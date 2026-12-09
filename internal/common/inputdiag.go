package common

import (
	"encoding/json"
	"log"
	"os"
	"time"
)

// inputDiagnostics logs where phone input time goes, when OTTOMAN_DEBUG_INPUT
// is set. The phone stamps each move/scroll with its own clock (`t`, ms) and
// reports main-thread stalls and text-view changes as "debug" messages. Per
// gesture it compares the phone's send spacing with the agent's arrival
// spacing: gaps in sending point at the phone (UI thread), even sending with
// bursty arrival points at the network or proxy.
type InputDiagnostics struct {
	enabled bool
	label   string
	stroke  struct {
		active                bool
		start, last           time.Time
		lastClient            float64
		n                     int
		maxArriveGap, maxSent float64
		phoneStalls, netStall int
	}
}

// NewInputDiagnostics reports timing as seen at one hop (label), so the same
// session logged at the Pi and at the desktop shows which hop adds delay.
func NewInputDiagnostics(label string) *InputDiagnostics {
	return &InputDiagnostics{enabled: InputDebugEnabled(), label: label}
}

// InputDebugEnabled reports whether OTTOMAN_DEBUG_INPUT is set.
func InputDebugEnabled() bool { return os.Getenv("OTTOMAN_DEBUG_INPUT") != "" }

type diagProbe struct {
	Type string   `json:"type"`
	T    *float64 `json:"t"`
}

// Observe inspects one raw socket message. It returns true for a diagnostics
// message, which the caller should not process further.
func (d *InputDiagnostics) Observe(data []byte) bool {
	var p diagProbe
	if json.Unmarshal(data, &p) != nil {
		return false
	}
	if p.Type == "debug" {
		if d.enabled {
			if len(data) > 400 {
				data = data[:400]
			}
			log.Printf("input-diag[%s] phone %s", d.label, data)
		}
		return true
	}
	if !d.enabled || (p.Type != "mousemoverel" && p.Type != "mousescroll") {
		return false
	}
	now := time.Now()
	s := &d.stroke
	if s.active && now.Sub(s.last) > 250*time.Millisecond {
		d.Flush()
	}
	if !s.active {
		s.active, s.start, s.n = true, now, 0
		s.maxArriveGap, s.maxSent, s.phoneStalls, s.netStall = 0, 0, 0, 0
	} else {
		arrive := float64(now.Sub(s.last).Microseconds()) / 1000
		sent := -1.0
		if p.T != nil {
			sent = *p.T - s.lastClient
		}
		s.maxArriveGap = max(s.maxArriveGap, arrive)
		s.maxSent = max(s.maxSent, sent)
		switch {
		case sent > 50:
			s.phoneStalls++
			log.Printf("input-diag[%s] %s: phone sent nothing for %.0fms (arrived after %.0fms)", d.label, p.Type, sent, arrive)
		case arrive > 50 && sent >= 0 && sent < 30:
			s.netStall++
			log.Printf("input-diag[%s] %s: sent %.0fms apart but arrived %.0fms apart (network/proxy)", d.label, p.Type, sent, arrive)
		}
	}
	if p.T != nil {
		s.lastClient = *p.T
	}
	s.last = now
	s.n++
	return false
}

// Flush logs the gesture in progress.
func (d *InputDiagnostics) Flush() {
	s := &d.stroke
	if !s.active {
		return
	}
	s.active = false
	if s.n < 3 {
		return
	}
	log.Printf("input-diag[%s] gesture: %d msgs over %s, max send gap %.0fms, max arrival gap %.0fms, phone stalls %d, network stalls %d",
		d.label, s.n, s.last.Sub(s.start).Round(time.Millisecond), s.maxSent, s.maxArriveGap, s.phoneStalls, s.netStall)
}
