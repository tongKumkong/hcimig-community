// Package source reads the machine the agent runs on: its inventory and its
// disks. Nothing here loads a driver or a kernel module; every platform uses
// only what the operating system ships with.
//
// On Windows the free space of each NTFS volume read through a shadow copy
// is not read: fsfree.go says how it is found and why no data that matters
// can be skipped.
package source

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// Options selects what to read and how to keep it consistent.
type Options struct {
	Disks   []string // names to include (empty = every fixed disk)
	Exclude []string // names to leave out
	Images  []string // raw image files to send instead of local disks
	// Freeze (Linux) stops writes to all filesystems for the duration of the
	// pass so the copy is consistent. Use it for the final pass.
	Freeze bool
	// FreezeMaxMinutes is the safety limit after which filesystems are thawed
	// no matter what.
	FreezeMaxMinutes int
	// NoSnapshot (Windows) reads the live disks without a VSS shadow copy.
	NoSnapshot bool
	// NoShadowSet (Windows): do not ask for one shadow copy set of all
	// volumes with the applications' writers (shadowset.go); every volume
	// gets a shadow copy of its own, one after the other, as before.
	NoShadowSet bool
	// Build: this program's version, for the record of shadow copy sets
	// that were begun and never ended (shadowTryBegin).
	Build string
	// TrackWrites (Linux) records which areas of the disks are written
	// between passes, so that a later pass reads only those. Only for a
	// process that stays up between passes (the managed agent): what a
	// process recorded is gone when it exits. StopTracking ends it.
	TrackWrites bool
	// Plain: read the machine with its software RAID turned into plain
	// disks (inventory/plain.go): the disks are then those of the plan,
	// and PlainPick names the ones of this migration (empty = all of
	// them). Disks and Exclude still say which of the machine's own disks
	// the plan is made from. An error when the machine has no such plan
	// now, or no longer offers a disk that PlainPick names.
	Plain     bool
	PlainPick []string
	// PlainIDs: the migration's name of each plain disk and the set's own
	// id when it was set up. A set the system has numbered anew since is
	// followed by its id (inventory.PlainPlan.FollowIDs).
	PlainIDs map[string]string
	Logf     func(format string, args ...interface{})
	// Detail, when set, gets one line for every single thing a check
	// looked at while the source was opened (Windows: each place of a
	// volume's piece that was compared with its shadow copy, with where
	// it was read on both sides and how the data begin). For a person at
	// the machine ("hcimig agent --try-open"): it shows a few bytes of the
	// disks, so it is never set for a copy and never goes to the manager.
	Detail func(format string, args ...interface{})
}

func (o *Options) logf(format string, args ...interface{}) {
	if o.Logf != nil {
		o.Logf(format, args...)
	}
}

// Session is an opened source: disks ready to read and a cleanup that
// releases snapshots and thaws filesystems. Close must always be called.
type Session struct {
	Machine *inventory.Machine
	Disks   []transfer.SourceDisk
	// Volumes: what each volume read from a snapshot says of its free space
	// (Windows; see fsfree.go). Empty elsewhere.
	Volumes []VolumeNote
	// Shadow: how the volumes were held for this pass (Windows: one shadow
	// copy set with the applications' writers, one without, or a shadow
	// copy per volume; shadowset.go). nil elsewhere.
	Shadow *ShadowNote
	// Held, when set, says whether what the session holds the source with
	// (frozen file systems) is still in place: an error when it was let go
	// before the session was closed. A final pass asks before it lets the
	// new VM adapt the system.
	Held    func() error
	closers []func() error
}

// VolumeNote is one volume read from a snapshot, for the trail: its size,
// what its file system has in use and calls free, and the free bytes that
// are not read. Why: the reason its free space is read all the same (""
// when it is not).
type VolumeNote struct {
	Name    string `json:"name"`
	FS      string `json:"fs"`
	Disk    string `json:"disk"`
	Size    int64  `json:"size"`
	Used    int64  `json:"used,omitempty"`
	Free    int64  `json:"free,omitempty"`
	NotRead int64  `json:"not_read,omitempty"`
	Why     string `json:"why,omitempty"`
	// Files: the page and hibernation files whose clusters are not read
	// either (fsfiles.go), with the bytes of each, and one entry for the
	// stores of the volume's shadow copies; FilesNotRead their sum.
	// Not a part of Free or NotRead.
	Files        []FileNote `json:"files,omitempty"`
	FilesNotRead int64      `json:"files_not_read,omitempty"`
}

