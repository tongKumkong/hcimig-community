//go:build linux

package source

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// md RAID sets turned into plain disks (inventory/plain.go says why).
//
// The running system already presents what a set holds as one device,
// /dev/mdN: reading that is reading the set, whatever its level, its
// superblock format or the state of its members (a degraded mirror reads
// whole). So the plain disk of a set is /dev/mdN byte for byte, with no
// table added (a file system or an LVM volume directly on a disk is as
// good a disk as any). The members are then not copied:
//
//   - a disk that holds nothing but members is left out;
//   - a disk that holds other things too is still copied, with the members
//     read as zeros (inventory.BlankPart). That also takes the set's
//     superblock away, which matters: the new VM would otherwise put a
//     second, stale copy of the set together from it.
//
// Only sets the system does not start from are turned here. A set that
// holds /, /boot, /boot/efi or /usr, or that the kernel's command line
// names, is copied as it is and said so: its boot loader, its ramdisk and
// that command line would all have to change with it, which is a later
// stage.

// mdFacts is what the plan needs to know of the running system besides
// /sys (given to mdPlain so that the tests can say it).
type mdFacts struct {
	// sysUse: sets the system needs at its start, with why ("it holds
	// /boot"). known=false: this kernel does not show what lies on what,
	// so nothing can be ruled out.
	sysUse map[string]string
	known  bool
	// cmdline: the kernel's command line.
	cmdline string
	// uuid: the set's UUID as mdadm writes it, "" when it could not be read.
	uuid func(s mdSet) string
	// names: the set's other names under /dev (/dev/md/data, ...).
	names func(set string) []string
	// probe fills in what the plain disk's content looks like (its table).
	probe func(d *inventory.Disk)
}

// sysName: a disk's name as /sys/block has it (cciss/c0d0 -> cciss!c0d0).
func sysName(n string) string { return strings.ReplaceAll(n, "/", "!") }

func sysBytes(p string) int64 {
	n, _ := strconv.ParseInt(readTrim(p), 10, 64)
	return n * 512
}

// diskParts: the partitions of a disk as /sys shows them, with where they
// lie. A kernel before 2.6.25 has no "partition" file: a directory of the
// disk that has a start is one.
func diskParts(sys, disk string) map[string]transfer.Extent {
	out := map[string]transfer.Extent{}
	ents, _ := os.ReadDir(filepath.Join(sys, "block", disk))
	for _, e := range ents {
		p := filepath.Join(sys, "block", disk, e.Name())
		if _, err := os.Stat(filepath.Join(p, "start")); err != nil {
			continue
		}
		out[e.Name()] = transfer.Extent{Offset: sysBytes(filepath.Join(p, "start")), Length: sysBytes(filepath.Join(p, "size"))}
	}
	return out
}

