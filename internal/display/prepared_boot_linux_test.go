//go:build linux

package display

import (
	"strings"
	"testing"

	"github.com/trolleyman/ottoman/internal/api"
	"github.com/trolleyman/ottoman/internal/ddc"
)

func modeOf(w, h int32, rate float64, scales ...float64) mutterMode {
	return mutterMode{ID: "m", Width: w, Height: h, RefreshRate: rate, SupportedScales: scales}
}

func TestPrepareBootConfigRendersTheLayoutInItsOwnLayoutMode(t *testing.T) {
	connected := []mutterMonitor{
		{Spec: deskSpec, Modes: []mutterMode{modeOf(2560, 1440, 59.95, 1, 2)}},
		{Spec: tvSpec, Modes: []mutterMode{modeOf(3840, 2160, 60, 1, 2)}},
		{Spec: sideSpec, Modes: []mutterMode{modeOf(1920, 1080, 60, 1)}},
	}
	// Mixed scales need the fractional feature, so positions stay logical.
	withTV := api.Layout{Id: "with-tv", Monitors: []api.LayoutMonitor{
		{Edid: monitorEDID(sideSpec), Width: 1920, Height: 1080, RefreshRate: 60, PositionX: 0, PositionY: 360, Scale: 1},
		{Edid: monitorEDID(deskSpec), Width: 2560, Height: 1440, RefreshRate: 59.95, PositionX: 1920, Scale: 1, Primary: true},
		{Edid: monitorEDID(tvSpec), Width: 3840, Height: 2160, RefreshRate: 60, PositionX: 4480, PositionY: 360, Scale: 2},
	}}
	p, ok := prepareBootConfig(withTV, connected)
	if !ok {
		t.Fatal("layout with every monitor connected was not prepared")
	}
	if !p.Fractional || len(p.Monitors) != 3 || len(p.Disabled) != 0 {
		t.Fatalf("prepared = %+v, want 3 fractional monitors and none disabled", p)
	}
	if tv := p.Monitors[2]; tv.X != 4480 || tv.Y != 360 || tv.Scale != 2 {
		t.Errorf("TV = %+v, want logical position 4480,360 at scale 2", tv)
	}

	// A uniform-scale layout uses the physical mode: positions scale up.
	tvOnly := api.Layout{Id: "tv", Monitors: []api.LayoutMonitor{
		{Edid: monitorEDID(tvSpec), Width: 3840, Height: 2160, RefreshRate: 60, Scale: 2, Primary: true},
	}}
	p, ok = prepareBootConfig(tvOnly, connected)
	if !ok || p.Fractional || len(p.Disabled) != 2 {
		t.Fatalf("TV-only prepared = %+v (ok=%v), want physical mode with both monitors disabled", p, ok)
	}

	missing := api.Layout{Id: "x", Monitors: []api.LayoutMonitor{{Edid: "NOPE:NOPE:1", Width: 1, Height: 1}}}
	if _, ok := prepareBootConfig(missing, connected); ok {
		t.Error("a layout naming a disconnected monitor was prepared")
	}
}

func TestResolvePreparedSpecsUsesThisBootsConnectors(t *testing.T) {
	p := PreparedBootConfig{
		Monitors: []PreparedMonitor{{Edid: "GSM:LG TV SSCR2:0x01"}},
		Disabled: []string{"AOC:Q27G4:A1"},
	}
	// The connectors were renumbered and the TV names itself differently.
	outputs := []ddc.Output{
		{Connector: "DP-3", Display: ddc.Display{Mfg: "AOC", Model: "Q27G4", Serial: "A1"}},
		{Connector: "HDMI-1", Display: ddc.Display{Mfg: "GSM", Model: "LG TV SSCR", Serial: "0x01"}},
	}
	specs, err := resolvePreparedSpecs(p, outputs)
	if err != nil {
		t.Fatal(err)
	}
	if got := specs["GSM:LG TV SSCR2:0x01"]; got.Connector != "HDMI-1" || got.Product != "LG TV SSCR" {
		t.Errorf("TV spec = %+v, want this boot's HDMI-1 and product name", got)
	}
	if got := specs["AOC:Q27G4:A1"]; got.Connector != "DP-3" {
		t.Errorf("monitor spec = %+v, want DP-3", got)
	}

	// Different hardware than prepared for: refuse rather than write a block
	// the display server would ignore.
	if _, err := resolvePreparedSpecs(p, outputs[:1]); err == nil {
		t.Error("a monitor that isn't connected was accepted")
	}
	extra := append(outputs, ddc.Output{Connector: "DP-9", Display: ddc.Display{Mfg: "X", Model: "Y", Serial: "Z"}})
	if _, err := resolvePreparedSpecs(p, extra); err == nil {
		t.Error("an extra connected monitor was accepted")
	}
}

func TestInstalledBlockReplacesTheSameHardwaresBlock(t *testing.T) {
	m := newBootConfigTest(t)
	if err := m.persistBootConfig([]persistLogicalMonitor{mon(deskSpec, 0, 0, true)},
		[]mutterMonitor{{Spec: deskSpec}, {Spec: tvSpec}}); err != nil {
		t.Fatal(err)
	}
	block := buildConfigurationXML([]persistLogicalMonitor{mon(tvSpec, 0, 0, true)}, []monitorSpec{deskSpec})
	if err := writeMonitorsXMLBlock(block, map[string]bool{specEDIDKey(deskSpec): true, specEDIDKey(tvSpec): true}); err != nil {
		t.Fatal(err)
	}
	xml := readMonitorsXML(t)
	if got := strings.Count(xml, "<configuration>"); got != 1 {
		t.Fatalf("%d blocks, want the old one replaced:\n%s", got, xml)
	}
	if !strings.Contains(xml, "<disabled>") || !strings.Contains(xml, "TV1</serial>") {
		t.Errorf("installed block missing:\n%s", xml)
	}
}
