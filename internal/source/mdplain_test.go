//go:build linux

package source

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// plainTree: a /sys tree like the lab's CentOS 6.6 with md RAID: vda is
// the system disk; md1 (raid1) on vdb1+vdc1, md5 (raid5) on vdb2+vdc2+vdd2,
// md9 (raid1, old superblock) on vdc3+vdd1. extra adds to it.
func plainTree(t *testing.T, extra func(w func(p, s string), set func(name, level, want, state, meta string, sectors int, members ...string), part func(disk, name string, start, sectors int))) string {
	t.Helper()
	sys := t.TempDir()
	w := func(p, s string) {
		p = filepath.Join(sys, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	itoa := fmtInt
	part := func(disk, name string, start, sectors int) {
		w("block/"+disk+"/"+name+"/partition", "1")
		w("block/"+disk+"/"+name+"/start", itoa(start))
		w("block/"+disk+"/"+name+"/size", itoa(sectors))
	}
	set := func(name, level, want, state, meta string, sectors int, members ...string) {
		w("block/"+name+"/size", itoa(sectors))
		w("block/"+name+"/md/level", level)
		w("block/"+name+"/md/raid_disks", want)
		w("block/"+name+"/md/degraded", "0")
		w("block/"+name+"/md/array_state", state)
		w("block/"+name+"/md/metadata_version", meta)
		for _, m := range members {
			w("block/"+name+"/slaves/"+m+"/dev", "8:1")
		}
	}
	for _, d := range []string{"vda", "vdb", "vdc", "vdd"} {
		w("block/"+d+"/size", "8388608") // 4 GiB
	}
	part("vda", "vda1", 2048, 1024000)
	part("vda", "vda2", 1026048, 7362560)
	part("vdb", "vdb1", 2048, 2097152)
	part("vdb", "vdb2", 2099200, 2097152)
	part("vdc", "vdc1", 2048, 2097152)
	part("vdc", "vdc2", 2099200, 2097152)
	part("vdc", "vdc3", 4196352, 2097152)
	part("vdd", "vdd1", 2048, 2097152)
	part("vdd", "vdd2", 2099200, 2097152)
	set("md1", "raid1", "2", "clean", "1.2", 2093056, "vdb1", "vdc1")
	set("md5", "raid5", "3", "active", "1.2", 4186112, "vdb2", "vdc2", "vdd2")
	set("md9", "raid1", "2", "clean", "0.90", 2097024, "vdc3", "vdd1")
	if extra != nil {
		extra(w, set, part)
	}
	return sys
}

func fmtInt(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func plainDisks(names ...string) []inventory.Disk {
	var out []inventory.Disk
	for _, n := range names {
		out = append(out, inventory.Disk{Name: n, Path: "/dev/" + n, Size: 4 << 30, Boot: n == "vda", Bootable: n == "vda"})
	}
	return out
}

func TestMdPlainLabLayout(t *testing.T) {
	sys := plainTree(t, nil)
	sets := mdSets(sys)
	f := mdFacts{known: true, sysUse: map[string]string{}, cmdline: "ro root=UUID=1234 rd_NO_LUKS quiet",
		uuid:  func(s mdSet) string { return "aaaaaaaa:bbbbbbbb:cccccccc:0000000" + s.Name[2:3] },
		names: func(set string) []string { return map[string][]string{"md1": {"/dev/md/data"}}[set] }}
	p := mdPlain(sys, sets, plainDisks("vda", "vdb", "vdc", "vdd"), f)
	if p == nil || len(p.Changes) != 3 || len(p.Kept) != 0 {
		t.Fatalf("plan %+v", p)
	}
	var names []string
	for _, d := range p.Disks {
		names = append(names, d.Name)
	}
	if got := strings.Join(names, ","); got != "vda,md1,md5,md9" {
		t.Fatalf("disks %s", got)
	}
	if got := strings.Join(p.Dropped, ","); got != "vdb,vdc,vdd" {
		t.Fatalf("dropped %s", got)
	}
	md1 := p.Disks[1]
	if md1.Size != 2093056*512 || md1.Path != "/dev/md1" || md1.Plain == nil || md1.Plain.Kind != "md" || md1.Plain.Dev != "/dev/md1" ||
		md1.Plain.ID != "aaaaaaaa:bbbbbbbb:cccccccc:00000001" || strings.Join(md1.Plain.Names, ",") != "/dev/md/data" ||
		strings.Join(md1.Plain.Under, ",") != "vdb,vdc" || md1.Boot || md1.Bootable {
		t.Fatalf("md1 %+v %+v", md1, md1.Plain)
	}
	if len(p.Disks[0].Blank) != 0 || !p.Disks[0].Boot {
		t.Fatalf("the system disk was changed: %+v", p.Disks[0])
	}
	c := p.Changes[0]
	if c.Set != "md RAID set md1 (raid1)" || c.Disk != "md1" || c.Size != md1.Size || strings.Join(c.From, ",") != "vdb1,vdc1" {
		t.Fatalf("change %+v", c)
	}
	for _, want := range []string{"md RAID set md1 (raid1, 2 of 2 members: vdb1, vdc1; state clean) becomes one plain disk of ", "read from /dev/md1",
		"vdb1 is not copied (nothing else is on vdb, which is left out); vdc1 is not copied (nothing else is on vdc, which is left out)",
		"mdadm.conf is commented out", "The source is only read"} {
		if !strings.Contains(c.Note, want) {
			t.Errorf("note lacks %q:\n%s", want, c.Note)
		}
	}
	if as := mdNotes(sets[:1]); c.AsIs != as[0] {
		t.Errorf("the line it takes the place of:\n%s\nwant\n%s", c.AsIs, as[0])
	}

	// The machine as a migration that turns the sets sees it.
	m := &inventory.Machine{Disks: plainDisks("vda", "vdb", "vdc", "vdd"), Notes: append([]string{"a note of something else"}, mdNotes(sets)...), Plain: p,
		Sets: []inventory.DiskSet{{Name: "md RAID set md1 (raid1)", Disks: []string{"vdb", "vdc"}}, {Name: "md RAID set md5 (raid5)", Disks: []string{"vdb", "vdc", "vdd"}}, {Name: "md RAID set md9 (raid1)", Disks: []string{"vdc", "vdd"}}}}
	pm, err := m.AsPlain(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(pm.Disks) != 4 || pm.Disks[0].Name != "vda" || pm.Disks[3].Index != 3 || len(pm.Sets) != 0 || len(m.Disks) != 4 || m.Disks[1].Name != "vdb" {
		t.Fatalf("as plain: %+v sets %+v", pm.Disks, pm.Sets)
	}
	if len(pm.Notes) != 4 || pm.Notes[0] != "a note of something else" || pm.Notes[1] != c.Note || strings.Contains(strings.Join(pm.Notes, "\n"), "put together again by the system on the new VM") {
		t.Fatalf("notes %q", pm.Notes)
	}
	// The machine's notes from another reading than the plan's, the set
	// between two of its working states meanwhile: still the same line.
	m2 := *m
	m2.Notes = nil
	for _, n := range m.Notes {
		m2.Notes = append(m2.Notes, strings.Replace(n, "state clean", "state write-pending", 1))
	}
	if strings.Join(m2.Notes, "\n") == strings.Join(m.Notes, "\n") {
		t.Fatal("the stand-in's notes name no state to change")
	}
	pm2, err := m2.AsPlain(nil)
	if err != nil || len(pm2.Notes) != 4 || strings.Contains(strings.Join(pm2.Notes, "\n"), "put together again by the system on the new VM") {
		t.Fatalf("notes read at another moment: %v %q", err, pm2.Notes)
	}
	// Only some of the plan's disks: the others' sets are not spoken of as turned.
	pm, err = m.AsPlain([]string{"vda", "MD5"})
	if err != nil || len(pm.Disks) != 2 || pm.Disks[1].Name != "md5" || len(pm.Sets) != 2 {
		t.Fatalf("a pick: %v %+v sets %+v", err, pm, pm.Sets)
	}
	if n := strings.Join(pm.Notes, "\n"); !strings.Contains(n, "md5 (raid5, 3 of 3 members: vdb2, vdc2, vdd2; state active) becomes one plain disk") || !strings.Contains(n, "md RAID set md1 (raid1, 2 of 2 members: vdb1, vdc1; state clean) is copied with its disks") {
		t.Fatalf("notes of a pick:\n%s", n)
	}
	// A disk the plan does not have: the source changed since.
	if _, err := m.AsPlain([]string{"vda", "md7"}); err == nil || !strings.Contains(err.Error(), "missing md7") || !strings.Contains(err.Error(), "vda, md1, md5, md9") {
		t.Fatalf("a disk that is gone: %v", err)
	}
	if _, err := (&inventory.Machine{Disks: plainDisks("vda")}).AsPlain(nil); err == nil {
		t.Fatal("a machine without a plan was turned")
	}
}

// A set that lies on disks on USB alone stays aside as they do, with what is shared
// from it. One that has a member on a disk of the machine's own is the machine's.
func TestAPlainSetOnUSBStaysAside(t *testing.T) {
	sys := plainTree(t, nil)
	for _, c := range []struct{ aside, disks, usb, dropped string }{
		{"", "vda md1 md5 md9", "", "vdb vdc vdd"},
		{"vdc", "vda md1 md5 md9", "", "vdb vdd"},
		{"vdb vdc", "vda md5 md9", "md1:1[Data]", "vdd"},
		{"vdb vdc vdd", "vda", "md1:1[Data] md5:1[Data] md9:1[Data]", ""},
	} {
		disks := plainDisks("vda", "vdb", "vdc", "vdd")
		for i, d := range disks {
			if strings.Contains(c.aside, d.Name) {
				disks[i].Bus, disks[i].Aside, disks[i].Shares = "usb", true, []string{"Data"}
			}
		}
		p := mdPlain(sys, mdSets(sys), disks, mdFacts{known: true, sysUse: map[string]string{}, uuid: func(s mdSet) string { return s.Name }})
		var own, usb []string
		p.Disks, p.USBDisks = apart(p.Disks, &Options{})
		for _, d := range p.Disks {
			own = append(own, d.Name)
		}
		for _, d := range p.USBDisks {
			usb = append(usb, fmt.Sprintf("%s:%d%v", d.Name, d.Index, d.Shares))
		}
		if got := [3]string{strings.Join(own, " "), strings.Join(usb, " "), strings.Join(p.Dropped, " ")}; got != [3]string{c.disks, c.usb, c.dropped} {
			t.Errorf("on USB %q: %q, want %q", c.aside, got, c)
		}
	}
}

func TestMdPlainWhatIsKept(t *testing.T) {
	sys := plainTree(t, func(w func(p, s string), set func(name, level, want, state, meta string, sectors int, members ...string), part func(disk, name string, start, sectors int)) {
		// A mirrored /boot beside a data partition and a member of a data set.
		for _, d := range []string{"sde", "sdf", "sdg"} {
			w("block/"+d+"/size", "8388608")
		}
		part("sde", "sde1", 2048, 1024000)
		part("sdf", "sdf1", 2048, 1024000)
		part("sde", "sde2", 1026048, 2097152) // a file system of its own
		part("sde", "sde3", 3123200, 2097152)
		part("sdf", "sdf3", 3123200, 2097152)
		set("md0", "raid1", "2", "clean", "1.0", 1023872, "sde1", "sdf1")
		set("md3", "raid1", "2", "clean", "1.2", 2093056, "sde3", "sdf3")
		set("md20", "raid1", "2", "inactive", "1.2", 0, "sdg")
		set("md30", "raid0", "2", "clean", "1.2", 100000, "dm-3", "dm-4")
		set("md40", "raid1", "2", "clean", "1.2", 100000, "sdz1")
		w("block/sdz/sdz1/start", "2048")
		w("block/sdz/sdz1/size", "200000")
		set("md127", "container", "2", "inactive", "external:imsm", 0, "sdg")
	})
	sets := mdSets(sys)
	f := mdFacts{known: true, sysUse: map[string]string{"md0": "it holds /boot"}, cmdline: "ro root=/dev/mapper/vg-root rd.md.uuid=11111111:22222222:33333333:44444444",
		uuid: func(s mdSet) string {
			if s.Name == "md9" {
				return "11111111-2222-2222-3333-333344444444"
			}
			return "99999999:99999999:99999999:9999999" + s.Name[len(s.Name)-1:]
		}}
	p := mdPlain(sys, sets, plainDisks("vda", "vdb", "vdc", "vdd", "sde", "sdf", "sdg"), f)
	if p == nil {
		t.Fatal("no plan")
	}
	kept := map[string]string{}
	for _, k := range p.Kept {
		kept[k.Set] = k.Why
	}
	for set, want := range map[string]string{
		"md RAID set md0 (raid1)":       "the system starts from it (it holds /boot)",
		"md RAID set md9 (raid1)":       "the kernel's command line names it (rd.md.uuid=11111111:22222222:33333333:44444444)",
		"md RAID set md20 (raid1)":      "it is not started on the source",
		"md RAID set md30 (raid0)":      "its member dm-3 is not a partition of one of this machine's disks",
		"md RAID set md40 (raid1)":      "its member sdz1 lies on sdz, which is not among the disks of this migration",
		"md RAID set md127 (container)": "a RAID of the machine's firmware",
	} {
		if !strings.Contains(kept[set], want) {
			t.Errorf("%s kept because %q, want %q", set, kept[set], want)
		}
	}
	var turned []string
	for _, c := range p.Changes {
		turned = append(turned, c.Disk)
	}
	if got := strings.Join(turned, ","); got != "md1,md3,md5" {
		t.Fatalf("turned %s; kept %+v", got, p.Kept)
	}
	// sde and sdf hold the mirrored /boot too: they are still copied, with
	// md3's members empty. vdc and vdd hold md9's members: still copied.
	by := map[string]inventory.Disk{}
	var names []string
	for _, d := range p.Disks {
		by[d.Name] = d
		names = append(names, d.Name)
	}
	if got := strings.Join(names, ","); got != "vda,vdc,vdd,sde,sdf,sdg,md1,md3,md5" {
		t.Fatalf("disks %s (dropped %v)", got, p.Dropped)
	}
	if got := strings.Join(p.Dropped, ","); got != "vdb" {
		t.Fatalf("dropped %s", got)
	}
	if b := by["sde"].Blank; len(b) != 1 || b[0].Name != "sde3" || b[0].Offset != 3123200*512 || b[0].Length != 2097152*512 || b[0].Of != "md3" {
		t.Fatalf("sde blank %+v", b)
	}
	if b := by["vdc"].Blank; len(b) != 2 || b[0].Name != "vdc1" || b[1].Name != "vdc2" || b[1].Of != "md5" {
		t.Fatalf("vdc blank %+v", b)
	}
	if n := p.Changes[1].Note; !strings.Contains(n, "sde3 arrives as an empty partition on sde; sdf3 arrives as an empty partition on sdf") {
		t.Errorf("md3's note: %s", n)
	}
	// A kernel that does not show what lies on what: nothing is turned.
	f.known = false
	if p := mdPlain(sys, sets, plainDisks("vda", "vdb", "vdc", "vdd", "sde", "sdf", "sdg"), f); p == nil || len(p.Changes) != 0 || len(p.Kept) != len(sets) ||
		!strings.Contains(p.Kept[1].Why, "does not show what its root file system lies on") {
		t.Fatalf("an old kernel: %+v", p)
	}
	// The command line names sets by UUID and this one's cannot be read.
	f.known, f.uuid = true, func(mdSet) string { return "" }
	if p := mdPlain(sys, sets, plainDisks("vda", "vdb", "vdc", "vdd"), f); len(p.Changes) != 0 || !strings.Contains(p.Kept[1].Why, "this set's UUID could not be read") {
		t.Fatalf("no UUID: %+v", p)
	}
	// Named as a device: root=/dev/md1, resume=/dev/md5p2.
	f.cmdline = "root=/dev/md1 resume=/dev/md5p2 ro"
	if p := mdPlain(sys, sets, plainDisks("vda", "vdb", "vdc", "vdd"), f); len(p.Changes) != 1 || p.Changes[0].Disk != "md9" {
		t.Fatalf("named on the command line: %+v", p)
	}
	if p := mdPlain(t.TempDir(), nil, plainDisks("vda"), f); p != nil {
		t.Fatalf("a machine without sets: %+v", p)
	}
}

func TestMdSuperUUID(t *testing.T) {
	// 1.2: the superblock 4 KiB into the member, the UUID's bytes in order.
	b := make([]byte, 1<<20)
	binary.LittleEndian.PutUint32(b[4096:], 0xa92b4efc)
	copy(b[4096+16:], []byte{0x6b, 0x8b, 0x45, 0x67, 0x32, 0x7b, 0x23, 0xc6, 0x64, 0x3c, 0x98, 0x69, 0x66, 0x33, 0x48, 0x73})
	if got := mdSuperUUID(bytes.NewReader(b), int64(len(b)), "1.2"); got != "6b8b4567:327b23c6:643c9869:66334873" {
		t.Errorf("1.2: %q", got)
	}
	if got := mdSuperUUID(bytes.NewReader(b), int64(len(b)), "1.1"); got != "" {
		t.Errorf("1.1 where there is none: %q", got)
	}
	// 0.90: 64 KiB before the end rounded down to 64 KiB, four words.
	b = make([]byte, 3<<20+12345)
	off := (len(b) &^ 65535) - 65536
	binary.LittleEndian.PutUint32(b[off:], 0xa92b4efc)
	binary.LittleEndian.PutUint32(b[off+20:], 0x6b8b4567)
	binary.LittleEndian.PutUint32(b[off+52:], 0x327b23c6)
	binary.LittleEndian.PutUint32(b[off+56:], 0x643c9869)
	binary.LittleEndian.PutUint32(b[off+60:], 0x66334873)
	if got := mdSuperUUID(bytes.NewReader(b), int64(len(b)), "0.90"); got != "6b8b4567:327b23c6:643c9869:66334873" {
		t.Errorf("0.90: %q", got)
	}
	// 1.0: at the end, 8 KiB before it rounded down to 4 KiB.
	b = make([]byte, 2<<20)
	off = (len(b)/512 - 16) &^ 7 * 512
	binary.LittleEndian.PutUint32(b[off:], 0xa92b4efc)
	copy(b[off+16:], []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	if got := mdSuperUUID(bytes.NewReader(b), int64(len(b)), "1.0"); got != "01020304:05060708:090a0b0c:0d0e0f10" {
		t.Errorf("1.0: %q", got)
	}
	if hexOnly("6B8B4567-327b-23c6:643c9869:66334873") != "6b8b4567327b23c6643c986966334873" {
		t.Error("hexOnly")
	}
}

func TestBlankPartsAndPlainState(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "disk")
	data := bytes.Repeat([]byte{0xAB}, 64<<10)
	if err := os.WriteFile(img, data, 0o600); err != nil {
		t.Fatal(err)
	}
	fh, err := os.Open(img)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	d := &localDisk{FileDisk: &transfer.FileDisk{F: fh, DiskInfo: inventory.Disk{Name: "sde", Size: 64 << 10}},
		blank: []transfer.Extent{{Offset: 8 << 10, Length: 8 << 10}, {Offset: 40 << 10, Length: 4 << 10}}}
	buf := make([]byte, 16<<10)
	if n, err := d.ReadAt(buf, 4<<10); err != nil || n != len(buf) {
		t.Fatal(n, err)
	}
	for i, c := range buf {
		at := 4<<10 + i
		want := byte(0xAB)
		if at >= 8<<10 && at < 16<<10 {
			want = 0
		}
		if c != want {
			t.Fatalf("byte %d of the disk reads %#x, want %#x", at, c, want)
		}
	}
	alloc, ok := d.Allocated()
	if !ok || len(alloc) != 3 || alloc[0] != (transfer.Extent{Offset: 0, Length: 8 << 10}) || alloc[1] != (transfer.Extent{Offset: 16 << 10, Length: 24 << 10}) || alloc[2] != (transfer.Extent{Offset: 44 << 10, Length: 20 << 10}) {
		t.Fatalf("allocated %+v %v", alloc, ok)
	}
	if _, ok := (&localDisk{FileDisk: d.FileDisk}).Allocated(); ok {
		t.Fatal("a disk without blank parts makes a statement about what holds data")
	}
	// Written areas that lie in the parts not copied (a write to a RAID
	// set shows on its members too) are not asked for again.
	wr := d.notBlank([]transfer.Extent{{Offset: 36 << 10, Length: 12 << 10}, {Offset: 0, Length: 4 << 10}, {Offset: 6 << 10, Length: 12 << 10}})
	if want := []transfer.Extent{{Offset: 0, Length: 4 << 10}, {Offset: 6 << 10, Length: 2 << 10}, {Offset: 16 << 10, Length: 2 << 10}, {Offset: 36 << 10, Length: 4 << 10}, {Offset: 44 << 10, Length: 4 << 10}}; !reflect.DeepEqual(wr, want) {
		t.Fatalf("written areas without the blank parts: %+v, want %+v", wr, want)
	}

	// The state of a set read as a plain disk: that of the disks under it.
	sys := t.TempDir()
	stat := func(disk, s string) {
		os.MkdirAll(filepath.Join(sys, disk), 0o755)
		os.WriteFile(filepath.Join(sys, disk, "stat"), []byte(s+"\n"), 0o644)
		os.WriteFile(filepath.Join(sys, disk, "size"), []byte("2048\n"), 0o644)
	}
	stat("vdb", "10 0 80 5 7 0 56 3 0 9 9")
	stat("vdc", "10 0 80 5 7 0 56 3 0 9 9")
	md := inventory.Disk{Name: "md1", Size: 1 << 20, Plain: &inventory.PlainDisk{Kind: "md", Under: []string{"vdb", "vdc"}}}
	a := diskState(sys, md)
	if a == "" || !strings.Contains(a, "|vdb|") || !strings.Contains(a, "|vdc|") {
		if readTrim("/proc/sys/kernel/random/boot_id") == "" {
			t.Skip("no boot id here")
		}
		t.Fatalf("state %q", a)
	}
	stat("vdc", "10 0 80 5 8 0 64 3 0 9 9") // one more write on a member
	if b := diskState(sys, md); b == "" || b == a {
		t.Fatalf("a write to a member left the state as it was: %q", b)
	}
	stat("vdc", "10 0 80 5 8 0 64 3 1 9 9") // a write on its way
	if b := diskState(sys, md); b != "" {
		t.Fatalf("a write on its way, and a state all the same: %q", b)
	}
	if b := diskState(sys, inventory.Disk{Name: "md2", Size: 1, Plain: &inventory.PlainDisk{Kind: "md"}}); b != "" {
		t.Fatalf("no disks under it, and a state: %q", b)
	}
}

// The record of what was written is asked for the device a disk is read
// from. A RAID set that the system numbers otherwise than at set-up keeps
// the migration's name and is read from where the system has it now.
func TestWritesAreTrackedOnTheDeviceThatIsRead(t *testing.T) {
	for _, c := range []struct {
		d    inventory.Disk
		want string
	}{
		{inventory.Disk{Name: "sda", Path: "/dev/sda"}, "sda"},
		{inventory.Disk{Name: "cciss/c0d0", Path: "/dev/cciss/c0d0"}, "cciss/c0d0"},
		{inventory.Disk{Name: "md127", Path: "/dev/md127", Plain: &inventory.PlainDisk{Kind: "md", Dev: "/dev/md127"}}, "md127"},
		// Renumbered: the migration's md127 is the system's md126 now.
		{inventory.Disk{Name: "md127", Path: "/dev/md126", Plain: &inventory.PlainDisk{Kind: "md", Dev: "/dev/md126"}}, "md126"},
		{inventory.Disk{Name: "md127", Path: "/dev/md127", Plain: &inventory.PlainDisk{Kind: "md"}}, "md127"},
	} {
		if got := trackedAs(c.d); got != c.want {
			t.Errorf("%s read from %s: tracked as %q, want %q", c.d.Name, c.d.Path, got, c.want)
		}
	}
}
