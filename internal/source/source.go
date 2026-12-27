// Package source reads the machine the agent runs on: its inventory and its
// disks. Nothing here loads a driver or a kernel module; every platform uses
// only what the operating system ships with.
//
// On Windows the free space of each NTFS volume read through a shadow copy
// is not read: fsfree.go says how it is found and why no data that matters
// can be skipped.
package source

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// Options selects what to read and how to keep it consistent.
type Options struct {
	Disks   []string // names to include (empty = every fixed disk, but see usbdisk.go)
	Exclude []string // names to leave out
	Images  []string // raw image files to send instead of local disks
	// Empty: the disks that the new VM gets new and empty (inventory/newdisk.go).
	// They are described and not read, and no write to them is held or recorded.
	Empty []string
	// ReadBefore: the disks that this migration's earlier copies read. One
	// that is no disk of its own by today's rule (inventory.Disk.View) is
	// read again, so that every disk keeps its place on the new VM.
	ReadBefore []string
	// Freeze (Linux) stops writes to all filesystems for the duration of the
	// pass so the copy is consistent. Use it for the final pass.
	Freeze bool
	// FreezeMaxMinutes is the safety limit after which filesystems are thawed
	// no matter what.
	FreezeMaxMinutes int
	// NoSnapshot (Windows) reads the live disks without a VSS shadow copy:
	// every volume is said to be read live, and a manager holds the cutover
	// on it until a person accepts that.
	NoSnapshot bool
	// NoShadowSet (Windows): do not ask for one shadow copy set of all
	// volumes with the applications' writers (shadowset.go); every volume
	// gets a shadow copy of its own, one after the other, as before.
	NoShadowSet bool
	// ReadOnlySet (Windows): the set is asked for with shadow copies that
	// nobody writes into, not even the applications' writers (readOnlySet).
	ReadOnlySet bool
	// ReadLive (Windows, not with Final): this copy may be read while Windows
	// runs, without shadow copies; another one follows (readlive.go).
	ReadLive bool
	// Final: this is the final copy of a cutover (Windows: every volume is
	// then asked for a shadow copy, shadowloss.go; Linux: Session.Settle).
	Final bool
	// LiveRounds (Windows): whoever ordered the copies knows that the end of a
	// final one can bring volumes that are read while Windows runs to one moment
	// (livesettle.go): each copy says for which it can (ShadowNote.Settles), and
	// the final one does it (Session.Settle). NeedMoment (with Final): it has to
	// for these ("D:"), or nothing is read and Open says why.
	LiveRounds bool
	NeedMoment []string
	// Audit, NoRecord (Linux, with Final): this copy compares every block to test
	// the record of writes, or was told to do without that record
	// (transfer.SendOptions).
	Audit, NoRecord bool
	// LatePause (Linux, with Freeze and Final): the pause may come at the end
	// of the copy, when little is left to read, where the writes of every
	// disk are recorded until then (Session.LatePause says whether it does).
	LatePause bool
	// Turn (Linux, with Freeze): waited for right before a pause that lasts
	// as long as the copy (an application group). nil: nothing to wait for.
	Turn func() error
	// Stop (Linux, with Final) stops the services that a person wants
	// stopped for this copy. Where the writes of every disk are recorded,
	// that can wait until little is left to read, and is left to who ordered
	// the copy (Session.LateStop); else it is called here, before anything is
	// paused or read. nil: there are none.
	Stop func() error
	// Apart (Windows, with Final) is called when not every volume that has a
	// letter or a folder comes from one shadow copy set, before any of them is
	// read: it stops what must not write while they are read from different
	// moments. An error ends the opening. nil: there is nothing like that.
	Apart func() error
	// NeedShadow (Windows, a final copy): the volumes, by label ("D:"), that
	// the copy before this one read from a shadow copy. When one of them
	// gets none now, nothing is read and Open says why (ShadowNote.missed).
	NeedShadow []string
	// Stopped, when set, says that the copy was stopped by a person: a wait
	// for a shadow copy then ends.
	Stopped func() bool
	// Build: this program's version, for the record of shadow copy sets
	// that were begun and never ended (shadowTryBegin).
	Build string
	// TrackWrites (Linux) records which areas of the disks are written
	// between passes, so that a later pass reads only those. Only for a
	// process that stays up between passes (the managed agent): what a
	// process recorded is gone when it exits. StopTracking ends it.
	TrackWrites bool
	// PerfEvents (Linux with a kernel before 3.10): the writes may be recorded there
	// too, with the kernel's perf events (track.Config.PerfEvents).
	PerfEvents bool
	// TrackName: the name of the record's tracing instance in the kernel
	// ("" = hcimig).
	TrackName string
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
	// Places: the migration's name of each of its disks and that disk's place
	// when it was set up (inventory.Disk.Place). A disk that the system calls
	// otherwise since is followed by it. LeftPlaces: the same of the disks that
	// it leaves out, which are never read under the name of one of its own.
	Places, LeftPlaces map[string]string
	Logf               func(format string, args ...interface{})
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
	// Versions: what a Windows keeps for its users of earlier states of its files
	// (versions.go). nil: not asked at this copy.
	Versions *inventory.Versions
	// Shadow: how the volumes were held for this pass (Windows: one shadow
	// copy set with the applications' writers, one without, or a shadow
	// copy per volume; shadowset.go). nil elsewhere.
	Shadow *ShadowNote
	// Settle, for a final copy of a running machine: what its end needs to come
	// to one moment (transfer.SendOptions.Settle), and SettleOf with it. LatePause:
	// nothing is paused yet, and will be at that end.
	Settle    transfer.Settler
	SettleOf  string
	LatePause bool
	// LateStop: Options.Stop was not called; the services run, and are to be
	// stopped at that end, before its pause.
	LateStop bool
	// Live: a running Linux machine read by its own agent. Unrecorded: its
	// disks whose writes the kernel does not record for it, each as
	// "sda (why)": a final copy cannot tell what was written there while it
	// read them.
	Live       bool
	Unrecorded []string
	// Held, when set, says whether what the session holds the source with
	// (frozen file systems) is still in place: an error when it was let go
	// before the session was closed. A final pass asks before it lets the
	// new VM adapt the system.
	Held    func() error
	closers []func() error
	copied  func() // see Copied
}

