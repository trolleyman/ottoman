package agent

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/pkg/errors"
	"github.com/trolleyman/ottoman/internal/api"
	"github.com/trolleyman/ottoman/internal/audio"
	"github.com/trolleyman/ottoman/internal/common"
	"github.com/trolleyman/ottoman/internal/config"
	"github.com/trolleyman/ottoman/internal/display"
	"github.com/trolleyman/ottoman/internal/input"
	"github.com/trolleyman/ottoman/internal/store"
	"github.com/trolleyman/ottoman/internal/textcontext"
	"github.com/trolleyman/ottoman/internal/tv"
)

// Agent is the display control agent running on the desktop
type Agent struct {
	config        *config.AgentConfig
	configPath    string
	router        *http.ServeMux
	server        *http.Server
	layouts       *display.Layouts
	layoutStore   *store.LayoutStore
	registry      *store.Registry
	control       *monitorControl
	tv            *tv.Manager
	displayMgr    display.Manager
	mouse         input.MouseController
	keyboard      input.KeyboardController
	audio         audio.Controller
	auth          *common.Authenticator
	startTime     time.Time
	currentLayout string
	greeter       bool

	// switchSeq counts requested layout switches. The startup decision never
	// overrides one (see startup_layout.go), and a retry or an automatic switch
	// gives way to any that arrives meanwhile.
	switchSeq atomic.Uint64
	// applyMu serialises layout changes, so an automatic one can't interleave
	// with a requested one. It also guards picked.
	applyMu sync.Mutex
	// picked is the layout last requested at the login screen that took effect;
	// see login_watch.go.
	picked string
	// carried is the layout the session inherited from the login screen, and
	// when; see alreadyCarried.
	carriedMu sync.Mutex
	carried   string
	carriedAt time.Time
}

// Ensure Agent implements StrictServerInterface
var _ api.StrictServerInterface = (*Agent)(nil)

// New creates a new agent instance.
func New(cfg *config.AgentConfig) (*Agent, error) {
	return newAgent(cfg, false, nil)
}

// NewGreeter creates an agent for the GDM login screen: it runs as the gdm user
// against the greeter's own Mutter, with uinput mouse/keyboard control. Audio
// and accessible text mirroring stay disabled. Startup preserves the layout.
func NewGreeter(cfg *config.AgentConfig) (*Agent, error) {
	return newAgent(cfg, true, input.NewGreeterControllers)
}

// newAgent builds an agent. The greeter factory is injectable so construction
// tests never access host input devices.
func newAgent(cfg *config.AgentConfig, greeter bool, greeterInput func() (input.MouseController, input.KeyboardController, error)) (*Agent, error) {
	if err := cfg.Validate(); err != nil {
		return nil, errors.Wrap(err, "invalid config")
	}

	// Load layouts from the data-dir store, migrating any legacy layouts that
	// still live in the config file (agent.layouts) on first run. The config
	// file is never written back to.
	layoutStore := store.NewLayoutStore("")
	loadedLayouts, err := layoutStore.LoadWithMigration(cfg.Layouts)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load layouts store")
	}
	layouts := display.NewLayoutsFromSlice(loadedLayouts)

	// Create display manager
	mgr, err := display.NewManager(layouts)
	if err != nil {
		return nil, errors.Wrap(err, "failed to create display manager")
	}

	// GDM can inject input through /dev/uinput once host setup grants access.
	// PipeWire and accessibility APIs remain restricted to the user session.
	var mouse input.MouseController
	var keyboard input.KeyboardController
	var audioCtl audio.Controller
	if greeter {
		mouse, keyboard, err = greeterInput()
		if err != nil {
			mouse, keyboard = nil, nil
			log.Printf("Greeter input unavailable: %v; run ottoman agent host-setup --greeter and reboot once", err)
		}
		log.Println("Greeter mode: uinput control enabled when available; audio and text mirroring disabled")
	} else {
		mouse, err = input.NewMouseController()
		if err != nil {
			return nil, errors.Wrap(err, "failed to create mouse controller")
		}
		keyboard, err = input.NewKeyboardController()
		if err != nil {
			return nil, errors.Wrap(err, "failed to create keyboard controller")
		}
		// Audio control is optional: if PipeWire/wpctl isn't available the agent
		// still runs, and the audio endpoints report the feature as unavailable.
		audioCtl, err = audio.NewController()
		if err != nil {
			log.Printf("Audio control unavailable: %v", err)
			audioCtl = nil
		}
	}

	// Monitor registry (friendly names, control backends, visibility) lives in
	// the data dir alongside layouts.
	registry, err := store.NewRegistry("")
	if err != nil {
		return nil, errors.Wrap(err, "failed to load monitor registry")
	}

	// TV manager (LG webOS). Each TV's transport is resolved from its monitor
	// registry entry (backend "tv"); pairing keys live in the data dir, not
	// the config, so a config redeploy can't drop them.
	tvMgr := tv.NewManager(registry, store.NewTVStore(""))
	control := newMonitorControl(registry)
	control.tv = tvMgr

	// The TV is never where the machine comes up on its own. It keeps its HDMI
	// link up in standby, so a display server restoring a TV-inclusive
	// configuration paints the desktop onto a dark panel before any agent
	// exists to notice - the fix has to be upstream of that, in what gets
	// persisted. Moving to the TV stays a live choice, and one made while the
	// machine is off is queued by the controller instead.
	//
	// Not in greeter mode: the login screen's display server reads gdm's own
	// config, which this agent has no business writing.
	if bc, ok := mgr.(display.BootConfigManager); ok && !greeter {
		bc.ExcludeFromBootConfig(func(edid string) bool {
			return control.backendFor(edid) == store.BackendTV
		})
	}

	a := &Agent{
		config:      cfg,
		configPath:  config.ConfigPath(),
		layouts:     layouts,
		layoutStore: layoutStore,
		registry:    registry,
		control:     control,
		tv:          tvMgr,
		displayMgr:  mgr,
		mouse:       mouse,
		keyboard:    keyboard,
		audio:       audioCtl,
		auth:        common.NewAuthenticator(cfg.AuthToken, cfg.LocalAuthRequired()),
		startTime:   time.Now(),
		greeter:     greeter,
	}

	if err := a.setupRoutes(); err != nil {
		return nil, err
	}

	return a, nil
}

