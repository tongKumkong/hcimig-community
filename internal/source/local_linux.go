//go:build linux

package source

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"hcimig/internal/inventory"
	"hcimig/internal/track"
	"hcimig/internal/transfer"
)

func readTrim(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

func localOS() (osName, kernel string, memMB int64) {
	kernel = readTrim("/proc/sys/kernel/osrelease")
	if f, err := os.Open("/etc/os-release"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "PRETTY_NAME=") {
				osName = strings.Trim(strings.TrimPrefix(sc.Text(), "PRETTY_NAME="), `"'`)
			}
		}
		f.Close()
	}
	for _, p := range []string{"/etc/redhat-release", "/etc/SuSE-release", "/etc/issue"} {
		if osName != "" {
			break
		}
		if s := readTrim(p); s != "" {
			osName = strings.TrimSpace(strings.Split(s, "\n")[0])
		}
	}
	if osName == "" {
		osName = "Linux"
	}
	if f, err := os.Open("/proc/meminfo"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fs := strings.Fields(sc.Text())
			if len(fs) >= 2 && fs[0] == "MemTotal:" {
				kb, _ := strconv.ParseInt(fs[1], 10, 64)
				memMB = (kb + 1023) / 1024
			}
		}
		f.Close()
	}
	memMB = installedOr(installedMemMB("/sys/devices/system/memory"), memMB)
	return
}