// FileNote is one file of a volume whose content is not read.
type FileNote struct {
	Name  string `json:"name"` // from the volume's root: \pagefile.sys
	Bytes int64  `json:"bytes"`
	// Stores: the entry stands for this many stores of shadow copies
	// (fsfiles.go, storageNote); 0: a file of its own.
	Stores int `json:"stores,omitempty"`
}

// StoresNotRead: how many stores of shadow copies the volumes hold whose
// content was not read, and their bytes. On the new VM they are files of
// zeros that Windows has no use for (see the adaptation, win_dead_stores).
func StoresNotRead(vols []VolumeNote) (files int, bytes int64) {
	for _, v := range vols {
		for _, f := range v.Files {
			if f.Stores > 0 {
				files += f.Stores
				bytes += f.Bytes
			}
		}
	}
	return files, bytes
}

// FreezeExpiredError: the file systems of the source were thawed by the
// freeze time limit while a pass still read them.
type FreezeExpiredError struct{ Minutes int }

func (e *FreezeExpiredError) Error() string {
	return fmt.Sprintf("the source's file systems were released by the freeze time limit (%d min) before the copy had read everything: what was read after that is not from one moment, so this copy is not used for the cutover. Nothing was switched. Copy once more right before the cutover so that the final copy is short, or give the agent a longer limit (--freeze-max MINUTES)", e.Minutes)
}

// Close releases everything the session holds, in reverse order.
func (s *Session) Close() error {
	var first error
	for i := len(s.closers) - 1; i >= 0; i-- {
		if err := s.closers[i](); err != nil && first == nil {
			first = err
		}
	}
	s.closers = nil
	return first
}

func (s *Session) onClose(f func() error) { s.closers = append(s.closers, f) }

// Inventory describes this machine without opening a session.
func Inventory(o Options) (*inventory.Machine, error) {
	m := baseMachine()
	if len(o.Images) > 0 {
		// An image file says nothing about the machine it came from: do not
		// pass off this computer's CPUs, memory and network cards as its own.
		m.Platform, m.OS, m.Kernel, m.NICs, m.CPUs, m.MemoryMB = "image", "disk image", "", nil, 2, 4096
		// Nor this computer's name: the record of the migration said the
		// source was the machine that sent the file (the lab, 2026-12-06).
		m.Hostname = strings.TrimSuffix(filepath.Base(o.Images[0]), filepath.Ext(o.Images[0]))
		for i, p := range o.Images {
			d, err := transfer.OpenImage(p, i)
			if err != nil {
				return nil, err
			}
			m.Disks = append(m.Disks, d.Info())
			d.Close()
		}
	} else {
		disks, err := localDisks(&o)
		if err != nil {
			return nil, err
		}
		m.Disks = selectDisks(disks, o)
		if len(m.Disks) == 0 {
			return nil, fmt.Errorf("no disks selected (found: %s)", names(disks))
		}
	}
	if len(o.Images) == 0 {
		m.Notes = append(m.Notes, localNotes(m.Disks)...)
		m.Sets = localSets()
		m.DevAliases = localAliases(m.Disks)
		m.Plain = localPlain(m.Disks)
		if !m.BootImage {
			// A powered-off machine started from the boot image runs the
			// image's system: its own roles were read from its disks
			// (guestIdentity).
			m.Roles = localRoles()
		}
	}
	// The boot disk always goes first: it lands on the first disk slot of
	// the new VM, which is what HCI boots from.
	m.Disks = inventory.OrderBootFirst(m.Disks)
	if m.Plain != nil {
		m.Plain.Disks = inventory.OrderBootFirst(m.Plain.Disks)
	}
	if fw := localFirmware(); fw != "" && len(o.Images) == 0 {
		m.Firmware = fw
	} else {
		m.Firmware = inventory.GuessFirmware(m.Disks)
	}
	if len(o.Images) == 0 {
		// The machine this runs on: the source itself, or the powered-off
		// source the boot image was started on.
		m.TPM = localTPM()
	}
	if o.Plain {
		moved, err := m.Plain.FollowIDs(o.PlainIDs)
		if err != nil {
			return nil, err
		}
		for _, l := range moved {
			if o.Logf != nil {
				o.Logf("%s", l)
			}
		}
		pm, err := m.AsPlain(o.PlainPick)
		if err != nil {
			return nil, err
		}
		m = pm
	}
	return m, nil
}