// mdPlain builds the plan from a /sys tree, the sets found in it and the
// disks of this migration. nil when no set can be turned and none has to
// be explained.
func mdPlain(sys string, sets []mdSet, disks []inventory.Disk, f mdFacts) *inventory.PlainPlan {
	if len(sets) == 0 {
		return nil
	}
	have := map[string]*inventory.Disk{}
	for i := range disks {
		have[sysName(disks[i].Name)] = &disks[i]
	}
	isSet := map[string]bool{}
	for _, s := range sets {
		isSet[s.Name] = true
	}
	plan := &inventory.PlainPlan{}
	type turned struct {
		set  mdSet
		disk inventory.Disk
	}
	var turn []turned
	// blank[disk][member]: the members of turned sets on each disk;
	// whole[disk]: the disk itself is a member of a turned set.
	blank := map[string]map[string]string{}
	whole := map[string]bool{}
	for _, s := range sets {
		name := "md RAID set " + s.short()
		size := sysBytes(filepath.Join(sys, "block", s.Name, "size"))
		meta := readTrim(filepath.Join(sys, "block", s.Name, "md", "metadata_version"))
		why := ""
		holders, _ := os.ReadDir(filepath.Join(sys, "block", s.Name, "holders"))
		switch {
		case s.Level == "container" || strings.HasPrefix(meta, "external:"):
			why = "it is a RAID of the machine's firmware, which hcimig does not turn"
		case s.State == "inactive" || s.State == "clear" || s.State == "" || size <= 0:
			why = "it is not started on the source, so what it holds cannot be read as one disk"
		case !f.known:
			why = "this system does not show what its root file system lies on (no /sys/dev/block, or no device behind the name it is mounted from), so hcimig cannot tell whether the system starts from this set"
		case f.sysUse[s.Name] != "":
			why = "the system starts from it (" + f.sysUse[s.Name] + "), and turning such a set is not built yet: its boot loader and its ramdisk would have to change with it"
		}
		for _, h := range holders {
			if why == "" && isSet[h.Name()] {
				why = "it is a part of another RAID set (" + h.Name() + ")"
			}
		}
		if why == "" {
			why = mdNamedAtBoot(s, f)
		}
		parts := map[string]transfer.Extent{} // member -> where on its disk; a whole disk: Length 0
		for _, m := range s.Members {
			if why != "" {
				break
			}
			disk := wholeDiskOf(sys, m)
			d := have[disk]
			switch {
			case isSet[m] || isSet[disk]:
				why = "it is built on another RAID set (" + m + ")"
			case d == nil && strings.HasPrefix(m, "dm-"):
				why = "its member " + m + " is not a partition of one of this machine's disks but a volume made of them"
			case d == nil:
				why = "its member " + m + " lies on " + strings.ReplaceAll(disk, "!", "/") + ", which is not among the disks of this migration"
			case disk == m:
				parts[m] = transfer.Extent{}
			default:
				e, ok := diskParts(sys, disk)[m]
				if !ok || e.Length <= 0 || e.Offset <= 0 || e.Offset+e.Length > d.Size {
					why = "where its member " + m + " lies on " + d.Name + " could not be read"
				}
				parts[m] = e
			}
		}
		if why != "" {
			plan.Kept = append(plan.Kept, inventory.PlainKept{Set: name, Why: why})
			continue
		}
		pd := inventory.Disk{Name: s.Name, Path: "/dev/" + s.Name, Size: size, Bus: "md",
			Model: "md RAID set " + s.short() + " as a plain disk"}
		pd.SectorSize, _ = strconv.Atoi(readTrim(filepath.Join(sys, "block", s.Name, "queue", "logical_block_size")))
		if pd.SectorSize == 0 {
			pd.SectorSize = 512
		}
		pd.Plain = &inventory.PlainDisk{Kind: "md", Dev: "/dev/" + s.Name, Level: s.Level}
		if f.uuid != nil {
			pd.Plain.ID = f.uuid(s)
		}
		if f.names != nil {
			pd.Plain.Names = f.names(s.Name)
		}
		pd.Aside = true // when all its disks do
		for _, m := range s.Members {
			disk := wholeDiskOf(sys, m)
			pd.Aside, pd.Shares = pd.Aside && have[disk].Aside, have[disk].Shares
			if disk == m {
				whole[disk] = true
			} else {
				if blank[disk] == nil {
					blank[disk] = map[string]string{}
				}
				blank[disk][m] = s.Name
			}
			pd.Plain.Under = append(pd.Plain.Under, strings.ReplaceAll(disk, "!", "/"))
		}
		pd.Plain.Under = uniq(pd.Plain.Under)
		if f.probe != nil {
			f.probe(&pd)
		}
		// A set is never what the machine starts from here.
		pd.Boot, pd.Bootable = false, false
		turn = append(turn, turned{s, pd})
	}
	if len(turn) == 0 && len(plan.Kept) == 0 {
		return nil
	}
	// The source's disks: left out, copied with empty parts, or as before.
	gone := map[string]bool{}
	for _, d := range disks {
		sn := sysName(d.Name)
		all := diskParts(sys, sn)
		mine := blank[sn]
		switch {
		case whole[sn], len(mine) > 0 && len(mine) == len(all) && !d.Boot && !d.Bootable:
			gone[sn] = true
			if !d.Aside {
				plan.Dropped = append(plan.Dropped, d.Name)
			}
			continue
		}
		var names []string
		for m := range mine {
			names = append(names, m)
		}
		sort.Slice(names, func(i, j int) bool { return numLess(names[i], names[j]) })
		d.Blank = nil
		for _, m := range names {
			d.Blank = append(d.Blank, inventory.BlankPart{Name: m, Offset: all[m].Offset, Length: all[m].Length, Of: mine[m]})
		}
		plan.Disks = append(plan.Disks, d)
	}
	for _, t := range turn {
		plan.Disks = append(plan.Disks, t.disk)
		s := t.set
		var where []string
		for _, m := range s.Members {
			disk := wholeDiskOf(sys, m)
			shown := strings.ReplaceAll(disk, "!", "/")
			switch {
			case disk == m:
				where = append(where, m+" is not copied")
			case gone[disk]:
				where = append(where, m+" is not copied (nothing else is on "+shown+", which is left out)")
			default:
				where = append(where, m+" arrives as an empty partition on "+shown)
			}
		}
		note := fmt.Sprintf("md RAID set %s becomes one plain disk of %s on the new VM, read from /dev/%s as the system sees it: the new platform keeps the copies of its disks itself, so the set is not needed there. %s. "+
			"On the new VM the set's line in mdadm.conf is commented out and its device name in fstab becomes UUID=. The source is only read",
			s.text(), transfer.Human(t.disk.Size), s.Name, strings.Join(where, "; "))
		switch {
		case s.Degraded > 0 && len(s.Rebuild) >= s.Degraded && len(s.Faulty) == 0:
			note += ". It is being rebuilt on the source now: read through the set, the plain disk is whole all the same"
		case s.Degraded > 0:
			note += fmt.Sprintf(". It is degraded on the source now (%d member(s) missing or faulty): read through the set, the plain disk is whole all the same", s.Degraded)
		}
		ch := inventory.PlainChange{Set: "md RAID set " + s.short(), Disk: s.Name, Size: t.disk.Size, From: append([]string(nil), s.Members...), Note: note}
		if n := mdNotes([]mdSet{s}); len(n) == 1 {
			ch.AsIs = n[0]
		}
		plan.Changes = append(plan.Changes, ch)
	}
	return plan
}