// installedMemMB is the memory the machine was given, counted from the
// kernel's memory blocks. MemTotal leaves out what the kernel keeps for
// itself (a 4 GiB machine reports about 3.6), so the new VM would be made
// smaller than the source. 0 when the kernel does not show its blocks.
func installedMemMB(dir string) int64 {
	bs, err := strconv.ParseInt(readTrim(dir+"/block_size_bytes"), 16, 64)
	if err != nil || bs <= 0 {
		return 0
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var n int64
	for _, e := range ents {
		name := e.Name()
		if !strings.HasPrefix(name, "memory") {
			continue
		}
		if _, err := strconv.Atoi(name[len("memory"):]); err != nil {
			continue
		}
		if readTrim(dir+"/"+name+"/online") == "1" {
			n++
		}
	}
	return n * bs >> 20
}

// localTPM: whether this machine has a TPM, as the kernel shows it.
func localTPM() string { return tpmFromSys("/sys/class/tpm") }

func localFirmware() string {
	if _, err := os.Stat("/sys/firmware/efi"); err == nil {
		return "uefi"
	}
	return "bios"
}

// localNICs lists interfaces backed by a device (physical or virtual
// hardware), not bridges, bonds members' masters, tunnels or containers.
func localNICs() []inventory.NIC {
	return goNICs(func(name string) bool {
		_, err := os.Stat("/sys/class/net/" + name + "/device")
		return err == nil
	})
}

var skipPrefixes = []string{"loop", "ram", "zram", "dm-", "md", "sr", "fd", "nbd", "zd", "pmem", "mtdblock", "rbd"}

func localDisks(o *Options) ([]inventory.Disk, error) {
	ents, err := os.ReadDir("/sys/block")
	if err != nil {
		return nil, err
	}
	var out []inventory.Disk
	for _, e := range ents {
		name := e.Name()
		skip := false
		for _, p := range skipPrefixes {
			if strings.HasPrefix(name, p) {
				skip = true
			}
		}
		if skip {
			continue
		}
		sys := "/sys/block/" + name
		sectors, _ := strconv.ParseInt(readTrim(sys+"/size"), 10, 64)
		if sectors <= 0 {
			continue
		}
		d := inventory.Disk{
			Name:      strings.ReplaceAll(name, "!", "/"),
			Size:      sectors * 512,
			Removable: readTrim(sys+"/removable") == "1",
			Model:     strings.TrimSpace(readTrim(sys+"/device/vendor") + " " + readTrim(sys+"/device/model")),
		}
		d.Path = "/dev/" + d.Name
		d.SectorSize, _ = strconv.Atoi(readTrim(sys + "/queue/logical_block_size"))
		if d.SectorSize == 0 {
			d.SectorSize = 512
		}
		switch {
		case strings.HasPrefix(name, "vd"):
			d.Bus = "virtio"
		case strings.HasPrefix(name, "nvme"):
			d.Bus = "nvme"
		case strings.HasPrefix(name, "xvd"):
			d.Bus = "xen"
		case strings.HasPrefix(name, "hd"):
			d.Bus = "ide"
		default:
			d.Bus = "scsi"
		}
		if f, err := os.Open(d.Path); err == nil {
			// The stick or virtual disk this machine was started from (a
			// physical server as a source): not one of its disks.
			if inventory.IsBootImage(f) {
				f.Close()
				continue
			}
			d.Table, d.HasESP, d.Bootable, d.BIOSBoot = inventory.ProbeDisk(f, d.SectorSize)
			d.Encrypted = inventory.ProbeEncrypted(f, d.SectorSize)
			f.Close()
		} else {
			o.logf("cannot open %s: %v (are you root?)", d.Path, err)
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return natLess(out[i].Name, out[j].Name) })
	// Ask the running system which disk it booted from.
	boot := map[string]bool{}
	for _, mp := range []string{"/boot/efi", "/boot", "/"} {
		if dev := mountSource(mp); dev != "" {
			for _, w := range wholeDisks(dev, 0) {
				boot[w] = true
			}
			if len(boot) > 0 {
				break
			}
		}
	}
	for i := range out {
		if boot[strings.ReplaceAll(out[i].Name, "/", "!")] && out[i].Bootable {
			out[i].Boot = true
			break
		}
	}
	return out, nil
}

// localNotes lists things an operator should know before migrating this
// machine: storage that is not copied, and storage that needs a decision.
func localNotes(disks []inventory.Disk) []string {
	var notes, net []string
	if f, err := os.Open("/proc/self/mounts"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fs := strings.Fields(sc.Text())
			if len(fs) < 3 {
				continue
			}
			switch fs[2] {
			case "nfs", "nfs4", "cifs", "smb3", "smbfs", "glusterfs", "ceph", "lustre", "gfs2", "ocfs2", "fuse.sshfs", "9p":
				net = append(net, fs[1]+" ("+fs[2]+" "+fs[0]+")")
				if fs[2] == "gfs2" || fs[2] == "ocfs2" {
					notes = append(notes, "cluster filesystem "+fs[2]+" on "+fs[1]+": the disk under it is shared with other nodes; do not copy it from every node")
				}
			}
		}
		f.Close()
	}
	if len(net) > 0 {
		notes = append(notes, "network mounts are not copied; the new VM reconnects to them if it can reach the server: "+strings.Join(net, ", "))
	}
	for _, d := range disks {
		sys := "/sys/block/" + strings.ReplaceAll(d.Name, "/", "!")
		if tgt, _ := filepath.EvalSymlinks(sys + "/device"); strings.Contains(tgt, "/session") || strings.Contains(tgt, "/rport-") {
			kind := "iSCSI"
			if strings.Contains(tgt, "/rport-") {
				kind = "Fibre Channel"
			}
			notes = append(notes, "disk "+d.Name+" ("+transfer.Human(d.Size)+") is a "+kind+" SAN LUN: it is copied like a local disk unless you leave it out; a LUN seen through several paths shows up as several disks")
		}
	}
	for _, p := range []string{"/etc/corosync/corosync.conf", "/etc/cluster/cluster.conf", "/etc/oracle/olr.loc"} {
		if _, err := os.Stat(p); err == nil {
			notes = append(notes, "cluster software is configured here ("+p+"): shared disks and the other nodes need a migration plan of their own")
			break
		}
	}
	notes = append(notes, mdNotes(mdSets("/sys"))...)
	notes = append(notes, hardwareBoundNotes()...)
	notes = append(notes, lowSpaceNotes(freeBytes)...)
	return notes
}

// toolsNeedFree: what the platform's guest tools need free to unpack and
// install at the first start of the new VM. On a CentOS 6.6 whose root file
// system was full the install failed at unpacking with nothing said before
// the cutover (the lab, 2026-12-05).
const toolsNeedFree = 300 << 20

// freeBytes: free bytes of the file system that holds path, and an id that
// is the same for two paths on one file system.
func freeBytes(path string) (free int64, fsid string, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, "", false
	}
	return int64(st.Bavail) * int64(st.Bsize), fmt.Sprint(st.Fsid, st.Blocks), true
}

