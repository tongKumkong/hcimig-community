//go:build !windows

package source

import (
	"runtime"

	"hcimig/internal/inventory"
)

// localMachineID: who this machine is (inventory.Machine.MachineID).
func localMachineID() string {
	if runtime.GOOS == "linux" {
		return inventory.ReadMachineID("")
	}
	return ""
}
