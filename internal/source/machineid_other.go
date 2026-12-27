//go:build !windows

package source

import (
	"os"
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

// localHardwareID: of a machine on hcimig's boot image. A Linux of its own says it in
// localMachineID (inventory.HWID).
func localHardwareID() *inventory.HardwareID {
	if os.Getenv("HCIMIG_BOOT_IMAGE") == "1" {
		return inventory.FirmwareHardwareID("")
	}
	return nil
}
