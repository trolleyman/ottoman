//go:build linux

package display

import (
	"github.com/pkg/errors"
	"github.com/trolleyman/ottoman/internal/api"
	"github.com/trolleyman/ottoman/internal/ddc"
)

// PrepareBootConfigs implements BootConfigPreparer. It reads the display
// server's state once and renders each layout the way applyLayout would apply
// it - same mode choice, scale snapping and coordinate space - but in the
// layout mode the layout itself needs rather than the current one, since
// installing it switches the fractional-scaling feature to match.
func (m *MutterManager) PrepareBootConfigs(layouts []api.Layout) (map[string]PreparedBootConfig, error) {
	_, monitors, _, _, err := m.getCurrentState()
	if err != nil {
		return nil, err
	}
	out := make(map[string]PreparedBootConfig, len(layouts))
	for _, layout := range layouts {
		if p, ok := prepareBootConfig(layout, monitors); ok {
			out[layout.Id] = p
		}
	}
	return out, nil
}

// prepareBootConfig renders one layout against the connected monitors. ok is
// false when a layout monitor isn't connected or has no matching mode.
func prepareBootConfig(layout api.Layout, connected []mutterMonitor) (PreparedBootConfig, bool) {
	byConnector := make(map[string]*mutterMonitor, len(connected))
	byEDID := make(map[string]*mutterMonitor, len(connected))
	for i := range connected {
		byConnector[connected[i].Spec.Connector] = &connected[i]
		byEDID[monitorEDID(connected[i].Spec)] = &connected[i]
	}

	fractional := layoutNeedsFractional(layout)
	targetMode := layoutModePhysical
	if fractional {
		targetMode = layoutModeLogical
	}

	p := PreparedBootConfig{Fractional: fractional}
	enabled := make(map[string]bool, len(layout.Monitors))
	for _, lm := range layout.Monitors {
		mon := resolveMonitor(lm, byEDID, byConnector)
		if mon == nil || monitorEDID(mon.Spec) == "" {
			return PreparedBootConfig{}, false
		}
		mode := pickMode(mon, lm)
		if mode == nil {
			return PreparedBootConfig{}, false
		}
		// The supported-scale lists only offer fractional values while the
		// feature is on, which it may not be now; take a fractional scale as
		// saved rather than snapping it to an integer.
		scale := lm.Scale
		if !isFractionalScale(scale) {
			scale = pickScale(mode, lm.Scale)
		}
		edid := monitorEDID(mon.Spec)
		enabled[edid] = true
		p.Monitors = append(p.Monitors, PreparedMonitor{
			Edid:    edid,
			X:       fromLogicalCoord(lm.PositionX, scale, targetMode),
			Y:       fromLogicalCoord(lm.PositionY, scale, targetMode),
			Width:   mode.Width,
			Height:  mode.Height,
			Rate:    mode.RefreshRate,
			Scale:   scale,
			Primary: lm.Primary,
		})
	}
	if len(p.Monitors) == 0 {
		return PreparedBootConfig{}, false
	}
	for i := range connected {
		if edid := monitorEDID(connected[i].Spec); edid != "" && !enabled[edid] {
			p.Disabled = append(p.Disabled, edid)
		}
	}
	return p, true
}

// InstallPreparedBootConfig makes p the boot configuration for the monitors
// connected right now, so the next display server to start comes up in it.
// It runs before the session's display server exists: the connectors come from
// the kernel (sysfs), and the fractional-scaling feature is set to what the
// layout needs, since that decides how the display server reads the positions.
//
// It refuses, changing nothing, unless the connected monitors are exactly the
// ones the configuration was prepared for: a block naming different hardware
// would be ignored by the display server at best.
func InstallPreparedBootConfig(p PreparedBootConfig) error {
	outputs := ddc.SysfsOutputs()
	specs, err := resolvePreparedSpecs(p, outputs)
	if err != nil {
		return err
	}

	var enabled []persistLogicalMonitor
	for _, pm := range p.Monitors {
		enabled = append(enabled, persistLogicalMonitor{
			spec: specs[pm.Edid], x: pm.X, y: pm.Y,
			width: pm.Width, height: pm.Height, rate: pm.Rate,
			scale: pm.Scale, primary: pm.Primary,
		})
	}
	var disabled []monitorSpec
	for _, e := range p.Disabled {
		disabled = append(disabled, specs[e])
	}
	current := make(map[string]bool, len(specs))
	for _, spec := range specs {
		current[specEDIDKey(spec)] = true
	}

	if _, err := setFractionalScaling(p.Fractional); err != nil {
		return errors.Wrap(err, "setting fractional scaling")
	}
	return writeMonitorsXMLBlock(buildConfigurationXML(enabled, disabled), current)
}

// resolvePreparedSpecs maps every monitor a prepared configuration names to
// the connector and identity it has on this boot. Identities are matched
// loosely (see matchIdentity): a TV names itself differently in standby.
func resolvePreparedSpecs(p PreparedBootConfig, outputs []ddc.Output) (map[string]monitorSpec, error) {
	ids := make([]string, len(outputs))
	for i, o := range outputs {
		ids[i] = o.Mfg + ":" + o.Model + ":" + o.Serial
	}
	want := make([]string, 0, len(p.Monitors)+len(p.Disabled))
	for _, pm := range p.Monitors {
		want = append(want, pm.Edid)
	}
	want = append(want, p.Disabled...)
	if len(want) != len(outputs) {
		return nil, errors.Errorf("prepared for %d connected monitors, %d are connected now", len(want), len(outputs))
	}

	specs := make(map[string]monitorSpec, len(want))
	used := make([]bool, len(outputs))
	for _, w := range want {
		i, ok := matchIdentity(w, ids)
		if !ok || used[i] {
			return nil, errors.Errorf("monitor %q is not connected now", w)
		}
		used[i] = true
		o := outputs[i]
		specs[w] = monitorSpec{Connector: o.Connector, Vendor: o.Mfg, Product: o.Model, Serial: o.Serial}
	}
	return specs, nil
}
