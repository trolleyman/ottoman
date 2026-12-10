package agent

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/trolleyman/ottoman/internal/input"
)

// Cursor prediction through Wi-Fi stalls.
//
// Some phones' Wi-Fi holds their outgoing packets for ~100ms twice a second
// (measured: a plain ping to the phone spikes every 512 Wi-Fi time units), so
// a dragged cursor freezes and then jumps. While the phone's movements are
// overdue the cursor keeps going at the recent speed; when the late ones
// arrive they first pay back what was predicted, so the cursor still ends
// exactly where the finger put it. If the phone's own timestamps show it had
// actually stopped, the overshoot is undone. Nothing is ever delayed.
const (
	predictTick     = 8 * time.Millisecond
	predictMinGap   = 28 * time.Millisecond  // overdue: no move for this long mid-stroke
	predictMax      = 120 * time.Millisecond // never predict more than this much motion
	predictGiveUp   = 300 * time.Millisecond // nothing arrived: the finger lifted; undo
	predictMinSpeed = 0.05                   // px/ms; slower than this isn't worth predicting
	strokeBreak     = 150 * time.Millisecond // a gap this long (by the phone's clock) ends a stroke
)

type cursorPredictor struct {
	mu      sync.Mutex
	mouse   input.MouseController
	enabled bool

	active     bool      // a stroke is in progress
	lastArrive time.Time // when the last real move arrived
	lastClient float64   // the phone's timestamp on it (ms)
	vx, vy     float64   // recent velocity, px per phone-ms

	predicting   bool
	lastStep     time.Time
	predictedFor time.Duration // motion predicted so far this stall
	debtX, debtY float64       // predicted motion not yet matched by real moves
	debtFrom     float64       // phone time the prediction started from
}

func newCursorPredictor(mouse input.MouseController) *cursorPredictor {
	return &cursorPredictor{mouse: mouse, enabled: true}
}

// lockedMouse serialises every mouse operation with the predictor, so a
// predicted step can't interleave with a click or scroll mid-event.
type lockedMouse struct{ p *cursorPredictor }

func (m lockedMouse) MoveTo(x, y int) error { m.p.mu.Lock(); defer m.p.mu.Unlock(); return m.p.mouse.MoveTo(x, y) }
func (m lockedMouse) GetPosition() (int, int, error) {
	m.p.mu.Lock()
	defer m.p.mu.Unlock()
	return m.p.mouse.GetPosition()
}
func (m lockedMouse) MoveRelative(dx, dy float64) error {
	m.p.mu.Lock()
	defer m.p.mu.Unlock()
	m.p.settleLocked()
	return m.p.mouse.MoveRelative(dx, dy)
}
func (m lockedMouse) Click(b input.MouseButton) error {
	m.p.mu.Lock()
	defer m.p.mu.Unlock()
	m.p.settleLocked()
	return m.p.mouse.Click(b)
}
func (m lockedMouse) ButtonDown(b input.MouseButton) error {
	m.p.mu.Lock()
	defer m.p.mu.Unlock()
	m.p.settleLocked()
	return m.p.mouse.ButtonDown(b)
}
func (m lockedMouse) ButtonUp(b input.MouseButton) error {
	m.p.mu.Lock()
	defer m.p.mu.Unlock()
	m.p.settleLocked()
	return m.p.mouse.ButtonUp(b)
}
func (m lockedMouse) Scroll(dx, dy int, precise bool) error {
	m.p.mu.Lock()
	defer m.p.mu.Unlock()
	return m.p.mouse.Scroll(dx, dy, precise)
}

// SetEnabled follows the phone's "Cursor prediction" setting.
func (p *cursorPredictor) SetEnabled(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !on {
		p.settleLocked()
		p.active = false
	}
	p.enabled = on
}

// Move applies a real move from the phone, stamped with its clock.
func (p *cursorPredictor) Move(dx, dy, client float64, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.enabled {
		p.mouse.MoveRelative(dx, dy)
		return
	}
	if !p.active || client-p.lastClient > float64(strokeBreak/time.Millisecond) || client < p.lastClient {
		// A new stroke: whatever was predicted for the last one is overshoot.
		p.settleLocked()
		p.active, p.vx, p.vy = true, 0, 0
	} else if dt := client - p.lastClient; dt > 0 {
		// Velocity from the phone's clock, which the stall doesn't distort.
		const k = 0.4
		p.vx = p.vx*(1-k) + dx/dt*k
		p.vy = p.vy*(1-k) + dy/dt*k
	}
	ax, ay := dx, dy
	if p.debtX != 0 || p.debtY != 0 {
		ax, p.debtX = pay(dx, p.debtX)
		ay, p.debtY = pay(dy, p.debtY)
	}
	if ax != 0 || ay != 0 {
		p.mouse.MoveRelative(ax, ay)
	}
	// Once the phone's clock has passed the stretch we predicted, the late
	// moves are all in: any prediction they didn't use was overshoot.
	if p.predicting || p.debtX != 0 || p.debtY != 0 {
		covered := float64((predictMinGap + p.predictedFor) / time.Millisecond)
		if client >= p.debtFrom+covered {
			p.settleLocked()
		}
	}
	p.predicting = false
	p.lastArrive, p.lastClient = now, client
}

// End marks the finger lifting (sent by the phone, so it can arrive late).
func (p *cursorPredictor) End() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.settleLocked()
	p.active = false
}

// Tick predicts motion while the phone's moves are overdue.
func (p *cursorPredictor) Tick(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.enabled || !p.active {
		return
	}
	gap := now.Sub(p.lastArrive)
	if gap >= predictGiveUp {
		p.settleLocked()
		p.active = false
		return
	}
	if gap < predictMinGap || math.Hypot(p.vx, p.vy) < predictMinSpeed || p.predictedFor >= predictMax {
		return
	}
	if !p.predicting {
		p.predicting = true
		p.lastStep = p.lastArrive.Add(predictMinGap)
		if p.predictedFor == 0 {
			p.debtFrom = p.lastClient
		}
	}
	dt := min(now.Sub(p.lastStep), predictMax-p.predictedFor)
	if dt <= 0 {
		return
	}
	// Ease off over the prediction window rather than running at full speed.
	ease := 1 - 0.5*float64(p.predictedFor)/float64(predictMax)
	ms := float64(dt) / float64(time.Millisecond)
	sx, sy := p.vx*ms*ease, p.vy*ms*ease
	p.mouse.MoveRelative(sx, sy)
	p.debtX += sx
	p.debtY += sy
	p.predictedFor += dt
	p.lastStep = now
}

// settleLocked undoes any predicted motion that real moves haven't matched.
func (p *cursorPredictor) settleLocked() {
	if p.debtX != 0 || p.debtY != 0 {
		p.mouse.MoveRelative(-p.debtX, -p.debtY)
	}
	p.debtX, p.debtY = 0, 0
	p.predicting = false
	p.predictedFor = 0
}

// run ticks the predictor until ctx ends.
func (p *cursorPredictor) run(ctx context.Context) {
	t := time.NewTicker(predictTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			p.Tick(now)
		}
	}
}

// pay applies a real delta against outstanding predicted motion on one axis:
// motion in the predicted direction is absorbed until the debt is cleared.
func pay(d, debt float64) (apply, remaining float64) {
	if debt == 0 || d == 0 || (d > 0) != (debt > 0) {
		return d, debt
	}
	if math.Abs(d) <= math.Abs(debt) {
		return 0, debt - d
	}
	return d - debt, 0
}
