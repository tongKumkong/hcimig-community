package source

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// madeSys is a made-up /sys and /dev: what the kernel shows of block devices.
type madeSys struct {
	t   *testing.T
	dir string
}

// add puts a device into it: where it lies under /sys/devices, whether it has a
// link to its hardware, and more files ("hidden=1").
func (m madeSys) add(name, under string, hardware bool, files ...string) {
	m.t.Helper()
	at := filepath.Join(m.dir, "sys/devices", under, name)
	must := func(err error) {
		if err != nil {
			m.t.Helper()
			m.t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(at, "queue"), 0755))
	must(os.MkdirAll(filepath.Join(m.dir, "sys/block"), 0755))
	must(os.MkdirAll(filepath.Join(m.dir, "dev"), 0755))
	must(os.WriteFile(filepath.Join(at, "size"), []byte("204800\n"), 0644))
	must(os.WriteFile(filepath.Join(at, "queue/logical_block_size"), []byte("512\n"), 0644))
	if hardware {
		must(os.MkdirAll(filepath.Join(at, "device"), 0755))
	}
	for _, f := range files {
		i := strings.IndexByte(f, '=')
		must(os.MkdirAll(filepath.Dir(filepath.Join(at, f[:i])), 0755))
		must(os.WriteFile(filepath.Join(at, f[:i]), []byte(f[i+1:]+"\n"), 0644))
	}
	must(os.Symlink(at, filepath.Join(m.dir, "sys/block", name)))
}

func (m madeSys) list(o Options) (all, chosen []inventory.Disk) {
	m.t.Helper()
	all, err := listDisks(filepath.Join(m.dir, "sys/block"), filepath.Join(m.dir, "dev"), filepath.Join(m.dir, "mountinfo"), &o)
	if err != nil {
		m.t.Fatal(err)
	}
	return all, selectDisks(all, o)
}

// holds writes what a device begins with: "sda1" the same every time, "sda1'" with
// a few places written since.
func (m madeSys) holds(name, what string) {
	m.t.Helper()
	p := make([]byte, 1<<20)
	was := strings.TrimSuffix(what, "'")
	for i := 0; i < 300; i++ { // most of it is empty
		copy(p[i*1024:], fmt.Sprintf("%s, sector %d", was, i))
	}
	if was != what {
		for i := 0; i < 100; i++ {
			copy(p[i*1024+100:], "written since")
		}
	}
	if err := os.WriteFile(filepath.Join(m.dir, "dev", name), p, 0644); err != nil {
		m.t.Fatal(err)
	}
}

// on makes the kernel's links between a device and what it lies on (a disk, or
// "disk/partition").
func (m madeSys) on(name string, lower ...string) {
	m.t.Helper()
	for _, l := range lower {
		for link, to := range map[string]string{
			filepath.Join(name, "slaves", filepath.Base(l)): l,
			filepath.Join(l, "holders", name):               name,
		} {
			link = filepath.Join(m.dir, "sys/block", link)
			if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
				m.t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(m.dir, "sys/block", to), link); err != nil {
				m.t.Fatal(err)
			}
		}
	}
}

func (m madeSys) mounts(s string) {
	m.t.Helper()
	if err := os.WriteFile(filepath.Join(m.dir, "mountinfo"), []byte(s), 0644); err != nil {
		m.t.Fatal(err)
	}
}

