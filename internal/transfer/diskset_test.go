package transfer

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

func disksOf(names ...string) []inventory.Disk {
	var out []inventory.Disk
	for i, n := range names {
		size := int64(100) << 30
		if i == 0 {
			size = 50 << 30
		}
		out = append(out, inventory.Disk{Index: i, Name: n, Size: size})
	}
	return out
}

// The confirmed case: a VM with a boot disk and two data disks of one size;
// after the first copy the first data disk is removed. The second data disk
// would go to the removed one's place and its own old copy would stay.
func TestARemovedDiskStopsTheCopy(t *testing.T) {
	first := DiskRefs(disksOf("Hard disk 1", "Hard disk 2", "Hard disk 3"))
	err := CheckDiskSet(first, disksOf("Hard disk 1", "Hard disk 3"), true)
	if err == nil {
		t.Fatal("a copy with one disk fewer than the earlier copies must be refused")
	}
	for _, w := range []string{DiskSetChanged, "gone: Hard disk 2", "Nothing was copied this time", "put it back", "add the machine again"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("the reason must say %q:\n%v", w, err)
		}
	}
	// Without durable names the number alone decides.
	if err := CheckDiskSet(DiskRefs(disksOf("sda", "sdb", "sdc")), disksOf("sda", "sdb"), false); err == nil || !strings.Contains(err.Error(), "there were 3, there are 2 now") {
		t.Fatalf("fewer disks, names not held to: %v", err)
	}
}

func TestDiskSetThatMayGoOn(t *testing.T) {
	first := DiskRefs(disksOf("Hard disk 1", "Hard disk 2", "Hard disk 3"))
	// The same disks; the reader may hand them over in another order.
	if err := CheckDiskSet(first, disksOf("Hard disk 3", "Hard disk 1", "Hard disk 2"), true); err != nil {
		t.Fatalf("the same disks in another order: %v", err)
	}
	// Nothing known of earlier copies: nothing to hold to.
	if err := CheckDiskSet(nil, disksOf("a"), true); err != nil {
		t.Fatal(err)
	}
	// A system that found its disks in another order after a restart (sda
	// and sdb changed names): not refused, the copy compares both in full.
	if err := CheckDiskSet(DiskRefs(disksOf("sda", "sdb")), disksOf("sdb", "sda"), false); err != nil {
		t.Fatal(err)
	}
	if err := CheckDiskSet(DiskRefs(disksOf("sda", "sdb")), disksOf("vda", "vdb"), false); err != nil {
		t.Fatalf("other names where names are not held to: %v", err)
	}
}

func TestAnAddedOrSwappedDiskStopsTheCopy(t *testing.T) {
	first := DiskRefs(disksOf("Hard disk 1", "Hard disk 2"))
	if err := CheckDiskSet(first, disksOf("Hard disk 1", "Hard disk 2", "Hard disk 3"), true); err == nil || !strings.Contains(err.Error(), "new: Hard disk 3") {
		t.Fatalf("an added disk: %v", err)
	}
	// One removed, another added: the number is the same, the disks are not.
	if err := CheckDiskSet(first, disksOf("Hard disk 1", "Hard disk 3"), true); err == nil || !strings.Contains(err.Error(), "gone: Hard disk 2") || !strings.Contains(err.Error(), "new: Hard disk 3") {
		t.Fatalf("a swapped disk: %v", err)
	}
}

// End to end, with real copies: boot disk, data A, data B (A and B of one
// size). After the first copy A is removed on the source. Held to the first
// copy's set, the second copy sends nothing and the new VM's disks stay as
// they were; without it (as every copy ran before) B is written over A's
// copy and B's own old copy stays as a third disk.
func TestSendRefusesWhenADiskWasRemoved(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	boot := mkImage(t, dir, "boot.img", 3<<20, 1)
	a := mkImage(t, dir, "a.img", 2<<20, 2)
	b := mkImage(t, dir, "b.img", 2<<20, 3)
	var tg []TargetDisk
	var paths []string
	for i, size := range []int64{3 << 20, 2 << 20, 2 << 20} {
		p := filepath.Join(dir, "t"+string(rune('0'+i))+".img")
		d, err := OpenImageTarget(p, size)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		tg, paths = append(tg, d), append(paths, p)
	}
	r := &Receiver{Disks: tg}
	res, _ := runPass(t, r, []string{boot, a, b}, SendOptions{BlockSize: bs})
	if len(res.Sent) != 3 || res.Sent[1].Size != 2<<20 || res.Sent[0].Name == "" {
		t.Fatalf("a pass says which disks it read: %+v", res.Sent)
	}
	same(t, a, paths[1], 2<<20)
	same(t, b, paths[2], 2<<20)

	// The second copy: A is gone. Held to the first copy's set.
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
	var disks []SourceDisk
	for i, p := range []string{boot, b} {
		d, err := OpenImage(p, i)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		disks = append(disks, d)
	}
	_, err = Send(snd, &inventory.Machine{Hostname: "test", Platform: "image", OS: "test", Firmware: "bios"}, disks, SendOptions{BlockSize: bs, Expect: res.Sent})
	snd.Close()
	<-done
	if err == nil || !strings.Contains(err.Error(), DiskSetChanged) || !strings.Contains(err.Error(), "there were 3, there are 2 now") {
		t.Fatalf("the copy must be refused: %v", err)
	}
	same(t, a, paths[1], 2<<20) // nothing was written over A's copy
	same(t, b, paths[2], 2<<20)

	// What happened before (and still does for a job with no earlier good
	// copy on record): B lands on A's place, the old copy of B stays.
	runPass(t, r, []string{boot, b}, SendOptions{BlockSize: bs})
	same(t, b, paths[1], 2<<20)
	same(t, b, paths[2], 2<<20)
}

