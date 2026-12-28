package display

import (
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/pkg/errors"
	"github.com/trolleyman/ottoman/internal/api"
)

// Manager handles display configuration switching
type Manager interface {
	ListMonitors() ([]api.Monitor, error)
	ApplyLayoutConfig(layout api.Layout) error
}

// LayoutApplyOutcome describes what actually happened to the display. A display
// server accepting an apply request is not proof the layout stuck: Mutter can
// report success and then roll the configuration back a second or two later, and
// it can also report a layout as already active while the screen shows something
// else. Reporting a bare "success" in those cases is actively misleading.
type LayoutApplyOutcome string

const (
	// OutcomeApplied means the display changed and now matches the layout.
	OutcomeApplied LayoutApplyOutcome = "applied"
	// OutcomeAlreadyActive means the display server already considered this
	// layout active, so nothing changed. If the screen disagrees, the display
	// server's state has drifted from reality.
	OutcomeAlreadyActive LayoutApplyOutcome = "already-active"
	// OutcomeRolledBack means the layout applied and was then reverted by the
	// display server.
	OutcomeRolledBack LayoutApplyOutcome = "rolled-back"
	// OutcomeMismatch means the request was accepted but the display never
	// matched the layout.
	OutcomeMismatch LayoutApplyOutcome = "mismatch"
	// OutcomeUnverified means the resulting state could not be read back.
	OutcomeUnverified LayoutApplyOutcome = "unverified"
)

// Ok reports whether the outcome means the layout is actually on screen.
func (o LayoutApplyOutcome) Ok() bool {
	return o == OutcomeApplied || o == OutcomeAlreadyActive || o == OutcomeUnverified
}

// LayoutApplyResult reports the verified outcome of applying a layout.
type LayoutApplyResult struct {
	Outcome LayoutApplyOutcome
	Detail  string
}

// BootConfigManager is implemented by display backends that persist a boot-time
// configuration the display server restores on its own (GNOME writes
// monitors.xml and applies it before any agent is running).
//
// That file is the reason a desktop can come up on a switched-off TV: the TV
// keeps its HDMI link up in standby, so it looks connected, and if it was in
// the last-applied layout the display server dutifully restores it. Nothing can
// be inferred at that point - the display server has already painted. So the
// fix is upstream: keep the TV out of what gets persisted, and it is never
// where the machine comes up unless it is explicitly asked for.
type BootConfigManager interface {
	// ExcludeFromBootConfig installs a predicate over monitor EDIDs. Monitors
	// it accepts are still driven normally; they are just never written into
	// the persisted boot configuration.
	ExcludeFromBootConfig(exclude func(edid string) bool)

	// ReconcileBootConfig rewrites the persisted configuration for the current
	// hardware from the live arrangement, applying that exclusion. It repairs a
	// file written before the exclusion existed - otherwise a boot config
	// naming the TV would survive until the next layout switch happened to
	// replace it.
	ReconcileBootConfig() error
}

// PreparedBootConfig is one layout rendered as the display server's boot
// configuration ahead of time, by a session that can ask the display server
// for modes and scales. It is installed later, before the next session's
// display server starts (see InstallPreparedBootConfig), so a session can come
// up directly in a layout chosen at the login screen instead of starting in
// the old one and switching.
//
// Monitors are identified by EDID identity, not connector: connectors can be
// renumbered between boots, so they are resolved against the hardware at
// install time.
type PreparedBootConfig struct {
	// Fractional is whether the layout needs GNOME's fractional-scaling
	// feature, which also decides the coordinate space X/Y are in.
	Fractional bool              `json:"fractional"`
	Monitors   []PreparedMonitor `json:"monitors"`
	// Disabled lists the connected monitors the layout leaves off.
	Disabled []string `json:"disabled,omitempty"`
}

// PreparedMonitor is one enabled monitor of a PreparedBootConfig, with its
// position already in the display server's coordinate space.
type PreparedMonitor struct {
	Edid    string  `json:"edid"`
	X       int32   `json:"x"`
	Y       int32   `json:"y"`
	Width   int32   `json:"width"`
	Height  int32   `json:"height"`
	Rate    float64 `json:"rate"`
	Scale   float64 `json:"scale"`
	Primary bool    `json:"primary,omitempty"`
}