// lowSpaceNotes: the file systems the guest tools are unpacked and
// installed on have little room. The disks are copied as they are, so the
// new VM has the same room.
func lowSpaceNotes(free func(string) (int64, string, bool)) []string {
	var notes []string
	seen := map[string]bool{}
	for _, p := range []string{"/", "/var/lib"} {
		n, id, ok := free(p)
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		if n < toolsNeedFree {
			notes = append(notes, fmt.Sprintf("the file system of %s has only %s free: the new VM will have the same, and the platform's guest tools need about %s there to install at its first start. Free some space before the cutover, or install the tools by hand afterwards", p, transfer.Human(n), transfer.Human(toolsNeedFree)))
		}
	}
	return notes
}

// localAliases records the device names that carry this hardware's identity
// (serial number, controller position) for the selected disks and their
// partitions. They vanish on the new hardware; the cutover rewrites
// references to them, and needs this list to know what each one was.
func localAliases(disks []inventory.Disk) map[string]string {
	mine := map[string]bool{}
	for _, d := range disks {
		mine[filepath.Base(strings.ReplaceAll(d.Name, "/", "!"))] = true
	}
	out := map[string]string{}
	for _, dir := range []string{"/dev/disk/by-id", "/dev/disk/by-path"} {
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if len(out) >= 4096 {
				return out
			}
			tgt, err := filepath.EvalSymlinks(filepath.Join(dir, e.Name()))
			if err != nil || !strings.HasPrefix(tgt, "/dev/") {
				continue
			}
			k := strings.TrimPrefix(tgt, "/dev/")
			sys := "/sys/class/block/" + strings.ReplaceAll(k, "/", "!")
			disk := filepath.Base(sys)
			if _, err := os.Stat(sys + "/partition"); err == nil {
				if real, err := filepath.EvalSymlinks(sys); err == nil {
					disk = filepath.Base(filepath.Dir(real))
				}
			}
			if mine[disk] {
				out[filepath.Join(dir, e.Name())] = k
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// hardwareBoundNotes points out configuration that names the old hardware:
// what the cutover fixes by itself, and what somebody has to look at.
func hardwareBoundNotes() []string {
	var notes []string
	grepAny := func(files []string, words ...string) (hit []string) {
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil || len(b) > 4<<20 {
				continue
			}
			for _, line := range strings.Split(string(b), "\n") {
				t := strings.TrimSpace(line)
				if t == "" || strings.HasPrefix(t, "#") {
					continue
				}
				for _, w := range words {
					if strings.Contains(t, w) {
						hit = append(hit, f)
						break
					}
				}
				if len(hit) > 0 && hit[len(hit)-1] == f {
					break
				}
			}
		}
		return hit
	}
	if hit := grepAny([]string{"/etc/fstab", "/etc/crypttab", "/etc/default/grub", "/boot/grub/menu.lst", "/boot/grub2/grub.cfg", "/boot/grub/grub.cfg"},
		"/dev/disk/by-id/", "/dev/disk/by-path/"); len(hit) > 0 {
		notes = append(notes, "disks are named by serial number or controller position in "+strings.Join(hit, ", ")+
			": these names change on HCI and are rewritten to UUID= at cutover")
	}
	rules, _ := filepath.Glob("/etc/udev/rules.d/*.rules")
	if hit := grepAny(rules, "ID_SERIAL", "ID_WWN", "ATTRS{serial}", "ATTRS{wwid}", "scsi_id", "oracleasm", "ENV{DM_UUID}"); len(hit) > 0 {
		notes = append(notes, "udev rules match disks by serial number or WWN ("+strings.Join(hit, ", ")+
			"): the disks get new serial numbers on HCI, so check these rules (typical for Oracle ASM and raw devices) after cutover")
	}
	if _, err := os.Stat("/etc/sysconfig/oracleasm"); err == nil {
		notes = append(notes, "Oracle ASMLib is configured: ASM disks are found by their own labels and normally survive, but verify the disk groups after cutover")
	}
	return notes
}

// mountSource returns the device mounted at mp.
func mountSource(mp string) string {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return ""
	}
	defer f.Close()
	dev := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) >= 2 && fs[1] == mp && strings.HasPrefix(fs[0], "/dev/") {
			dev = fs[0]
		}
	}
	return dev
}

