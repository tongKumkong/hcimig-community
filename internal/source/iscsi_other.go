//go:build !linux && !windows

package source

import "hcimig/internal/inventory"

func localISCSI([]inventory.Disk) []inventory.ISCSI { return nil }