// Open prepares the disks for one pass.
func Open(o Options) (*Session, error) {
	m, err := Inventory(o)
	if err != nil {
		return nil, err
	}
	s := &Session{Machine: m}
	if len(o.Images) > 0 {
		// Open in inventory order (boot disk first), not command-line order.
		for _, info := range m.Disks {
			d, err := transfer.OpenImage(info.Path, info.Index)
			if err != nil {
				s.Close()
				return nil, err
			}
			d.DiskInfo = info
			s.Disks = append(s.Disks, d)
			s.onClose(d.Close)
		}
		return s, nil
	}
	if err := openLocal(s, &o); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// LocalKernel: the kernel release (Linux) or system version (Windows,
// "10.0.20348") of this machine, as the inventory says it: for the
// manager to pick the build a self-update downloads (/dl/auto).
func LocalKernel() string {
	_, k, _ := localOS()
	return k
}

func baseMachine() *inventory.Machine {
	m := &inventory.Machine{Platform: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU()}
	m.Hostname, _ = os.Hostname()
	m.OS, m.Kernel, m.MemoryMB = localOS()
	m.NICs = localNICs()
	if runtime.GOOS == "linux" {
		m.Hardware = inventory.ReadHardware("")
	}
	// Linux and Windows (since 2026-12-11): an agent installed again on the
	// same machine is the same source (manager, sameMachineAgain).
	m.MachineID = localMachineID()
	guestIdentity(m, os.Getenv)
	return m
}

// guestIdentity replaces what the running system says about itself with
// what was found on the disks. A powered-off machine started from the boot
// image runs the image's Linux, not its own system: without this it would be
// listed under the image's host name and operating system. The boot image
// looks the values up (probe-guest) and passes them in the environment.
func guestIdentity(m *inventory.Machine, getenv func(string) string) {
	clip := func(s string, n int) string {
		s = strings.TrimSpace(s)
		if len(s) > n {
			s = s[:n]
		}
		return s
	}
	if v := clip(getenv("HCIMIG_GUEST_HOSTNAME"), 63); v != "" {
		m.Hostname = v
	}
	if v := clip(getenv("HCIMIG_GUEST_OS"), 80); v != "" {
		m.OS = v
		// The running kernel is the boot image's, not this system's.
		m.Kernel = ""
	}
	switch v := getenv("HCIMIG_GUEST_PLATFORM"); v {
	case "linux", "windows":
		m.Platform = v
	}
	if getenv("HCIMIG_BOOT_IMAGE") == "1" {
		m.BootImage = true
		// The system that runs is the image's: its id is not the machine's.
		m.MachineID = ""
	}
	// What the system on the disks is used for (probe-guest's "look").
	if v := getenv("HCIMIG_GUEST_LOOK"); v != "" && len(v) < 16<<10 {
		var f inventory.GuestFacts
		if json.Unmarshal([]byte(v), &f) == nil {
			m.Roles = f.Roles()
		}
	}
}

func selectDisks(all []inventory.Disk, o Options) []inventory.Disk {
	in := func(list []string, d inventory.Disk) bool {
		for _, n := range list {
			n = strings.TrimPrefix(strings.TrimSpace(n), "/dev/")
			if n != "" && (strings.EqualFold(n, d.Name) || strings.EqualFold("/dev/"+n, d.Path)) {
				return true
			}
		}
		return false
	}
	var out []inventory.Disk
	for _, d := range all {
		if in(o.Exclude, d) {
			continue
		}
		if len(o.Disks) > 0 {
			if in(o.Disks, d) {
				out = append(out, d)
			}
			continue
		}
		if d.Removable {
			continue
		}
		out = append(out, d)
	}
	return out
}

func names(d []inventory.Disk) string {
	var n []string
	for _, x := range d {
		n = append(n, x.Name)
	}
	if len(n) == 0 {
		return "none"
	}
	return strings.Join(n, ", ")
}

// goNICs lists interfaces with a hardware address using the portable API.
func goNICs(keep func(name string) bool) []inventory.NIC {
	var out []inventory.NIC
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if len(i.HardwareAddr) != 6 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		if keep != nil && !keep(i.Name) {
			continue
		}
		n := inventory.NIC{Name: i.Name, MAC: i.HardwareAddr.String()}
		if addrs, err := i.Addrs(); err == nil {
			for _, a := range addrs {
				n.Addrs = append(n.Addrs, a.String())
			}
		}
		out = append(out, n)
	}
	return out
}

// installedOr takes the installed memory size when it is believable next to
// what the system can use: not less, and not more than a quarter (plus
// 1 GiB) above it. Anything else keeps the usable size.
func installedOr(installedMB, usableMB int64) int64 {
	if installedMB >= usableMB && installedMB <= usableMB+usableMB/4+1024 {
		return installedMB
	}
	return usableMB
}
