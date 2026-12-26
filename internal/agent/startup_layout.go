package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/trolleyman/ottoman/internal/api"
	"github.com/trolleyman/ottoman/internal/display"
	"github.com/trolleyman/ottoman/internal/store"
)

// Choosing the layout the machine comes up in.
//
// Which screens to use follows from which ones are switched on: the TV off
// means the monitors (Normal), the TV on with the monitors off means the TV
// alone, and everything on means all of them. That is decided exactly once
// per login screen, by the greeter agent, because it's the first thing on
// screen after boot. The session inherits the decision instead of making its
// own: `agent prepare-session` runs before GNOME Shell and installs the chosen
// layout as the session's boot configuration, so the session's display server
// comes up in it directly - no probe, and no second switch after login.
//
// Probing is kept off the critical path so a boot never waits on it: the TV
// probe starts immediately, in parallel with the greeter's settle delay and
// the monitor checks, and a TV that doesn't answer within a couple of seconds
// counts as off. Nothing is applied when the screen is already right.

const (
	// loginScreenStateDir is where the greeter (gdm) leaves its decision for
	// the user's session. Created per boot by systemd-tmpfiles, owned by gdm
	// and group-readable by the user (see installGreeter), and on tmpfs, so a
	// decision never outlives the boot it was made for.
	loginScreenStateDir = "/run/ottoman"
	loginScreenChoice   = loginScreenStateDir + "/login-screen-layout.json"

	// tvConnectTimeout bounds the TCP connect that tells a TV that is
	// listening from one that is off. A TV on the LAN answers in milliseconds.
	tvConnectTimeout = 1500 * time.Millisecond
	// tvPanelTimeout bounds asking a listening TV whether its panel is lit.
	tvPanelTimeout = 3 * time.Second
	// networkWait bounds waiting for the network to come up at boot before
	// giving up on reaching the TV (and treating it as off). Only spent when
	// there is no route to the TV at all; a down TV on an up network costs
	// tvConnectTimeout.
	networkWait = 15 * time.Second

	// carriedLayoutGrace is how long after startup a request to switch the
	// session to the layout it inherited from the login screen is treated as
	// redundant. The controller re-sends a queued "on wake" layout to the
	// session when it comes up; it's already there, so re-applying it would
	// only blink the screens.
	carriedLayoutGrace = 2 * time.Minute
)

// startupChoice is the greeter's decision, as handed to the session.
type startupChoice struct {
	Layout string    `json:"layout"`
	At     time.Time `json:"at"`
}

// screenPower is one connected screen and whether it's switched on.
type screenPower struct {
	edid string
	tv   bool
	on   bool
}

// startupMonitorSet is the rule: TV off -> the monitors that are on; TV on and
// no monitor on -> the TVs; both -> everything that's on. ok is false when
// there's no TV involved (nothing to decide) or nothing is on at all (nothing
// to show, so leave the screens alone).
func startupMonitorSet(screens []screenPower) ([]string, bool) {
	var tvs, monitors []string
	anyTV := false
	for _, s := range screens {
		if s.tv {
			anyTV = true
			if s.on {
				tvs = append(tvs, s.edid)
			}
		} else if s.on {
			monitors = append(monitors, s.edid)
		}
	}
	if !anyTV {
		return nil, false
	}
	var set []string
	switch {
	case len(tvs) == 0:
		set = monitors
	case len(monitors) == 0:
		set = tvs
	default:
		set = append(monitors, tvs...)
	}
	return set, len(set) > 0
}

// layoutForSet picks the saved layout that uses exactly these screens,
// preferring the last one used when several do.
func layoutForSet(layouts *display.Layouts, set []string, last string) (api.Layout, bool) {
	id, ok := layouts.MatchBySet(set)
	if !ok {
		return api.Layout{}, false
	}
	if last != "" && last != id {
		if l, ok := layouts.Get(last); ok && sameMonitorSet(l, set) {
			id = last
		}
	}
	return layouts.Get(id)
}

