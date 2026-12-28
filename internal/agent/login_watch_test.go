package agent

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/trolleyman/ottoman/internal/api"
	"github.com/trolleyman/ottoman/internal/display"
	"github.com/trolleyman/ottoman/internal/store"
)

// fakeDisplay is a display server with a set of connected screens, of which the
// active layout's are lit. outcomes scripts successive verified applies.
type fakeDisplay struct {
	layouts   *display.Layouts
	connected []string
	active    string
	applied   []string
	outcomes  []display.LayoutApplyOutcome
	onApply   func()
	err       error // fails every apply
}

func (d *fakeDisplay) ListMonitors() ([]api.Monitor, error) {
	layout, _ := d.layouts.Get(d.active)
	var out []api.Monitor
	for _, id := range d.connected {
		m := api.Monitor{Edid: id}
		for _, lm := range layout.Monitors {
			if lm.Edid == id {
				m.Active = &api.ActiveMonitor{Width: lm.Width, Height: lm.Height}
			}
		}
		out = append(out, m)
	}
	return out, nil
}

func (d *fakeDisplay) ApplyLayoutConfig(l api.Layout) error {
	_, err := d.ApplyLayoutConfigVerified(l)
	return err
}

func (d *fakeDisplay) ApplyLayoutConfigVerified(l api.Layout) (display.LayoutApplyResult, error) {
	d.applied = append(d.applied, l.Id)
	if d.err != nil {
		return display.LayoutApplyResult{}, d.err
	}
	if d.onApply != nil {
		d.onApply()
	}
	outcome := display.OutcomeApplied
	if len(d.outcomes) > 0 {
		outcome, d.outcomes = d.outcomes[0], d.outcomes[1:]
	}
	if outcome.Ok() {
		d.active = l.Id
	}
	return display.LayoutApplyResult{Outcome: outcome}, nil
}

