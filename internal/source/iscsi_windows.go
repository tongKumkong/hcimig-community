package source

import "hcimig/internal/inventory"

// localISCSI: MSiSCSI is the Microsoft iSCSI Initiator Service.
func localISCSI(disks []inventory.Disk) []inventory.ISCSI {
	start, _ := regDword(`SYSTEM\CurrentControlSet\Services\MSiSCSI`, "Start")
	return iscsiOfWindows(disks, start)
}
