//go:build windows

package source

import (
	"unsafe"

	"hcimig/internal/inventory"
)

var procGetSystemFirmwareTable = kernel32.NewProc("GetSystemFirmwareTable")

// firmwareTables: the SMBIOS tables as Windows hands them out (no shell, no WMI). nil:
// Windows XP and Server 2003 without SP1 have no GetSystemFirmwareTable.
func firmwareTables() []byte {
	if procGetSystemFirmwareTable.Find() == nil {
		const rsmb = 'R'<<24 | 'S'<<16 | 'M'<<8 | 'B'
		n, _, _ := procGetSystemFirmwareTable.Call(rsmb, 0, 0, 0)
		if n > 0 && n < 1<<20 {
			buf := make([]byte, n)
			if got, _, _ := procGetSystemFirmwareTable.Call(rsmb, 0, uintptr(unsafe.Pointer(&buf[0])), n); got > 0 && got <= n {
				return buf[:got]
			}
		}
	}
	return nil
}

// localMachineID: who this Windows machine is (inventory.WindowsMachineID):
// the firmware's hardware UUID, and the id Windows gave itself at setup, which is
// alone where the firmware's tables cannot be read.
func localMachineID() string {
	return inventory.WindowsMachineID(inventory.SMBIOSUUID(firmwareTables()), regString(`SOFTWARE\Microsoft\Cryptography`, "MachineGuid"))
}

// localHardwareID: the hardware id as this Windows shows it.
func localHardwareID() *inventory.HardwareID { return inventory.SMBIOSHardwareID(firmwareTables()) }
