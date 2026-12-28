package agent

import (
	"log"
	"time"

	"github.com/trolleyman/ottoman/internal/api"
)

// A TV's audio output can take a few seconds to appear after the layout using
// it is applied, so a layout's output is looked for this often, this many times.
// Variables so tests don't have to wait for them.
var (
	layoutAudioInterval = time.Second
	layoutAudioAttempts = 10
)

// applyLayoutAudio makes the layout's audio output the default one. An output
// that never appears leaves the sound where it is, and a newer switch than seq
// takes over from this one.
func (a *Agent) applyLayoutAudio(layout api.Layout, seq uint64) {
	if a.audio == nil || layout.Audio == nil || layout.Audio.Name == "" {
		return
	}
	for attempt := 1; ; attempt++ {
		if a.switchSeq.Load() != seq {
			return
		}
		// Set even when it's already the default: it may only be standing in for
		// a chosen output that is away, and would lose out when that returns.
		err := a.audio.SetDefault(layout.Audio.Name)
		if err == nil {
			log.Printf("Layout %q: audio output set to %q", layout.Id, layout.Audio.Description)
			return
		}
		if attempt >= layoutAudioAttempts {
			log.Printf("Layout %q: audio output %q isn't available, leaving the sound as it is: %v", layout.Id, layout.Audio.Description, err)
			return
		}
		time.Sleep(layoutAudioInterval)
	}
}