// A path to an NVMe disk that several controllers reach is not a second disk
// (every copy of such a machine ended with "open /dev/nvme0c0n1: no such
// file"), and neither is what a backup agent, DRBD or bcache shows of the disks
// that are listed.
func TestDisksAreWhatTheKernelSays(t *testing.T) {
	m := madeSys{t, t.TempDir()}
	m.add("sda", "pci0000:00/ata1/block", true, "size=1000", "sda1/partition=1", "sda1/size=300", "sda2/partition=2", "sda2/size=600")
	m.add("sdb", "pci0000:00/ata2/block", true, "size=2000")
	m.add("cciss!c0d0", "pci0000:00/cciss0/block", true, "size=3000")
	m.add("nvme0n1", "virtual/nvme-subsystem/nvme-subsys0", true)
	m.add("nvme0c0n1", "pci0000:00/nvme/nvme0", true, "hidden=1")
	m.add("nvme1n1", "pci0000:00/nvme/nvme1", true, "hidden=0", "size=4000")
	m.add("nvme2n1", "virtual/nvme-subsystem/nvme-subsys2", false) // older kernels: no link
	m.add("dm-0", "virtual/block", false, "size=500")
	for _, v := range []string{"loop0", "ram0", "zram0", "md0", "nbd0", "zd0"} {
		m.add(v, "virtual/block", false, "size=777")
	}
	m.on("dm-0", "sda/sda2")
	// Views: by the kernel's links, or a snapshot as large as what it shows.
	m.add("bcache0", "virtual/block", false, "dev=251:0", "size=1984")
	m.on("bcache0", "sdb", "nvme1n1")
	m.add("drbd0", "virtual/block", false, "dev=147:0", "size=490")
	m.on("drbd0", "dm-0")
	m.add("blksnap-image_259:0", "virtual/block", false, "size=300")
	m.add("veeamimage0", "virtual/block", false, "size=500")
	m.add("datto0", "virtual/block", false, "size=1000")
	// No views: a volume of storage over the network, one of those with a
	// disk's size but in use, DRBD on a kernel that makes no links, and a
	// cache on a disk that is not copied.
	m.add("scinia", "virtual/block", false, "size=777") // as large as a loop device, which is not copied
	m.add("scinib", "virtual/block", false, "size=2000", "dev=252:16")
	m.add("scinic", "virtual/block", false, "size=2000")
	m.add("drbd1", "virtual/block", false, "size=2990")
	m.add("bcache1", "virtual/block", false, "size=770")
	m.on("bcache1", "nbd0")
	m.add("dm-1", "virtual/block", false, "size=1990")
	m.on("dm-1", "scinic")
	// Not mounted and as large as a partition, but with data of its own: a volume
	// that a database uses as it is.
	m.add("scinid", "virtual/block", false, "size=300")
	m.add("scinie", "virtual/block", false, "size=1000") // empty, as sda is not
	for name, what := range map[string]string{"sda": "sda", "sda1": "sda1", "dm-0": "dm-0", "blksnap-image_259:0": "sda1'",
		"veeamimage0": "dm-0", "datto0": "sda'", "scinid": "+DATA", "sdb": "sdb", "scinib": "sdb", "scinic": "scinic"} {
		m.holds(name, what)
	}
	if err := os.WriteFile(filepath.Join(m.dir, "dev/scinie"), make([]byte, 1<<20), 0644); err != nil {
		t.Fatal(err)
	}
	m.mounts("31 22 252:16 / /srv rw - xfs /dev/scinib rw\n32 22 251:0 / /srv/our\\040files rw - xfs /dev/bcache0 rw\n")
	all, chosen := m.list(Options{})
	if got := names(chosen); got != "bcache1, cciss/c0d0, drbd1, nvme0n1, nvme1n1, nvme2n1, sda, sdb, scinia, scinib, scinic, scinid, scinie" {
		t.Errorf("the machine's disks are %s", got)
	}
	// What is left out is named, with why.
	why := map[string]string{}
	for _, d := range all {
		why[d.Name] = d.View
	}
	for name, want := range map[string]string{
		"bcache0":             "it lies on nvme1n1, sdb and arrives with it",
		"drbd0":               "it lies on sda and arrives with it",
		"blksnap-image_259:0": "a backup's snapshot of sda1",
		"veeamimage0":         "a backup's snapshot of dm-0",
		"datto0":              "a backup's snapshot of sda,",
	} {
		if !strings.HasPrefix(why[name], name+" (") || !strings.Contains(why[name], want) {
			t.Errorf("%s: %q, want %q", name, why[name], want)
		}
	}
	if !strings.Contains(why["bcache0"], "holds /srv/our files)") {
		t.Errorf("bcache0: %q does not say where it is mounted", why["bcache0"])
	}
	// Named, one is read as before; so is one that the earlier copies of a
	// migration read, or every later disk would move up on the new VM.
	if _, chosen = m.list(Options{Disks: []string{"sda", "/dev/drbd0"}}); names(chosen) != "drbd0, sda" {
		t.Errorf("sda and drbd0 were named, chosen are %s", names(chosen))
	}
	if _, chosen = m.list(Options{ReadBefore: []string{"sda", "drbd0"}}); !strings.Contains(names(chosen), "drbd0, ") || strings.Contains(names(chosen), "bcache0") {
		t.Errorf("the earlier copies read drbd0, chosen are %s", names(chosen))
	}
}