// agentHandler wraps the strict handler to allow manual handling of WebSockets
type agentHandler struct {
	api.ServerInterface
	agent *Agent
}

// ConnectTrackpad overrides the generated handler to handle WebSocket upgrades manually
func (h *agentHandler) ConnectTrackpad(w http.ResponseWriter, r *http.Request) {
	h.agent.handleTrackpad(w, r)
}

// setupRoutes configures HTTP routes
func (a *Agent) setupRoutes() error {
	inner := http.NewServeMux()

	// Create the strict handler
	strictHandler := api.NewStrictHandler(a, nil)

	// Wrap it to handle WebSockets manually
	handler := &agentHandler{
		ServerInterface: strictHandler,
		agent:           a,
	}

	// Register generated routes
	api.HandlerWithOptions(handler, api.StdHTTPServerOptions{
		BaseRouter: inner,
	})

	// The controller mirrors the TV registry + pairing keys from here so it can
	// keep driving the TV when this agent (the desktop) is down. It's a bespoke
	// endpoint (not in the OpenAPI spec) — a more specific ServeMux pattern than
	// the SPA catch-all, so it takes precedence.
	inner.HandleFunc("GET /api/tv/export", a.handleTVExport)
	// The layouts mirror needs the saved definitions and last-known selection,
	// not a fresh display probe. Keeping this separate from /api/layouts prevents
	// the controller's background cache refresh from querying Mutter.
	inner.HandleFunc("GET /api/layouts/export", a.handleLayoutsExport)
	inner.HandleFunc("POST /api/clipboard/image", a.handleImageClipboard)
	inner.HandleFunc("GET /api/clipboard/text", a.handleTextClipboard)
	inner.HandleFunc("POST /api/clipboard/text", a.handleTextClipboard)
	inner.HandleFunc("GET /api/media/artwork", a.handleMediaArtwork)
	inner.HandleFunc("GET /api/media", a.handleMedia)
	inner.HandleFunc("POST /api/media", a.handleMedia)

	if err := common.SetupSPAHandler(inner); err != nil {
		return errors.Wrap(err, "failed to create SPA handler")
	}

	// Outer mux: the session endpoints need the ResponseWriter to set the
	// session cookie, which the generated strict handler never sees, so they are
	// registered here and shadow the generated ones on the inner mux.
	a.router = http.NewServeMux()
	a.auth.RegisterAuthRoutes(a.router)
	a.router.Handle("/", inner)

	return nil
}

