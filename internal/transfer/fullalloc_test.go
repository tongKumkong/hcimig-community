package transfer

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"hcimig/internal/inventory"
)

// fullAllocDisk keeps a record of what changed and, like the Nutanix
// reader, says which areas hold data only when asked for a pass that reads
// the whole disk.
type fullAllocDisk struct {
	*trackDisk
	ext        []Extent
	fullAsked  int
	plainAsked int
}

func (d *fullAllocDisk) Allocated() ([]Extent, bool) { d.plainAsked++; return nil, false }
func (d *fullAllocDisk) AllocatedForFull() ([]Extent, bool) {
	d.fullAsked++
	return d.ext, true
}

// Seen at a site (2026-12-09): the compare of the whole disk before a
// cutover read all 200 GiB of a disk of which 46 held data, because the
// reader gives its list of data areas only to a pass that does not know
// what changed. A pass that knows and reads everything all the same now
// asks for the list: the never-written areas are not read but for the
// check reads, and what the record missed is still counted.
func TestCompareEverythingSkipsNeverWritten(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 64 << 20 // 1024 blocks
	const blocks = size / bs
	src := filepath.Join(dir, "s.img")
	data := make([]byte, size)
	copy(data[8<<20:], bytes.Repeat([]byte("data"), 1<<20)) // 4 MiB = 64 blocks hold data
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	ext := []Extent{{Offset: 8 << 20, Length: 4 << 20}}
	open := func(token string, written map[string][]Extent) *fullAllocDisk {
		fd, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		return &fullAllocDisk{trackDisk: &trackDisk{FileDisk: fd, token: token, written: written}, ext: ext}
	}
	dstPath := filepath.Join(dir, "t.img")
	td, err := OpenImageTarget(dstPath, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}

	// The first copy: nothing is known, the list is asked for.
	d := open("c1", nil)
	res, _ := passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 2})
	same(t, src, dstPath, size)
	if d.fullAsked != 1 || d.reads > 64+allocCheckFirst+blocks/allocCheckEvery+1 {
		t.Fatalf("first copy: asked %d, %d reads", d.fullAsked, d.reads)
	}
	memo := res.Memo

	// The compare before a cutover: one reported write, one the record missed.
	f, _ := os.OpenFile(src, os.O_RDWR, 0)
	f.WriteAt([]byte{1, 2, 3}, 9<<20)  // reported
	f.WriteAt([]byte{4, 5, 6}, 10<<20) // missed, inside the data area
	f.Close()
	d = open("c2", map[string][]Extent{"c1": {{Offset: 9 << 20, Length: 3}}})
	res, _ = passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 2, Last: memo, Audit: true})
	same(t, src, dstPath, size)
	st := res.Disks[0]
	want := int64(64 + allocCheckFirst + (blocks-64)/allocCheckVerify + 1)
	if d.fullAsked != 1 || d.reads > want || d.reads < 64 || !st.Audited || st.RecordMissed != 1 || st.Unallocated != blocks-64 {
		t.Fatalf("compare: asked %d, %d reads (at most %d), stats %+v", d.fullAsked, d.reads, want, st)
	}

	// A later copy that only reads what changed does not ask.
	res, _ = passDisks(t, r, []SourceDisk{open("c3", nil)}, SendOptions{BlockSize: bs, Workers: 2})
	d = open("c4", map[string][]Extent{"c3": nil})
	passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 2, Last: res.Memo})
	if d.fullAsked != 0 {
		t.Fatalf("a copy of the changes asked for the data areas %d time(s)", d.fullAsked)
	}
}

