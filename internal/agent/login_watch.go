package agent

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/trolleyman/ottoman/internal/api"
	"github.com/trolleyman/ottoman/internal/display"
	"github.com/trolleyman/ottoman/internal/store"
)

// Following the screens while the login screen is up.
//
// The startup decision is made once, but the login screen can stay up for a
// long time after it, and screens get switched on and off meanwhile - by the
// user, and by the display server re-arranging itself when one appears. So the
// greeter keeps watching until login:
//
//   - The decision handed to the session always names the layout on screen,
//     whoever put it there, so logging in never changes which screens are used.
//   - A monitor that appears while the TV is on brings up the layout with both.
//   - A TV that is switched off while it's in use hands over to the monitors.
//
// A layout requested by the user outranks an appearing monitor, but not its own
// TV being switched off: that would leave the login screen on a dark panel.
//
// Monitors are followed by whether they're connected, not by asking them over
// DDC/CI: polling the bus stutters the display, and some monitors fail the read
// while on. Nothing here runs in the session.

const (
	// loginWatchInterval paces reading the arrangement. A change is acted on
	// once two reads in a row agree, since a waking monitor drops and re-appears.
	loginWatchInterval = 2 * time.Second
	// tvWatchInterval paces asking the TV whether it's on, and tvOffReads is how
	// many answers in a row it takes to believe it was switched off.
	tvWatchInterval = 3 * time.Second
	tvOffReads      = 2
)

// tvPower is what a TV said about its panel. A TV that can't be asked is
// unknown, which is no evidence that it was switched off.
type tvPower int

const (
	tvUnknown tvPower = iota
	tvOff
	tvOn
)

// tvWatch turns a TV's individual answers into a settled on/off state.
type tvWatch struct {
	mu     sync.Mutex
	on     map[string]bool
	misses map[string]int
}

func (w *tvWatch) observe(edid string, p tvPower) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.on == nil {
		w.on, w.misses = map[string]bool{}, map[string]int{}
	}
	switch p {
	case tvOn:
		w.on[edid], w.misses[edid] = true, 0
	case tvOff:
		if w.misses[edid]++; w.misses[edid] >= tvOffReads {
			w.on[edid] = false
		}
	}
}

func (w *tvWatch) snapshot() map[string]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]bool, len(w.on))
	for edid, on := range w.on {
		out[edid] = on
	}
	return out
}

// loginWatch follows the screens at the login screen. It only holds what was
// last seen; deciding and applying are the agent's.
type loginWatch struct {
	tvs      map[string]bool // the configured TVs
	monitors []string        // connected non-TV monitors, once settled
	seeded   bool            // whether monitors holds a read yet
	tvsOn    map[string]bool
	last     string // the previous read, to tell when the screens have settled
}

// screenChange is what happened to the screens since the last settled read.
type screenChange struct {
	arrived bool     // a monitor appeared
	tvsOff  []string // TVs that were on and no longer are
}

// connectedMonitors lists the connected screens that aren't TVs, sorted.
func (w *loginWatch) connectedMonitors(screens []liveScreen) []string {
	var out []string
	for _, s := range screens {
		if !w.tvs[s.edid] {
			out = append(out, s.edid)
		}
	}
	slices.Sort(out)
	return out
}

// observe takes one read of the screens. settled is false while they're still
// changing, in which case nothing is reported and the change is kept for later.
func (w *loginWatch) observe(screens []liveScreen, layout string, tvsOn map[string]bool) (change screenChange, settled bool) {
	sig := layout
	for _, s := range screens {
		sig += "\x00" + s.edid
		if s.lit {
			sig += "*"
		}
	}
	settled = sig == w.last
	w.last = sig
	if !settled {
		return screenChange{}, false
	}

	monitors := w.connectedMonitors(screens)
	for _, m := range monitors {
		if w.seeded && !slices.Contains(w.monitors, m) {
			change.arrived = true
		}
	}
	for edid, was := range w.tvsOn {
		if was && !tvsOn[edid] {
			change.tvsOff = append(change.tvsOff, edid)
		}
	}
	w.monitors, w.seeded, w.tvsOn = monitors, true, tvsOn
	return change, true
}

// liveScreen is a connected screen, by its saved identity, and whether the
// display server is using it.
type liveScreen struct {
	edid string
	lit  bool
}

// liveScreens resolves the identities the screens report now to the saved ones.
func (a *Agent) liveScreens(monitors []api.Monitor) []liveScreen {
	known := a.knownIdentities()
	var out []liveScreen
	for _, m := range monitors {
		if m.Edid != "" {
			out = append(out, liveScreen{display.ResolveIdentity(m.Edid, known), m.Active != nil})
		}
	}
	return out
}

func litSet(screens []liveScreen) []string {
	var out []string
	for _, s := range screens {
		if s.lit {
			out = append(out, s.edid)
		}
	}
	return out
}

// liveLayout is the saved layout on screen, or failing an exact match the one
// using the same screens (the display server may arrange them its own way).
func (a *Agent) liveLayout(monitors []api.Monitor, screens []liveScreen) string {
	if id, ok := a.layouts.GetClosest(monitors, a.currentLayout); ok {
		return id
	}
	if l, ok := layoutForSet(a.layouts, litSet(screens), store.LoadCurrentLayout()); ok {
		return l.Id
	}
	return ""
}

