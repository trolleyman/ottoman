package ddc

import "testing"

func TestMutterConnectorName(t *testing.T) {
	for in, want := range map[string]string{
		"card1-HDMI-A-1": "HDMI-1",
		"card2-DP-6":     "DP-6",
		"card0-eDP-1":    "eDP-1",
		"card1-DVI-D-1":  "DVI-D-1",
	} {
		if got := MutterConnectorName(in); got != want {
			t.Errorf("MutterConnectorName(%q) = %q, want %q", in, got, want)
		}
	}
}