// wholeDisks resolves a device (partition, LVM volume, md array) to the
// names of the whole disks underneath it, as they appear in /sys/block.
func wholeDisks(dev string, depth int) []string {
	if depth > 6 {
		return nil
	}
	var st syscall.Stat_t
	if err := syscall.Stat(dev, &st); err != nil {
		return nil
	}
	major, minor := (st.Rdev>>8)&0xfff, (st.Rdev&0xff)|((st.Rdev>>12)&0xfff00)
	sys, err := filepath.EvalSymlinks(fmt.Sprintf("/sys/dev/block/%d:%d", major, minor))
	if err != nil {
		return nil
	}
	if slaves, _ := os.ReadDir(sys + "/slaves"); len(slaves) > 0 {
		var out []string
		for _, s := range slaves {
			out = append(out, wholeDisks("/dev/"+strings.ReplaceAll(s.Name(), "!", "/"), depth+1)...)
		}
		return out
	}
	if _, err := os.Stat(sys + "/partition"); err == nil {
		return []string{filepath.Base(filepath.Dir(sys))}
	}
	return []string{filepath.Base(sys)}
}

// natLess orders sda < sdb < sdaa and nvme0n1 < nvme0n2 < nvme1n1.
func natLess(a, b string) bool {
	if len(a) != len(b) && strings.TrimRight(a, "0123456789") == a && strings.TrimRight(b, "0123456789") == b {
		return len(a) < len(b)
	}
	return a < b
}

func openLocal(s *Session, o *Options) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("reading raw disks needs root")
	}
	for _, info := range s.Machine.Disks {
		// Direct I/O keeps hundreds of gigabytes of reads out of the page
		// cache of a production machine. Fall back to buffered reads where
		// the device does not support it.
		f, err := os.OpenFile(info.Path, os.O_RDONLY|syscall.O_DIRECT, 0)
		if err != nil {
			f, err = os.OpenFile(info.Path, os.O_RDONLY, 0)
		}
		if err != nil {
			return fmt.Errorf("open %s: %v", info.Path, err)
		}
		d := &transfer.FileDisk{F: f, DiskInfo: info}
		ld := &localDisk{FileDisk: d}
		for _, b := range info.Blank {
			ld.blank = append(ld.blank, transfer.Extent{Offset: b.Offset, Length: b.Length})
			o.logf("%s: %s (%s) is not read and arrives as zeros: what it held is copied as the plain disk %s", info.Name, b.Name, transfer.Human(b.Length), b.Of)
		}
		sort.Slice(ld.blank, func(i, j int) bool { return ld.blank[i].Offset < ld.blank[j].Offset })
		if p := info.Plain; p != nil {
			o.logf("%s: the content of the %s set, read from %s as one plain disk (%s); its members on %s are not copied", info.Name, p.Level, p.Dev, transfer.Human(info.Size), strings.Join(p.Under, ", "))
		}
		s.Disks = append(s.Disks, ld)
		s.onClose(d.Close)
	}
	// An md RAID set with one of its disks left out of this migration
	// arrives incomplete: said at every copy. Not for a set that travels
	// as a plain disk, or whose members were left empty for one.
	have := map[string]bool{}
	for _, info := range s.Machine.Disks {
		have[info.Name] = true
	}
	plain := map[string]bool{}
	if o.Plain && s.Machine.Plain != nil {
		for _, c := range s.Machine.Plain.Changes {
			plain[c.Disk] = true
		}
	}
	var asIs []mdSet
	for _, set := range mdSets("/sys") {
		if !plain[set.Name] {
			asIs = append(asIs, set)
		}
	}
	for _, w := range mdLeftOut(asIs, have) {
		o.logf("WARNING: %s", w)
	}
	// Write tracking starts with the first pass and keeps running between
	// passes; a disk joins it before anything is cut.
	var tr *track.Tracker
	if o.TrackWrites {
		tr = localTracker(o)
	}
	var tracked []*localDisk
	if tr != nil {
		for _, sd := range s.Disks {
			d := sd.(*localDisk)
			// A RAID set read as a plain disk is recorded on the set's own
			// device (/sys/block/mdN): everything that changes what the set
			// holds reaches it as a write to that device, from a file
			// system, a partition of the set or LVM on it, and the kernel
			// counts those writes there, so the record is checked like any
			// other disk's. What md itself writes to the members (a
			// rebuild, its superblocks) does not change what the set holds
			// and is not asked for.
			d.trackAs = trackedAs(d.DiskInfo)
			if d.trackAs != d.DiskInfo.Name {
				o.logf("write tracking: %s is read from %s, so what is written to %s is its record", d.DiskInfo.Name, d.DiskInfo.Path, d.trackAs)
			}
			if err := tr.Add(d.trackAs); err != nil {
				trackingOff(o, d.DiskInfo.Name, err)
				d.compareAll = true
				continue
			}
			tracked = append(tracked, d)
		}
	}
	if o.Freeze {
		thaw, held, err := freezeAll(o)
		if err != nil {
			return err
		}
		s.Held = held
		s.onClose(func() error { thaw(); return nil })
	} else if len(o.Images) == 0 {
		flushOnly(o)
	}
	// The cut that this pass's written areas are counted from, and the
	// state of each disk (see writeState). Both come before the pass reads
	// anything, and AFTER the freeze: freezing writes out what the
	// filesystems still held in memory. A cut before that would leave those
	// writes in the generation that ends, which this pass does not read
	// (it reads the areas of the generation before) and the next pass does
	// not ask for; a state named before that would call a disk unchanged
	// that is about to change.
	if len(tracked) > 0 {
		names := make([]string, len(tracked))
		for i, d := range tracked {
			names[i] = d.trackAs
		}
		toks, errs := tr.CutDisks(names)
		for i, d := range tracked {
			var rep *track.Replaced
			if errors.As(errs[i], &rep) {
				// The device under this name was replaced (a RAID set
				// stopped and put together again): it is tracked anew
				// right here, before this pass reads, so that only this
				// pass compares it in full. Seen on the lab: two sets
				// that swapped their numbers were compared in full in
				// every later pass.
				o.logf("write tracking: %v", rep)
				if err := tr.Add(d.trackAs); err != nil {
					errs[i] = err
				} else {
					toks[i], errs[i] = tr.Cut(d.trackAs)
				}
			}
			if errs[i] != nil {
				trackingOff(o, d.DiskInfo.Name, errs[i])
				d.compareAll = true
				continue
			}
			d.tracker, d.change = tr, toks[i]
		}
	}
	for _, sd := range s.Disks {
		if d, ok := sd.(*localDisk); ok {
			// A disk the tracker gave up on is compared in full, as its line
			// says: the reason is often that the kernel does not count its
			// writes, and then unmoved counters are no proof either.
			if !d.compareAll {
				d.state = diskState(sysBlock, d.DiskInfo)
			}
		}
	}
	return nil
}

