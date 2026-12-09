package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/trolleyman/ottoman/internal/api"
	"github.com/trolleyman/ottoman/internal/store"
	"github.com/trolleyman/ottoman/internal/tv"
)

// tvSyncInterval bounds how often the controller re-mirrors the agent's TV
// registry + pairing keys. The data changes only during TV setup, so a
// five-minute fallback refresh (plus the immediate startup sync) avoids waking
// the agent continuously while keeping the offline mirror reasonably fresh.
const tvSyncInterval = 5 * time.Minute

// startTVSync mirrors the agent's TV registry + pairing keys into the local
// store, once immediately and then on a ticker, so the controller can drive the
// TV directly the moment the agent (desktop) goes down. Best-effort: a failed
// sync (agent down, etc.) is logged at most once per transition and retried on
// the next tick, leaving the last-known mirror in place.
func (c *Controller) startTVSync(ctx context.Context) {
	if c.registry == nil {
		return // TV mirror unavailable (see New)
	}
	startMirrorSync(ctx, "TV", tvSyncInterval, c.syncTVFromAgent)
}

// syncTVFromAgent fetches the agent's TV export and writes it into the local
// registry + pairing-key store.
func (c *Controller) syncTVFromAgent(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	// Pairing data belongs to the primary agent. A secondary OS may have no TV registry.
	base := *c.agentBase
	base.Path = strings.TrimSuffix(base.Path, "/") + "/api/tv/export"
	url := base.String()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	if c.config.AuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.config.AuthToken)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.Errorf("agent returned status %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return errors.Wrap(err, "read TV export")
	}
	// Skip the store writes when nothing changed — this runs periodically and the
	// controller often lives on an SD card, so needless rewrites are real wear.
	if bytes.Equal(raw, c.lastTVExport) {
		return nil
	}

	var exp tv.Export
	if err := json.Unmarshal(raw, &exp); err != nil {
		return errors.Wrap(err, "decode TV export")
	}

	entries := make([]store.MonitorEntry, 0, len(exp.TVs))
	for _, t := range exp.TVs {
		entries = append(entries, store.MonitorEntry{
			Edid:         t.Edid,
			FriendlyName: t.FriendlyName,
			Backend:      store.BackendTV,
			TV:           t.TV,
		})
	}
	if err := c.registry.ReplaceTVEntries(entries); err != nil {
		return errors.Wrap(err, "save mirrored TV registry")
	}
	for _, t := range exp.TVs {
		if t.PairingKey == "" {
			continue
		}
		if err := c.tvStore.SavePairingKey(t.Edid, t.PairingKey); err != nil {
			log.Printf("Failed to save mirrored pairing key for %s: %v", t.Edid, err)
		}
	}
	c.lastTVExport = raw
	return nil
}

// localTVEntry returns the mirrored registry entry for an EDID if it's a known
// TV the controller can drive locally, and whether it exists. Used by the
// monitor endpoints to select direct control without contacting the agent.
func (c *Controller) localTVEntry(edid string) (store.MonitorEntry, bool) {
	if c.registry == nil || c.tv == nil || edid == "" {
		return store.MonitorEntry{}, false
	}
	e, ok := c.registry.Get(edid)
	if !ok || e.Backend != store.BackendTV || e.TV == nil || e.TV.Host == "" {
		return store.MonitorEntry{}, false
	}
	return e, true
}

// The following local* helpers drive a mirrored TV directly (WoL / SSAP) and
// are reached from the monitor endpoints before trying the agent. Each
// returns a user-facing message on success. Callers must have already confirmed
// the EDID is a known TV via localTVEntry.

// localSetPower turns a TV on via Wake-on-LAN or off via SSAP.
func (c *Controller) localSetPower(ctx context.Context, edid string, on bool) (string, error) {
	if on {
		if err := c.tv.PowerOn(edid); err != nil {
			return "", err
		}
		c.forgetLocalTV(edid)
		return "TV powering on via Pi", nil
	}
	if err := c.tv.PowerOff(ctx, edid); err != nil {
		return "", err
	}
	c.forgetLocalTV(edid)
	return "TV powering off via Pi", nil
}

// localSetVolume sets a TV's volume and/or mute over SSAP.
func (c *Controller) localSetVolume(ctx context.Context, edid string, volume *int, muted *bool) (string, error) {
	if volume != nil {
		if err := c.tv.SetVolume(ctx, edid, *volume); err != nil {
			return "", err
		}
	}
	if muted != nil {
		if err := c.tv.SetMute(ctx, edid, *muted); err != nil {
			return "", err
		}
	}
	c.forgetLocalTV(edid)
	return "volume updated via Pi", nil
}

