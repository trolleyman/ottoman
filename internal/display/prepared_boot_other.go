//go:build !linux

package display

import "github.com/pkg/errors"

// InstallPreparedBootConfig is only supported with GNOME Mutter on Linux.
func InstallPreparedBootConfig(p PreparedBootConfig) error {
	return errors.New("installing a prepared boot configuration is only supported on Linux")
}