// Copied is told, before Close, that the copy got through.
func (s *Session) Copied() {
	if s.copied != nil {
		s.copied()
	}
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
	return fmt.Sprintf("the source's file systems were released by the freeze time limit (%d min) before the copy had read everything: what was read after that is not from one moment, so this copy is not used for the cutover. Nothing was switched. Another copy before it does not make the final copy shorter: install the agent again with a limit that is longer than a copy takes (--freeze-max MINUTES), or migrate the machine powered off from the boot image", e.Minutes)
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

// tableID: what the partition table of a disk calls the disk: the signature of an MBR and
// the disk's GUID of a GPT (behind sectors of 512 or 4096 bytes).
func tableID(d io.ReaderAt) (id []byte) {
	b := make([]byte, 4096+512)
	n, _ := d.ReadAt(b, 0)
	b = b[:n]
	if len(b) >= 512 {
		id = append(id, b[440:444]...)
	}
	for _, at := range []int{512, 4096} {
		if len(b) >= at+72 && string(b[at:at+8]) == "EFI PART" {
			id = append(id, b[at+56:at+72]...)
		}
	}
	return id
}

// firmwareSaid: it is said once, not with every look at the machine.
var firmwareSaid sync.Once

// onlyADisk: the name of a file that says which disk it is, and not of which machine.
var onlyADisk = regexp.MustCompile(`(?i)^(disk|drive|image)?[ ._-]?\d*$`)

// ImageName is what a source is called that is an image file: like the file, or like the
// folder that it is in when the file is only called disk0 or the like. Until 2026-12-26 it
// was called like the computer that sends it, and so was every other image sent from there.
func ImageName(file string) string {
	name := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	if at, err := filepath.Abs(file); err == nil && onlyADisk.MatchString(name) && !strings.HasPrefix(at, "/dev/") {
		if dir := filepath.Base(filepath.Dir(at)); dir != string(filepath.Separator) {
			return dir
		}
	}
	return name
}

// Inventory describes this machine without opening a session.
func Inventory(o Options) (*inventory.Machine, error) {
	m := baseMachine()
	if !o.Plain && len(o.Disks) > 0 {
		o.Disks = append(o.Disks[:len(o.Disks):len(o.Disks)], o.Empty...)
	}
	needs := localNeeds
	var chosen []inventory.Disk // of this machine: also those on USB that stay aside
	if len(o.Images) > 0 {
		// An image file says nothing about the machine it came from: do not
		// pass off this computer's CPUs, memory and network cards as its own.
		m.Platform, m.OS, m.Kernel, m.NICs, m.CPUs, m.MemoryMB = "image", "disk image", "", nil, 2, 4096
		m.Notes = nil
		// Nor this computer's name: the record of the migration said the
		// source was the machine that sent the file (the lab, 2026-12-06).
		m.Hostname = ImageName(o.Images[0])
		id := m.MachineID
		for i, p := range o.Images {
			d, err := transfer.OpenImage(p, i)
			if err != nil {
				return nil, err
			}
			m.Disks = append(m.Disks, d.Info())
			if abs, err := filepath.Abs(p); err == nil {
				p = abs
			}
			id += fmt.Sprintf("\n%s\n%d %x", p, d.Info().Size, tableID(d))
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() { // (that of a disk says when somebody wrote to it)
				id += fmt.Sprint(" ", st.ModTime().UnixNano())
			}
			d.Close()
		}
		// Nor its identity: two images sent from one computer, one after the other, are two
		// sources. The lab, 2026-12-25: the second took the place of the first, and its disk
		// was written over the first one's new VM. The same file, not written since, is the
		// same source. (Machines made from one template share size and disk id, and may pass
		// through the same file one after the other: then only the time tells.)
		sum := sha256.Sum256([]byte(id))
		m.MachineID = inventory.ImageID + hex.EncodeToString(sum[:8])
	} else {
		disks, err := localDisks(&o)
		if err != nil {
			return nil, err
		}
		if m.BootImage {
			look, _ := guestLook(os.Getenv)
			needs = func() func(inventory.Disk) *inventory.Need {
				return func(d inventory.Disk) *inventory.Need { return d.NeededBy(look.Needs) }
			}
			for i, d := range disks {
				if d.Aside {
					disks[i].Shares = look.USBShares[d.Name]
				}
			}
		} else {
			nameShares(disks, localShares, folderDisks)
			m.NetStays = localNetStays(disks)
		}
		chosen = selectDisks(disks, o)
		m.Disks, m.USBDisks = apart(chosen, &o)
		for _, d := range disks {
			if d.View != "" && len(selectDisks([]inventory.Disk{d}, o)) == 0 {
				m.Notes = append(m.Notes, d.View)
			}
		}
		m.ISCSI = localISCSI(disks)
		if len(m.Disks) == 0 {
			return nil, fmt.Errorf("no disks selected (found: %s)", names(disks))
		}
	}
	if len(o.Images) == 0 {
		m.NoShadows = o.NoSnapshot && m.Platform == "windows"
		m.Notes = append(m.Notes, localNotes(m.Disks)...)
		m.Sets = localSets()
		m.DevAliases = localAliases(m.Disks)
		if m.Plain = localPlain(chosen); m.Plain != nil {
			m.Plain.Disks, m.Plain.USBDisks = apart(m.Plain.Disks, &o)
		}
		if !m.BootImage {
			// A powered-off machine started from the boot image runs the
			// image's system: its own roles were read from its disks
			// (guestIdentity).
			m.Listens, m.ListensUDP = localListens()
			m.WebSites = localWebSites(m.Listens)
			m.Scheduled = scheduledSeen.take(scheduledWait, localScheduled)
			m.Roles = localRoles(m.Listens)
			m.Domain = localDomain()
			m.RestartWaitSince = localRestartWait()
			m.Writers = localWriters.take(time.Now(), func() []wrote { return localWrites(m) })
			m.StopCandidates = stopCandidates(m.Writers, m.Roles)
			m.ByHand, m.NotMounted = append(localByHand(m.Serves()), localNetByHand(m.NICs)...), localNotMounted()
			m.Attached = inventory.CleanAttached(append(localAttached(m), localSharePrograms()...))
			m.StandIns = localStandIns()
			if m.Platform == "linux" && noPassword("/") {
				m.Notes = append(m.Notes, inventory.NoPasswordSaid)
			}
			if localPhysical(m) {
				m.Desktop = localDesktop()
			}
			countFree(m.Disks)
		} else {
			m.Attached = inventory.MoreAttached(m.Attached, localAttached(m))
		}
	}
	// The boot disk always goes first: it lands on the first disk slot of
	// the new VM, which is what HCI boots from.
	m.Disks = inventory.OrderBootFirst(m.Disks)
	if len(o.Images) == 0 {
		seeVolumes(m.Disks, needs)
	}
	if fw := localFirmware(); fw != "" && len(o.Images) == 0 {
		m.Firmware = fw
		if m.BootImage {
			if m.Firmware = inventory.StartsAs(fw, m.Disks); m.Firmware != fw && o.Logf != nil {
				firmwareSaid.Do(func() {
					o.Logf("the boot image was started as %s, but the system on this machine's disks starts as %s only: the new VM gets %s", strings.ToUpper(fw), strings.ToUpper(m.Firmware), strings.ToUpper(m.Firmware))
				})
			}
		}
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
		if len(o.PlainPick) > 0 {
			o.PlainPick = append(o.PlainPick[:len(o.PlainPick):len(o.PlainPick)], o.Empty...)
		}
		pm, err := m.AsPlain(o.PlainPick)
		if err != nil {
			return nil, err
		}
		m = pm
	}
	if m.Disks, m.EmptyDisks = inventory.PartEmpty(m.Disks, o.Empty); len(m.EmptyDisks) != len(o.Empty) {
		return nil, fmt.Errorf("a disk that is to be new and empty on the new VM is not there: %s (found of them: %s)", strings.Join(o.Empty, ", "), names(m.EmptyDisks))
	}
	return m, nil
}

// Open prepares the disks for one pass.
func Open(o Options) (*Session, error) {
	m, err := Inventory(o)
	if err != nil {
		return nil, err
	}
	if err := describeEmpty(m, o.Final); err != nil {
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
		if errors.Is(err, errOpenAgain) {
			return Open(o) // (once: o.Apart is nil now)
		}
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

// ThisMachine is what tells this machine from another one with a copy of its
// disks: the firmware's hardware UUID ("": none that tells machines apart) and
// the addresses of its network cards, as the inventory lists them.
func ThisMachine() (uuid string, macs []string) {
	uuid = inventory.BoardUUID(localMachineID())
	nics, _, _ := localNICs()
	for _, n := range nics {
		if n.MAC != "" {
			macs = append(macs, strings.ToLower(n.MAC))
		}
	}
	return uuid, macs
}

func baseMachine() *inventory.Machine {
	m := &inventory.Machine{Platform: runtime.GOOS, Arch: localArch(), CPUs: runtime.NumCPU()}
	m.Hostname, _ = os.Hostname()
	m.OS, m.Kernel, m.MemoryMB = localOS()
	var facts []cardFacts
	m.NICs, m.Notes, facts = localNICs()
	m.Hardware = localHardware()
	// Linux and Windows (since 2026-12-11): an agent installed again on the
	// same machine is the same source (manager, sameMachineAgain).
	m.MachineID, m.HardwareID = localMachineID(), localHardwareID()
	guestIdentity(m, os.Getenv)
	if m.BootImage {
		for i, n := range m.NICs {
			m.NICs[i].PCI = nicStack{root: "/"}.place(n.Name)
		}
	}
	proposeCards(m, facts, localPhysical(m))
	return m
}

func localPhysical(m *inventory.Machine) bool { return m.Hardware != nil && m.Hardware.Physical }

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
		// The system that runs is the image's: its id is not the machine's, nor is what it
		// has on the cards.
		m.MachineID = ""
		for i := range m.NICs {
			m.NICs[i].Within = nil
		}
	}
	// What the system on the disks is used for.
	if f, ok := guestLook(getenv); ok {
		m.Roles = f.Roles()
		m.Attached = inventory.CleanAttached(f.Attached)
		m.StandIns = inventory.CleanStandIns(f.StandIns)
		m.NICs = f.Within.OnCards(m.NICs, nil)
		if localPhysical(m) {
			m.Desktop = f.Desktop
		}
		if f.LastDisk == "virtio" || f.LastDisk == "ide" {
			m.LastDisk = f.LastDisk
		}
		for _, n := range f.Notes() {
			if !n.Running {
				m.Notes = append(m.Notes, n.Text)
			}
		}
	}
	// What the image cannot do for these disks, said before the first copy
	// (probe-guest's "notes").
	if v := getenv("HCIMIG_GUEST_NOTES"); v != "" && len(v) < 16<<10 {
		var notes []string
		if json.Unmarshal([]byte(v), &notes) == nil {
			for _, n := range notes {
				if n = clip(n, 1000); n != "" {
					m.Notes = append(m.Notes, n)
				}
			}
		}
	}
}

// guestLook: what the boot image found on the disks (probe-guest's "look").
func guestLook(getenv func(string) string) (f inventory.GuestFacts, ok bool) {
	v := getenv("HCIMIG_GUEST_LOOK")
	ok = v != "" && len(v) < 64<<10 && json.Unmarshal([]byte(v), &f) == nil
	return f, ok
}

// diskIn: the disk is one of those that list names.
func diskIn(list []string, d inventory.Disk) bool {
	for _, n := range list {
		n = strings.TrimPrefix(strings.TrimSpace(n), "/dev/")
		if n != "" && (strings.EqualFold(n, d.Name) || strings.EqualFold("/dev/"+n, d.Path)) {
			return true
		}
	}
	return false
}

func selectDisks(all []inventory.Disk, o Options) []inventory.Disk {
	var out []inventory.Disk
	for _, d := range all {
		if diskIn(o.Exclude, d) {
			continue
		}
		if len(o.Disks) > 0 {
			if diskIn(o.Disks, d) {
				out = append(out, d)
			}
			continue
		}
		if d.Removable && d.Bus != "usb" || d.View != "" && !diskIn(o.ReadBefore, d) {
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

// goNICs lists interfaces with a hardware address using the portable API,
// and what look knows of each (cards.go). look: nil, or false for one that is
// no card.
func goNICs(look func(i net.Interface) (cardFacts, bool)) ([]inventory.NIC, []cardFacts) {
	var out []inventory.NIC
	var facts []cardFacts
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if len(i.HardwareAddr) != 6 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		var f cardFacts
		if look != nil {
			var ok bool
			if f, ok = look(i); !ok {
				continue
			}
		}
		n := inventory.NIC{Name: i.Name, MAC: i.HardwareAddr.String(), GUID: f.guid, Gateway: f.gateway}
		if addrs, err := i.Addrs(); err == nil {
			for _, a := range addrs {
				n.Addrs = append(n.Addrs, a.String())
			}
		}
		n.DHCP = leasedNow(n.Addrs, f.leased)
		out, facts = append(out, n), append(facts, f)
	}
	return out, facts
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
