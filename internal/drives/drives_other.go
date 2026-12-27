//go:build !linux && !windows

package drives

import "hcimig/internal/inventory"

// Now: only a Linux and a Windows say it.
func Now() *inventory.Drives { return nil }
