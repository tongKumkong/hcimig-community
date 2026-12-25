package dest

import (
	"fmt"
	"time"
)

// The space of a new VM's disks. Dynamic allocation (the metadata written
// ahead) makes first writes, which is all that a first copy is, faster than
// thin. The platform's own papers do not agree on where it ends: 8 TB for one
// disk in the manual of HCI, 16 TB in SCP's specification, and Sangfor's own
// migration tool goes over to thin above 16 TB. So up to the smaller figure it
// is asked for, up to the larger one it is asked for and given up when the
// platform refuses, and above that a disk is thin from the start.
const (
	DynamicSureGB = 8 << 10
	DynamicEndsGB = 16 << 10
)

// DiskTime is how much longer than a small VM's the creation of one with these
// disks may take: 10 minutes for each full TB. HCI 6.12 needed 10 minutes for a
// dynamic disk of 9 TB, and said "40 %" all the while (the lab, 2026-12-25).
func DiskTime(diskMB []int64) time.Duration {
	var gb int64
	for _, mb := range diskMB {
		gb += mb >> 10
	}
	return time.Duration(gb>>10) * 10 * time.Minute
}

// SizeText is a disk's size as a person says it ("20 TB", "9.5 TB", "512 GB").
func SizeText(gb int64) string {
	if gb < 1<<10 {
		return fmt.Sprintf("%d GB", gb)
	}
	return fmt.Sprintf("%.4g TB", float64(gb)/(1<<10))
}