// mdNamedAtBoot: why a set that the kernel's command line names is not
// turned ("" when it does not). The start of the system waits for what is
// named there (root=, resume=, rd.md.uuid=).
func mdNamedAtBoot(s mdSet, f mdFacts) string {
	uuid := ""
	if f.uuid != nil {
		uuid = hexOnly(f.uuid(s))
	}
	names := []string{"/dev/" + s.Name}
	if f.names != nil {
		names = append(names, f.names(s.Name)...)
	}
	for _, tok := range strings.Fields(f.cmdline) {
		k, v, _ := strings.Cut(tok, "=")
		switch k {
		case "rd.md.uuid", "rd_MD_UUID":
			if uuid == "" {
				return "the kernel's command line names RAID sets by UUID (" + tok + ") and this set's UUID could not be read, so hcimig cannot tell whether the start of the system waits for it"
			}
			if hexOnly(v) == uuid {
				return "the kernel's command line names it (" + tok + "): the start of the system waits for it"
			}
		}
		for _, n := range names {
			if v == n || strings.HasPrefix(v, n+"p") && strings.Trim(v[len(n)+1:], "0123456789") == "" {
				return "the kernel's command line names it (" + tok + "): the start of the system needs it"
			}
		}
	}
	return ""
}

// hexOnly: a UUID without its punctuation, in small letters, so that
// mdadm's form (four groups with colons) and the others compare.
func hexOnly(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'f' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// mdSuperUUID reads a set's UUID from the superblock of one of its
// members, in the form mdadm writes it (four groups of eight hex digits).
// meta: the set's metadata_version ("0.90", "1.0", "1.1", "1.2"); size:
// the member's size in bytes. "" when it is not there.
func mdSuperUUID(r interface {
	ReadAt([]byte, int64) (int, error)
}, size int64, meta string) string {
	const magic = 0xa92b4efc
	var off int64
	switch meta {
	case "1.2":
		off = 4096
	case "1.1":
		off = 0
	case "1.0":
		off = (size/512 - 16) &^ 7 * 512
	case "0.90", "0.90.00", "0.90.03":
		off = size&^65535 - 65536
	default:
		return ""
	}
	if off < 0 {
		return ""
	}
	b := make([]byte, 4096)
	if n, _ := r.ReadAt(b, off); n < 256 {
		return ""
	}
	if binary.LittleEndian.Uint32(b) != magic {
		return ""
	}
	if strings.HasPrefix(meta, "0.90") {
		// Four words of the host's byte order: set_uuid0 at word 5, the
		// other three at words 13 to 15.
		w := func(i int) uint32 { return binary.LittleEndian.Uint32(b[4*i:]) }
		return fmt.Sprintf("%08x:%08x:%08x:%08x", w(5), w(13), w(14), w(15))
	}
	u := b[16:32]
	return fmt.Sprintf("%x:%x:%x:%x", u[0:4], u[4:8], u[8:12], u[12:16])
}

// localPlain: the plan of this machine, for the disks of this migration.
func localPlain(disks []inventory.Disk) *inventory.PlainPlan {
	sets := mdSets("/sys")
	if len(sets) == 0 {
		return nil
	}
	f := mdFacts{cmdline: readTrim("/proc/cmdline")}
	f.sysUse, f.known = mdSystemUse()
	uuids := map[string]string{}
	f.uuid = func(s mdSet) string {
		if u, ok := uuids[s.Name]; ok {
			return u
		}
		u := readTrim("/sys/block/" + s.Name + "/md/uuid")
		meta := readTrim("/sys/block/" + s.Name + "/md/metadata_version")
		for _, m := range s.Members {
			if u != "" {
				break
			}
			if fh, err := os.Open("/dev/" + strings.ReplaceAll(m, "!", "/")); err == nil {
				size := sysBytes("/sys/class/block/" + m + "/size")
				if size <= 0 {
					size = sysBytes("/sys/block/" + wholeDiskOf("/sys", m) + "/" + m + "/size")
				}
				u = mdSuperUUID(fh, size, meta)
				fh.Close()
			}
		}
		uuids[s.Name] = u
		return u
	}
	f.names = mdOtherNames()
	f.probe = func(d *inventory.Disk) {
		if fh, err := os.Open(d.Path); err == nil {
			d.Table, d.HasESP, _, d.BIOSBoot = inventory.ProbeDisk(fh, d.SectorSize)
			d.Encrypted = inventory.ProbeEncrypted(fh, d.SectorSize)
			fh.Close()
		}
	}
	return mdPlain("/sys", sets, disks, f)
}

// mdSystemUse: the sets under the file systems the system needs at its
// start. known is false where the kernel does not show what lies on what.
func mdSystemUse() (use map[string]string, known bool) {
	use = map[string]string{}
	if _, err := os.Stat("/sys/dev/block"); err != nil {
		return use, false
	}
	for _, mp := range []string{"/", "/boot", "/boot/efi", "/usr"} {
		dev := mountSource(mp)
		if mp == "/" {
			// The root file system's device must be one that can be
			// followed down to its disks ("/dev/root" of an old system is
			// a name without a device): otherwise nothing is ruled out.
			var st syscall.Stat_t
			if dev == "" || syscall.Stat(dev, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFBLK {
				return use, false
			}
		}
		if dev == "" {
			continue
		}
		for _, md := range mdUnder(dev, 0) {
			if use[md] == "" {
				use[md] = "it holds " + mp
			}
		}
	}
	return use, true
}

// mdUnder: the md RAID sets a device lies on, through whatever is between
// (LVM, encryption, another set).
func mdUnder(dev string, depth int) []string {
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
	if _, err := os.Stat(sys + "/partition"); err == nil {
		sys = filepath.Dir(sys) // a partition of a set: md0p1
	}
	var out []string
	if _, err := os.Stat(sys + "/md"); err == nil {
		out = append(out, filepath.Base(sys))
	}
	slaves, _ := os.ReadDir(sys + "/slaves")
	for _, s := range slaves {
		out = append(out, mdUnder("/dev/"+strings.ReplaceAll(s.Name(), "!", "/"), depth+1)...)
	}
	return uniq(out)
}

// mdOtherNames: the names under /dev/md and /dev/disk/by-id that point to
// each set ("md0" -> "/dev/md/data", "/dev/disk/by-id/md-name-host:data").
func mdOtherNames() func(string) []string {
	by := map[string][]string{}
	for _, dir := range []string{"/dev/md", "/dev/disk/by-id"} {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if dir != "/dev/md" && !strings.HasPrefix(e.Name(), "md-") {
				continue
			}
			tgt, err := filepath.EvalSymlinks(filepath.Join(dir, e.Name()))
			if err != nil || !strings.HasPrefix(tgt, "/dev/md") {
				continue
			}
			k := strings.TrimPrefix(tgt, "/dev/")
			if len(by[k]) < 16 {
				by[k] = append(by[k], filepath.Join(dir, e.Name()))
			}
		}
	}
	return func(set string) []string {
		n := append([]string(nil), by[set]...)
		sort.Strings(n)
		return n
	}
}
