//go:build linux

package display

import (
	"encoding/hex"
	"reflect"
	"strings"
	"testing"

	"github.com/trolleyman/ottoman/internal/api"
)

func TestXrandrRejectsStaleOutputsBeforeDisablingScreens(t *testing.T) {
	m := &LinuxManager{}
	connected := []api.Monitor{{Port: "HDMI-0"}, {Port: "DP-0"}, {Port: "DP-4"}}
	for _, ports := range [][]string{nil, {""}, {"HDMI-2"}, {"DP-0", "HDMI-2"}, {"DP-0", "DP-0"}} {
		layout := api.Layout{}
		for _, port := range ports {
			layout.Monitors = append(layout.Monitors, api.LayoutMonitor{Port: port, Width: 1920, Height: 1080})
		}
		args, err := m.buildXrandrArgs(layout, connected)
		if err == nil || len(args) != 0 {
			t.Errorf("ports %v: got args %v, err %v; want no commands and an error", ports, args, err)
		}
	}
}

func TestXrandrValidLayoutEnablesTargetBeforeDisablingOthers(t *testing.T) {
	m := &LinuxManager{}
	args, err := m.buildXrandrArgs(api.Layout{Monitors: []api.LayoutMonitor{
		{Port: "HDMI-0", Width: 3840, Height: 2160, RefreshRate: 60, Primary: true},
	}}, []api.Monitor{{Port: "HDMI-0"}, {Port: "DP-0"}})
	want := []string{"--output", "HDMI-0", "--mode", "3840x2160", "--rate", "60.00", "--pos", "0x0", "--primary", "--output", "DP-0", "--off"}
	if err != nil || !reflect.DeepEqual(args, want) {
		t.Fatalf("args=%v err=%v; want %v", args, err, want)
	}
}

