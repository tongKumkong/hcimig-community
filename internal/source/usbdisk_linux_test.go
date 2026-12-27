//go:build linux

package source

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const usbAt = "pci0000:00/0000:00:14.0/usb2/2-1/2-1:1.0/host6/target6:0:0/6:0:0:0/block"

// A disk is known to be on USB by where it is plugged in: one in a case says
// "removable 0" as a built-in one does.
func TestALinuxKnowsItsDisksOnUSB(t *testing.T) {
	m := madeSys{t, t.TempDir()}
	m.add("nvme0n1", "pci0000:00/0000:00:1d.0/nvme/nvme0", true, "removable=0")
	m.add("sda", usbAt, true, "removable=0", "size=2000", "sda1/partition=1")
	m.add("sdb", "pci0000:00/0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0/block", true, "removable=0", "size=3000")
	m.add("sdc", strings.Replace(usbAt, "2-1/2-1:1.0/host6", "2-2/2-2:1.0/host7", 1), true, "removable=1", "size=4000")
	all, _ := m.list(Options{})
	var bus []string
	for _, d := range all {
		bus = append(bus, d.Name+" "+d.Bus)
	}
	if got, want := strings.Join(bus, ", "), "nvme0n1 nvme, sda usb, sdb scsi, sdc usb"; got != want {
		t.Errorf("the disks: %s, want %s", got, want)
	}
	o := Options{}
	asideUSB(all, map[string]bool{"nvme0n1": true}, joined(filepath.Join(m.dir, "sys/block"), all), &o)
	if got, want := saidDisks(apart(selectDisks(all, o), &o)), "nvme0n1 sdb | sda@1 sdc@2"; got != want {
		t.Errorf("a copy reads: %q, want %q", got, want)
	}
}

