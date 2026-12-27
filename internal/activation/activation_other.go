//go:build !windows
// +build !windows

package activation

import "hcimig/internal/inventory"

// Now: only Windows is activated.
func Now() (inventory.Activation, bool) { return inventory.Activation{}, false }