// BootConfigPreparer is implemented by display backends that can render
// layouts as boot configurations without applying them.
type BootConfigPreparer interface {
	// PrepareBootConfigs renders every layout whose monitors are all
	// connected; the rest are left out of the result.
	PrepareBootConfigs(layouts []api.Layout) (map[string]PreparedBootConfig, error)
}

// ResolveIdentity returns the identity in known that names the same physical
// display as id (see matchIdentity), or id itself when none does. A TV reports
// a different product name in standby than when on, so an identity read at the
// login screen has to be resolved before it can be compared with saved ones.
func ResolveIdentity(id string, known []string) string {
	if i, ok := matchIdentity(id, known); ok {
		return known[i]
	}
	return id
}

// VerifyingManager is implemented by display backends that can confirm what
// actually happened to the display after an apply, rather than just reporting
// that the request was accepted.
type VerifyingManager interface {
	ApplyLayoutConfigVerified(layout api.Layout) (LayoutApplyResult, error)
}

// Layouts manages display layout configurations
type Layouts struct {
	layouts map[string]api.Layout
}

func NewLayouts() *Layouts {
	return &Layouts{
		layouts: make(map[string]api.Layout),
	}
}

// NewLayoutsFromSlice creates a Layouts store from a slice of layouts
func NewLayoutsFromSlice(layouts []api.Layout) *Layouts {
	s := &Layouts{
		layouts: make(map[string]api.Layout),
	}
	for _, layout := range layouts {
		s.layouts[layout.Id] = layout
	}
	return s
}

// ToSlice returns all layouts as a slice (for saving to config)
func (s *Layouts) ToSlice() []api.Layout {
	layouts := make([]api.Layout, 0, len(s.layouts))
	for _, layout := range s.layouts {
		layouts = append(layouts, layout)
	}
	return layouts
}

// Get returns a layout by id
func (s *Layouts) Get(id string) (api.Layout, bool) {
	layout, ok := s.layouts[id]
	return layout, ok
}

// List returns all layouts
func (s *Layouts) List() []api.Layout {
	var layouts = make([]api.Layout, 0, len(s.layouts))
	for _, layout := range s.layouts {
		layouts = append(layouts, layout)
	}
	return layouts
}

// Set adds or updates a layout
func (s *Layouts) Set(layout api.Layout) {
	s.layouts[layout.Id] = layout
}

// Delete removes a layout
func (s *Layouts) Delete(id string) {
	delete(s.layouts, id)
}

// FindByIDOrAlias returns the layout matching the given ID, or a list of layouts with that alias
func (s *Layouts) FindByIDOrAlias(query string) []api.Layout {
	var matches []api.Layout
	for _, layout := range s.layouts {
		// Check ID
		if layout.Id == query {
			return []api.Layout{layout}
		}
		// Check aliases
		if slices.Contains(layout.Aliases, query) {
			matches = append(matches, layout)
		}
	}
	return matches
}

// GetClosest returns the layout matching the provided monitors.
//
// Several layouts can legitimately match at once (two that differ only in a
// field the display can't distinguish). Iterating the layout map directly made
// the winner depend on Go's randomised map order, so the reported current layout
// could differ between calls. When there's a tie, prefer is returned if it's
// among the matches — the layout the user actually switched to is the right
// answer — and otherwise the lowest ID wins so the result is at least stable.
func (s *Layouts) GetClosest(monitors []api.Monitor, prefer string) (string, bool) {
	var found []string
	for id, layout := range s.layouts {
		if matches(monitors, layout) {
			found = append(found, id)
		}
	}
	if len(found) == 0 {
		return "", false
	}
	if prefer != "" && slices.Contains(found, prefer) {
		return prefer, true
	}
	sort.Strings(found)
	return found[0], true
}

// MatchBySet returns the ID of a saved layout whose set of monitors — compared
// by EDID, ignoring position, scale and which one is primary — is exactly the
// given EDIDs. Unlike GetClosest it deliberately disregards geometry: it's used
// to find the layout for a *subset* of the physically-connected monitors (e.g.
// when a TV in the current arrangement is powered off), where the monitors that
// remain still carry their old positions and so wouldn't match on geometry.
// Ties break to the lowest ID for stability; ok is false if no layout uses
// exactly that set (or any given EDID is empty, since an unidentifiable monitor
// can't be set-matched).
func (s *Layouts) MatchBySet(edids []string) (string, bool) {
	want := make(map[string]bool, len(edids))
	for _, e := range edids {
		if e == "" {
			return "", false
		}
		want[e] = true
	}
	if len(want) == 0 {
		return "", false
	}
	var found []string
	for id, layout := range s.layouts {
		if len(layout.Monitors) != len(want) {
			continue
		}
		ok := true
		for _, lm := range layout.Monitors {
			if lm.Edid == "" || !want[lm.Edid] {
				ok = false
				break
			}
		}
		if ok {
			found = append(found, id)
		}
	}
	if len(found) == 0 {
		return "", false
	}
	sort.Strings(found)
	return found[0], true
}