// Disks of which the system has made one thing are not taken apart: without the
// one on USB the volume group, the RAID set or the Btrfs would lack a part.
func TestDisksThatTheSystemJoined(t *testing.T) {
	m := madeSys{t, t.TempDir()}
	for i, n := range []string{"sda", "sdb", "sdc", "sdd", "sde", "sdf", "sdg", "sdh"} {
		m.add(n, fmt.Sprintf("pci0000:00/ata%d/block", i), true, n+"1/partition=1", n+"2/partition=2")
	}
	m.add("sdi", usbAt, true)
	const vg, other = "LVM-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "LVM-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	// One volume on each of two disks: the group is what joins them.
	m.add("dm-0", "virtual/block", false, "dm/uuid="+vg+"1111")
	m.on("dm-0", "sda/sda2")
	m.add("dm-1", "virtual/block", false, "dm/uuid="+vg+"2222")
	m.on("dm-1", "sdb/sdb1")
	m.add("dm-2", "virtual/block", false, "dm/uuid="+other+"1111")
	m.on("dm-2", "sdc/sdc1")
	// A volume of a RAID set of two disks, and another file system beside it.
	m.add("md0", "virtual/block", false)
	m.on("md0", "sdd", "sde/sde1")
	m.add("dm-3", "virtual/block", false, "dm/uuid=CRYPT-LUKS2-cccc")
	m.on("dm-3", "md0")
	for i, p := range []string{"sdf/sdf1", "sdg", "sdh/sdh2"} {
		fs := []string{"one", "one", "two"}[i]
		l := filepath.Join(m.dir, "sys/fs/btrfs", fs, "devices", filepath.Base(p))
		if err := os.MkdirAll(filepath.Dir(l), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(m.dir, "sys/block", p), l); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := m.list(Options{})
	seen := map[string]bool{}
	var got []string
	for _, s := range joined(filepath.Join(m.dir, "sys/block"), all) {
		sort.Strings(s)
		if one := strings.Join(s, "+"); !seen[one] {
			seen[one] = true
			got = append(got, one)
		}
	}
	sort.Strings(got)
	if want := "sda+sdb sdd+sde sdf+sdg"; strings.Join(got, " ") != want {
		t.Errorf("joined: %v, want %s", got, want)
	}
}

// In the boot image no volume group is put together, and /sys knows of none: what
// the disks say of themselves. A backup of the machine's disk says the same as the
// disk, and is no part of its volume group.
func TestAVolumeGroupThatReachesOntoUSB(t *testing.T) {
	const usb2 = "pci0000:00/0000:00:14.0/usb2/2-2/2-2:1.0/host7/target7:0:0/7:0:0:0/block"
	// lvm writes a disk of which the part from start on belongs to a volume group.
	lvm := func(m madeSys, name string, start int, group, id string) {
		b := make([]byte, 3<<20)
		num := func(at int, vals ...uint64) {
			for i, v := range vals {
				binary.LittleEndian.PutUint64(b[start+at+8*i:], v)
			}
		}
		if start > 0 {
			b[446+4], b[510], b[511] = 0x8e, 0x55, 0xaa
			binary.LittleEndian.PutUint32(b[446+8:], uint32(start/512))
		}
		copy(b[start+512:], "LABELONE")
		b[start+512+20] = 32 // where its header begins
		copy(b[start+512+24:], "LVM2 001"+id)
		num(512+32+40, 1<<20, 0, 0, 0, 4096, 1044480) // the data, the descriptions
		copy(b[start+4096+4:], " LVM2 x[5A%r0N*>\x01")
		num(4096+24, 4096, 1044480, 1536, 900)
		copy(b[start+4096+512:], "vg-old {\nid = \"not in use any more\"\n")
		copy(b[start+4096+1536:], "vg-files {\nid = \""+group+"\"\nseqno = 2\n\nphysical_volumes {\n\npv0 {\nid = \"another\"\n")
		if err := os.WriteFile(filepath.Join(m.dir, "dev", name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const one, two = "2wPAQU-x4Qa-SmLq-D9L4-fTHl-kNh5-aaaaaa", "Zz1abc-x4Qa-SmLq-D9L4-fTHl-kNh5-bbbbbb"
	pv := func(c string) string { return strings.Repeat(c, 32) }
	for _, c := range []struct {
		what     string
		sda, sdc [2]string // both on USB: volume group and part
		want     string
	}{
		{"its volume group reaches onto one", [2]string{one, pv("b")}, [2]string{two, pv("c")}, "sda sdb | sdc@2"},
		{"a backup of its disk", [2]string{one, pv("a")}, [2]string{two, pv("c")}, "sdb | sda@1 sdc@1"},
		{"a backup, and a volume group that reaches onto the other", [2]string{one, pv("a")}, [2]string{one, pv("d")}, "sdb sdc | sda@1"},
	} {
		m := madeSys{t, t.TempDir()}
		m.add("sda", usbAt, true)
		m.add("sdb", "pci0000:00/0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0/block", true)
		m.add("sdc", usb2, true)
		lvm(m, "sda", 0, c.sda[0], c.sda[1])
		lvm(m, "sdb", 1<<20, one, pv("a"))
		lvm(m, "sdc", 1<<20, c.sdc[0], c.sdc[1])
		all, _ := m.list(Options{})
		o := Options{}
		asideUSB(all, nil, joined(filepath.Join(m.dir, "sys/block"), all), &o)
		if got := saidDisks(apart(selectDisks(all, o), &o)); got != c.want {
			t.Errorf("%s: a copy reads %q, want %q", c.what, got, c.want)
		}
	}
}

// Where a folder lies is read off the list of mounts.
func TestWhereAFolderLies(t *testing.T) {
	const info = `25 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw
47 25 8:17 / /mnt/usb rw,relatime shared:2 - fuseblk /dev/sdb1 rw,user_id=0
48 25 0:45 /data /mnt/my\040disk rw,relatime - btrfs /dev/sdc1 rw,subvol=/data
49 25 0:46 / /mnt/usb/net rw,relatime shared:3 master:4 - nfs4 nas:/export rw
50 25 8:33 / /mnt/two rw - ext4 /dev/sdd1 rw
51 50 8:49 / /mnt/two rw - ext4 /dev/sde1 rw
a line of another kind`
	for path, want := range map[string]string{"/mnt/usb/scan": "/dev/sdb1", "/mnt/usb/": "/dev/sdb1", "/mnt/usb2": "/dev/sda2", "/mnt/my disk/x": "/dev/sdc1",
		"/mnt/usb/net/x": "nas:/export", "/mnt/two/x": "/dev/sde1", "/": "/dev/sda2", "scan": ""} {
		if got := mountOf(info, path); got != want {
			t.Errorf("%s lies on %q, want %q", path, got, want)
		}
	}
}