// trackedAs: the kernel's name of the device a disk is read from, which is
// where its writes are recorded. For all but one case that is the disk's
// own name. A RAID set read as a plain disk keeps the name the migration
// gave it when the system numbers its sets otherwise later
// (inventory.FollowIDs) and is read from the device the system has it on
// now: the record asked for must be that device's. Seen on the lab
// (2026-12-07, two sets that had swapped their numbers): each disk was
// read from the right set and given the other set's record of what was
// written. The check blocks caught it one copy later and everything was
// compared; without them the new VM would have kept stale blocks.
func trackedAs(d inventory.Disk) string {
	if p := d.Plain; p != nil && strings.HasPrefix(p.Dev, "/dev/") && len(p.Dev) > len("/dev/") {
		return strings.TrimPrefix(p.Dev, "/dev/")
	}
	return d.Name
}

// localDisk is a disk of this machine with the state of its content named
// (transfer.Stater) and, where the kernel's block trace can be used, the
// areas written since an earlier pass (transfer.ChangeTracker).
type localDisk struct {
	*transfer.FileDisk
	state   string
	tracker *track.Tracker
	change  string // the cut of this pass; "" = not tracked
	// compareAll: write tracking is not in use for this disk (trackingOff).
	compareAll bool
	// trackAs: the name the tracker knows this disk by (trackedAs).
	trackAs string
	// blank: parts that are not copied and read as zeros (the members of
	// sets that travel as plain disks of their own), sorted.
	blank []transfer.Extent
}

// ReadAt answers zeros for the blank parts, whatever the disk holds there.
func (d *localDisk) ReadAt(p []byte, off int64) (int, error) {
	n, err := d.FileDisk.ReadAt(p, off)
	zeroParts(p[:n], off, d.blank)
	return n, err
}

