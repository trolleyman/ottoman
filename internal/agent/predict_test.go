package agent

import (
	"math"
	"testing"
	"time"

	"github.com/trolleyman/ottoman/internal/input"
)

type trackingMouse struct {
	input.MouseController
	x, y  float64
	moves int
}

func (m *trackingMouse) MoveRelative(dx, dy float64) error { m.x += dx; m.y += dy; m.moves++; return nil }

type predictSim struct {
	t     *testing.T
	p     *cursorPredictor
	mouse *trackingMouse
	base  time.Time
	now   time.Duration
}

func newPredictSim(t *testing.T) *predictSim {
	m := &trackingMouse{}
	return &predictSim{t: t, p: newCursorPredictor(m), mouse: m, base: time.Unix(0, 0)}
}

// advance runs the predictor's ticker up to `to`.
func (s *predictSim) advance(to time.Duration) {
	for s.now+predictTick <= to {
		s.now += predictTick
		s.p.Tick(s.base.Add(s.now))
	}
	s.now = to
}
func (s *predictSim) move(dx float64, client time.Duration) {
	s.p.Move(dx, 0, float64(client/time.Millisecond), s.base.Add(s.now))
}

// A finger moving steadily at 0.5px/ms whose moves stall for 100ms on Wi-Fi.
func TestPredictionFillsAStallAndEndsExact(t *testing.T) {
	s := newPredictSim(t)
	client := time.Duration(0)
	for i := 0; i < 20; i++ { // 320ms of normal movement
		client += 16 * time.Millisecond
		s.advance(client)
		s.move(8, client)
	}
	before := s.mouse.x
	// The phone keeps moving but nothing arrives for 100ms.
	stallStart := s.now
	s.advance(stallStart + 100*time.Millisecond)
	if moved := s.mouse.x - before; moved < 20 {
		t.Fatalf("cursor froze during the stall: moved %.1fpx", moved)
	}
	// The late moves arrive together, then movement resumes.
	for i := 0; i < 6; i++ {
		client += 16 * time.Millisecond
		s.move(8, client)
	}
	for i := 0; i < 5; i++ {
		client += 16 * time.Millisecond
		s.advance(s.now + 16*time.Millisecond)
		s.move(8, client)
	}
	if want := 31 * 8.0; math.Abs(s.mouse.x-want) > 0.01 {
		t.Fatalf("cursor ended at %.2f, want exactly %.2f", s.mouse.x, want)
	}
}

// The finger really stopped: the overshoot is taken back.
func TestPredictionUndoesOvershootWhenTheFingerStopped(t *testing.T) {
	s := newPredictSim(t)
	client := time.Duration(0)
	for i := 0; i < 20; i++ {
		client += 16 * time.Millisecond
		s.advance(client)
		s.move(8, client)
	}
	s.advance(s.now + 400*time.Millisecond)
	if math.Abs(s.mouse.x-160) > 0.01 {
		t.Fatalf("overshoot left in place: cursor at %.2f, want 160", s.mouse.x)
	}
}

// With the setting off nothing is predicted.
func TestPredictionCanBeTurnedOff(t *testing.T) {
	s := newPredictSim(t)
	s.p.SetEnabled(false)
	client := time.Duration(0)
	for i := 0; i < 20; i++ {
		client += 16 * time.Millisecond
		s.advance(client)
		s.move(8, client)
	}
	s.advance(s.now + 100*time.Millisecond)
	if s.mouse.x != 160 {
		t.Fatalf("predicted while disabled: %.2f", s.mouse.x)
	}
}