// handleTVExport serves the TV registry entries and their SSAP pairing keys so
// the controller can mirror them (see internal/tv.Export). It exposes pairing
// keys, so it requires the same bearer token as the rest of the API when one is
// configured.
func (a *Agent) handleTVExport(w http.ResponseWriter, r *http.Request) {
	if token := a.config.AuthToken; token != "" {
		want := "Bearer " + token
		got := r.Header.Get("Authorization")
		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(a.tv.Export()); err != nil {
		log.Printf("TV export encode failed: %v", err)
	}
}

// handleLayoutsExport serves the agent's in-memory layout state without asking
// the display backend to rediscover the current arrangement. It is used only by
// the controller's offline mirror; interactive /api/layouts requests still
// reconcile the cache with Mutter so manual display changes remain detectable.
func (a *Agent) handleLayoutsExport(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(a.cachedLayoutsResponse()); err != nil {
		log.Printf("Layouts export encode failed: %v", err)
	}
}

// CheckHealth implements api.StrictServerInterface
func (a *Agent) CheckHealth(ctx context.Context, request api.CheckHealthRequestObject) (api.CheckHealthResponseObject, error) {
	return api.CheckHealth200TextResponse("OK"), nil
}

// Auth implements api.StrictServerInterface
func (a *Agent) Auth(ctx context.Context, request api.AuthRequestObject) (api.AuthResponseObject, error) {
	if request.Body == nil || request.Body.Token == "" {
		msg := "missing token"
		return api.Auth401JSONResponse{Success: false, Message: &msg}, nil
	}

	if subtle.ConstantTimeCompare([]byte(request.Body.Token), []byte(a.config.AuthToken)) != 1 {
		msg := "invalid token"
		return api.Auth401JSONResponse{Success: false, Message: &msg}, nil
	}

	// Note: Cookie setting is handled by middleware or manual handler if strictly required,
	// but StrictServerInterface doesn't easily support setting cookies on the response object
	// without a custom response type visit.
	// For now, we return success. The client might rely on the cookie which is a limitation here.
	// To fix this properly in strict mode, we'd need to access the ResponseWriter.
	// However, for the Agent, we can rely on the token being passed in headers for subsequent requests.
	return api.Auth200JSONResponse{Success: true}, nil
}

// Logout implements api.StrictServerInterface
func (a *Agent) Logout(ctx context.Context, request api.LogoutRequestObject) (api.LogoutResponseObject, error) {
	// Cookie clearing would happen here if we had access to ResponseWriter
	return api.Logout200JSONResponse{Success: true}, nil
}

// CheckAuth implements api.StrictServerInterface
func (a *Agent) CheckAuth(ctx context.Context, request api.CheckAuthRequestObject) (api.CheckAuthResponseObject, error) {
	authenticated := true
	return api.CheckAuth200JSONResponse{Authenticated: &authenticated}, nil
}

// GetStatus implements api.StrictServerInterface
func (a *Agent) GetStatus(ctx context.Context, request api.GetStatusRequestObject) (api.GetStatusResponseObject, error) {
	return a.getStatusResponse()
}

// GetAgentStatus implements api.StrictServerInterface
func (a *Agent) GetAgentStatus(ctx context.Context, request api.GetAgentStatusRequestObject) (api.GetAgentStatusResponseObject, error) {
	// Agent status is the same as status for the agent
	resp, _ := a.getStatusResponse()
	return api.GetAgentStatus200JSONResponse(resp), nil
}

func (a *Agent) getStatusResponse() (api.GetStatus200JSONResponse, error) {
	hostname, _ := os.Hostname()
	uptime := time.Since(a.startTime).Round(time.Second).String()
	_, port, _ := net.SplitHostPort(a.config.ListenAddress)

	ip := getOutboundIP()
	var ipAddr api.StatusResponse_IpAddress
	if err := ipAddr.FromStatusResponseIpAddress0(ip); err != nil {
		return api.GetStatus200JSONResponse{}, err
	}

	// greeter tells the controller which agent answered: the login screen's or
	// the session's. They serve the same API on the same port, and a queued
	// layout has to reach both (see controller/pending.go).
	greeter := a.greeter
	return api.GetStatus200JSONResponse{
		Status:    "ok",
		Os:        runtime.GOOS,
		Version:   common.BuildRevision(),
		Uptime:    uptime,
		Hostname:  hostname,
		IpAddress: ipAddr,
		Port:      port,
		Greeter:   &greeter,
	}, nil
}

func getOutboundIP() string {
	conn, err := net.Dial("udp", "8.8.8.8:80")
	if err != nil {
		return ""
	}
	defer conn.Close()
	localAddr := conn.LocalAddr().(*net.UDPAddr)
	return localAddr.IP.String()
}

// GetLayouts implements api.StrictServerInterface
func (a *Agent) GetLayouts(ctx context.Context, request api.GetLayoutsRequestObject) (api.GetLayoutsResponseObject, error) {
	// Update current layout from display manager to ensure it's fresh. The
	// layout we last switched to breaks ties between layouts the display can't
	// tell apart, so it isn't replaced by an equally-matching sibling.
	if monitors, err := a.displayMgr.ListMonitors(); err == nil {
		if current, ok := a.layouts.GetClosest(monitors, a.currentLayout); ok {
			a.currentLayout = current
		}
	}
	return a.cachedLayoutsResponse(), nil
}

// cachedLayoutsResponse returns the saved layouts and last-known current layout
// without touching the display backend. Layout mutations and switches update
// this state directly; interactive reads reconcile it with manual changes.
func (a *Agent) cachedLayoutsResponse() api.GetLayouts200JSONResponse {
	allLayouts := a.layouts.List()
	// Sort by minimum integer alias (if any), then by ID
	sort.Slice(allLayouts, func(i, j int) bool {
		ai := minIntAlias(allLayouts[i].Aliases)
		aj := minIntAlias(allLayouts[j].Aliases)
		if ai != aj {
			// Layouts with an integer alias come first
			if ai == nil {
				return false
			}
			if aj == nil {
				return true
			}
			return *ai < *aj
		}
		return allLayouts[i].Id < allLayouts[j].Id
	})

	// allLayouts is already []api.Layout, no conversion needed
	return api.GetLayouts200JSONResponse{
		Layouts:       allLayouts,
		CurrentLayout: a.currentLayout,
	}
}

// minIntAlias returns the smallest integer alias, or nil if none
func minIntAlias(aliases []string) *int {
	var result *int
	for _, a := range aliases {
		if v, err := strconv.Atoi(a); err == nil {
			if result == nil || v < *result {
				result = &v
			}
		}
	}
	return result
}

// SwitchLayout implements api.StrictServerInterface
func (a *Agent) SwitchLayout(ctx context.Context, request api.SwitchLayoutRequestObject) (api.SwitchLayoutResponseObject, error) {
	if request.Body == nil || request.Body.Layout == "" {
		return api.SwitchLayout400JSONResponse{Code: 400, Error: "layout name is required"}, nil
	}
	layoutName := request.Body.Layout

	log.Printf("Switching to layout: %s", layoutName)

	layouts := a.layouts.FindByIDOrAlias(layoutName)
	if len(layouts) == 0 {
		return api.SwitchLayout404JSONResponse{Code: 404, Error: fmt.Sprintf("layout %q not found", layoutName)}, nil
	}
	if len(layouts) > 1 {
		return api.SwitchLayout400JSONResponse{Code: 400, Error: fmt.Sprintf("layout %q is ambiguous", layoutName)}, nil
	}

	layout := layouts[0]
	started := time.Now()
	seq := a.switchSeq.Add(1)

	// The session just came up in this layout from the login screen; the
	// controller re-sending a queued layout shouldn't blink the screens.
	if !a.greeter && a.alreadyCarried(layout.Id) {
		msg := fmt.Sprintf("Already in layout: %s", layoutName)
		a.currentLayout = layoutName
		return api.SwitchLayout200JSONResponse{Success: true, CurrentLayout: layoutName, Message: &msg}, nil
	}

	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	result, err := a.applyVerified(layout, seq, started)
	if err != nil {
		log.Printf("Failed to apply layout: %v", err)
		// Nothing changed, so it doesn't count as a choice: the login screen
		// would otherwise not turn the TV on when every screen is off.
		a.switchSeq.CompareAndSwap(seq, seq-1)
		return api.SwitchLayout500JSONResponse{Code: 500, Error: err.Error()}, nil
	}

	if result.Outcome.Ok() {
		log.Printf("Layout %q: %s (%s)", layoutName, result.Outcome, result.Detail)
	} else {
		// Loud, because this is the case that previously looked like success.
		log.Printf("WARNING: layout %q did not take effect: %s (%s)", layoutName, result.Outcome, result.Detail)
	}

	a.currentLayout = layoutName
	a.recordCurrentLayout(layout.Id)
	if result.Outcome.Ok() {
		go a.applyLayoutAudio(layout, seq)
	}
	if a.greeter && result.Outcome.Ok() {
		// The login screen is where the session will start, whoever chose it.
		a.picked = layout.Id
		writeLoginScreenChoice(layout.Id)
	}

	msg := result.Detail
	if msg == "" {
		msg = fmt.Sprintf("Switched to layout: %s", layoutName)
	}
	outcome := api.SwitchLayoutResponseOutcome(result.Outcome)
	return api.SwitchLayout200JSONResponse{
		Success:       true,
		CurrentLayout: layoutName,
		Message:       &msg,
		Outcome:       &outcome,
	}, nil
}

// GetCurrentLayout implements api.StrictServerInterface
func (a *Agent) GetCurrentLayout(ctx context.Context, request api.GetCurrentLayoutRequestObject) (api.GetCurrentLayoutResponseObject, error) {
	var currentLayout string
	monitors, err := a.displayMgr.ListMonitors()
	if err != nil {
		log.Printf("Failed to list monitors: %v", err)
		currentLayout = a.currentLayout
	} else {
		if layout, ok := a.layouts.GetClosest(monitors, a.currentLayout); ok {
			currentLayout = layout
		}
	}

	if currentLayout == "" {
		currentLayout = a.currentLayout
	}

	return api.GetCurrentLayout200JSONResponse{
		Success:       true,
		CurrentLayout: currentLayout,
	}, nil
}

// SaveCurrentLayout implements api.StrictServerInterface
// captureCurrentMonitors snapshots the currently active display configuration
// as layout monitors. Inactive (disabled) monitors are omitted, so an empty
// result means nothing is currently driving a display.
func (a *Agent) captureCurrentMonitors() ([]api.LayoutMonitor, error) {
	monitors, err := a.displayMgr.ListMonitors()
	if err != nil {
		return nil, err
	}
	configs := make([]api.LayoutMonitor, 0, len(monitors))
	for _, m := range monitors {
		if m.Active == nil {
			continue
		}
		configs = append(configs, api.LayoutMonitor{
			Name:        m.Name,
			Edid:        m.Edid,
			Port:        m.Port,
			Width:       m.Active.Width,
			Height:      m.Active.Height,
			RefreshRate: m.Active.RefreshRate,
			PositionX:   m.Active.PositionX,
			PositionY:   m.Active.PositionY,
			Primary:     m.Active.Primary,
			Scale:       m.Active.Scale,
		})
	}
	return configs, nil
}

func (a *Agent) SaveCurrentLayout(ctx context.Context, request api.SaveCurrentLayoutRequestObject) (api.SaveCurrentLayoutResponseObject, error) {
	if request.Body == nil || request.Body.Name == "" {
		return api.SaveCurrentLayout400JSONResponse{Code: 400, Error: "name is required"}, nil
	}
	name := request.Body.Name
	id := ""
	if request.Body.Id != nil {
		id = *request.Body.Id
	}

	// Generate ID if not provided
	if id == "" {
		id = slugify(name)
	}

	monitorConfigs, err := a.captureCurrentMonitors()
	if err != nil {
		return api.SaveCurrentLayout500JSONResponse{Code: 500, Error: "failed to get current monitors"}, nil
	}

	layout := api.Layout{
		Id:       id,
		Name:     name,
		Emoji:    request.Body.Emoji,
		Aliases:  []string{},
		Monitors: monitorConfigs,
	}

	a.layouts.Set(layout)

	// Save to config file
	if err := a.saveLayouts(); err != nil {
		log.Printf("Failed to save layouts: %v", err)
		return api.SaveCurrentLayout500JSONResponse{Code: 500, Error: "failed to save layout"}, nil
	}

	return api.SaveCurrentLayout200JSONResponse{
		Success: true,
		Layout:  layout,
	}, nil
}

// RemoveLayout implements api.StrictServerInterface
func (a *Agent) RemoveLayout(ctx context.Context, request api.RemoveLayoutRequestObject) (api.RemoveLayoutResponseObject, error) {
	if request.Body == nil || request.Body.Layout == "" {
		return api.RemoveLayout400JSONResponse{Code: 400, Error: "layout name is required"}, nil
	}
	layoutName := request.Body.Layout

	if _, ok := a.layouts.Get(layoutName); !ok {
		return api.RemoveLayout404JSONResponse{Code: 404, Error: fmt.Sprintf("layout %q not found", layoutName)}, nil
	}

	log.Printf("Removing layout: %s", layoutName)
	a.layouts.Delete(layoutName)

	if a.currentLayout == layoutName {
		a.currentLayout = ""
	}

	if err := a.saveLayouts(); err != nil {
		log.Printf("Failed to save layouts: %v", err)
		return api.RemoveLayout500JSONResponse{Code: 500, Error: "failed to save config"}, nil
	}

	msg := fmt.Sprintf("Removed layout: %s", layoutName)
	return api.RemoveLayout200JSONResponse{
		Success: true,
		Message: &msg,
	}, nil
}

// UpdateLayout implements api.StrictServerInterface
func (a *Agent) UpdateLayout(ctx context.Context, request api.UpdateLayoutRequestObject) (api.UpdateLayoutResponseObject, error) {
	if request.Body == nil || request.Body.Id == "" {
		return api.UpdateLayout400JSONResponse{Code: 400, Error: "layout id is required"}, nil
	}
	id := request.Body.Id

	if _, ok := a.layouts.Get(id); !ok {
		return api.UpdateLayout404JSONResponse{Code: 404, Error: fmt.Sprintf("layout %q not found", id)}, nil
	}

	// Normalise and validate the new alias set: trim, drop blanks/dupes, and
	// reject any alias already claimed by another layout (or matching another
	// layout's ID), which would make switching ambiguous.
	if request.Body.Aliases != nil {
		seen := make(map[string]bool)
		cleaned := make([]string, 0, len(*request.Body.Aliases))
		for _, raw := range *request.Body.Aliases {
			alias := strings.TrimSpace(raw)
			if alias == "" || seen[alias] {
				continue
			}
			if alias == id {
				continue // an alias equal to the layout's own ID is redundant
			}
			if owner := a.layouts.AliasOwner(alias, id); owner != "" {
				return api.UpdateLayout400JSONResponse{Code: 400, Error: fmt.Sprintf("alias %q is already used by layout %q", alias, owner)}, nil
			}
			seen[alias] = true
			cleaned = append(cleaned, alias)
		}
		request.Body.Aliases = &cleaned
	}

	if request.Body.Name != nil {
		trimmed := strings.TrimSpace(*request.Body.Name)
		if trimmed == "" {
			return api.UpdateLayout400JSONResponse{Code: 400, Error: "name cannot be empty"}, nil
		}
		request.Body.Name = &trimmed
	}

	// Optionally re-capture the layout's geometry from the live display, so an
	// existing layout can be brought up to date in place after adjusting the
	// monitors — rather than having to delete it and save a new one, which would
	// lose its id, aliases and position in the list.
	captured := false
	if request.Body.CaptureMonitors != nil && *request.Body.CaptureMonitors {
		monitors, err := a.captureCurrentMonitors()
		if err != nil {
			log.Printf("Failed to read monitors while re-capturing layout %q: %v", id, err)
			return api.UpdateLayout500JSONResponse{Code: 500, Error: "failed to read the current display configuration"}, nil
		}
		if len(monitors) == 0 {
			return api.UpdateLayout400JSONResponse{Code: 400, Error: "no active monitors to capture"}, nil
		}
		a.layouts.SetMonitors(id, monitors)
		captured = true
	}

	if request.Body.Monitors != nil {
		if captured {
			return api.UpdateLayout400JSONResponse{Code: 400, Error: "monitors and capture_monitors cannot be combined"}, nil
		}
		monitors, err := display.NormalizeLayoutMonitors(*request.Body.Monitors)
		if err != nil {
			return api.UpdateLayout400JSONResponse{Code: 400, Error: err.Error()}, nil
		}
		a.layouts.SetMonitors(id, monitors)
	}

	a.layouts.SetAudio(id, request.Body.Audio)
	layout, _ := a.layouts.UpdateMeta(id, request.Body.Name, request.Body.Emoji, request.Body.Aliases)

	if err := a.saveLayouts(); err != nil {
		log.Printf("Failed to save layouts: %v", err)
		return api.UpdateLayout500JSONResponse{Code: 500, Error: "failed to save layout"}, nil
	}

	if captured {
		log.Printf("Updated layout: %s (re-captured %d monitors from the current display)", id, len(layout.Monitors))
	} else {
		log.Printf("Updated layout: %s", id)
	}
	return api.UpdateLayout200JSONResponse{
		Success: true,
		Layout:  &layout,
	}, nil
}

// GetMonitors implements api.StrictServerInterface
func (a *Agent) GetMonitors(ctx context.Context, request api.GetMonitorsRequestObject) (api.GetMonitorsResponseObject, error) {
	monitors, err := a.displayMgr.ListMonitors()
	if err != nil {
		return api.GetMonitors502JSONResponse{Code: 502, Error: err.Error()}, nil
	}

	apiMonitors := make([]api.Monitor, 0)
	for _, m := range monitors {
		mon := api.Monitor{
			Edid:         m.Edid,
			Manufacturer: m.Manufacturer,
			Name:         m.Name,
			Port:         m.Port,
			Modes:        m.Modes,
		}
		if m.Active != nil {
			mon.Active = &api.ActiveMonitor{
				Height:      m.Active.Height,
				Model:       m.Active.Model,
				PositionX:   m.Active.PositionX,
				PositionY:   m.Active.PositionY,
				Primary:     m.Active.Primary,
				RefreshRate: m.Active.RefreshRate,
				Width:       m.Active.Width,
				Scale:       m.Active.Scale,
			}
		}
		apiMonitors = append(apiMonitors, mon)
	}

	// Some monitors should stay visible even when they aren't currently
	// enumerated as connected displays — a configured TV drops off HDMI when
	// powered off, and a monitor that's part of a saved layout is one the user
	// cares about and may just have turned off. Inject synthetic (inactive)
	// entries for those so their cards persist; enrich() then tags each with its
	// backend + capabilities (a disconnected DDC monitor gets no live controls).
	present := make(map[string]bool, len(apiMonitors))
	for _, m := range apiMonitors {
		present[m.Edid] = true
	}
	remember := func(edid, name string) {
		if edid == "" || present[edid] {
			return
		}
		present[edid] = true
		apiMonitors = append(apiMonitors, api.Monitor{Edid: edid, Name: name})
	}

	// The configured TVs (still controllable over the network when off).
	for _, tvEntry := range a.control.registry.TVEntries() {
		name := tvEntry.FriendlyName
		if name == "" {
			name = "TV"
		}
		remember(tvEntry.Edid, name)
	}
	// Every monitor referenced by a saved layout.
	for _, layout := range a.layouts.List() {
		for _, lm := range layout.Monitors {
			remember(lm.Edid, lm.Name)
		}
	}

	// Add registry + control metadata (friendly name, backend, capabilities,
	// current brightness, visibility) so any frontend renders the right controls.
	apiMonitors = a.control.enrich(apiMonitors)

	return api.GetMonitors200JSONResponse(apiMonitors), nil
}

// Shutdown implements api.StrictServerInterface
func (a *Agent) Shutdown(ctx context.Context, request api.ShutdownRequestObject) (api.ShutdownResponseObject, error) {
	log.Println("Shutdown requested via API")

	// Flush response, then shut down after a brief delay
	go func() {
		time.Sleep(1 * time.Second)

		var cmd *exec.Cmd
		switch runtime.GOOS {
		case "windows":
			cmd = exec.Command("shutdown", "/s", "/t", "1")
		case "linux":
			cmd = exec.Command("systemctl", "poweroff")
		default:
			log.Printf("Shutdown not supported on %s", runtime.GOOS)
			return
		}

		if out, err := cmd.CombinedOutput(); err != nil {
			log.Printf("Shutdown command failed: %v: %s", err, string(out))
		}
	}()

	msg := "Shutdown initiated"
	return api.Shutdown200JSONResponse{
		Success: true,
		Message: &msg,
	}, nil
}

// ConnectTrackpad implements api.StrictServerInterface (stub, handled by wrapper)
func (a *Agent) ConnectTrackpad(ctx context.Context, request api.ConnectTrackpadRequestObject) (api.ConnectTrackpadResponseObject, error) {
	return nil, nil
}

// Wake implements api.StrictServerInterface (stub)
func (a *Agent) Wake(ctx context.Context, request api.WakeRequestObject) (api.WakeResponseObject, error) {
	return api.Wake404JSONResponse{Code: 404, Error: "not supported on agent"}, nil
}

// SimReset implements api.StrictServerInterface (stub)
func (a *Agent) SimReset(ctx context.Context, request api.SimResetRequestObject) (api.SimResetResponseObject, error) {
	return api.SimReset404JSONResponse{Code: 404, Error: "not supported on agent"}, nil
}

// SimSetState implements api.StrictServerInterface (stub)
func (a *Agent) SimSetState(ctx context.Context, request api.SimSetStateRequestObject) (api.SimSetStateResponseObject, error) {
	return api.SimSetState404JSONResponse{Code: 404, Error: "not supported on agent"}, nil
}

// SimState implements api.StrictServerInterface (stub)
func (a *Agent) SimState(ctx context.Context, request api.SimStateRequestObject) (api.SimStateResponseObject, error) {
	return api.SimState404JSONResponse{Code: 404, Error: "not supported on agent"}, nil
}

// handleTrackpad handles WebSocket connections for trackpad input
// This is called by the wrapper, bypassing the strict handler
func (a *Agent) handleTrackpad(w http.ResponseWriter, r *http.Request) {
	// Greeter input remains optional when device permissions have not been set up.
	if a.mouse == nil || a.keyboard == nil {
		http.Error(w, "input control not available", http.StatusServiceUnavailable)
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		log.Printf("Trackpad WebSocket accept error: %v", err)
		return
	}
	defer conn.CloseNow()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	modifierToKey := func(m api.Modifier) string {
		switch m {
		case api.Shift:
			return "Shift"
		case api.Ctrl:
			return "Control"
		case api.Alt:
			return "Alt"
		case api.Meta:
			return "Meta"
		}
		return ""
	}

	currentModifiers := make(map[string]bool)
	updateModifiers := func(mods []api.Modifier) {
		target := make(map[string]bool)
		for _, m := range mods {
			if k := modifierToKey(m); k != "" {
				target[k] = true
			}
		}
		for k := range currentModifiers {
			if !target[k] {
				a.keyboard.KeyUp(k, nil)
				delete(currentModifiers, k)
			}
		}
		for k := range target {
			if !currentModifiers[k] {
				a.keyboard.KeyDown(k, nil)
				currentModifiers[k] = true
			}
		}
	}

	var latestX, latestY atomic.Int32
	var posReady atomic.Bool

	// Send an initial message immediately so the frontend detects the
	// connection: it treats the first message as proof the agent end of the
	// proxy is live. Prefer the real cursor position (X11), but fall back to a
	// bare "connected" ping when position is unreadable — e.g. the uinput
	// backend on Wayland, where the socket and input injection work fine but
	// the cursor position can't be queried.
	msg := api.TrackpadMessage{}
	mx, my, posErr := a.mouse.GetPosition()
	posSupported := posErr == nil
	if posSupported {
		msg.FromTrackpadMessageMousePositionUpdate(api.TrackpadMessageMousePositionUpdate{X: mx, Y: my})
		latestX.Store(int32(mx))
		latestY.Store(int32(my))
	} else {
		msg.FromTrackpadMessageConnected(api.TrackpadMessageConnected{Type: api.Connected})
	}
	data, _ := json.Marshal(msg)
	if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
		return
	}

	// Position update sender goroutine (60Hz), skip if position unchanged. Only
	// runs when the backend can read the cursor position; otherwise it would
	// busy-poll a call that always errors and never send anything.
	var lastSentX, lastSentY atomic.Int32
	lastSentX.Store(latestX.Load())
	lastSentY.Store(latestY.Load())
	if posSupported {
		go func() {
			ticker := time.NewTicker(16 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					var x, y int32
					if !posReady.Swap(false) {
						// Poll current position to catch external movement
						mx, my, err := a.mouse.GetPosition()
						if err != nil {
							continue
						}
						x, y = int32(mx), int32(my)
					} else {
						x = latestX.Load()
						y = latestY.Load()
					}
					if x == lastSentX.Load() && y == lastSentY.Load() {
						continue
					}
					lastSentX.Store(x)
					lastSentY.Store(y)
					msg := api.TrackpadMessage{}
					msg.FromTrackpadMessageMousePositionUpdate(api.TrackpadMessageMousePositionUpdate{
						X: int(x),
						Y: int(y),
					})
					data, _ := json.Marshal(msg)
					if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
						return
					}
				}
			}
		}()
	}

	// Track what the client is currently holding down so we can release it if the
	// connection drops or a key-up never arrives (mobile keyboards are unreliable
	// about firing key-up). Without this, a held key stays pressed on the virtual
	// device and wedges input until the user logs out.
	heldKeys := make(map[string]bool)
	heldButtons := make(map[input.MouseButton]bool)
	defer func() {
		for key := range heldKeys {
			a.keyboard.KeyUp(key, nil)
		}
		for btn := range heldButtons {
			a.mouse.ButtonUp(btn)
		}
		updateModifiers(nil) // release any held modifier keys
	}()

	conn.SetReadLimit(64 * 1024)
	textSession := textcontext.New(ctx, a.textContextBackend, func(v api.TrackpadMessageTextContext) error {
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return conn.Write(ctx, websocket.MessageText, data)
	})

	diag := common.NewInputDiagnostics("desktop")
	defer diag.Flush()

	// Read loop
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			break
		}
		if diag.Observe(data) {
			continue
		}

		var msg api.TrackpadMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}

		castMsg, err := msg.ValueByDiscriminator()
		if err != nil {
			continue
		}

		switch v := castMsg.(type) {
		case api.TrackpadMessageTextWatch:
			textSession.Watch(ctx, v)
		case api.TrackpadMessageTextEdit:
			textSession.Edit(ctx, v)

		case api.TrackpadMessageMouseMoveRelative:
			a.mouse.MoveRelative(v.Dx, v.Dy)
		case api.TrackpadMessageMouseClick:
			updateModifiers(v.Modifiers)
			a.mouse.Click(input.ParseMouseButton(string(v.Btn)))
		case api.TrackpadMessageMouseDown:
			updateModifiers(v.Modifiers)
			btn := input.ParseMouseButton(string(v.Btn))
			a.mouse.ButtonDown(btn)
			heldButtons[btn] = true
		case api.TrackpadMessageMouseUp:
			updateModifiers(v.Modifiers)
			btn := input.ParseMouseButton(string(v.Btn))
			a.mouse.ButtonUp(btn)
			delete(heldButtons, btn)
		case api.TrackpadMessageMouseScroll:
			precise := v.Precise != nil && *v.Precise
			a.mouse.Scroll(int(v.Dx), int(v.Dy), precise)
		case api.TrackpadMessageKeyDown:
			updateModifiers(v.Modifiers)
			a.keyboard.KeyDown(v.Key, nil)
			heldKeys[v.Key] = true
		case api.TrackpadMessageKeyUp:
			updateModifiers(v.Modifiers)
			a.keyboard.KeyUp(v.Key, nil)
			delete(heldKeys, v.Key)
		case api.TrackpadMessageText:
			// Text already contains its intended case. Release any modifier left
			// behind by an unreliable mobile key-up before typing it, otherwise a
			// stale Shift inverts every following letter.
			updateModifiers(nil)
			a.typeText(v.Text)
		case api.TrackpadMessageMouseMoveTo:
			a.mouse.MoveTo(v.X, v.Y)
		}
	}
}