// Allocated (transfer.AllocHinter): a block that lies wholly in a blank
// part is not read at all. No statement for a disk without such parts.
func (d *localDisk) Allocated() ([]transfer.Extent, bool) {
	if len(d.blank) == 0 {
		return nil, false
	}
	var out []transfer.Extent
	at := int64(0)
	for _, b := range d.blank {
		if b.Offset > at {
			out = append(out, transfer.Extent{Offset: at, Length: b.Offset - at})
		}
		if e := b.Offset + b.Length; e > at {
			at = e
		}
	}
	if at < d.DiskInfo.Size {
		out = append(out, transfer.Extent{Offset: at, Length: d.DiskInfo.Size - at})
	}
	return out, true
}

// zeroParts clears the bytes of p (read from offset off) that lie in parts.
func zeroParts(p []byte, off int64, parts []transfer.Extent) {
	for _, b := range parts {
		lo, hi := b.Offset-off, b.Offset+b.Length-off
		if lo < 0 {
			lo = 0
		}
		if hi > int64(len(p)) {
			hi = int64(len(p))
		}
		for i := lo; i < hi; i++ {
			p[i] = 0
		}
	}
}

// diskState: writeState for a disk of the source; for a RAID set read as a
// plain disk, the states of the disks under it together (every write to
// the set is a write to them, and their counters are the ones known to be
// kept by every kernel). "" as soon as one of them gives no proof.
func diskState(sys string, d inventory.Disk) string {
	if d.Plain == nil {
		return writeState(sys, d)
	}
	if len(d.Plain.Under) == 0 {
		return ""
	}
	parts := []string{"plain v1", d.Name, strconv.FormatInt(d.Size, 10)}
	for _, u := range d.Plain.Under {
		st := writeState(sys, inventory.Disk{Name: u, Size: sysBytes(filepath.Join(sys, sysName(u), "size"))})
		if st == "" {
			return ""
		}
		parts = append(parts, st)
	}
	return strings.Join(parts, "||")
}

// StateToken: two passes that see the same token read the same bytes.
func (d *localDisk) StateToken() string { return d.state }

// ChangeToken names the cut this pass reads from.
// ReadsLive: the disk is read while the machine runs (transfer.LiveReader).
func (d *localDisk) ReadsLive() bool { return true }

func (d *localDisk) ChangeToken() string { return d.change }

// ChangedSince returns what was written between an earlier pass's cut and
// this pass's.
func (d *localDisk) ChangedSince(token string) ([]transfer.Extent, error) {
	if d.tracker == nil {
		return nil, errors.New("writes to this disk are not tracked in this run of the agent")
	}
	ext, err := d.tracker.Since(d.trackAs, token)
	return d.notBlank(ext), err
}

// notBlank takes the parts that are not copied out of a list of written
// areas: a write to a RAID set shows on its members too, and those are
// zeros on the new VM whatever is written to them.
func (d *localDisk) notBlank(ext []transfer.Extent) []transfer.Extent {
	if len(d.blank) == 0 || len(ext) == 0 {
		return ext
	}
	return subtractExtents(mergeExtents(ext), d.blank)
}

// WrittenSinceCut: what was written since this pass's cut, up to now (a
// new cut; the next pass still asks from this pass's cut, which covers it).
func (d *localDisk) WrittenSinceCut() ([]transfer.Extent, error) {
	if d.tracker == nil || d.change == "" {
		return nil, errors.New("writes to this disk are not tracked in this run of the agent")
	}
	if _, err := d.tracker.Cut(d.trackAs); err != nil {
		return nil, err
	}
	ext, err := d.tracker.Since(d.trackAs, d.change)
	return d.notBlank(ext), err
}

var (
	_ transfer.Stater        = (*localDisk)(nil)
	_ transfer.ChangeTracker = (*localDisk)(nil)
	_ transfer.DuringTracker = (*localDisk)(nil)
)

// tracking is the one write tracker of this process (internal/track). It is
// started at the first pass and kept running, because only a tracker that
// ran without a break since the last pass can say what that pass missed.
var tracking struct {
	sync.Mutex
	started bool
	t       *track.Tracker
	logf    func(string, ...interface{})
	said    map[string]bool
}

// localTracker returns the process's write tracker, starting it at the
// first call; nil when tracking is not possible here (said once in the log).
func localTracker(o *Options) *track.Tracker {
	tracking.Lock()
	defer tracking.Unlock()
	tracking.logf = o.Logf // the tracker's own messages go to the current pass's log
	if !tracking.started {
		tracking.started = true
		t, err := track.Start(track.Config{Logf: func(f string, a ...interface{}) {
			tracking.Lock()
			l := tracking.logf
			tracking.Unlock()
			if l != nil {
				l(f, a...)
			}
		}})
		if err != nil {
			o.logf("write tracking is not in use: %v. Every later pass compares the whole disks, as before.", err)
			return nil
		}
		tracking.t = t
		o.logf("write tracking: later passes read only the areas written since the pass before (%s)", t.Describe())
	}
	return tracking.t
}

