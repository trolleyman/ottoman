package agent

import (
	"slices"
	"testing"

	"github.com/trolleyman/ottoman/internal/api"
	"github.com/trolleyman/ottoman/internal/display"
)

const (
	tvID   = "GSM:LG TV SSCR2:0x01"
	leftID = "PHL:PHL 243V7:0x02"
	mainID = "AOC:Q27G4:A1"
)

func TestStartupMonitorSet(t *testing.T) {
	screens := func(tv, left, main bool) []screenPower {
		return []screenPower{{edid: leftID, on: left}, {edid: mainID, on: main}, {edid: tvID, tv: true, on: tv}}
	}
	for _, tc := range []struct {
		name           string
		tv, left, main bool
		want           []string
		ok             bool
	}{
		{"TV off: the monitors", false, true, true, []string{leftID, mainID}, true},
		{"TV on, monitors off: the TV", true, false, false, []string{tvID}, true},
		{"everything on: everything", true, true, true, []string{leftID, mainID, tvID}, true},
		{"TV on, one monitor on: both", true, false, true, []string{mainID, tvID}, true},
		{"everything off: leave it", false, false, false, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := startupMonitorSet(screens(tc.tv, tc.left, tc.main))
			if ok != tc.ok || !slices.Equal(got, tc.want) {
				t.Errorf("got %v (ok=%v), want %v (ok=%v)", got, ok, tc.want, tc.ok)
			}
		})
	}

	if _, ok := startupMonitorSet([]screenPower{{edid: mainID, on: true}}); ok {
		t.Error("decided something with no TV involved")
	}
}

func TestLayoutForSetPrefersTheLastUsed(t *testing.T) {
	mons := func(ids ...string) []api.LayoutMonitor {
		var out []api.LayoutMonitor
		for _, id := range ids {
			out = append(out, api.LayoutMonitor{Edid: id})
		}
		return out
	}
	layouts := display.NewLayoutsFromSlice([]api.Layout{
		{Id: "normal", Monitors: mons(leftID, mainID)},
		{Id: "normal-alt", Monitors: mons(mainID, leftID)},
		{Id: "tv", Monitors: mons(tvID)},
		{Id: "with-tv", Monitors: mons(leftID, mainID, tvID)},
	})
	if l, ok := layoutForSet(layouts, []string{tvID, mainID, leftID}, ""); !ok || l.Id != "with-tv" {
		t.Errorf("all on -> %q, want with-tv", l.Id)
	}
	if l, ok := layoutForSet(layouts, []string{leftID, mainID}, "normal-alt"); !ok || l.Id != "normal-alt" {
		t.Errorf("monitors -> %q, want the last used normal-alt", l.Id)
	}
	if l, ok := layoutForSet(layouts, []string{leftID, mainID}, "tv"); !ok || l.Id != "normal" {
		t.Errorf("monitors with an unrelated last-used -> %q, want normal", l.Id)
	}
	if _, ok := layoutForSet(layouts, []string{mainID}, ""); ok {
		t.Error("found a layout for a set nothing uses")
	}
}

func TestTVToWakeOnlyWhenEveryScreenIsOff(t *testing.T) {
	const otherTV = "GSM:OTHER:0x09"
	for _, tc := range []struct {
		name    string
		screens []screenPower
		tvs     []string
		want    string
		ok      bool
	}{
		{"all off", []screenPower{{edid: leftID}, {edid: tvID, tv: true}}, []string{tvID}, tvID, true},
		{"prefers the connected TV", []screenPower{{edid: tvID, tv: true}}, []string{otherTV, tvID}, tvID, true},
		{"TV not connected yet", []screenPower{{edid: leftID}}, []string{tvID}, tvID, true},
		{"a monitor is on", []screenPower{{edid: tvID, tv: true}, {edid: leftID, on: true}}, []string{tvID}, "", false},
		{"the TV is on", []screenPower{{edid: tvID, tv: true, on: true}, {edid: leftID}}, []string{tvID}, "", false},
		{"no TV", []screenPower{{edid: leftID}}, nil, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := tvToWake(tc.screens, tc.tvs); got != tc.want || ok != tc.ok {
				t.Errorf("got %q (ok=%v), want %q (ok=%v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}