// sameScale compares scale factors, treating an unset (0) scale as 100% so
// layouts saved before scale was recorded still match an unscaled display.
func sameScale(a, b float64) bool {
	if a <= 0 {
		a = 1
	}
	if b <= 0 {
		b = 1
	}
	return math.Abs(a-b) < 1e-6
}

// sameRefreshRate compares refresh rates loosely. Modes report rates like
// 59.93939208984375, and a layout may have been applied via the closest
// available mode, so an exact comparison would spuriously fail to match. The
// tolerance is wide enough to absorb that but still separates 60Hz from 144Hz.
func sameRefreshRate(a, b float64) bool {
	if a <= 0 || b <= 0 {
		return true // unknown on either side: don't let it veto a match
	}
	return math.Abs(a-b) < 0.5
}

func matches(monitors []api.Monitor, layout api.Layout) bool {
	// Count active monitors (connected and configured)
	activeMonitorsCount := 0
	for _, m := range monitors {
		if m.Active != nil {
			activeMonitorsCount++
		}
	}

	if len(layout.Monitors) != activeMonitorsCount {
		return false
	}

	used := make([]bool, len(monitors))

	// Check each layout monitor matches a physical monitor
	for _, lm := range layout.Monitors {
		found := false
		for i, m := range monitors {
			if m.Active == nil || used[i] {
				continue
			}

			// Match by EDID first, then by port
			if lm.Edid != "" {
				if lm.Edid != m.Edid {
					continue
				}
			} else if lm.Port != "" {
				if lm.Port != m.Port {
					continue
				}
			}

			// Check geometry
			if lm.Width != m.Active.Width || lm.Height != m.Active.Height {
				continue
			}
			if lm.PositionX != m.Active.PositionX || lm.PositionY != m.Active.PositionY {
				continue
			}
			// Geometry alone doesn't identify a layout: two layouts can place the
			// same monitors identically and differ only in which one is primary,
			// their scale, or their refresh rate. Without these, such layouts are
			// indistinguishable and the wrong one gets reported as current.
			if lm.Primary != m.Active.Primary {
				continue
			}
			if !sameScale(lm.Scale, m.Active.Scale) {
				continue
			}
			if !sameRefreshRate(lm.RefreshRate, m.Active.RefreshRate) {
				continue
			}

			used[i] = true
			found = true
			break
		}
		if !found {
			return false
		}
	}

	return true
}

// AliasOwner returns the ID of the layout that already claims the given alias,
// ignoring the layout identified by exceptID. Empty string means the alias
// (or matching layout ID) is free to use.
func (s *Layouts) AliasOwner(alias, exceptID string) string {
	for id, layout := range s.layouts {
		if id == exceptID {
			continue
		}
		if id == alias || slices.Contains(layout.Aliases, alias) {
			return id
		}
	}
	return ""
}

// SetAudio sets the audio output a layout switches to; nil leaves it alone and
// an empty name clears it.
func (s *Layouts) SetAudio(id string, audio *api.LayoutAudio) {
	layout, ok := s.layouts[id]
	if !ok || audio == nil {
		return
	}
	layout.Audio = nil
	if audio.Name != "" {
		layout.Audio = audio
	}
	s.layouts[id] = layout
}

// UpdateMeta updates a layout's editable metadata (name, emoji, aliases) in
// place, preserving its monitors. Any nil field is left unchanged; a non-nil
// emoji of "" clears it. Returns the updated layout and whether it existed.
// SetMonitors replaces a layout's monitor configuration, leaving its identity
// and metadata (id, name, emoji, aliases) untouched. Used to re-capture an
// existing layout from the live display rather than deleting and re-saving it.
func (s *Layouts) SetMonitors(id string, monitors []api.LayoutMonitor) (api.Layout, bool) {
	layout, ok := s.layouts[id]
	if !ok {
		return api.Layout{}, false
	}
	layout.Monitors = monitors
	s.layouts[id] = layout
	return layout, true
}