// StopTracking ends write tracking for good in this process: the kernel's
// tracing instance is removed, so that nothing keeps tracing the disks after
// the agent has gone. Later passes of this process compare everything.
func StopTracking() {
	tracking.Lock()
	t := tracking.t
	tracking.t, tracking.started = nil, true
	tracking.Unlock()
	if t != nil {
		t.Close()
	}
}

// trackingOff says, once per disk and reason, why a disk's written areas
// are not known.
func trackingOff(o *Options, disk string, err error) {
	tracking.Lock()
	defer tracking.Unlock()
	if tracking.said == nil {
		tracking.said = map[string]bool{}
	}
	k := disk + "\x00" + err.Error()
	if tracking.said[k] {
		return
	}
	tracking.said[k] = true
	o.logf("write tracking is not in use for %s: %v. Later passes compare this disk in full.", disk, err)
}

// sysBlock is where the kernel shows its block devices (a variable for the
// tests).
var sysBlock = "/sys/block"

// writeState names the state of a disk's content by what the kernel has
// written to it since this boot: the counters of completed write and discard
// requests and of the sectors they covered (/sys/block/<disk>/stat), with
// the boot's own id. Every write that goes through the kernel's block layer,
// from any partition, volume or RAID set on the disk, moves them. So two
// passes that find the same counters read the same bytes, and the second
// one need not read the disk again (transfer.PassMemo): the cutover of a
// machine started from the hcimig image, whose disks nobody writes to, is a
// matter of seconds whatever their size. A disk of a running system that
// was written to gives a new token, and everything is compared as before.
//
// "" (no proof) when the counters cannot be read, while a request is still
// on its way to the disk, or when the kernel was told not to count this
// disk (queue/iostats 0, a tuning for fast disks): its counters stand still
// whatever is written.
func writeState(sys string, d inventory.Disk) string {
	if d.Name == "" || d.Size <= 0 {
		return ""
	}
	boot := readTrim("/proc/sys/kernel/random/boot_id")
	if boot == "" {
		return ""
	}
	dir := filepath.Join(sys, strings.ReplaceAll(d.Name, "/", "!"))
	if readTrim(filepath.Join(dir, "queue", "iostats")) == "0" {
		return ""
	}
	f := strings.Fields(readTrim(filepath.Join(dir, "stat")))
	// Fields: reads(4), then write requests, merges, sectors, ticks; in
	// flight; two times; then (kernel 4.18+) discard requests, merges,
	// sectors, ticks.
	if len(f) < 11 {
		return ""
	}
	for _, v := range f {
		if _, err := strconv.ParseUint(v, 10, 64); err != nil {
			return ""
		}
	}
	if f[8] != "0" {
		return "" // something is being written right now
	}
	discards := "-"
	if len(f) >= 15 {
		discards = f[11] + "/" + f[13]
	}
	return fmt.Sprintf("linux-writes v1|boot=%s|%s|%d|w=%s/%s|d=%s", boot, d.Name, d.Size, f[4], f[6], discards)
}

// ---------------------------------------------------------------------------
// Filesystem freeze

const (
	fiFreeze = 0xC0045877 // _IOWR('X', 119, int)
	fiThaw   = 0xC0045878 // _IOWR('X', 120, int)
)

var freezable = map[string]bool{"ext3": true, "ext4": true, "xfs": true, "btrfs": true, "reiserfs": true, "jfs": true, "f2fs": true, "ext2": true}

func ioctlFS(mount string, req uintptr) error {
	f, err := os.Open(mount)
	if err != nil {
		return err
	}
	defer f.Close()
	var arg int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, uintptr(unsafe.Pointer(&arg))); e != 0 {
		return e
	}
	return nil
}