func TestParseXrandrOutput(t *testing.T) {
	input := `Screen 0: minimum 8 x 8, current 4480 x 1440, maximum 32767 x 32767
HDMI-0 connected (normal left inverted right x axis y axis)
   3840x2160     60.00 +  59.94    50.00    29.97    25.00    23.98
   4096x2160     59.94    50.00    29.97    25.00    24.00    23.98
   2560x1440     59.95
   1920x1080    119.88   100.00    60.00    59.94    50.00    29.97    25.00    23.98
   1280x1024     60.02
   1280x720      59.94    50.00
   1152x864      60.00
   1024x768      60.00
   800x600       60.32
   720x576       50.00
   720x480       59.94
   640x480       59.95    59.94    59.93
DP-0 connected primary 2560x1440+1920+0 (normal left inverted right x axis y axis) 597mm x 336mm
   2560x1440     60.00*+ 180.00   170.00   165.00   144.00   120.00
   1920x1080    119.88    60.00    59.94    50.00
   1280x1440     59.91
   1280x1024     75.02    60.02
   1280x720      59.94    50.00
   1024x768     119.99    99.97    75.03    70.07    60.00
   800x600      119.97    99.66    75.00    72.19    60.32    56.25
   720x576       50.00
   720x480       59.94
   640x480      119.52    99.77    75.00    72.81    59.94    59.93
DP-1 disconnected (normal left inverted right x axis y axis)
DP-2 connected 1920x1080+0+360 (normal left inverted right x axis y axis) 527mm x 296mm
   1920x1080     60.00*+  74.97    59.94    50.00
   1680x1050     59.95
   1440x900      59.89
   1280x1024     75.02    60.02
   1280x960      60.00
   1280x720      60.00    59.94    50.00
   1024x768      75.03    70.07    60.00
   800x600       75.00    72.19    60.32    56.25
   720x576       50.00
   720x480       59.94
   640x480       75.00    72.81    59.94    59.93
DP-3 disconnected (normal left inverted right x axis y axis)
DP-4 disconnected (normal left inverted right x axis y axis)
DP-5 disconnected (normal left inverted right x axis y axis)
HDMI-A-1-0 disconnected (normal left inverted right x axis y axis)
DisplayPort-1-0 disconnected (normal left inverted right x axis y axis)
DisplayPort-1-1 disconnected (normal left inverted right x axis y axis)
DisplayPort-1-2 disconnected (normal left inverted right x axis y axis)
`

	monitors, err := parseXrandrOutput(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(monitors) != 3 {
		t.Fatalf("expected 3 monitors, got %d", len(monitors))
	}

	// HDMI-0 (inactive)
	if monitors[0].Port != "HDMI-0" || monitors[0].Active != nil {
		t.Errorf("expected HDMI-0 to be inactive, got %v", monitors[0])
	}

	// DP-0 (active)
	if monitors[1].Port != "DP-0" || monitors[1].Active == nil || !monitors[1].Active.Primary || monitors[1].Active.Width != 2560 {
		t.Errorf("expected DP-0 to be active primary 2560x1440, got %v", monitors[1])
	}

	// DP-2 (active)
	if monitors[2].Port != "DP-2" || monitors[2].Active == nil || monitors[2].Active.Primary || monitors[2].Active.Width != 1920 {
		t.Errorf("expected DP-2 to be active non-primary 1920x1080, got %v", monitors[2])
	}
}

// testEDID builds an EDID base block naming a display, as xrandr --props
// prints it (hex, 16 bytes per line).
func testEDID(vendor, name string, serial uint32) string {
	raw := make([]byte, 128)
	copy(raw, []byte{0x00, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0x00})
	code := uint16(vendor[0]-'A'+1)<<10 | uint16(vendor[1]-'A'+1)<<5 | uint16(vendor[2]-'A'+1)
	raw[8], raw[9] = byte(code>>8), byte(code)
	raw[12], raw[13], raw[14], raw[15] = byte(serial), byte(serial>>8), byte(serial>>16), byte(serial>>24)
	desc := raw[54:72]
	desc[3] = 0xFC
	text := []byte(name + "\n            ")
	copy(desc[5:18], text[:13])
	hexed := hex.EncodeToString(raw)
	var b strings.Builder
	for i := 0; i < len(hexed); i += 32 {
		b.WriteString("\t\t" + hexed[i:i+32] + "\n")
	}
	return b.String()
}

func TestParseXrandrPropsReadsEDIDIdentity(t *testing.T) {
	input := "Screen 0: minimum 8 x 8, current 3840 x 2160, maximum 32767 x 32767\n" +
		"HDMI-0 connected primary 3840x2160+0+0 (normal left inverted right x axis y axis) 1600mm x 900mm\n" +
		"\tEDID: \n" + testEDID("GSM", "LG TV SSCR2", 0x01010101) +
		"\tCONNECTOR_ID: 1 \n\t\tsupported: 1\n" +
		"   3840x2160     60.00*+  59.94\n" +
		"DP-2 connected (normal left inverted right x axis y axis)\n" +
		"\tEDID: \n" + testEDID("PHL", "PHL 243V7", 0x1910) +
		"   1920x1080     60.00 +\n" +
		"DP-4 disconnected (normal left inverted right x axis y axis)\n"
	monitors, err := parseXrandrOutput(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(monitors) != 2 {
		t.Fatalf("got %d monitors: %+v", len(monitors), monitors)
	}
	if got := monitors[0].Edid; got != "GSM:LG TV SSCR2:0x01010101" {
		t.Errorf("HDMI-0 edid = %q", got)
	}
	if monitors[0].Active == nil || monitors[0].Active.RefreshRate != 60 {
		t.Errorf("HDMI-0 active mode lost: %+v", monitors[0].Active)
	}
	if got := monitors[1].Edid; got != "PHL:PHL 243V7:0x00001910" {
		t.Errorf("DP-2 edid = %q", got)
	}
}

// The login screen (NVIDIA X driver) and the session (kernel/Mutter) name the
// same connectors differently. A layout captured in the session must land on
// the right displays by identity, and never on whatever reuses its port name.
func TestXrandrResolvesSessionLayoutByIdentity(t *testing.T) {
	m := &LinuxManager{}
	current := []api.Monitor{
		{Port: "HDMI-0", Edid: "GSM:LG TV SSCR:0x01010101"}, // the TV's standby EDID
		{Port: "DP-4", Edid: "PHL:PHL 243V7:0x00001910"},
		{Port: "DP-2", Edid: "AOC:Q27G4:2S6R6HA023228"},
	}
	args, err := m.buildXrandrArgs(api.Layout{Monitors: []api.LayoutMonitor{
		{Edid: "GSM:LG TV SSCR2:0x01010101", Port: "HDMI-1", Width: 3840, Height: 2160, Primary: true},
	}}, current)
	want := []string{"--output", "HDMI-0", "--mode", "3840x2160", "--pos", "0x0", "--primary", "--output", "DP-4", "--off", "--output", "DP-2", "--off"}
	if err != nil || !reflect.DeepEqual(args, want) {
		t.Fatalf("args=%v err=%v; want %v", args, err, want)
	}

	// DP-4 here is the Philips; in the session it was the AOC.
	args, err = m.buildXrandrArgs(api.Layout{Monitors: []api.LayoutMonitor{
		{Edid: "AOC:Q27G4:2S6R6HA023228", Port: "DP-4", Width: 2560, Height: 1440},
	}}, current)
	if err != nil || len(args) < 2 || args[1] != "DP-2" {
		t.Fatalf("AOC resolved to %v (err %v); want DP-2", args, err)
	}

	// A display that isn't there must not fall back to a same-named port.
	if args, err := m.buildXrandrArgs(api.Layout{Monitors: []api.LayoutMonitor{
		{Edid: "DEL:U2720Q:ABC", Port: "DP-2", Width: 3840, Height: 2160},
	}}, current); err == nil {
		t.Fatalf("absent display resolved by port: %v", args)
	}
}

func TestMatchIdentityLooseOnlyWhenUnambiguous(t *testing.T) {
	if _, ok := matchIdentity("GSM:LG TV SSCR2:0x01010101", []string{"GSM:LG TV SSCR:0x01010101", "GSM:LG TV SSCR2 Pro:0x01010101"}); ok {
		t.Error("ambiguous loose match accepted")
	}
	if _, ok := matchIdentity("GSM:LG TV SSCR2:0x01010101", []string{"GSM:LG TV SSCR:0x02020202"}); ok {
		t.Error("matched despite a different serial")
	}
}
