package transfer

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"hcimig/internal/inventory"
)

// freeAre is a look that finds this.
func freeAre(free [][]Extent) *FreeLook {
	return NewFreeLook(func() [][]Extent { return free })
}

// What is free on a source whose disks do not say it themselves (SendOptions.Free)
// is not read, and the new VM has zeros there. The next copy goes by the record as
// long as the same is free, also with a memo that the manager kept. When something
// else is free, or nobody can say what, it compares everything: a program can take
// free space into use without a write.
func TestWhatIsFreeIsLeftOut(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	dir := t.TempDir()
	src, dst := mkImage(t, dir, "s.img", size, 35), filepath.Join(dir, "t.img")
	poke := func(off int64, b []byte) {
		f, err := os.OpenFile(src, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteAt(b, off); err != nil {
			t.Fatal(err)
		}
	}
	free := [][]Extent{{{300 * bs, 100 * bs}, {600 * bs, 50 * bs}}}
	for _, e := range free[0] {
		poke(e.Offset, bytes.Repeat([]byte("nobody's"), int(e.Length)/8))
	}
	td, err := OpenImageTarget(dst, size)
	if err != nil {
		t.Fatal(err)
	}
	defer td.Close()
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
	var last *SendResult
	// pass is a copy; named is what the record says was written since the last one.
	// It reads want blocks of the areas in look, and all: whole disks.
	pass := func(what string, o SendOptions, named []Extent, look []Extent, want int, all bool) *SendResult {
		t.Helper()
		fd, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer fd.Close()
		d := &trackDisk{FileDisk: fd, token: "now", written: map[string][]Extent{"now": named}}
		o.BlockSize, o.Workers = bs, 4
		if last != nil {
			b, _ := json.Marshal(last.Memo)
			o.Last = &PassMemo{}
			if err := json.Unmarshal(b, o.Last); err != nil {
				t.Fatal(err)
			}
		}
		res, _ := passDisks(t, r, []SourceDisk{d}, o)
		n := 0
		for _, off := range d.offs {
			if overlaps(look, off, bs) {
				n++
			}
		}
		if n != want || (len(d.offs) > size/bs/2) != all || res.ReportWrong || res.Memo == nil && !o.Final {
			t.Fatalf("%s: %d blocks were read, %d of them there; record wrong: %v; %+v", what, len(d.offs), n, res.ReportWrong, res.Disks[0])
		}
		// Outside what is free the new VM is the source.
		a, _ := os.ReadFile(src)
		b, _ := os.ReadFile(dst)
		for _, l := range o.Free.seen() {
			for _, e := range l {
				copy(a[e.Offset:e.Offset+e.Length], b[e.Offset:e.Offset+e.Length])
			}
		}
		if !bytes.Equal(a, b) {
			t.Fatalf("%s: the new VM holds something else", what)
		}
		return res
	}
	last = pass("the first copy", SendOptions{Free: freeAre(free)}, nil, free[0], 0, true)
	if b, _ := os.ReadFile(dst); last.Disks[0].FSFree != 150 || !IsZero(b[300*bs:400*bs]) || !IsZero(b[600*bs:650*bs]) {
		t.Fatalf("no zeros where it was free: %+v", last.Disks[0])
	}
	poke(10*bs, []byte("written since"))
	poke(320*bs, []byte("written and deleted"))
	last = pass("the same is free", SendOptions{Free: freeAre(free)}, []Extent{{10 * bs, 512}, {320 * bs, 512}}, free[0], 0, false)
	// Block 610 belongs to a file now, and nothing was written.
	less := [][]Extent{{{300 * bs, 100 * bs}, {600 * bs, 10 * bs}, {611 * bs, 39 * bs}}}
	last = pass("less is free", SendOptions{Free: freeAre(less)}, nil, []Extent{{610 * bs, bs}}, 1, true)
	last = pass("the same is free again", SendOptions{Free: freeAre(less)}, nil, less[0], 0, false)
	last = pass("the machine runs", SendOptions{}, nil, free[0], 150, true)
	last = pass("it still runs", SendOptions{Audit: true}, nil, free[0], 150, true)
	// All of it is on the new VM: the record is good for the last copy, which reads
	// what it names, and that block once more to see that it names all of it.
	pass("it is off for its last copy", SendOptions{Free: freeAre(free), Final: true}, []Extent{{320 * bs, 512}, {20 * bs, 512}}, free[0], 2+inside(checkBlocks(size/bs), 320, free[0], bs), false)
}

// inside counts the blocks of l in the areas, without b.
func inside(l []int64, b int64, areas []Extent, bs int64) (n int) {
	for _, c := range l {
		if c != b && overlaps(areas, c*bs, bs) {
			n++
		}
	}
	return n
}

// The machine is off for its last copy, and nothing was left out before: the copy goes
// by the record and does not look for what is free, which takes seconds, or minutes
// where the volumes are large. It looks once, where that decides something.
func TestFreeSpaceIsLookedForOnlyWhereItCounts(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	free := [][]Extent{{{300 * bs, 100 * bs}}}
	at := checkBlocks(size / bs)
	inFree, inUse := at[80], at[20]
	if !overlaps(free[0], inFree*bs, bs) || overlaps(free[0], inUse*bs, bs) {
		t.Fatal("the check blocks lie elsewhere")
	}
	for _, k := range []struct {
		what    string
		change  int64 // a block that holds something else than at the first copy
		named   []Extent
		much    int64 // freeWorth
		looks   int
		whole   bool // it compared everything
		inThere int  // blocks read of what is free
	}{
		{"nothing but what is named", 320, []Extent{{320 * bs, bs}}, 1 << 40, 0, false, inside(at, 320, free[0], bs) + 1},
		{"a check block that is free reads otherwise", inFree, nil, 1 << 40, 1, false, inside(at, -1, free[0], bs)},
		{"a check block in use differs", inUse, nil, 1 << 40, 1, true, inside(at, -1, free[0], bs)},
		{"much was written", 320, []Extent{{310 * bs, 50 * bs}}, 50 * bs, 1, false, 0},
	} {
		t.Run(k.what, func(t *testing.T) {
			defer func(was int64) { freeWorth = was }(freeWorth)
			freeWorth = k.much
			dir := t.TempDir()
			src := mkImage(t, dir, "s.img", size, 36)
			td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
			if err != nil {
				t.Fatal(err)
			}
			defer td.Close()
			r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
			looks := 0
			pass := func(o SendOptions) (*SendResult, *trackDisk) {
				fd, err := OpenImage(src, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer fd.Close()
				d := &trackDisk{FileDisk: fd, token: "now", written: map[string][]Extent{"now": k.named}}
				o.BlockSize, o.Workers = bs, 4
				res, _ := passDisks(t, r, []SourceDisk{d}, o)
				return res, d
			}
			first, _ := pass(SendOptions{})
			f, err := os.OpenFile(src, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.WriteAt(bytes.Repeat([]byte{0xA5}, bs), k.change*bs); err != nil {
				t.Fatal(err)
			}
			f.Close()
			res, d := pass(SendOptions{Final: true, Last: first.Memo, Free: NewFreeLook(func() [][]Extent { looks++; return free })})
			n := 0
			for _, off := range d.offs {
				if overlaps(free[0], off, bs) {
					n++
				}
			}
			if looks != k.looks || res.ReportWrong != k.whole || (len(d.offs) > size/bs/2) != k.whole || n != k.inThere {
				t.Errorf("%d looks, record wrong: %v, %d blocks read, %d of them free (want %d)", looks, res.ReportWrong, len(d.offs), n, k.inThere)
			}
		})
	}
	t.Run("blocks that a try before this one sent", func(t *testing.T) {
		looks := 0
		s := &sender{bs: bs, o: SendOptions{Final: true, Seen: NewSeen(), Free: NewFreeLook(func() [][]Extent { looks++; return free })}}
		d := &FileDisk{DiskInfo: inventory.Disk{Size: size}}
		if missed, _ := s.judgeEarlier(0, d, nil, nil); len(missed) > 0 || looks > 0 {
			t.Errorf("no such block: %v, %d looks", missed, looks)
		}
		s.o.Seen.noteOutside(0, inFree*bs)
		s.o.Seen.noteOutside(0, inUse*bs)
		if missed, _ := s.judgeEarlier(0, d, nil, nil); len(missed) != 1 || missed[0] != inUse*bs || looks != 1 {
			t.Errorf("%v speak against the record after %d looks, want only %d", missed, looks, inUse*bs)
		}
	})
}
