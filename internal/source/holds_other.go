//go:build !linux && !windows

package source

import (
	"errors"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

func openRaw(inventory.Disk) (transfer.SourceDisk, func() error, error) {
	return nil, nil, errors.New("not on this system")
}
func localHolds() map[string][]inventory.DiskVolume { return nil }
func localNeeds() func(inventory.Disk) *inventory.Need {
	return func(inventory.Disk) *inventory.Need { return nil }
}
