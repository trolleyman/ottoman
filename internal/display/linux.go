//go:build linux

package display

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/trolleyman/ottoman/internal/api"
	"github.com/trolleyman/ottoman/internal/common"
	"github.com/trolleyman/ottoman/internal/ddc"
)

// monitorCache stores cached xrandr output
type monitorCache struct {
	monitors  []api.Monitor
	timestamp time.Time
	mu        sync.RWMutex
}

// LinuxManager implements display management on Linux using xrandr
type LinuxManager struct {
	store *Layouts
	cache *monitorCache
}

func newPlatformManager(store *Layouts) (Manager, error) {
	// Prefer the GNOME Mutter D-Bus backend under Wayland: xrandr only talks to
	// XWayland there and cannot reconfigure real outputs. Fall back to xrandr
	// on X11 (or if Mutter is unavailable).
	if isWaylandSession() {
		if mgr, err := newMutterManager(store); err == nil {
			log.Printf("Display backend: GNOME Mutter (Wayland D-Bus)")
			return mgr, nil
		} else {
			log.Printf("Mutter display backend unavailable, falling back to xrandr: %v", err)
		}
	}

	// Check if xrandr is available
	if _, err := exec.LookPath("xrandr"); err != nil {
		return nil, errors.Wrap(err, "no usable display backend: mutter unavailable and xrandr not found")
	}
	log.Printf("Display backend: xrandr")
	return &LinuxManager{
		store: store,
		cache: &monitorCache{},
	}, nil
}

// isWaylandSession reports whether we're running under a Wayland session.
func isWaylandSession() bool {
	if strings.EqualFold(os.Getenv("XDG_SESSION_TYPE"), "wayland") {
		return true
	}
	return os.Getenv("WAYLAND_DISPLAY") != ""
}

// ListMonitors returns information about connected monitors
// Results are cached and only refreshed when stale (>30s old) or after layout changes
func (m *LinuxManager) ListMonitors() ([]api.Monitor, error) {
	// Check cache first
	m.cache.mu.RLock()
	if m.cache.monitors != nil && time.Since(m.cache.timestamp) < 30*time.Second {
		monitors := m.cache.monitors
		m.cache.mu.RUnlock()
		log.Printf("Using cached xrandr output (age: %v)", time.Since(m.cache.timestamp).Round(time.Millisecond))
		return monitors, nil
	}
	m.cache.mu.RUnlock()

	// Cache miss or stale - query xrandr
	monitors, err := m.queryXrandr()
	if err != nil {
		return nil, err
	}

	// Update cache
	m.cache.mu.Lock()
	m.cache.monitors = monitors
	m.cache.timestamp = time.Now()
	m.cache.mu.Unlock()

	return monitors, nil
}

func runXrandrQuery() (string, error) {
	return runXrandr("--query")
}

// runXrandr runs one xrandr query. ListMonitors uses --props, which prints the
// same report plus each output's properties - its EDID among them.
func runXrandr(arg string) (string, error) {
	stdout, stderr, err := common.RunCmdAllOutput("xrandr", arg)
	if err != nil {
		combinedOutput := strings.TrimSpace(fmt.Sprintf("%s\n%s", stdout, stderr))
		if combinedOutput != "" {
			combinedOutput = fmt.Sprintf(": %s", combinedOutput)
		}
		return "", errors.Wrapf(err, "xrandr query failed%s", combinedOutput)
	}
	return stdout, nil
}

// queryXrandr runs xrandr and parses the output
func (m *LinuxManager) queryXrandr() ([]api.Monitor, error) {
	// --props for the EDIDs: connector names differ between the NVIDIA X
	// driver (the GDM login screen) and the kernel/Mutter (the Wayland
	// session), so a layout captured in the session can only be found here
	// by display identity, never by port.
	output, err := runXrandr("--props")
	if err != nil {
		return nil, err
	}

	monitors, err := parseXrandrOutput(output)
	if err != nil {
		return nil, errors.Wrap(err, "failed to parse xrandr output")
	}
	SortMonitors(monitors)
	return monitors, nil
}