// A disk that is reached over several paths is one disk, the one that the
// system's multipath service makes of them. Until 2026-12-24 every path was
// listed as a disk, and that one was not.
func TestADiskWithSeveralPathsIsOneDisk(t *testing.T) {
	m := madeSys{t, t.TempDir()}
	was := sysBlock
	sysBlock = filepath.Join(m.dir, "sys/block")
	defer func() { sysBlock = was }()
	const counted = "stat=9 0 72 1 5 0 %d 1 0 1 1 0 0 0 0 0 0"
	for i, p := range []string{"sda", "sdb", "sdc", "sdd"} {
		m.add(p, "pci0000:00/rport-"+p+"/block", true, "size=8000", "device/vendor=DELL    ", "device/model=ME4084", fmt.Sprintf(counted, 40+i))
	}
	m.add("sde", "pci0000:00/ata1/block", true, "size=1000")
	m.add("dm-0", "virtual/block", false, "size=8000", "dm/name=mpatha", "dm/uuid=mpath-3600a", "queue/iostats=0")
	m.on("dm-0", "sda", "sdb", "sdc", "sdd")
	m.add("dm-1", "virtual/block", false, "size=1000", "dm/name=mpathap1", "dm/uuid=part1-mpath-3600a")
	m.on("dm-1", "dm-0")
	m.add("dm-2", "virtual/block", false, "size=6000", "dm/name=mpathap2", "dm/uuid=part2-mpath-3600a")
	m.on("dm-2", "dm-0")
	m.add("dm-3", "virtual/block", false, "size=5500", "dm/name=vg-root", "dm/uuid=LVM-x")
	m.on("dm-3", "dm-2")
	m.add("dm-9", "virtual/block", false, "size=5500", "dm/name=vg-home", "dm/uuid=LVM-y")
	m.on("dm-9", "dm-2")
	m.add("datto0", "virtual/block", false, "size=5500") // a backup's snapshot of one of the two volumes
	m.holds("dm-3", "root")
	m.holds("dm-9", "home")
	m.holds("datto0", "root'")
	// Another one, which is called by its number, and one that has lost its paths.
	m.add("nvme0n1", "pci0000:00/nvme0", true, "size=700")
	m.add("dm-4", "virtual/block", false, "size=700", "dm/name=3600b0", "dm/uuid=mpath-3600b0")
	m.on("dm-4", "nvme0n1")
	m.add("dm-5", "virtual/block", false, "size=700", "dm/name=3600b0-part3", "dm/uuid=part3-mpath-3600b0")
	m.on("dm-5", "dm-4")
	m.add("dm-6", "virtual/block", false, "size=900", "dm/name=mpathz", "dm/uuid=mpath-3600z")

	all, chosen := m.list(Options{})
	if got := names(chosen); got != "mapper/3600b0, sde, mapper/mpatha" {
		t.Fatalf("the machine's disks are %s", got)
	}
	d := chosen[2]
	if d.Path != filepath.Join(m.dir, "dev/mapper/mpatha") || d.Model != "DELL ME4084" || d.Bus != "scsi" || chosen[0].Bus != "nvme" || d.Size != 8000*512 {
		t.Errorf("listed as %+v", d)
	}
	if names(all) != "datto0, mapper/3600b0, sde, mapper/mpatha" || !strings.Contains(all[0].View, "snapshot of dm-3") {
		t.Errorf("listed are %s; %q", names(all), all[0].View)
	}
	// Its writes are recorded where the system writes: on the device itself.
	if n := trackedAs(d); n != "dm-0" {
		t.Errorf("tracked as %s", n)
	}
	// It and its partitions, by the names that the cutover makes of the disk's.
	parts := fmt.Sprint(mpathParts(sysBlock, chosen))
	if parts != "map[dm-0:mapper/mpatha dm-1:mpatha1 dm-2:mpatha2 dm-4:mapper/3600b0 dm-5:3600b0p3]" {
		t.Errorf("partitions: %s", parts)
	}
	// Whether anything was written is what the paths have counted together.
	one := diskState(sysBlock, d)
	if one == "" || diskState(sysBlock, d) != one {
		t.Errorf("state %q, then %q", one, diskState(sysBlock, d))
	}
	stat := filepath.Join(sysBlock, "sdc/stat")
	if err := os.WriteFile(stat, []byte(strings.TrimPrefix(fmt.Sprintf(counted, 50), "stat=")), 0644); err != nil {
		t.Fatal(err)
	}
	if two := diskState(sysBlock, d); two == "" || two == one {
		t.Errorf("written over the third path: state %q, before %q", two, one)
	}
	if err := os.Remove(stat); err != nil {
		t.Fatal(err)
	}
	if st := diskState(sysBlock, d); st != "" {
		t.Errorf("one path does not count: state %q", st)
	}

	// Who names a path means the paths: --disk, --exclude, and a migration
	// whose earlier copies read one, whose disks all keep their place.
	for want, o := range map[string]Options{
		"sdb":                                    {Disks: []string{"/dev/sdb"}},
		"mapper/3600b0, sda, sdc, sdd, sde":      {Exclude: []string{"sdb"}},
		"mapper/3600b0, sda, sdb, sdc, sdd, sde": {ReadBefore: []string{"sda", "sde"}},
		"mapper/mpatha":                          {Disks: []string{"mapper/mpatha"}},
		"mapper/3600b0, sde, mapper/mpatha":      {ReadBefore: []string{"sde", "mapper/mpatha"}},
	} {
		if _, chosen := m.list(o); names(chosen) != want {
			t.Errorf("%+v: chosen are %s, want %s", o, names(chosen), want)
		}
	}
}

