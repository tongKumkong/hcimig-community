package transfer

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"hcimig/internal/inventory"
)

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
		for _, l := range o.Free {
			for _, e := range l {
				copy(a[e.Offset:e.Offset+e.Length], b[e.Offset:e.Offset+e.Length])
			}
		}
		if !bytes.Equal(a, b) {
			t.Fatalf("%s: the new VM holds something else", what)
		}
		return res
	}
	last = pass("the first copy", SendOptions{Free: free}, nil, free[0], 0, true)
	if b, _ := os.ReadFile(dst); last.Disks[0].FSFree != 150 || !IsZero(b[300*bs:400*bs]) || !IsZero(b[600*bs:650*bs]) {
		t.Fatalf("no zeros where it was free: %+v", last.Disks[0])
	}
	poke(10*bs, []byte("written since"))
	poke(320*bs, []byte("written and deleted"))
	last = pass("the same is free", SendOptions{Free: free}, []Extent{{10 * bs, 512}, {320 * bs, 512}}, free[0], 0, false)
	// Block 610 belongs to a file now, and nothing was written.
	less := [][]Extent{{{300 * bs, 100 * bs}, {600 * bs, 10 * bs}, {611 * bs, 39 * bs}}}
	last = pass("less is free", SendOptions{Free: less}, nil, []Extent{{610 * bs, bs}}, 1, true)
	last = pass("the same is free again", SendOptions{Free: less}, nil, less[0], 0, false)
	last = pass("the machine runs", SendOptions{}, nil, free[0], 150, true)
	last = pass("it still runs", SendOptions{Audit: true}, nil, free[0], 150, true)
	// All of it is on the new VM: the record is good for the last copy, with less to
	// read of what it names.
	pass("it is off for its last copy", SendOptions{Free: free, Final: true}, []Extent{{320 * bs, 512}, {20 * bs, 512}}, free[0], 0, false)
}
