package source

import "hcimig/internal/inventory"

func localISCSI(disks []inventory.Disk) []inventory.ISCSI { return iscsiTargets("/", disks) }