// frozenMounts returns one mount point per freezable filesystem, deepest
// first so that the root filesystem is frozen last and thawed first.
func frozenMounts() []string {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return nil
	}
	defer f.Close()
	seen := map[string]bool{}
	var mounts []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 3 || !freezable[fs[2]] || !strings.HasPrefix(fs[0], "/dev/") || seen[fs[0]] {
			continue
		}
		seen[fs[0]] = true
		mp := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\134`, `\`).Replace(fs[1])
		mounts = append(mounts, mp)
	}
	sort.SliceStable(mounts, func(i, j int) bool {
		return strings.Count(filepath.Clean(mounts[i]), "/")+len(mounts[i]) > strings.Count(filepath.Clean(mounts[j]), "/")+len(mounts[j])
	})
	// "/" always last.
	sort.SliceStable(mounts, func(i, j int) bool { return mounts[i] != "/" && mounts[j] == "/" })
	return mounts
}

// freezeAll freezes every local filesystem. A separate guard process holds
// the list and thaws when this process dies or the time limit passes, so a
// crash can never leave the machine frozen.
//
// held says whether the freeze is still in place. The guard thaws after the
// limit without a word to this process, which went on reading a system that
// was writing again and handed the result to the cutover as if it were from
// one moment (found by reading the code after a CentOS 6.6 run whose final
// copy read every disk under the freeze, 2026-12-05). A final pass asks.
func freezeAll(o *Options) (thaw func(), held func() error, err error) {
	mounts := frozenMounts()
	if len(mounts) == 0 {
		o.logf("freeze: no freezable filesystems are mounted")
		return func() {}, nil, nil
	}
	limit := o.FreezeMaxMinutes
	if limit <= 0 {
		limit = 60
	}
	self, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	guard := exec.Command(self, append([]string{"thaw-guard", strconv.Itoa(limit)}, mounts...)...)
	pipe, err := guard.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	guard.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := guard.Start(); err != nil {
		return nil, nil, fmt.Errorf("freeze: cannot start the thaw guard: %v", err)
	}
	// The guard ends when it has thawed: by the limit, or after thaw()
	// below closed its pipe.
	exited := make(chan struct{})
	go func() { guard.Wait(); close(exited) }()
	var mu sync.Mutex
	done := false
	thaw = func() {
		mu.Lock()
		if done {
			mu.Unlock()
			return
		}
		done = true
		mu.Unlock()
		for i := len(mounts) - 1; i >= 0; i-- {
			ioctlFS(mounts[i], fiThaw)
		}
		pipe.Close()
		<-exited
		o.logf("freeze: filesystems thawed")
	}
	held = func() error {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return nil // released on purpose
		}
		select {
		case <-exited:
			return &FreezeExpiredError{Minutes: limit}
		default:
			return nil
		}
	}
	syscall.Sync()
	o.logf("freeze: stopping writes on %s (auto-thaw after %d min)", strings.Join(mounts, ", "), limit)
	for _, m := range mounts {
		if err := ioctlFS(m, fiFreeze); err != nil && err != syscall.EBUSY {
			thaw()
			return nil, nil, fmt.Errorf("freeze %s: %v", m, err)
		}
	}
	return thaw, held, nil
}

// ThawGuard is the body of the internal "thaw-guard" command: wait until the
// parent closes the pipe (or dies) or the limit passes, then thaw.
func ThawGuard(args []string) {
	if len(args) < 2 {
		return
	}
	mins, _ := strconv.Atoi(args[0])
	mounts := args[1:]
	gone := make(chan struct{})
	go func() {
		buf := make([]byte, 16)
		for {
			if _, err := os.Stdin.Read(buf); err != nil {
				close(gone)
				return
			}
		}
	}()
	select {
	case <-gone:
	case <-time.After(time.Duration(mins) * time.Minute):
	}
	for i := len(mounts) - 1; i >= 0; i-- {
		ioctlFS(mounts[i], fiThaw)
	}
}

// flushOnly writes out what the filesystems still hold in memory, without
// stopping anyone from writing (owner 2026-12-09: a freeze holds every
// writing program for the whole final copy, too much for a proof of
// concept; for production the services are stopped first). It is what a
// pass does when it does not freeze. A system that cannot finish in a
// minute is read as it is.
func flushOnly(o *Options) {
	done := make(chan struct{})
	t0 := time.Now()
	go func() { syscall.Sync(); close(done) }()
	select {
	case <-done:
		o.logf("flushed the filesystems to disk in %s (writes are not paused)", time.Since(t0).Round(time.Millisecond))
	case <-time.After(time.Minute):
		o.logf("flushing the filesystems to disk is still running after a minute: reading on (writes are not paused)")
	}
}
