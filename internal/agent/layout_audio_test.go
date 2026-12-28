package agent

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/trolleyman/ottoman/internal/api"
	"github.com/trolleyman/ottoman/internal/audio"
	"github.com/trolleyman/ottoman/internal/store"
)

// fakeAudio fails to set an output until it has been asked appearsAfter times.
type fakeAudio struct {
	audio.Controller
	appearsAfter int
	asked        int
	onAsk        func()
	output       string
}

func (f *fakeAudio) SetDefault(name string) error {
	f.asked++
	if f.onAsk != nil {
		f.onAsk()
	}
	if f.asked <= f.appearsAfter {
		return errors.New("no such sink")
	}
	f.output = name
	return nil
}

func TestLayoutAudioOutput(t *testing.T) {
	oldInterval, oldAttempts := layoutAudioInterval, layoutAudioAttempts
	layoutAudioInterval, layoutAudioAttempts = time.Millisecond, 3
	t.Cleanup(func() { layoutAudioInterval, layoutAudioAttempts = oldInterval, oldAttempts })

	speakers := &api.LayoutAudio{Name: "usb", Description: "Speakers"}
	for _, tc := range []struct {
		name         string
		audio        *api.LayoutAudio
		appearsAfter int
		newer        bool
		want         string
		asked        int
	}{
		{"set", speakers, 0, false, "usb", 1},
		{"not chosen", nil, 0, false, "", 0},
		{"appears late", speakers, 2, false, "usb", 3},
		{"never appears", speakers, 99, false, "", 3},
		{"newer switch takes over", speakers, 99, true, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeAudio{appearsAfter: tc.appearsAfter}
			a := &Agent{audio: f}
			if tc.newer {
				f.onAsk = func() { a.switchSeq.Add(1) }
			}
			a.applyLayoutAudio(api.Layout{Id: "x", Audio: tc.audio}, 0)
			if f.output != tc.want || f.asked != tc.asked {
				t.Errorf("output %q after %d asks, want %q after %d", f.output, f.asked, tc.want, tc.asked)
			}
		})
	}
}

func TestUpdateLayoutAudio(t *testing.T) {
	a, _, _ := loginScreenAgent(t, tvID)
	a.layoutStore = store.NewLayoutStore(filepath.Join(t.TempDir(), "layouts.json"))
	update := func(body api.UpdateLayoutJSONRequestBody) *api.LayoutAudio {
		t.Helper()
		resp, err := a.UpdateLayout(context.Background(), api.UpdateLayoutRequestObject{Body: &body})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := resp.(api.UpdateLayout200JSONResponse); !ok {
			t.Fatalf("update failed: %#v", resp)
		}
		saved, err := a.layoutStore.Load()
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range saved {
			if l.Id == "tv" {
				return l.Audio
			}
		}
		t.Fatal("layout not saved")
		return nil
	}
	name := "Telly"
	if got := update(api.UpdateLayoutJSONRequestBody{Id: "tv", Audio: &api.LayoutAudio{Name: "hdmi", Description: "TV"}}); got == nil || got.Name != "hdmi" {
		t.Fatalf("saved %+v, want hdmi", got)
	}
	if got := update(api.UpdateLayoutJSONRequestBody{Id: "tv", Name: &name}); got == nil || got.Name != "hdmi" {
		t.Fatalf("a rename left %+v, want hdmi", got)
	}
	if got := update(api.UpdateLayoutJSONRequestBody{Id: "tv", Audio: &api.LayoutAudio{}}); got != nil {
		t.Fatalf("clearing left %+v", got)
	}
}