// invalidateCache clears the monitor cache, forcing next ListMonitors to re-query
func (m *LinuxManager) invalidateCache() {
	m.cache.mu.Lock()
	m.cache.monitors = nil
	m.cache.mu.Unlock()
	log.Printf("Monitor cache invalidated")
}

// parseXrandrOutput parses xrandr --query output
func parseXrandrOutput(output string) ([]api.Monitor, error) {
	var monitors []api.Monitor

	// Regex patterns
	// Matches: "DP-1 connected primary 2560x1440+0+0 (normal left inverted right x axis y axis) 597mm x 336mm"
	outputPattern := regexp.MustCompile(`^(\S+)\s+(connected|disconnected)\s*(primary)?\s*(\d+x\d+\+\d+\+\d+)?`)
	// Matches: "   2560x1440     59.95*+  143.91    119.99"
	modePattern := regexp.MustCompile(`^\s+(\d+)x(\d+)\s+([\d.]+)(\*)?(\+)?`)

	scanner := bufio.NewScanner(strings.NewReader(output))
	var currentMonitor *api.Monitor
	var currentActive *api.ActiveMonitor
	var edidHex strings.Builder
	inEDID := false
	finishEDID := func() {
		if !inEDID {
			return
		}
		inEDID = false
		if currentMonitor == nil {
			return
		}
		applyXrandrEDID(currentMonitor, edidHex.String())
	}

	for scanner.Scan() {
		line := scanner.Text()

		// --props: "\tEDID:" followed by "\t\t<hex>" lines.
		if inEDID {
			if hex := strings.TrimSpace(line); strings.HasPrefix(line, "\t\t") && isHex(hex) {
				edidHex.WriteString(hex)
				continue
			}
			finishEDID()
		}
		if strings.HasPrefix(line, "\t") {
			if strings.TrimSpace(line) == "EDID:" {
				inEDID = true
				edidHex.Reset()
			}
			continue // other output properties
		}

		// Check for output line
		if matches := outputPattern.FindStringSubmatch(line); len(matches) > 0 {
			// Save previous monitor if any
			if currentMonitor != nil {
				if currentActive != nil {
					currentMonitor.Active = currentActive
				}
				monitors = append(monitors, *currentMonitor)
			}

			port := matches[1]
			connected := matches[2] == "connected"
			primary := matches[3] == "primary"

			if !connected {
				currentMonitor = nil
				currentActive = nil
				continue
			}

			currentMonitor = &api.Monitor{
				Edid:         "", // Not available from xrandr
				Port:         port,
				Name:         port, // Use port as name on Linux
				Manufacturer: "",   // Not available from xrandr
			}
			currentActive = nil

			// Parse geometry if present (e.g., "2560x1440+0+0")
			if len(matches) > 4 && matches[4] != "" {
				currentActive = &api.ActiveMonitor{
					Primary: primary,
					Model:   "",  // Not available from xrandr
					Scale:   1.0, // xrandr scaling isn't captured; assume 100%
				}
				geom := matches[4]
				parts := strings.Split(geom, "+")
				if len(parts) >= 3 {
					res := strings.Split(parts[0], "x")
					if len(res) == 2 {
						currentActive.Width, _ = strconv.Atoi(res[0])
						currentActive.Height, _ = strconv.Atoi(res[1])
					}
					currentActive.PositionX, _ = strconv.Atoi(parts[1])
					currentActive.PositionY, _ = strconv.Atoi(parts[2])
				}
			}
			continue
		}

		if currentMonitor != nil {
			appendXrandrModes(currentMonitor, line)
		}

		// Check for mode line (resolution and refresh rate)
		if currentActive != nil && currentActive.RefreshRate == 0 {
			if matches := modePattern.FindStringSubmatch(line); len(matches) > 0 {
				// Check if this is the active mode (marked with *)
				if len(matches) > 4 && matches[4] == "*" {
					width, _ := strconv.Atoi(matches[1])
					height, _ := strconv.Atoi(matches[2])
					refreshRate, _ := strconv.ParseFloat(matches[3], 64)

					// Only update if not already set from geometry
					if currentActive.Width == 0 {
						currentActive.Width = width
						currentActive.Height = height
					}
					currentActive.RefreshRate = refreshRate
				}
			}
		}
	}

	finishEDID()
	// Don't forget the last monitor
	if currentMonitor != nil {
		if currentActive != nil {
			currentMonitor.Active = currentActive
		}
		monitors = append(monitors, *currentMonitor)
	}

	return monitors, nil
}

