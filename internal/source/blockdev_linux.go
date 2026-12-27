package source

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// What a block device is.
//
// /sys/block lists the machine's disks and everything that is made of them.
// Until 2026-12-24 a name that was not on a short list (loop, dm-, md, ...) was
// a disk. An NVMe disk that several controllers may reach has a second device
// per path beside it (nvme0c0n1), as large and with no file in /dev: such a
// machine showed two disks, and every copy ended at once. The snapshot of a
// backup agent, DRBD and bcache were disks too: their data went over twice,
// and a copy during a backup was refused for the disk that had come. So the
// kernel is asked what a device is.
//
// Leaving a disk out loses its data, so a device is only left out when it is
// shown to be another view of disks that are listed. Not every real disk has
// hardware that the kernel can name (some storage over the network has none).

// hiddenDev: a path to a disk that is listed itself. No program can open it.
func hiddenDev(sys string) bool { return readTrim(sys+"/hidden") == "1" }

// softDev: the kernel names no hardware behind this device, and no subsystem
// that has any (an NVMe disk with several paths lies under nvme-subsystem).
func softDev(sys string) bool {
	if _, err := os.Stat(sys + "/device"); err == nil || len(mpathPaths(sys)) > 0 {
		return false
	}
	real, err := filepath.EvalSymlinks(sys)
	return err == nil && strings.HasSuffix(filepath.Dir(real), "/devices/virtual/block")
}

// A disk of a storage network that the machine reaches over several paths has a
// device for each of them, and the system's multipath service makes one of all:
// /dev/mapper/mpatha. Until 2026-12-24 the paths were listed, as so many disks,
// and that one was not: four disks of 2 TiB instead of one, and the write record
// refuses a single path, because it does not see what goes over the others. Now
// that device is the disk, as it is for the system itself. It is called by the
// name its administrator knows, which stays when the system numbers its devices
// otherwise after a restart.

// mpathPaths: the paths of the device at sys, none if it is no such disk.
func mpathPaths(sys string) (paths []string) {
	if !strings.HasPrefix(readTrim(sys+"/dm/uuid"), "mpath-") {
		return nil
	}
	ents, _ := os.ReadDir(sys + "/slaves")
	for _, e := range ents {
		paths = append(paths, e.Name())
	}
	return paths
}

// mpathDisks: those disks in sysBlock with their paths, and which devices are
// such a path. Where the operator names a path, or the migration's earlier
// copies read one, the paths stay the disks.
func mpathDisks(sysBlock string, ents []os.DirEntry, o *Options) (disks map[string][]string, path map[string]bool) {
	disks, path = map[string][]string{}, map[string]bool{}
next:
	for _, e := range ents {
		paths := mpathPaths(filepath.Join(sysBlock, e.Name()))
		for _, p := range paths {
			p = strings.ReplaceAll(p, "!", "/")
			for _, named := range [][]string{o.Disks, o.Exclude, o.ReadBefore} {
				if diskIn(named, inventory.Disk{Name: p, Path: "/dev/" + p}) {
					continue next
				}
			}
		}
		if len(paths) > 0 {
			disks[e.Name()] = paths
		}
		for _, p := range paths {
			path[p] = true
		}
	}
	return disks, path
}

// sysDev: the kernel's name, as sysBlock has it, of the device that a disk is.
func sysDev(sysBlock, name string) string {
	if m := strings.TrimPrefix(name, "mapper/"); m != name {
		files, _ := filepath.Glob(sysBlock + "/dm-*/dm/name")
		for _, f := range files {
			if readTrim(f) == m {
				return filepath.Base(filepath.Dir(filepath.Dir(f)))
			}
		}
	}
	return sysName(name)
}

// mpathParts: the devices of those of these disks that have several paths, and
// of their partitions (dm-2, called /dev/mapper/mpatha2, mpathap2 or
// mpatha-part2 by the system), and the name the cutover knows each by
// (mapper/mpatha, mpatha2).
func mpathParts(sysBlock string, disks []inventory.Disk) map[string]string {
	of, out := map[string]string{}, map[string]string{}
	for _, d := range disks {
		if m := strings.TrimPrefix(d.Name, "mapper/"); m != d.Name {
			dev := sysDev(sysBlock, d.Name)
			of[readTrim(filepath.Join(sysBlock, dev, "dm/uuid"))], out[dev] = m, d.Name
		}
	}
	files, _ := filepath.Glob(sysBlock + "/dm-*/dm/uuid")
	for _, f := range files {
		u := strings.TrimPrefix(readTrim(f), "part") // part2-mpath-3600...
		i := strings.IndexByte(u, '-')
		if i < 1 || of[u[i+1:]] == "" {
			continue
		}
		m, n := of[u[i+1:]], u[:i]
		if c := m[len(m)-1]; c >= '0' && c <= '9' {
			n = "p" + n
		}
		out[filepath.Base(filepath.Dir(filepath.Dir(f)))] = m + n
	}
	return out
}