// localSetBacklight sets a TV's OLED backlight over SSAP. The agent routes a
// brightness request for a TV-backed monitor to the backlight; direct control
// does the same.
func (c *Controller) localSetBacklight(ctx context.Context, edid string, brightness int) (string, error) {
	if err := c.tv.SetBacklight(ctx, edid, brightness); err != nil {
		return "", err
	}
	c.forgetLocalTV(edid)
	return "backlight updated via Pi", nil
}

// forgetLocalTV drops a TV's cached state after a change made through the Pi,
// so the next poll reports the new state rather than flipping the UI back to
// the old one for up to localTVTTL.
func (c *Controller) forgetLocalTV(edid string) {
	c.localTV.mu.Lock()
	delete(c.localTV.samples, edid)
	c.localTV.mu.Unlock()
}

// localTVTTL is how long a cached TV state is served before a background
// refresh; localTVFirstWait is how long a request waits for the very first
// sample of a TV so the card doesn't arrive empty.
const (
	localTVTTL       = 10 * time.Second
	localTVFirstWait = 1500 * time.Millisecond
)

type localTVSample struct {
	state         api.MonitorTVState
	haveState     bool
	backlight     int
	haveBacklight bool
	at            time.Time
}

type localTVCache struct {
	mu         sync.Mutex
	samples    map[string]localTVSample
	refreshing map[string]chan struct{}
}

// localTVState returns a TV's cached live state, refreshing it in the
// background when stale. The dials behind it take up to 4s each when the TV is
// off; doing them inline made the agent-down /api/monitors outlast the
// server's write timeout, so the TV vanished from the UI until it was on.
func (c *Controller) localTVState(edid string) (localTVSample, bool) {
	lc := &c.localTV
	lc.mu.Lock()
	if lc.samples == nil {
		lc.samples = map[string]localTVSample{}
		lc.refreshing = map[string]chan struct{}{}
	}
	sample, have := lc.samples[edid]
	done, inflight := lc.refreshing[edid]
	if (!have || time.Since(sample.at) > localTVTTL) && !inflight {
		done = make(chan struct{})
		lc.refreshing[edid] = done
		go c.refreshLocalTV(edid, done)
	}
	lc.mu.Unlock()
	if have {
		return sample, true
	}
	select {
	case <-done:
	case <-time.After(localTVFirstWait):
	}
	lc.mu.Lock()
	defer lc.mu.Unlock()
	sample, have = lc.samples[edid]
	return sample, have
}

func (c *Controller) refreshLocalTV(edid string, done chan struct{}) {
	ctx := context.Background()
	var sample localTVSample
	sample.state, sample.haveState = c.tv.StateFor(ctx, edid)
	// A TV that's off can't report its backlight; skip the second dial.
	if sample.haveState && sample.state.On {
		sample.backlight, sample.haveBacklight = c.tv.Backlight(ctx, edid)
	}
	sample.at = time.Now()
	lc := &c.localTV
	lc.mu.Lock()
	lc.samples[edid] = sample
	delete(lc.refreshing, edid)
	lc.mu.Unlock()
	close(done)
}

// localTVMonitors synthesises the /api/monitors response from the mirrored TV
// registry, with each TV's live state, so the web UI still shows and controls
// the TVs when the agent is down. Returns nil if the mirror is unavailable.
func (c *Controller) localTVMonitors(ctx context.Context) []api.Monitor {
	if c.registry == nil || c.tv == nil {
		return nil
	}
	entries := c.registry.TVEntries()
	monitors := make([]api.Monitor, 0, len(entries))
	for _, e := range entries {
		name := e.FriendlyName
		if name == "" {
			name = "TV"
		}
		backend := store.BackendTV
		caps := &api.MonitorCapabilities{Brightness: true, Power: true, Volume: true}
		mon := api.Monitor{
			Edid:           e.Edid,
			Name:           name,
			ControlBackend: &backend,
			Capabilities:   caps,
		}
		if e.FriendlyName != "" {
			mon.FriendlyName = &e.FriendlyName
		}
		if e.TV != nil {
			mon.Tv = &api.TVConn{Type: &e.TV.Type, Host: &e.TV.Host, Mac: &e.TV.Mac}
		}
		if sample, ok := c.localTVState(e.Edid); ok {
			if sample.haveState {
				st := sample.state
				mon.TvState = &st
			}
			if sample.haveBacklight {
				b := sample.backlight
				mon.Brightness = &b
			}
		}
		monitors = append(monitors, mon)
	}
	return monitors
}