func loginScreenAgent(t *testing.T, connected ...string) (*Agent, *fakeDisplay, *loginWatch) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dir)
	oldChoice, oldQuiet, oldMax, oldPoll := loginScreenChoice, retryQuiet, retrySettleMax, retryPoll
	loginScreenChoice = filepath.Join(dir, "choice.json")
	retryQuiet, retrySettleMax, retryPoll = time.Millisecond, 20*time.Millisecond, time.Millisecond
	t.Cleanup(func() {
		loginScreenChoice, retryQuiet, retrySettleMax, retryPoll = oldChoice, oldQuiet, oldMax, oldPoll
	})

	mons := func(ids ...string) []api.LayoutMonitor {
		var out []api.LayoutMonitor
		for _, id := range ids {
			out = append(out, api.LayoutMonitor{Edid: id, Width: 1920, Height: 1080})
		}
		return out
	}
	layouts := display.NewLayoutsFromSlice([]api.Layout{
		{Id: "normal", Monitors: mons(leftID, mainID)},
		{Id: "tv", Monitors: mons(tvID)},
		{Id: "with-tv", Monitors: mons(leftID, mainID, tvID)},
	})
	registry, err := store.NewRegistry(filepath.Join(dir, "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDisplay{layouts: layouts, connected: connected, active: "tv"}
	a := &Agent{layouts: layouts, registry: registry, displayMgr: d, greeter: true}
	w := &loginWatch{tvs: map[string]bool{tvID: true}}
	return a, d, w
}

// settle reads the screens until a change would have been acted on and seen.
func settle(a *Agent, w *loginWatch, tv bool) {
	for range 4 {
		a.followScreens(w, map[string]bool{tvID: tv})
	}
}

func wantLogin(t *testing.T, d *fakeDisplay, layout string) {
	t.Helper()
	c, _ := readLoginScreenChoice()
	if d.active != layout || c.Layout != layout {
		t.Fatalf("screen shows %q and the session gets %q, want %q for both (applied %v)", d.active, c.Layout, layout, d.applied)
	}
}

func pick(t *testing.T, a *Agent, layout string) {
	t.Helper()
	resp, err := a.SwitchLayout(context.Background(), api.SwitchLayoutRequestObject{Body: &api.SwitchLayoutJSONRequestBody{Layout: layout}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.(api.SwitchLayout200JSONResponse); !ok {
		t.Fatalf("switch to %q: %#v", layout, resp)
	}
}

// The boot this was written for: up on the TV, monitors switched on (GNOME
// moves to them by itself), TV switched off, log in.
func TestLoginScreenFollowsTheScreens(t *testing.T) {
	a, d, w := loginScreenAgent(t, tvID, leftID)
	writeLoginScreenChoice("tv")
	settle(a, w, true)
	wantLogin(t, d, "tv")

	d.connected = []string{tvID, leftID, mainID}
	d.active = "normal"
	settle(a, w, true)
	wantLogin(t, d, "with-tv")

	settle(a, w, false)
	wantLogin(t, d, "normal")
	if len(d.applied) != 2 {
		t.Errorf("applied %v, want one switch per change", d.applied)
	}

	// Coming back on is not a reason to move.
	settle(a, w, true)
	wantLogin(t, d, "normal")
}

func TestLoginChoiceFollowsTheDisplayServersOwnSwitch(t *testing.T) {
	a, d, w := loginScreenAgent(t, tvID, leftID, mainID)
	writeLoginScreenChoice("tv")
	settle(a, w, true)
	d.active = "normal"
	settle(a, w, true)
	wantLogin(t, d, "normal")
	if len(d.applied) != 0 {
		t.Errorf("applied %v, want nothing", d.applied)
	}
}

func TestLoginChoiceWithdrawnWhenNoLayoutMatches(t *testing.T) {
	a, d, w := loginScreenAgent(t, tvID, leftID)
	writeLoginScreenChoice("tv")
	d.layouts.Set(api.Layout{Id: "left", Monitors: []api.LayoutMonitor{{Edid: leftID}}})
	d.active = "left"
	a.layouts = display.NewLayoutsFromSlice([]api.Layout{{Id: "tv", Monitors: []api.LayoutMonitor{{Edid: tvID}}}})
	settle(a, w, true)
	if c, ok := readLoginScreenChoice(); ok {
		t.Errorf("session still gets %q", c.Layout)
	}
}

func TestPickedLayoutOutranksAppearingMonitor(t *testing.T) {
	a, d, w := loginScreenAgent(t, tvID, leftID)
	settle(a, w, true)
	pick(t, a, "tv")
	d.connected = append(d.connected, mainID)
	d.active = "normal" // the display server's own reaction
	settle(a, w, true)
	wantLogin(t, d, "tv")

	// But a pick can't hold the login screen on a TV that was switched off.
	settle(a, w, false)
	wantLogin(t, d, "normal")
}

func TestLoginWatchWaitsForScreensToSettle(t *testing.T) {
	w := &loginWatch{tvs: map[string]bool{tvID: true}}
	base := []liveScreen{{tvID, true}}
	both := []liveScreen{{tvID, true}, {mainID, false}}
	w.observe(base, "tv", nil)
	if c, _ := w.observe(base, "tv", nil); c.arrived {
		t.Error("the first read reported an arrival")
	}
	if c, settled := w.observe(both, "tv", nil); settled || c.arrived {
		t.Error("acted on a single read")
	}
	if _, settled := w.observe(base, "tv", nil); settled {
		t.Error("a flapping monitor counted as settled")
	}
	w.observe(both, "tv", nil)
	if c, settled := w.observe(both, "tv", nil); !settled || !c.arrived {
		t.Error("missed a monitor that stayed")
	}
}

func TestTVWatchNeedsRepeatedOffAnswers(t *testing.T) {
	w := &tvWatch{}
	for i, step := range []struct {
		p    tvPower
		want bool
	}{{tvOff, false}, {tvOn, true}, {tvOff, true}, {tvOn, true}, {tvOff, true}, {tvUnknown, true}, {tvUnknown, true}, {tvOff, false}} {
		w.observe(tvID, step.p)
		if got := w.snapshot()[tvID]; got != step.want {
			t.Fatalf("step %d: on=%v, want %v", i, got, step.want)
		}
	}
}

func TestRevertedLayoutIsRetriedOnce(t *testing.T) {
	back, ok := display.OutcomeRolledBack, display.OutcomeApplied
	for _, tc := range []struct {
		name     string
		outcomes []display.LayoutApplyOutcome
		late     time.Duration
		newer    bool
		want     display.LayoutApplyOutcome
		applies  int
	}{
		{"sticks first time", []display.LayoutApplyOutcome{ok}, 0, false, ok, 1},
		{"sticks on the retry", []display.LayoutApplyOutcome{back, ok}, 0, false, ok, 2},
		{"came back by itself", []display.LayoutApplyOutcome{back, display.OutcomeAlreadyActive}, 0, false, ok, 2},
		{"reverted twice", []display.LayoutApplyOutcome{back, back, ok}, 0, false, back, 2},
		{"never matched", []display.LayoutApplyOutcome{display.OutcomeMismatch, ok}, 0, false, display.OutcomeMismatch, 1},
		{"no time left", []display.LayoutApplyOutcome{back, ok}, time.Minute, false, back, 1},
		{"newer request waiting", []display.LayoutApplyOutcome{back, ok}, 0, true, back, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, d, _ := loginScreenAgent(t, tvID, leftID, mainID)
			d.outcomes = tc.outcomes
			if tc.newer {
				d.onApply = func() { a.switchSeq.Add(1) }
			}
			layout, _ := a.layouts.Get("normal")
			got, err := a.applyVerified(layout, 0, time.Now().Add(-tc.late))
			if err != nil || got.Outcome != tc.want || len(d.applied) != tc.applies {
				t.Errorf("got %v after %d applies (err %v), want %v after %d", got.Outcome, len(d.applied), err, tc.want, tc.applies)
			}
		})
	}
}

func TestAFailedSwitchIsNotAChoice(t *testing.T) {
	a, d, _ := loginScreenAgent(t, tvID, leftID)
	d.err = errors.New("layout monitor is not connected")
	resp, err := a.SwitchLayout(context.Background(), api.SwitchLayoutRequestObject{Body: &api.SwitchLayoutJSONRequestBody{Layout: "normal"}})
	if _, refused := resp.(api.SwitchLayout500JSONResponse); err != nil || !refused {
		t.Fatalf("SwitchLayout = %T, %v; want a 500", resp, err)
	}
	// Counting it would stop the login screen from turning the TV on.
	if got := a.switchSeq.Load(); got != 0 {
		t.Errorf("switchSeq = %d after a failed switch, want 0", got)
	}

	d.err = nil
	pick(t, a, "tv")
	if got := a.switchSeq.Load(); got != 1 {
		t.Errorf("switchSeq = %d after a switch that worked, want 1", got)
	}
}