// A snapshot of a Btrfs file system: its superblock is written anew all the time
// and nothing else lies in the first MiB. A file system of its own has its own id.
func TestTheBeginningOfABtrfs(t *testing.T) {
	m := madeSys{t, t.TempDir()}
	if err := os.MkdirAll(filepath.Join(m.dir, "dev"), 0755); err != nil {
		t.Fatal(err)
	}
	write := func(name, id, generation string) string {
		p := make([]byte, 1<<20)
		copy(p[0x10000:], generation)
		copy(p[0x10020:], id)
		copy(p[0x10040:], "_BHRfS_M"+generation)
		at := filepath.Join(m.dir, "dev", name)
		if err := os.WriteFile(at, p, 0644); err != nil {
			t.Fatal(err)
		}
		return at
	}
	of, snap, other := write("sda2", "0123456789abcdef", "8"), write("snap", "0123456789abcdef", "7"), write("sdb", "fedcba9876543210", "8")
	if !sameStart(snap, of) || sameStart(other, of) || sameStart(filepath.Join(m.dir, "dev/none"), of) {
		t.Errorf("a snapshot %v, another one %v, one that cannot be read %v", sameStart(snap, of), sameStart(other, of), sameStart(filepath.Join(m.dir, "dev/none"), of))
	}
}

// A file system on a disk that nobody copies is not waited for, however much a
// backup has written there. In doubt it is.
func TestBesidesTheDisksOfTheCopy(t *testing.T) {
	m := madeSys{t, t.TempDir()}
	m.add("sda", "pci/ata1/block", true, "sda1/partition=1", "sda2/partition=2")
	m.add("sdb", "pci/ata2/block", true, "sdb1/partition=1")
	m.add("sdc", "pci/ata3/block", true)
	m.add("sdd", "pci/ata4/block", true)
	for _, v := range []string{"dm-0", "dm-1", "dm-2", "dm-3", "md0", "loop0", "scinia"} {
		m.add(v, "virtual/block", false)
	}
	m.on("dm-0", "sdb/sdb1")        // a volume on the disk that is not copied
	m.on("dm-1", "sdb/sdb1", "sdc") // one that reaches onto a copied one
	m.on("md0", "sdb", "sdd")
	m.on("dm-2", "md0") // a volume on a RAID set of two that are not
	m.on("dm-3", "sdc")
	m.on("loop0", "sdb") // (the kernel does not say it of a loop device)
	sys := filepath.Join(m.dir, "sys")
	if err := os.Remove(filepath.Join(sys, "block/loop0/slaves/sdb")); err != nil {
		t.Fatal(err)
	}
	m.add("dm-4", "virtual/block", false, "dm/name=mpatha") // a disk with several paths
	m.on("dm-4", "sdd")
	if err := os.MkdirAll(filepath.Join(sys, "dev/block"), 0755); err != nil {
		t.Fatal(err)
	}
	dev := map[string]string{"8:1": "sda/sda1", "8:17": "sdb/sdb1", "8:16": "sdb", "253:0": "dm-0", "253:1": "dm-1", "253:2": "dm-2", "253:3": "dm-3", "253:4": "dm-4", "7:0": "loop0", "252:0": "scinia"}
	for n, at := range dev {
		if err := os.Symlink(filepath.Join(sys, "block", at), filepath.Join(sys, "dev/block", n)); err != nil {
			t.Fatal(err)
		}
	}
	of := func(names ...string) string {
		var l []transfer.SourceDisk
		for _, n := range names {
			l = append(l, &transfer.FileDisk{DiskInfo: inventory.Disk{Name: n, Path: "/dev/" + n}})
		}
		not := besides(filepath.Join(sys, "block"), l)
		var out []string
		for n, at := range dev {
			if not(n) {
				out = append(out, at)
			}
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}
	if got := of("sda", "sdc"); got != "dm-0 dm-2 dm-4 sdb sdb/sdb1" {
		t.Errorf("sda and sdc are copied, besides them: %s", got)
	}
	was := sysBlock
	sysBlock = filepath.Join(sys, "block")
	defer func() { sysBlock = was }()
	if got := of("sda", "mapper/mpatha"); got != "dm-0 dm-1 dm-3 sdb sdb/sdb1" {
		t.Errorf("a disk with several paths is copied, besides it: %s", got)
	}
	if got := of("sda", "gone"); got != "" {
		t.Errorf("one of the copy's disks is not found: %s", got)
	}
	if besides(sysBlock, nil)("9:9") {
		t.Error("a device that is not there")
	}
}