// markViews finds which of devs, the devices in sysBlock that may be disks, are
// views of the others (inventory.Disk.View).
func markViews(sysBlock, dev, mountinfo string, devs []inventory.Disk) {
	at := func(d inventory.Disk) string { return filepath.Join(sysBlock, sysDev(sysBlock, d.Name)) }
	disks := map[string]bool{} // those with hardware
	for _, d := range devs {
		if !softDev(at(d)) {
			disks[filepath.Base(at(d))] = true
		}
	}
	if len(disks) == len(devs) {
		return
	}
	sizes := deviceSizes(sysBlock, disks)
	for i, d := range devs {
		if disks[filepath.Base(at(d))] {
			continue
		}
		what := transfer.Human(d.Size)
		mounts := mountedFrom(at(d), mountinfo)
		if len(mounts) > 0 {
			what += ", holds " + strings.Join(mounts, ", ")
		}
		lower, of := lowerDisks(at(d), disks, 0), ""
		for _, s := range sizes[readTrim(at(d)+"/size")] {
			if of == "" && sameStart(d.Path, dev+"/"+s) {
				of = s
			}
		}
		switch {
		case liesOn(lower, disks):
			// bcache, DRBD.
			devs[i].View = d.Name + " (" + what + ") is not copied as a disk of its own: it lies on " + strings.Join(lower, ", ") + " and arrives with it"
		case of != "" && len(mounts) == 0 && !hasHolders(at(d)):
			// As large as another device to the sector, begins with the same
			// data, and nothing of this machine lies on it.
			devs[i].View = d.Name + " (" + what + ") is not copied as a disk of its own: it looks like a backup's snapshot of " + of + ", which is copied. If it is a disk, start the agent with --disk for every disk to copy, this one too"
		}
	}
}

// lowerDisks: what is under the device at sys by the kernel's own links, down to
// disks; none for a driver that does not say.
func lowerDisks(sys string, disks map[string]bool, depth int) (out []string) {
	ents, _ := os.ReadDir(filepath.Join(sys, "slaves"))
	if depth > 6 {
		return nil
	}
	seen := map[string]bool{}
	for _, e := range ents {
		at, err := filepath.EvalSymlinks(filepath.Join(sys, "slaves", e.Name()))
		if err != nil {
			return nil
		}
		if _, err := os.Stat(at + "/partition"); err == nil {
			at = filepath.Dir(at)
		}
		low := []string{filepath.Base(at)}
		if !disks[low[0]] {
			if under := lowerDisks(at, disks, depth+1); len(under) > 0 {
				low = under
			}
		}
		for _, l := range low {
			if !seen[l] {
				seen[l] = true
				out = append(out, l)
			}
		}
	}
	return out
}

// joined: those of disks of which the system has made one thing: a volume group, a
// RAID set, a cache before a disk, a Btrfs over several. None when no disk is on
// USB: then there is nothing to tell apart.
func joined(sysBlock string, disks []inventory.Disk) (sets [][]string) {
	name, have, some := map[string]string{}, map[string]bool{}, false
	for _, d := range disks {
		dev := sysDev(sysBlock, d.Name)
		name[dev], have[dev], some = d.Name, true, some || d.Bus == "usb"
	}
	if !some {
		return nil
	}
	of := map[string][]string{}
	put := func(set, dev string) {
		if have[dev] {
			of[set] = append(of[set], name[dev])
		}
	}
	// In the boot image no volume group is put together: what the disks say of
	// themselves. A part that one of the machine's own disks has too is a copy of it.
	met := map[string]bool{}
	for _, usb := range []bool{false, true} {
		for _, d := range disks {
			if (d.Bus == "usb") != usb {
				continue
			}
			f, err := os.Open(d.Path)
			if err != nil {
				continue
			}
			for _, p := range inventory.LVMParts(f, d.SectorSize) {
				if !met[p.ID] {
					met[p.ID] = true
					put(p.Group, sysDev(sysBlock, d.Name))
				}
			}
			f.Close()
		}
	}
	ents, _ := os.ReadDir(sysBlock)
	for _, e := range ents {
		set := e.Name()
		// "LVM-", the id of the volume group and the one of the volume.
		if u := readTrim(filepath.Join(sysBlock, set, "dm/uuid")); strings.HasPrefix(u, "LVM-") && len(u) > 36 {
			set = u[:36]
		}
		for _, l := range lowerDisks(filepath.Join(sysBlock, e.Name()), have, 0) {
			put(set, l)
		}
	}
	devs, _ := filepath.Glob(filepath.Join(filepath.Dir(sysBlock), "fs/btrfs/*/devices/*"))
	for _, l := range devs {
		at, err := filepath.EvalSymlinks(l)
		if err != nil {
			continue
		}
		if _, err := os.Stat(at + "/partition"); err == nil {
			at = filepath.Dir(at)
		}
		put(filepath.Dir(l), filepath.Base(at))
	}
	for _, s := range of {
		if len(s) > 1 {
			sets = append(sets, s)
		}
	}
	return sets
}