// ApplyLayoutConfig applies a display configuration using xrandr
func (m *LinuxManager) ApplyLayoutConfig(layout api.Layout) error {
	// Connector names can change between sessions and after hotplug. Never use
	// a cached topology to decide which real outputs to disable.
	m.invalidateCache()
	monitors, err := m.ListMonitors()
	if err != nil {
		return err
	}

	args, err := m.buildXrandrArgs(layout, monitors)
	if err != nil {
		return err
	}

	output, err := common.RunCmdOutput("xrandr", args...)
	if err != nil {
		return errors.Wrapf(err, "xrandr failed\nOutput: %s", string(output))
	}

	// Invalidate cache since we changed the display configuration
	m.invalidateCache()
	return nil
}

// buildXrandrArgs builds xrandr command arguments for a layout
func (m *LinuxManager) buildXrandrArgs(layout api.Layout, currentMonitors []api.Monitor) ([]string, error) {
	// xrandr may merely warn about an unknown output and still execute --off
	// for all the others. Reject the entire request before issuing any command.
	if len(layout.Monitors) == 0 {
		return nil, errors.New("layout must enable at least one connected monitor")
	}
	var args []string
	configured := make(map[string]bool)

	for _, mon := range layout.Monitors {
		target, ok := resolveXrandrOutput(mon, currentMonitors)
		outputName := target.Port
		if !ok || outputName == "" {
			return nil, errors.Errorf("layout monitor %q (port=%q) is not connected; recapture the layout for this session", mon.Name, mon.Port)
		}
		if configured[outputName] {
			return nil, errors.Errorf("layout contains output %q more than once", outputName)
		}
		if mon.Width <= 0 || mon.Height <= 0 {
			return nil, errors.Errorf("layout monitor %q has an invalid resolution", outputName)
		}
		configured[outputName] = true

		args = append(args, "--output", outputName)

		// Set mode (resolution)
		mode := fmt.Sprintf("%dx%d", mon.Width, mon.Height)
		args = append(args, "--mode", mode)

		// Set refresh rate if specified
		if mon.RefreshRate > 0 {
			args = append(args, "--rate", fmt.Sprintf("%.2f", mon.RefreshRate))
		}

		// Set position
		pos := fmt.Sprintf("%dx%d", mon.PositionX, mon.PositionY)
		args = append(args, "--pos", pos)

		// Set as primary if needed
		if mon.Primary {
			args = append(args, "--primary")
		}
	}

	// Turn off monitors that are connected but not in the layout
	for _, mon := range currentMonitors {
		if !configured[mon.Port] {
			args = append(args, "--output", mon.Port, "--off")
		}
	}

	return args, nil
}

var (
	xrandrModeLine = regexp.MustCompile(`^\s+(\d+)x(\d+)i?\s+(.+)$`)
	xrandrRate     = regexp.MustCompile(`([\d.]+)(\*)?\s*(\+)?`)
)