// H3 (the lab, 2026-12-11, read in the code): another VHDX put at the same
// controller place of a Hyper-V VM has the same name, size and number. The
// disk's own identity is held to; the refusal names it earlier and now.
func TestAnotherDiskInTheSamePlaceStopsTheCopy(t *testing.T) {
	with := func(ids ...string) []inventory.Disk {
		ds := disksOf("Hard disk SCSI 0:0", "Hard disk SCSI 0:1")
		for i := range ds {
			ds[i].Ident = ids[i]
		}
		return ds
	}
	first := DiskRefs(with("disk id aaaa", "disk id bbbb"))
	err := CheckDiskSet(first, with("disk id aaaa", "disk id cccc"), true)
	if err == nil || !strings.Contains(err.Error(), "another disk in the same place: Hard disk SCSI 0:1 was disk id bbbb, is disk id cccc now") || !strings.Contains(err.Error(), DiskSetChanged) {
		t.Fatalf("a swapped VHDX: %v", err)
	}
	// The same disks in another order, and an identity one side does not
	// know (a set kept before identities were): not refused.
	ds := with("disk id bbbb", "disk id aaaa")
	ds[0].Name, ds[1].Name = "Hard disk SCSI 0:1", "Hard disk SCSI 0:0"
	if err := CheckDiskSet(first, ds, true); err != nil {
		t.Fatalf("the same disks in another order: %v", err)
	}
	if err := CheckDiskSet(DiskRefs(disksOf("Hard disk SCSI 0:0", "Hard disk SCSI 0:1")), with("disk id aaaa", "disk id cccc"), true); err != nil {
		t.Fatalf("no identity kept earlier: %v", err)
	}
	// Names not held to (Nutanix): place by place.
	nx := func(ids ...string) []inventory.Disk {
		ds := disksOf("scsi.0", "scsi.1")
		for i := range ds {
			ds[i].Ident = ids[i]
		}
		return ds
	}
	if err := CheckDiskSet(DiskRefs(nx("u1", "u2")), nx("u1", "u3"), false); err == nil || !strings.Contains(err.Error(), "scsi.1 was u2, is u3 now") {
		t.Fatalf("Nutanix, another vmdisk: %v", err)
	}
}

// Each disk goes to its place, or, where one does not fit there, the largest to the
// largest. A disk that grew beyond what is left for it is named, with what can be done.
func TestWhereEachDiskGoes(t *testing.T) {
	for _, c := range []struct {
		name       string
		need, have []int64
		to         string
		bySize     bool
		none       int
	}{
		{"each in its place", []int64{40, 100}, []int64{40, 120, 5}, "[0 1]", false, -1},
		{"by their size", []int64{100, 40}, []int64{40, 120}, "[1 0]", true, -1},
		{"one grew", []int64{40, 130}, []int64{40, 120}, "[]", true, 1},
		{"the smaller one grew", []int64{50, 100}, []int64{40, 100}, "[]", true, 0},
	} {
		if to, bySize, none := PlaceDisks(c.need, c.have); fmt.Sprint(to) != c.to || bySize != c.bySize || none != c.none {
			t.Errorf("%s: %v, by size %v, none for %d", c.name, to, bySize, none)
		}
	}
	size := func(sizes ...int64) (l []inventory.Disk) {
		for i, n := range sizes {
			l = append(l, inventory.Disk{Name: fmt.Sprintf("sd%c", 'a'+i), Size: n})
		}
		return l
	}
	have := []TargetDisk{&memTarget{name: "/dev/vda", data: make([]byte, 10)}}
	_, _, grew := mapDisks(size(20), have)
	_, _, more := mapDisks(size(5, 5), have)
	for _, c := range []struct {
		err  error
		says string // "": nothing, or the refusal says it itself
	}{
		{grew, "make its disk for it at least as large"}, {more, "Take that disk away again"},
		{fmt.Errorf("%v. %s", more, NotOnUSB([]DiskRef{{Name: "sdb", Size: 1 << 30}})), ""},
		{errors.New(OtherSectors + ": source disk sda has sectors of 4096 bytes"), ""}, {errors.New("connection reset by peer"), ""},
	} {
		if how := DiskAdvice(c.err); (how == "") != (c.says == "") || !strings.Contains(how, c.says) {
			t.Errorf("%v: %q", c.err, how)
		}
	}
}