// knownIdentities is every monitor identity Ottoman has saved, for resolving
// the identity a screen reports now (see display.ResolveIdentity).
func (a *Agent) knownIdentities() []string {
	seen := map[string]bool{}
	var out []string
	add := func(e string) {
		if e != "" && !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	for _, e := range a.registry.List() {
		add(e.Edid)
	}
	for _, l := range a.layouts.List() {
		for _, lm := range l.Monitors {
			add(lm.Edid)
		}
	}
	return out
}

// chooseLoginScreenLayout is the greeter's startup decision (see the top of
// this file). Falls back to matchSessionArrangement when no TV is involved.
func (a *Agent) chooseLoginScreenLayout() {
	// A decision from an earlier login screen this boot must not be inherited
	// by the next session if this one decides nothing.
	if err := os.Remove(loginScreenChoice); err != nil && !os.IsNotExist(err) {
		log.Printf("Greeter: cannot clear the previous layout decision: %v", err)
	}

	// Start the TV probes first: they're the slow part, and nothing about them
	// depends on the display having settled.
	tvs := map[string]chan bool{}
	for _, e := range a.registry.List() {
		if e.Backend != store.BackendTV {
			continue
		}
		host, ok := a.tv.Host(e.Edid)
		if !ok {
			continue
		}
		ch := make(chan bool, 1)
		tvs[e.Edid] = ch
		go func(edid, host string) { ch <- a.tvPanelOn(edid, host) }(e.Edid, host)
	}
	if len(tvs) == 0 {
		time.Sleep(greeterSettle)
		a.matchSessionArrangement()
		return
	}

	time.Sleep(greeterSettle)
	monitors, err := a.displayMgr.ListMonitors()
	if err != nil {
		log.Printf("Greeter: cannot read displays: %v", err)
		return
	}

	known := a.knownIdentities()
	var screens []screenPower
	for _, m := range monitors {
		if m.Edid == "" {
			continue
		}
		edid := display.ResolveIdentity(m.Edid, known)
		_, isTV := tvs[edid]
		screens = append(screens, screenPower{edid: edid, tv: isTV})
	}
	// The monitor checks run while the TV probes finish.
	var wg sync.WaitGroup
	for i := range screens {
		wg.Add(1)
		go func(s *screenPower) {
			defer wg.Done()
			if s.tv {
				s.on = <-tvs[s.edid]
			} else {
				s.on = a.monitorOn(s.edid)
			}
		}(&screens[i])
	}
	wg.Wait()

	set, ok := startupMonitorSet(screens)
	if !ok {
		log.Printf("Greeter: nothing to decide (screens: %s); leaving the login screen as-is", describeScreens(screens))
		return
	}
	layout, ok := layoutForSet(a.layouts, set, store.LoadCurrentLayout())
	if !ok {
		log.Printf("Greeter: no saved layout uses exactly %v (screens: %s); leaving the login screen as-is", set, describeScreens(screens))
		return
	}
	if a.explicitSwitch.Load() {
		log.Printf("Greeter: a layout was requested while deciding; keeping it")
		return
	}

	if current, ok := a.layouts.GetClosest(monitors, layout.Id); ok && current == layout.Id {
		log.Printf("Greeter: already in %q (screens: %s)", layoutLabel(layout), describeScreens(screens))
	} else if err := a.displayMgr.ApplyLayoutConfig(layout); err != nil {
		log.Printf("Greeter: failed to apply %q: %v", layoutLabel(layout), err)
		return
	} else {
		log.Printf("Greeter: switched to %q (screens: %s)", layoutLabel(layout), describeScreens(screens))
	}
	a.currentLayout = layout.Id
	writeLoginScreenChoice(layout.Id)
}

// tvPanelOn reports whether a TV's panel is lit, within a couple of seconds
// on an up network. A TV that doesn't accept a connection is off; one that
// does may still be in standby (Quick Start+ keeps its network up), so it is
// asked. At boot the network may not be up yet - the dial fails at once with
// no route - and only then is it worth waiting, up to networkWait.
func (a *Agent) tvPanelOn(edid, host string) bool {
	deadline := time.Now().Add(networkWait)
	addr := net.JoinHostPort(host, "3001")
	for {
		conn, err := net.DialTimeout("tcp", addr, tvConnectTimeout)
		if err == nil {
			conn.Close()
			ctx, cancel := context.WithTimeout(context.Background(), tvPanelTimeout)
			defer cancel()
			return a.tv.Reachable(ctx, edid)
		}
		if !errors.Is(err, syscall.ENETUNREACH) || time.Now().After(deadline) {
			return false
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// monitorOn reports whether a connected monitor is switched on. A monitor
// that's off stops answering DDC/CI, so one read settles it. Where DDC can't
// be used (no i2c access, or no bus for this monitor) being connected is all
// there is to go on, and counts as on.
func (a *Agent) monitorOn(edid string) bool {
	// Access first: resolving the backend of an unregistered monitor runs
	// display detection, which without access falls back to a slow scan.
	if !i2cAccessible() {
		return true
	}
	backend := a.control.backendFor(edid)
	if backend != store.BackendDDC && backend != store.BackendI2C {
		return true
	}
	bus, ok := a.control.ddcBusFor(edid)
	if !ok {
		return true
	}
	_, err := ddcGetBrightness(backend, bus)
	return err == nil
}

// i2cAccessible reports whether this process may use the i2c buses. Checked
// first because the greeter (gdm) only can after host-setup adds it to the
// i2c group, and display detection without access falls back to a slow
// ddcutil scan.
func i2cAccessible() bool {
	buses, _ := filepath.Glob("/dev/i2c-*")
	for _, b := range buses {
		if f, err := os.OpenFile(b, os.O_RDWR, 0); err == nil {
			f.Close()
			return true
		}
	}
	return false
}

func describeScreens(screens []screenPower) string {
	s := ""
	for i, sc := range screens {
		if i > 0 {
			s += ", "
		}
		state := "off"
		if sc.on {
			state = "on"
		}
		kind := ""
		if sc.tv {
			kind = " (TV)"
		}
		s += sc.edid + kind + " " + state
	}
	return s
}

func layoutLabel(l api.Layout) string {
	if l.Name != "" {
		return l.Name
	}
	return l.Id
}

// writeLoginScreenChoice hands the greeter's layout to the next session.
// Best-effort: without it the session just starts in its own configuration.
func writeLoginScreenChoice(id string) {
	data, err := json.Marshal(startupChoice{Layout: id, At: time.Now()})
	if err != nil {
		return
	}
	if err := atomicWrite(loginScreenChoice, data, 0o640); err != nil {
		log.Printf("Greeter: cannot hand the layout to the session (run `ottoman agent host-setup --greeter`): %v", err)
	}
}

func readLoginScreenChoice() (startupChoice, bool) {
	data, err := os.ReadFile(loginScreenChoice)
	if err != nil {
		return startupChoice{}, false
	}
	var c startupChoice
	if json.Unmarshal(data, &c) != nil || c.Layout == "" {
		return startupChoice{}, false
	}
	return c, true
}

// choiceConsumedPath records which greeter decision a session has already
// taken up, so restarting the agent mid-session (a redeploy, a crash) never
// drags the display back to the login screen's layout. The user's runtime dir
// lasts exactly as long as the boot, like the decision itself.
func choiceConsumedPath() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "ottoman-"+strconv.Itoa(os.Getuid()))
	}
	return filepath.Join(dir, "ottoman-login-screen-layout-taken")
}

func choiceConsumed(c startupChoice) bool {
	data, err := os.ReadFile(choiceConsumedPath())
	return err == nil && string(data) == c.At.Format(time.RFC3339Nano)
}

func markChoiceConsumed(c startupChoice) {
	path := choiceConsumedPath()
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(c.At.Format(time.RFC3339Nano)), 0o600); err != nil {
		log.Printf("Warning: cannot record taking up the login screen's layout: %v", err)
	}
}