// appendXrandrModes records each width x height @ rate on a mode line. xrandr
// can't scale the way Mutter does, so no scales are offered.
func appendXrandrModes(mon *api.Monitor, line string) {
	m := xrandrModeLine.FindStringSubmatch(line)
	if m == nil {
		return
	}
	width, _ := strconv.Atoi(m[1])
	height, _ := strconv.Atoi(m[2])
	var modes []api.MonitorMode
	if mon.Modes != nil {
		modes = *mon.Modes
	}
	for _, r := range xrandrRate.FindAllStringSubmatch(m[3], -1) {
		rate, err := strconv.ParseFloat(r[1], 64)
		if err != nil || rate <= 0 {
			continue
		}
		preferred := r[3] == "+"
		modes = append(modes, api.MonitorMode{Width: width, Height: height, RefreshRate: rate, Preferred: &preferred})
	}
	mon.Modes = &modes
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

// applyXrandrEDID identifies an output from its EDID property, in the same
// "vendor:product:serial" form the Mutter backend uses.
func applyXrandrEDID(mon *api.Monitor, hexEDID string) {
	raw, err := hex.DecodeString(hexEDID)
	if err != nil {
		return
	}
	id, ok := ddc.EDIDIdentity(raw)
	if !ok {
		return
	}
	mon.Edid = id
	vendor, product, _ := strings.Cut(id, ":")
	mon.Manufacturer = vendor
	if product, _, _ = strings.Cut(product, ":"); product != "" {
		mon.Name = product
		if mon.Active != nil {
			mon.Active.Model = product
		}
	}
}

// resolveXrandrOutput finds the connected output showing a layout monitor:
// by display identity when the layout and the outputs carry one, and by port
// only when they can't be compared that way. Port alone is not trusted across
// sessions - the same name can be a different physical display.
func resolveXrandrOutput(lm api.LayoutMonitor, current []api.Monitor) (api.Monitor, bool) {
	if lm.Edid != "" {
		ids := make([]string, len(current))
		for i, mon := range current {
			ids[i] = mon.Edid
		}
		if i, ok := matchIdentity(lm.Edid, ids); ok {
			return current[i], true
		}
	}
	for _, mon := range current {
		if lm.Port != "" && mon.Port == lm.Port && (lm.Edid == "" || mon.Edid == "") {
			return mon, true
		}
	}
	return api.Monitor{}, false
}

// GetAvailableModes returns available modes for a monitor
// Note: This always queries xrandr since it's not used in hot paths
func (m *LinuxManager) GetAvailableModes(monitorName string) ([]ModeInfo, error) {
	output, err := runXrandrQuery()
	if err != nil {
		return nil, err
	}
	return parseMonitorModes(string(output), monitorName)
}

// ModeInfo represents a display mode
type ModeInfo struct {
	Width       int
	Height      int
	RefreshRate float64
	Current     bool
	Preferred   bool
}

// parseMonitorModes extracts available modes for a specific monitor
func parseMonitorModes(output string, monitorName string) ([]ModeInfo, error) {
	var modes []ModeInfo
	inMonitor := false

	outputPattern := regexp.MustCompile(`^(\S+)\s+(connected|disconnected)`)
	modePattern := regexp.MustCompile(`^\s+(\d+)x(\d+)\s+(.+)`)
	ratePattern := regexp.MustCompile(`([\d.]+)(\*)?(\+)?`)

	scanner := bufio.NewScanner(strings.NewReader(output))

	for scanner.Scan() {
		line := scanner.Text()

		// Check for output line
		if matches := outputPattern.FindStringSubmatch(line); len(matches) > 0 {
			inMonitor = matches[1] == monitorName
			continue
		}

		// Parse mode lines
		if inMonitor {
			if matches := modePattern.FindStringSubmatch(line); len(matches) > 0 {
				width, _ := strconv.Atoi(matches[1])
				height, _ := strconv.Atoi(matches[2])
				ratesStr := matches[3]

				// Parse all refresh rates on this line
				rateMatches := ratePattern.FindAllStringSubmatch(ratesStr, -1)
				for _, rm := range rateMatches {
					rate, _ := strconv.ParseFloat(rm[1], 64)
					modes = append(modes, ModeInfo{
						Width:       width,
						Height:      height,
						RefreshRate: rate,
						Current:     rm[2] == "*",
						Preferred:   rm[3] == "+",
					})
				}
			}
		}
	}

	return modes, nil
}