// besides says of a device ("8:17") that all it lies on are disks this machine
// knows and this copy reads none of. In doubt it does not: for a loop device, whose
// file can be anywhere, a driver that does not say what is under it, and when one
// of the copy's disks is not found here by its name.
func besides(sysBlock string, copied []transfer.SourceDisk) func(dev string) bool {
	// down notes what the device at a place in /sys lies on, itself first, and says
	// whether that ends at disks: those have their hardware there.
	var down func(at string, depth int, met map[string]bool) bool
	down = func(at string, depth int, met map[string]bool) bool {
		if _, err := os.Stat(at + "/partition"); err == nil {
			at = filepath.Dir(at)
		}
		met[filepath.Base(at)] = true
		under, _ := os.ReadDir(at + "/slaves")
		if len(under) == 0 || depth > 8 {
			_, err := os.Stat(at + "/device")
			return err == nil && depth <= 8
		}
		known := true
		for _, e := range under {
			to, err := filepath.EvalSymlinks(filepath.Join(at, "slaves", e.Name()))
			known = err == nil && down(to, depth+1, met) && known
		}
		return known
	}
	read := map[string]bool{}
	for _, d := range copied {
		i := d.Info()
		for _, name := range []string{sysDev(sysBlock, i.Name), sysName(trackedAs(i))} {
			at, err := filepath.EvalSymlinks(filepath.Join(sysBlock, name))
			if err != nil {
				return func(string) bool { return false }
			}
			down(at, 0, read)
		}
	}
	return func(dev string) bool {
		at, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(sysBlock), "dev/block", dev))
		met := map[string]bool{}
		if err != nil || !down(at, 0, met) {
			return false
		}
		for name := range met {
			if read[name] {
				return false
			}
		}
		return true
	}
}

// liesOn: lower are disks of these, and nothing else.
func liesOn(lower []string, disks map[string]bool) bool {
	for _, l := range lower {
		if !disks[l] {
			return false
		}
	}
	return len(lower) > 0
}

// sameStart: the two devices begin with the same data, as a snapshot and what it
// shows do (partition table, superblock). The size alone says too little: a
// volume of a storage network that a database uses without a file system is not
// mounted either, and can be as large as another disk.
func sameStart(a, b string) bool {
	start := func(path string) []byte {
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		p := make([]byte, 1<<20)
		n, _ := io.ReadFull(f, p)
		return p[:n]
	}
	x, y := start(a), start(b)
	if len(x) != len(y) {
		return false
	}
	const id, magic = 0x10020, 0x10040 // Btrfs writes its superblock anew all the time
	if len(x) > magic+8 && string(x[magic:magic+8]) == "_BHRfS_M" && bytes.Equal(x[id:id+16], y[id:id+16]) {
		return true
	}
	same, other, none := 0, 0, make([]byte, 512)
	for ; len(x) >= 512; x, y = x[512:], y[512:] {
		if !bytes.Equal(x[:512], y[:512]) {
			other++
		} else if !bytes.Equal(x[:512], none) {
			same++
		}
	}
	return same > other
}

// deviceSizes: which devices have a size, of these disks, their partitions and
// what lies on them alone (LVM, RAID).
func deviceSizes(sysBlock string, disks map[string]bool) map[string][]string {
	out := map[string][]string{}
	ents, _ := os.ReadDir(sysBlock)
	for _, e := range ents {
		if !disks[e.Name()] && !liesOn(lowerDisks(filepath.Join(sysBlock, e.Name()), disks, 0), disks) {
			continue
		}
		parts, _ := filepath.Glob(filepath.Join(sysBlock, e.Name(), "*", "partition"))
		for _, p := range append(parts, filepath.Join(sysBlock, e.Name(), "size")) {
			if n := readTrim(filepath.Join(filepath.Dir(p), "size")); n != "" && n != "0" {
				out[n] = append(out[n], strings.ReplaceAll(filepath.Base(filepath.Dir(p)), "!", "/"))
			}
		}
	}
	return out
}

// hasHolders: something of the kernel lies on the device or on one of its
// partitions (LVM, RAID, multipath).
func hasHolders(sys string) bool {
	h, _ := filepath.Glob(sys + "/holders/*")
	p, _ := filepath.Glob(sys + "/*/holders/*")
	return len(h)+len(p) > 0
}

// mountedFrom: where the file systems of the device at sys and of its
// partitions are mounted.
func mountedFrom(sys, mountinfo string) (at []string) {
	devs := map[string]bool{}
	files, _ := filepath.Glob(sys + "/*/dev") // partitions
	for _, f := range append(files, sys+"/dev") {
		if n := readTrim(f); n != "" {
			devs[n] = true
		}
	}
	seen := map[string]bool{}
	for _, l := range strings.Split(readTrim(mountinfo), "\n") {
		// 36 35 98:0 / /mnt rw,noatime - ext3 /dev/root rw
		f := strings.Fields(l)
		if len(f) > 4 && devs[f[2]] && !seen[f[4]] {
			seen[f[4]] = true
			at = append(at, mountPath(f[4]))
		}
	}
	return at
}