// preparedBootConfigsPath holds every layout rendered as a boot configuration
// by the last session (see display.PreparedBootConfig).
func preparedBootConfigsPath() string {
	return filepath.Join(store.DataDir(), "prepared-boot-configs.json")
}

var prepareMu sync.Mutex

// prepareBootConfigs renders the saved layouts for `agent prepare-session` to
// install before a later session starts. Cheap: one display-server query.
func (a *Agent) prepareBootConfigs() {
	p, ok := a.displayMgr.(display.BootConfigPreparer)
	if !ok || a.greeter {
		return
	}
	prepareMu.Lock()
	defer prepareMu.Unlock()
	configs, err := p.PrepareBootConfigs(a.layouts.List())
	if err != nil {
		log.Printf("Warning: cannot prepare layouts for the next login: %v", err)
		return
	}
	data, err := json.MarshalIndent(configs, "", "  ")
	if err != nil {
		return
	}
	if err := atomicWrite(preparedBootConfigsPath(), data, 0o644); err != nil {
		log.Printf("Warning: cannot save layouts prepared for the next login: %v", err)
	}
}

// PrepareSession installs the login screen's layout as this session's boot
// configuration. Run (by ottoman-session-prep.service) before GNOME Shell
// starts, so the session comes up in that layout rather than switching to it.
// Every failure leaves the configuration alone; the session agent then
// switches after login instead.
func PrepareSession() error {
	c, ok := readLoginScreenChoice()
	if !ok {
		log.Println("No layout decided at the login screen; starting in the saved configuration")
		return nil
	}
	if choiceConsumed(c) {
		log.Printf("The login screen's layout %q was already taken up this boot", c.Layout)
		return nil
	}
	data, err := os.ReadFile(preparedBootConfigsPath())
	if err != nil {
		log.Printf("No prepared layouts (%v); the agent will switch to %q after login", err, c.Layout)
		return nil
	}
	var configs map[string]display.PreparedBootConfig
	if err := json.Unmarshal(data, &configs); err != nil {
		log.Printf("Prepared layouts are unreadable (%v); the agent will switch to %q after login", err, c.Layout)
		return nil
	}
	p, ok := configs[c.Layout]
	if !ok {
		log.Printf("Layout %q isn't prepared; the agent will switch to it after login", c.Layout)
		return nil
	}
	backupBootConfig()
	if err := display.InstallPreparedBootConfig(p); err != nil {
		log.Printf("Cannot start the session in %q (%v); the agent will switch to it after login", c.Layout, err)
		return nil
	}
	log.Printf("The session will start in the login screen's layout %q", c.Layout)
	return nil
}