// runLoginScreen makes the startup decision and then follows the screens until
// the greeter exits.
func (a *Agent) runLoginScreen(ctx context.Context) {
	w := &loginWatch{tvs: map[string]bool{}}
	for _, e := range a.registry.TVEntries() {
		w.tvs[e.Edid] = true
	}
	if monitors := a.chooseLoginScreenLayout(); monitors != nil {
		w.monitors, w.seeded = w.connectedMonitors(a.liveScreens(monitors)), true
	}
	if len(w.tvs) == 0 {
		return // no choice between screens to follow
	}

	tvs := &tvWatch{}
	for edid := range w.tvs {
		go func() {
			for {
				tvs.observe(edid, a.askTVPower(ctx, edid))
				if !sleepContext(ctx, tvWatchInterval) {
					return
				}
			}
		}()
	}
	for sleepContext(ctx, loginWatchInterval) {
		a.followScreens(w, tvs.snapshot())
	}
}

// followScreens takes one read of the login screen and acts on what changed.
func (a *Agent) followScreens(w *loginWatch, tvsOn map[string]bool) {
	started := time.Now()
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	seq := a.switchSeq.Load()

	monitors, err := a.displayMgr.ListMonitors()
	if err != nil {
		return
	}
	screens := a.liveScreens(monitors)
	current := a.liveLayout(monitors, screens)
	change, settled := w.observe(screens, current, tvsOn)
	if !settled || len(litSet(screens)) == 0 {
		return
	}

	if target, why := a.followTarget(w, screens, change); target.Id != "" && target.Id != current {
		result, err := a.applyVerified(target, seq, started)
		switch {
		case err != nil:
			log.Printf("Greeter: %s, but %q failed to apply: %v", why, layoutLabel(target), err)
		case !result.Outcome.Ok():
			log.Printf("Greeter: %s, but %q did not take effect: %s", why, layoutLabel(target), result.Detail)
		default:
			log.Printf("Greeter: %s; switched to %q", why, layoutLabel(target))
			current = target.Id
		}
	}
	if current != "" {
		a.currentLayout = current
	}
	recordLoginScreenLayout(current)
}

// followTarget picks the layout a change calls for; empty for none.
func (a *Agent) followTarget(w *loginWatch, screens []liveScreen, change screenChange) (api.Layout, string) {
	usesDarkTV := func(edids []string) bool {
		return slices.ContainsFunc(edids, func(e string) bool { return slices.Contains(change.tvsOff, e) })
	}
	if picked, ok := a.layouts.Get(a.picked); ok {
		var edids []string
		for _, m := range picked.Monitors {
			edids = append(edids, m.Edid)
		}
		if usesDarkTV(edids) {
			a.picked = ""
		} else if change.arrived {
			return picked, "a monitor appeared, keeping the requested layout"
		}
	}

	why := ""
	switch {
	case usesDarkTV(litSet(screens)):
		why = "the TV was switched off"
	case change.arrived:
		why = "a monitor appeared"
	default:
		return api.Layout{}, ""
	}
	set := slices.Clone(w.monitors)
	for _, s := range screens {
		if w.tvsOn[s.edid] {
			set = append(set, s.edid)
		}
	}
	layout, ok := layoutForSet(a.layouts, set, store.LoadCurrentLayout())
	if !ok {
		log.Printf("Greeter: %s, but no saved layout uses exactly [%s]; leaving the login screen as-is", why, strings.Join(set, ", "))
	}
	return layout, why
}

// recordLoginScreenLayout keeps the decision handed to the session in step with
// the screen. With no saved layout on screen there's nothing to hand over, and
// a stale decision would move the session elsewhere, so it is withdrawn.
func recordLoginScreenLayout(id string) {
	c, ok := readLoginScreenChoice()
	switch {
	case id == "" && ok:
		if err := os.Remove(loginScreenChoice); err != nil {
			log.Printf("Greeter: cannot withdraw the layout decision: %v", err)
			return
		}
		log.Printf("Greeter: no saved layout matches the login screen; the session will use its own configuration")
	case id != "" && c.Layout != id:
		writeLoginScreenChoice(id)
		log.Printf("Greeter: the session will start in %q", id)
	}
}

// askTVPower asks a TV once whether its panel is lit. Not accepting connections
// means off. A failure after that, or having no network, says nothing about it.
func (a *Agent) askTVPower(ctx context.Context, edid string) tvPower {
	host, ok := a.tv.Host(edid)
	if !ok {
		return tvUnknown
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, "3001"), tvConnectTimeout)
	if errors.Is(err, syscall.ENETUNREACH) {
		return tvUnknown
	}
	if err != nil {
		return tvOff
	}
	conn.Close()
	ctx, cancel := context.WithTimeout(ctx, tvPanelTimeout)
	defer cancel()
	on, err := a.tv.PanelOn(ctx, edid)
	switch {
	case err != nil:
		return tvUnknown
	case on:
		return tvOn
	default:
		return tvOff
	}
}

// sleepContext waits for d; false means ctx ended first.
func sleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