// A machine with several thin disks: what is left to read counts the disks to
// come by what they hold, from the first report on. With their full size the
// time left was up to six times too long.
func TestReadLeftOfTheDisksToCome(t *testing.T) {
	dir := t.TempDir()
	const bs, mb = 64 << 10, int64(1 << 20)
	var disks []SourceDisk
	r := &Receiver{Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
	sizes, used, asked := []int64{4 * mb, 64 * mb, 16 * mb}, []int64{2 * mb, 6 * mb, 4 * mb}, []*fullAllocDisk{}
	for i, size := range sizes {
		p := filepath.Join(dir, string(rune('a'+i)))
		if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		fd, err := OpenImage(p, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		d := &fullAllocDisk{trackDisk: &trackDisk{FileDisk: fd}, ext: []Extent{{Offset: mb, Length: used[i]}}}
		td, err := OpenImageTarget(p+".new", size)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { td.Close() })
		disks, asked, r.Disks = append(disks, d), append(asked, d), append(r.Disks, td)
	}
	left := map[int]int64{} // as each disk ends
	passDisks(t, r, disks, SendOptions{BlockSize: bs, Workers: 2, Progress: func(p Progress) {
		if p.Phase == "syncing" {
			left[p.Disk] = p.ReadLeft
		}
	}})
	holds := func(i int) int64 { return used[i] + (sizes[i]-used[i])/allocCheckEvery }
	if left[0] != holds(1)+holds(2) || left[1] != holds(2) || left[2] != 0 {
		t.Fatalf("left as the disks end: %v, want %d, %d and 0", left, holds(1)+holds(2), holds(2))
	}
	for i, d := range asked {
		if d.reads > used[i]/bs+allocCheckFirst+sizes[i]/bs/allocCheckEvery+1 {
			t.Errorf("disk %d: %d blocks read", i, d.reads)
		}
	}
}

// freeImage is a disk of a running system: it says how much of it is free and, when its
// turn comes, where.
type freeImage struct {
	*FileDisk
	free []Extent
}

func (d freeImage) FreeAreas() []Extent { return d.free }

// Free space is not read, and the time left of a first copy counted it as if it were: with
// 100 GB on a disk of 1 TB it began ten times too long.
func TestFreeSpaceIsNotLeftToRead(t *testing.T) {
	const bs, mb = 64 << 10, int64(1 << 20)
	sd := &sendDisk{size: 100 * mb, free: []Extent{{Offset: 10*mb + 1, Length: 50 * mb}, {Offset: 90 * mb, Length: 10 * mb}}}
	s := &sender{bs: bs}
	sd.readsOnly(nil, false, bs)
	for from, want := range map[int64]int64{0: 40*mb + bs, 50 * mb: 30 * mb, 80 * mb: 10 * mb, 95 * mb: 0} {
		if got, ok := s.readLeft(sd, from); !ok || got != want {
			t.Errorf("from %d MB: %d left, want %d", from/mb, got, want)
		}
	}
	// The platform says as well what was never written: only of that a share is read.
	sd.readsOnly([]Extent{{Offset: 0, Length: 30 * mb}}, true, bs)
	if got, _ := s.readLeft(sd, 0); got != 10*mb+bs+30*mb/allocCheckEvery {
		t.Errorf("both say something: %d left", got)
	}

	dir := t.TempDir()
	var disks []SourceDisk
	r := &Receiver{Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
	for i, d := range []struct{ size, free int64 }{{4 * mb, 0}, {64 * mb, 56 * mb}} {
		p := filepath.Join(dir, string(rune('a'+i)))
		if err := os.WriteFile(p, make([]byte, d.size), 0o600); err != nil {
			t.Fatal(err)
		}
		fd, err := OpenImage(p, i)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		fd.DiskInfo.Free = d.free
		td, err := OpenImageTarget(p+".new", d.size)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { td.Close() })
		disks, r.Disks = append(disks, freeImage{fd, []Extent{{Offset: d.size - d.free, Length: d.free}}}), append(r.Disks, td)
	}
	// Where the reader looked into the file systems from outside, it knows the places.
	s = &sender{bs: bs, o: SendOptions{Free: freeAre([][]Extent{nil, {{Offset: 32 * mb, Length: 32 * mb}}})}}
	if s.planReads(disks, []int64{4 * mb, 64 * mb}, make([]*[]Extent, 2)); s.reads[1] != 32*mb {
		t.Errorf("seen from outside: %d to read of the disk to come, want %d", s.reads[1], 32*mb)
	}
	left := map[int]int64{}
	passDisks(t, r, disks, SendOptions{BlockSize: bs, Workers: 2, Progress: func(p Progress) {
		if p.Phase == "syncing" {
			left[p.Disk] = p.ReadLeft
		}
	}})
	if left[0] != 8*mb || left[1] != 0 {
		t.Errorf("left as the disks end: %v, want %d and 0", left, 8*mb)
	}
}

// The time left of such a pass follows from what is still to read.
func TestReadLeft(t *testing.T) {
	s := &sender{bs: 1 << 20}
	sd := &sendDisk{size: 200 << 30}
	if _, ok := s.readLeft(sd, 0); ok {
		t.Fatal("a pass that skips nothing reports what is left to read")
	}
	sd.skip, sd.haveSkip = []Extent{{Offset: 0, Length: 40 << 30}, {Offset: 100 << 30, Length: 6 << 30}}, true
	for _, c := range []struct{ from, want int64 }{
		{0, 46<<30 + (154<<30)/allocCheckEvery},
		{20 << 30, 26<<30 + (154<<30)/allocCheckEvery},
		{103 << 30, 3<<30 + (94<<30)/allocCheckEvery},
		{150 << 30, (50 << 30) / allocCheckEvery},
	} {
		if got, ok := s.readLeft(sd, c.from); !ok || got != c.want {
			t.Fatalf("from %d: %d, want %d", c.from, got, c.want)
		}
	}
	s.o.Audit = true
	if got, _ := s.readLeft(sd, 0); got != 46<<30+(154<<30)/allocCheckVerify {
		t.Fatalf("compare-everything: %d", got)
	}
}
