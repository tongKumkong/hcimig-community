//go:build windows

package source

import (
	"unsafe"

	"hcimig/internal/inventory"
)

var procGetSystemFirmwareTable = kernel32.NewProc("GetSystemFirmwareTable")

// localMachineID: who this Windows machine is (inventory.WindowsMachineID):
// the firmware's hardware UUID, read from the SMBIOS tables Windows hands
// out (no shell, no WMI), and the id Windows gave itself at setup. Windows
// XP and Server 2003 without SP1 have no GetSystemFirmwareTable: Windows'
// own id alone then.
func localMachineID() string {
	uuid := ""
	if procGetSystemFirmwareTable.Find() == nil {
		const rsmb = 'R'<<24 | 'S'<<16 | 'M'<<8 | 'B'
		n, _, _ := procGetSystemFirmwareTable.Call(rsmb, 0, 0, 0)
		if n > 0 && n < 1<<20 {
			buf := make([]byte, n)
			if got, _, _ := procGetSystemFirmwareTable.Call(rsmb, 0, uintptr(unsafe.Pointer(&buf[0])), n); got > 0 && got <= n {
				uuid = inventory.SMBIOSUUID(buf[:got])
			}
		}
	}
	return inventory.WindowsMachineID(uuid, regString(`SOFTWARE\Microsoft\Cryptography`, "MachineGuid"))
}