// textContextBackend never starts accessibility observers on the login screen.
func (a *Agent) textContextBackend(ctx context.Context) (textcontext.Backend, error) {
	if a.greeter {
		return nil, textcontext.ErrUnavailable
	}
	return textcontext.Native(ctx)
}

// typeText sends literal text through the backend's layout-aware text path.
// Navigation and shortcut keys continue to use discrete key events.
func (a *Agent) typeText(text string) {
	if err := a.keyboard.TypeText(text); err != nil {
		log.Printf("Text input failed: %v", err)
	}
}

// Run starts the agent
func Run(config *config.AgentConfig) error {
	agent, err := New(config)
	if err != nil {
		return err
	}

	return agent.Start()
}

// RunGreeter starts GDM display/layout and uinput control without text mirroring.
func RunGreeter(config *config.AgentConfig) error {
	agent, err := NewGreeter(config)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startGreeterReload(ctx)
	return agent.Start()
}

type logResponseWriter struct {
	http.ResponseWriter
	status int
}

func (w *logResponseWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Start starts the HTTP server
func (a *Agent) Start() error {
	a.server = &http.Server{
		Addr:         a.config.ListenAddress,
		Handler:      common.LoggingMiddleware(a.auth.Middleware(a.router)),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	// Handle graceful shutdown
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

	// Push config + layouts to the greeter copy now rather than waiting for the
	// next layout switch: a config-only change (a rotated token, a new listen
	// address) would otherwise leave the login screen stale indefinitely.
	a.mirrorToGreeter()

	common.WarnIfFrontEndBypassesAuth("agent", a.config.ListenAddress, a.config.LocalAuthRequired())

	go func() {
		log.Printf("Agent starting at http://%s", a.config.ListenAddress)
		ln, err := common.ListenWithRetry("tcp", a.config.ListenAddress)
		if err != nil {
			log.Fatalf("Server error: %v", err)
		}
		if err := a.server.Serve(ln); err != http.ErrServerClosed {
			log.Fatalf("Server error: %v", err)
		}
	}()

	// The layout the machine comes up in is decided at the login screen, from
	// which screens are switched on, and kept in step with them until login (see
	// login_watch.go); the session inherits it rather than deciding again (see
	// startup_layout.go). The session then keeps the TV out
	// of the persisted boot configuration - the login screen's choice was for
	// this boot only - and prepares the layouts for the next login.
	if a.greeter {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go a.runLoginScreen(ctx)
	} else {
		go func() {
			a.takeUpLoginScreenLayout()
			a.reconcileBootConfig()
			a.prepareBootConfigs()
		}()
	}

	<-stop
	log.Println("Shutting down agent...")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	return a.server.Shutdown(ctx)
}

// greeterSettle lets GDM finish its own display setup before the login screen
// is matched to the session's arrangement.
const greeterSettle = 2 * time.Second

// matchSessionArrangement gives the login screen the resolution, refresh rate,
// position and primary the user's session uses, for exactly the displays that
// are already lit. GDM's display server has its own (default) configuration,
// so without this the login screen came up at a different resolution from
// the desktop. It never changes WHICH displays are on: only a saved layout
// whose monitor set equals the lit set qualifies, so it can't move the login
// screen onto a TV that's off or away from the screen in front of the user.
func (a *Agent) matchSessionArrangement() {
	monitors, err := a.displayMgr.ListMonitors()
	if err != nil {
		log.Printf("Greeter: cannot read displays to match the session: %v", err)
		return
	}
	var lit []string
	for _, m := range monitors {
		if m.Active != nil {
			lit = append(lit, m.Edid)
		}
	}
	id, ok := a.layouts.MatchBySet(lit)
	if !ok {
		log.Printf("Greeter: no saved layout uses exactly the lit displays %v; leaving the login screen as-is", lit)
		return
	}
	// Two layouts can share a monitor set; prefer the one last used.
	if last := store.LoadCurrentLayout(); last != "" && last != id {
		if l, ok := a.layouts.Get(last); ok && sameMonitorSet(l, lit) {
			id = last
		}
	}
	if current, ok := a.layouts.GetClosest(monitors, id); ok && current == id {
		return
	}
	layout, _ := a.layouts.Get(id)
	if err := a.displayMgr.ApplyLayoutConfig(layout); err != nil {
		log.Printf("Greeter: failed to match the session's %q arrangement: %v", layout.Name, err)
		return
	}
	log.Printf("Greeter: matched the session's %q arrangement", layout.Name)
}

func sameMonitorSet(layout api.Layout, edids []string) bool {
	if len(layout.Monitors) != len(edids) {
		return false
	}
	want := make(map[string]bool, len(edids))
	for _, e := range edids {
		want[e] = true
	}
	for _, lm := range layout.Monitors {
		if !want[lm.Edid] {
			return false
		}
	}
	return true
}

// CheckStatus checks if an agent is reachable
func CheckStatus(addr string) string {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(common.HealthURL(addr))
	if err != nil {
		return fmt.Sprintf("ERROR: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		return "OK"
	}
	return fmt.Sprintf("ERROR: status %d", resp.StatusCode)
}

// slugify converts a string into a URL-friendly slug
func slugify(input string) string {
	// Replace spaces with dashes and remove non-alphanumeric characters
	slug := regexp.MustCompile(`[^a-zA-Z0-9]+`).ReplaceAllString(strings.ToLower(input), "-")
	return strings.Trim(slug, "-")
}

// saveLayouts persists the current layouts to the data-dir store. The config
// file is deliberately left untouched so that redeploying the config template
// can never clobber saved layouts.
func (a *Agent) saveLayouts() error {
	if err := a.layoutStore.Save(a.layouts.ToSlice()); err != nil {
		return err
	}
	a.mirrorToGreeter()
	go a.prepareBootConfigs()
	return nil
}

// recordCurrentLayout persists the user's last requested layout as metadata.
// Neither agent restores it automatically at startup.
func (a *Agent) recordCurrentLayout(id string) {
	if a.greeter {
		return
	}
	if err := store.SaveCurrentLayout(id); err != nil {
		log.Printf("Warning: failed to record current layout: %v", err)
	}
	a.mirrorToGreeter()
}

// greeterDataDir is the gdm-readable copy the login-screen agent reads its
// layouts + current-layout from (see internal/agent/hostsetup.go greeterRoot).
const greeterDataDir = "/var/lib/ottoman/greeter/.local/share/ottoman"

// greeterConfigDir is where the login-screen agent looks for its config: its
// autostart entry points XDG_CONFIG_HOME inside greeterRoot.
const (
	greeterConfigDir  = "/var/lib/ottoman/greeter/.config/ottoman"
	greeterConfigPath = greeterConfigDir + "/config.toml"
)

// mirrorToGreeter keeps the greeter's copy of the config, layouts and
// current-layout in sync with the user's, so the login screen reflects the
// latest state. No-op unless the greeter agent is installed. Best-effort;
// failures are logged, not fatal.
func (a *Agent) mirrorToGreeter() {
	if a.greeter {
		return
	}
	if _, err := os.Stat(greeterDataDir); err != nil {
		// Only absence means "not installed" — anything else (e.g. a
		// permission-denied traversal) would silently strand the greeter on
		// stale layouts, so say so.
		if !os.IsNotExist(err) {
			log.Printf("Warning: cannot access greeter data dir: %v", err)
		}
		return
	}
	// registry.json and tv.json support explicit TV control at the login screen.
	for _, name := range []string{"layouts.json", "current-layout", "registry.json", "tv.json"} {
		if err := copyFileInto(filepath.Join(store.DataDir(), name), filepath.Join(greeterDataDir, name)); err != nil {
			log.Printf("Warning: failed to mirror %s to greeter: %v", name, err)
		}
	}

	if _, err := MirrorConfigToGreeter(a.configPath); err != nil {
		log.Printf("Warning: failed to mirror config to greeter: %v", err)
	}
}

// MirrorConfigToGreeter copies the config file at path into the greeter's
// gdm-readable copy. Reports whether it copied; false with no error means the
// greeter agent isn't installed.
//
// host-setup copies the config once at install time, so without this the
// greeter keeps running against whatever the config said back then: a rotated
// auth token or a changed listen address never reaches it, and the drift is
// invisible because nothing else reads that copy. The greeter dir already holds
// the token, so mirroring the file adds no exposure.
//
// Exported because the config CLI calls it too - a `config set` from a shell
// should reach the login screen without waiting for the agent to restart.
func MirrorConfigToGreeter(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	// The directory, not the file: a greeter installed before the user had a
	// config has the dir but no config.toml yet, and that copy still needs one.
	if _, err := os.Stat(greeterConfigDir); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if err := copyFileInto(path, greeterConfigPath); err != nil {
		return false, err
	}
	return true, nil
}

// copyFileInto copies src to dst atomically (temp + rename in dst's dir, so the
// group/setgid inheritance of that dir applies). A missing src is not an error.
func copyFileInto(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0640); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