// takeUpLoginScreenLayout runs once at session-agent startup. It doesn't
// decide anything: it confirms the session came up in the layout the login
// screen chose (prepare-session normally sees to that) and switches only when
// it didn't.
func (a *Agent) takeUpLoginScreenLayout() {
	c, ok := readLoginScreenChoice()
	if !ok || choiceConsumed(c) {
		return
	}
	markChoiceConsumed(c)
	layout, ok := a.layouts.Get(c.Layout)
	if !ok {
		return
	}
	monitors, err := a.displayMgr.ListMonitors()
	if err != nil {
		log.Printf("Startup: cannot read displays: %v", err)
		return
	}
	if current, ok := a.layouts.GetClosest(monitors, layout.Id); ok && current == layout.Id {
		log.Printf("Startup: the session came up in the login screen's layout %q", layoutLabel(layout))
	} else if a.explicitSwitch.Load() {
		return
	} else if err := a.displayMgr.ApplyLayoutConfig(layout); err != nil {
		log.Printf("Startup: failed to apply the login screen's layout %q: %v", layoutLabel(layout), err)
		return
	} else {
		log.Printf("Startup: switched to the login screen's layout %q", layoutLabel(layout))
	}
	a.currentLayout = layout.Id
	a.recordCurrentLayout(layout.Id)
	a.carriedMu.Lock()
	a.carried, a.carriedAt = layout.Id, time.Now()
	a.carriedMu.Unlock()
}

// alreadyCarried reports whether switching to id would only repeat the layout
// the session just inherited from the login screen (see carriedLayoutGrace).
func (a *Agent) alreadyCarried(id string) bool {
	a.carriedMu.Lock()
	carried, at := a.carried, a.carriedAt
	a.carriedMu.Unlock()
	if carried == "" || carried != id || time.Since(at) > carriedLayoutGrace {
		return false
	}
	monitors, err := a.displayMgr.ListMonitors()
	if err != nil {
		return false
	}
	current, ok := a.layouts.GetClosest(monitors, id)
	return ok && current == id
}

// reconcileBootConfig keeps the TV out of the session's persisted boot
// configuration. prepare-session may have installed a layout with the TV in
// it for this boot; rewriting it from the live arrangement minus the TV means
// a later boot that doesn't go through the login screen's decision still
// comes up on the monitors. Writes nothing when the file is already right.
func (a *Agent) reconcileBootConfig() {
	bc, ok := a.displayMgr.(display.BootConfigManager)
	if !ok {
		return
	}
	if err := bc.ReconcileBootConfig(); err != nil {
		log.Printf("Startup: could not reconcile the boot configuration: %v", err)
	}
	a.restoreBootConfigIfTVOnly()
}

// bootConfigBackupPath keeps the session's boot configuration as it was before
// prepare-session replaced it, for restoreBootConfigIfTVOnly.
func bootConfigBackupPath() string {
	return filepath.Join(filepath.Dir(choiceConsumedPath()), "ottoman-monitors.xml.before")
}

func monitorsXMLPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "monitors.xml")
}

func backupBootConfig() {
	_ = os.Remove(bootConfigBackupPath())
	if path := monitorsXMLPath(); path != "" {
		if data, err := os.ReadFile(path); err == nil {
			_ = os.WriteFile(bootConfigBackupPath(), data, 0o600)
		}
	}
}

// restoreBootConfigIfTVOnly undoes prepare-session when the session is on the
// TV alone. Reconciling can't remove the TV from such a configuration - there
// would be no screen left - so without this a TV-only login would become the
// boot default for any later boot that skips the login screen's decision.
func (a *Agent) restoreBootConfigIfTVOnly() {
	backup := bootConfigBackupPath()
	data, err := os.ReadFile(backup)
	if err != nil {
		return
	}
	defer os.Remove(backup)
	monitors, err := a.displayMgr.ListMonitors()
	if err != nil {
		return
	}
	active := 0
	for _, m := range monitors {
		if m.Active == nil {
			continue
		}
		active++
		if a.control.backendFor(m.Edid) != store.BackendTV {
			return
		}
	}
	if active == 0 {
		return
	}
	if path := monitorsXMLPath(); path != "" {
		if err := atomicWrite(path, data, 0o644); err != nil {
			log.Printf("Startup: cannot restore the boot configuration: %v", err)
		}
	}
}
