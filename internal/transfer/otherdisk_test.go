package transfer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// swappedDisk is an image that stands in one place of a source, with what a
// platform says of that place: "nothing was written since the last copy", by a
// record of writes or by the state of a machine that is off.
type swappedDisk struct {
	*FileDisk
	state, cut string
}

func (d swappedDisk) StateToken() string                    { return d.state }
func (d swappedDisk) ChangeToken() string                   { return d.cut }
func (d swappedDisk) ChangedSince(string) ([]Extent, error) { return nil, nil }

// A disk of the source can be exchanged for another one of the same size
// between two copies. The platform's word is about the disk that is there now,
// and the new VM holds the other one: it does not say where the two differ.
// The check blocks do not either when both disks hold little.
func TestAnotherDiskInTheSamePlaceIsComparedInFull(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	checked := map[int64]bool{}
	for _, b := range checkBlocks(size / bs) {
		checked[b] = true
	}
	var free []int64 // blocks that no check reads
	for b := int64(100); len(free) < 2; b++ {
		if !checked[b] {
			free = append(free, b)
		}
	}
	dir := t.TempDir()
	image := func(name string, block int64) string {
		p := filepath.Join(dir, name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := f.Truncate(size); err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt([]byte("what "+name+" holds"), block*bs); err != nil {
			t.Fatal(err)
		}
		return p
	}
	first, second := image("first", free[0]), image("second", free[1])
	for _, c := range []struct {
		what   string
		path   string
		is     DiskRef // the first copy read "Disk 2", id "a"
		before bool    // the last copy was made by a release that did not note which disks it read
		whole  bool
	}{
		{"another name", second, DiskRef{Name: "Disk 3"}, false, true},
		{"the same name and another identity", second, DiskRef{Name: "Disk 2", ID: "b"}, false, true},
		{"the same disk", first, DiskRef{Name: "Disk 2", ID: "a"}, false, false},
		{"the same disk under another name", first, DiskRef{Name: "Disk 3", ID: "a"}, false, false},
		{"not known which disk it was", first, DiskRef{Name: "Disk 3"}, true, false},
	} {
		for _, off := range []bool{false, true} {
			dst := filepath.Join(t.TempDir(), "dst")
			td, err := OpenImageTarget(dst, size)
			if err != nil {
				t.Fatal(err)
			}
			r := &Receiver{Disks: []TargetDisk{td}}
			copyOf := func(path string, is DiskRef, cut string, last *PassMemo) *SendResult {
				fd, err := OpenImage(path, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer fd.Close()
				fd.DiskInfo.Name, fd.DiskInfo.Ident = is.Name, is.ID
				d := swappedDisk{FileDisk: fd, cut: cut}
				if off {
					d.state, d.cut = "off, not written", ""
				}
				res, _ := passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 4, Last: last})
				return res
			}
			memo := copyOf(first, DiskRef{Name: "Disk 2", ID: "a"}, "1", nil).Memo
			b, err := json.Marshal(memo) // as it goes through the manager
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]interface{}
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			if c.before {
				delete(m, "disks")
			}
			b, _ = json.Marshal(m)
			last := &PassMemo{}
			if err := json.Unmarshal(b, last); err != nil {
				t.Fatal(err)
			}
			st := copyOf(c.path, c.is, "2", last).Disks[0]
			if c.whole != (st.NotRead == 0) {
				t.Errorf("%s (machine off: %v): %d of %d blocks were not read", c.what, off, st.NotRead, st.Blocks)
			}
			a, _ := os.ReadFile(c.path)
			got, _ := os.ReadFile(dst)
			if string(a) != string(got) {
				t.Errorf("%s (machine off: %v): the copy ended well, and the new VM does not hold the disk that the source has now", c.what, off)
			}
			td.Close()
		}
	}
}