func (s *Layouts) UpdateMeta(id string, name, emoji *string, aliases *[]string) (api.Layout, bool) {
	layout, ok := s.layouts[id]
	if !ok {
		return api.Layout{}, false
	}
	if name != nil {
		layout.Name = *name
	}
	if emoji != nil {
		layout.Emoji = emoji
	}
	if aliases != nil {
		layout.Aliases = *aliases
	}
	s.layouts[id] = layout
	return layout, true
}

// AddAlias adds an alias to a layout
func (s *Layouts) AddAlias(id, alias string) bool {
	layout, ok := s.layouts[id]
	if !ok {
		return false
	}
	// Check if alias already exists
	for _, a := range layout.Aliases {
		if a == alias {
			return true // Already exists
		}
	}
	layout.Aliases = append(layout.Aliases, alias)
	s.layouts[id] = layout
	return true
}

// RemoveAlias removes an alias from a layout
func (s *Layouts) RemoveAlias(id, alias string) bool {
	layout, ok := s.layouts[id]
	if !ok {
		return false
	}
	for i, a := range layout.Aliases {
		if a == alias {
			layout.Aliases = append(layout.Aliases[:i], layout.Aliases[i+1:]...)
			s.layouts[id] = layout
			return true
		}
	}
	return false
}

// NewManager creates a platform-specific display manager
// This is implemented in platform-specific files (windows.go, linux.go)
func NewManager(store *Layouts) (Manager, error) {
	return newPlatformManager(store)
}

// matchIdentity finds the display identity in candidates that names the same
// physical display as want ("vendor:product:serial"). An exact match wins.
// Failing that, a display that agrees on vendor and serial and whose product
// name extends the other's (an LG TV reports "LG TV SSCR" in standby and
// "LG TV SSCR2" once on) matches - but only when exactly one candidate does,
// so a loose rule can never pick between two similar monitors.
func matchIdentity(want string, candidates []string) (int, bool) {
	if want == "" {
		return 0, false
	}
	for i, c := range candidates {
		if c == want {
			return i, true
		}
	}
	wv, wp, ws := splitIdentity(want)
	found := -1
	for i, c := range candidates {
		cv, cp, cs := splitIdentity(c)
		if cv == "" || cv != wv || cs != ws || cp == "" || wp == "" {
			continue
		}
		if !strings.HasPrefix(cp, wp) && !strings.HasPrefix(wp, cp) {
			continue
		}
		if found >= 0 {
			return 0, false
		}
		found = i
	}
	return found, found >= 0
}

func splitIdentity(id string) (vendor, product, serial string) {
	parts := strings.SplitN(id, ":", 3)
	if len(parts) != 3 {
		return "", "", ""
	}
	return parts[0], parts[1], parts[2]
}

// NormalizeLayoutMonitors validates an edited monitor configuration and
// shifts it so the arrangement starts at 0,0, as display servers expect.
func NormalizeLayoutMonitors(in []api.LayoutMonitor) ([]api.LayoutMonitor, error) {
	if len(in) == 0 {
		return nil, errors.New("a layout needs at least one monitor")
	}
	seen := make(map[string]bool, len(in))
	primaries := 0
	minX, minY := in[0].PositionX, in[0].PositionY
	for _, m := range in {
		key := m.Edid
		if key == "" {
			key = "port:" + m.Port
		}
		if key == "port:" {
			return nil, errors.New("every monitor needs an EDID or a port")
		}
		if seen[key] {
			return nil, errors.Errorf("monitor %q appears more than once", m.Name)
		}
		seen[key] = true
		if m.Width <= 0 || m.Height <= 0 {
			return nil, errors.Errorf("monitor %q has an invalid resolution", m.Name)
		}
		if m.Scale < 0 || m.RefreshRate < 0 {
			return nil, errors.Errorf("monitor %q has an invalid scale or refresh rate", m.Name)
		}
		if m.Primary {
			primaries++
		}
		minX, minY = min(minX, m.PositionX), min(minY, m.PositionY)
	}
	if primaries != 1 {
		return nil, errors.New("exactly one monitor must be primary")
	}
	out := make([]api.LayoutMonitor, len(in))
	for i, m := range in {
		m.PositionX -= minX
		m.PositionY -= minY
		if m.Scale == 0 {
			m.Scale = 1
		}
		out[i] = m
	}
	return out, nil
}
