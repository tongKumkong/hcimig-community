package inventory

import (
	"path"
	"strings"
)

// Drives is what the system of a new VM says of its disks and of the volumes on them
// (internal/drives, cmd/hcimig-report). The manager compares it with what the source had
// (Disk.Holds).
type Drives struct {
	// Asked: the system has not answered yet. Nothing else is said then.
	Asked bool `json:"asked,omitempty"`
	// Disks: how many the system sees. A CD, a disk on USB and one of a storage network do
	// not count. Pooled: there is one that a Windows made of others in a storage pool. It
	// does not show those, and this one does not count either.
	Disks  int  `json:"disks"`
	Pooled bool `json:"pooled,omitempty"`
	// Offline: those that a Windows sees and does not use.
	Offline []OfflineDisk `json:"offline,omitempty"`
	// Here: the volumes on them that can be used, by letter or folder. A Windows also names
	// one without either (At ""). More: so many are not named.
	Here []DiskVolume `json:"here,omitempty"`
	More int          `json:"more,omitempty"`
	// Locked: the letters or folders of those that BitLocker keeps locked.
	Locked []string `json:"locked,omitempty"`
	// NotMounted: what a Linux has in its list, /etc/fstab, and not mounted, and the places of
	// its automounter.
	NotMounted []NotMounted `json:"not_mounted,omitempty"`
}

// OfflineDisk: its number in Disk Management, and its size.
type OfflineDisk struct {
	Disk int   `json:"disk"`
	Size int64 `json:"size,omitempty"`
}

// NotMounted is a line of /etc/fstab for a disk of the machine itself. Gone: nothing here
// has the name in it. OnDemand: the system does not mount it at its start (noauto). Without
// a Dev it is the place of an automounter: what belongs there, or below it, is mounted for
// the first who asks.
type NotMounted struct {
	At       string `json:"at"`
	Dev      string `json:"dev,omitempty"`
	Gone     bool   `json:"gone,omitempty"`
	OnDemand bool   `json:"on_demand,omitempty"`
}

// mountsItself: below these the system, or a program, mounts for itself.
var mountsItself = []string{"/run/", "/media/", "/tmp/", "/snap/", "/var/snap/", "/dev/", "/var/lib/docker/", "/var/lib/containers/", "/var/lib/containerd/", "/var/lib/kubelet/", "/var/lib/machines/", "/var/lib/lxd/", "/var/lib/incus/", "/var/lib/hcimig/"}

// MountsItself: does the system, or a program, mount for itself what is mounted here? What
// is not there after a restart comes again when somebody needs it.
func MountsItself(at string) bool {
	for _, p := range mountsItself {
		if strings.HasPrefix(at, p) {
			return true
		}
	}
	return false
}

// StartsFrom: the volumes that a system starts from. Nobody looks for them by name.
func (v DiskVolume) StartsFrom() bool {
	switch path.Clean(v.At) {
	case "/boot", "/boot/efi", "/efi":
		return true
	}
	return false
}
