package agent

import (
	"log"
	"slices"
	"strings"
	"time"

	"github.com/trolleyman/ottoman/internal/api"
	"github.com/trolleyman/ottoman/internal/display"
)

// Pacing of the retry after the display server reverts a layout. Variables so
// tests don't have to wait for them.
var (
	// retryQuiet is how long the connected monitors must stay the same to count
	// as settled, and retrySettleMax bounds waiting for that.
	retryQuiet     = time.Second
	retrySettleMax = 2 * time.Second
	retryPoll      = 250 * time.Millisecond
	// retryCutoff is the latest a retry may start after the request arrived. It
	// takes about 3s to verify, and the controller gives up on the agent at 10s.
	retryCutoff = 5500 * time.Millisecond
)

// applyVerified applies a layout and, where the backend can tell, confirms it
// stuck. A monitor waking up drops off and re-appears, which makes the display
// server fall back to another configuration, so a reverted layout is applied
// once more when the monitors have settled - unless a newer switch than seq was
// requested meanwhile. Called with applyMu held.
func (a *Agent) applyVerified(layout api.Layout, seq uint64, started time.Time) (display.LayoutApplyResult, error) {
	v, ok := a.displayMgr.(display.VerifyingManager)
	if !ok {
		return display.LayoutApplyResult{Outcome: display.OutcomeUnverified}, a.displayMgr.ApplyLayoutConfig(layout)
	}
	result, err := v.ApplyLayoutConfigVerified(layout)
	if err != nil || result.Outcome != display.OutcomeRolledBack {
		return result, err
	}

	a.waitForMonitorsToSettle(seq)
	if a.switchSeq.Load() != seq || time.Since(started) > retryCutoff {
		return result, nil
	}
	log.Printf("Layout %q was reverted by the display server; trying once more", layout.Id)
	retried, err := v.ApplyLayoutConfigVerified(layout)
	if err != nil {
		log.Printf("Retrying layout %q failed: %v", layout.Id, err)
		return result, nil
	}
	if retried.Outcome.Ok() {
		// Including already-active: the display server came back to it by itself.
		return display.LayoutApplyResult{Outcome: display.OutcomeApplied, Detail: "layout is active after a second try"}, nil
	}
	return retried, nil
}

// waitForMonitorsToSettle waits for the connected monitors to stop changing,
// for retrySettleMax at most or until a newer switch is requested.
func (a *Agent) waitForMonitorsToSettle(seq uint64) {
	last, since := "", time.Now()
	for deadline := time.Now().Add(retrySettleMax); time.Now().Before(deadline); time.Sleep(retryPoll) {
		if a.switchSeq.Load() != seq {
			return
		}
		monitors, err := a.displayMgr.ListMonitors()
		if err != nil {
			continue
		}
		var ids []string
		for _, m := range monitors {
			ids = append(ids, m.Port+"="+m.Edid)
		}
		slices.Sort(ids)
		if now := strings.Join(ids, "\x00"); now != last {
			last, since = now, time.Now()
		} else if time.Since(since) >= retryQuiet {
			return
		}
	}
}
