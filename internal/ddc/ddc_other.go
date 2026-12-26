//go:build !linux

package ddc

import "github.com/pkg/errors"

var errUnsupported = errors.New("DDC/CI control is only supported on Linux")

// Available reports whether DDC control is available (never, off Linux).
func Available() bool { return false }

// Output is a connected display's connector and identity (Linux only).
type Output struct {
	Connector string
	Display
}

// SysfsOutputs is unsupported off Linux.
func SysfsOutputs() []Output { return nil }

// Detect is unsupported off Linux.
func Detect() ([]Display, error) { return nil, errUnsupported }

// SysfsDisplays is unsupported off Linux (DRM sysfs is a Linux interface).
func SysfsDisplays() []Display { return nil }

// GetBrightness is unsupported off Linux.
func GetBrightness(bus int) (int, error) { return 0, errUnsupported }

// SetBrightness is unsupported off Linux.
func SetBrightness(bus, percent int) error { return errUnsupported }

// SetPower is unsupported off Linux.
func SetPower(bus int, on bool) error { return errUnsupported }

// GetBrightnessDirect is unsupported off Linux.
func GetBrightnessDirect(bus int) (int, error) { return 0, errUnsupported }

// SetBrightnessDirect is unsupported off Linux.
func SetBrightnessDirect(bus, percent int) error { return errUnsupported }

// SetPowerDirect is unsupported off Linux.
func SetPowerDirect(bus int, on bool) error { return errUnsupported }
