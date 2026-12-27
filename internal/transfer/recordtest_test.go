package transfer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// slowTrack is a source that keeps a record and takes this long for each read.
type slowTrack struct {
	*trackDisk
	each time.Duration
}

func (d *slowTrack) ReadAt(p []byte, off int64) (int, error) {
	time.Sleep(d.each)
	return d.trackDisk.ReadAt(p, off)
}

// In a final copy with the machine off, its users wait for every block that is compared
// only to test the source's record. The copy a moment before tested the same record with
// as many, so what it needed for them says how many can be had in testFor. Fewer than
// testLeast of a disk are never compared, and they are spread over all of it: one that
// differs has the whole disk compared, as ever.
func TestAFinalCopyWithTheMachineOffTestsTheRecordForSecondsOnly(t *testing.T) {
	defer func(was time.Duration) { testFor = was }(testFor)
	testFor = 100 * time.Millisecond
	const bs, size = 64 << 10, 32 << 20
	for _, k := range []struct {
		what        string
		each        time.Duration // the source, for a read
		o           SendOptions
		ago         time.Duration
		missed      bool // the last block was written, and the record does not say so
		least, most int64
	}{
		{"right after a copy", 2 * time.Millisecond, SendOptions{Final: true, Off: true}, 0, false, testLeast, 100},
		{"a slow source", 10 * time.Millisecond, SendOptions{Final: true, Off: true}, 0, false, testLeast, testLeast},
		{"a record that missed something", 2 * time.Millisecond, SendOptions{Final: true, Off: true}, 0, true, testLeast, 100},
		{"a record that is not proven", 2 * time.Millisecond, SendOptions{Final: true, Off: true, Sample: 200}, 0, false, testLeast, 100},
		{"the machine runs", 2 * time.Millisecond, SendOptions{Final: true}, 0, false, 256, 256},
		{"another copy follows", 2 * time.Millisecond, SendOptions{Off: true}, 0, false, 256, 256},
		{"an hour later", 2 * time.Millisecond, SendOptions{Final: true, Off: true}, time.Hour, false, 256, 256},
		{"the clock was set back", 2 * time.Millisecond, SendOptions{Final: true, Off: true}, -time.Minute, false, 256, 256},
	} {
		t.Run(k.what, func(t *testing.T) {
			dir := t.TempDir()
			src := mkImage(t, dir, "s.img", size, 41)
			dst := filepath.Join(dir, "t.img")
			td, err := OpenImageTarget(dst, size)
			if err != nil {
				t.Fatal(err)
			}
			defer td.Close()
			r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
			pass := func(each time.Duration, o SendOptions) (*SendResult, *trackDisk) {
				fd, err := OpenImage(src, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer fd.Close()
				d := &slowTrack{&trackDisk{FileDisk: fd, token: "now", written: map[string][]Extent{"now": nil}}, each}
				o.BlockSize, o.Workers = bs, 1
				res, _ := passDisks(t, r, []SourceDisk{d}, o)
				return res, d.trackDisk
			}
			first, _ := pass(0, SendOptions{})
			if first.Memo.Test != nil {
				t.Fatalf("a copy of the whole disk says that it tested the record: %+v", first.Memo.Test)
			}
			before, _ := pass(k.each, SendOptions{Last: first.Memo, Sample: k.o.Sample})
			b, _ := json.Marshal(before.Memo) // the manager keeps it
			last := &PassMemo{}
			if err := json.Unmarshal(b, last); err != nil || last.Test == nil || last.Test.Blocks != unchangedCheck+int64(k.o.Sample) {
				t.Fatalf("%v: the copy before: %s", err, b)
			}
			last.Test.Ended -= int64(k.ago / time.Second)
			k.o.Last = last
			if k.missed {
				f, err := os.OpenFile(src, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				f.WriteAt([]byte("not in the record"), size-bs)
				f.Close()
			}
			res, d := pass(k.each, k.o)
			st := res.Disks[0]
			if n := st.Sampled; n < k.least || n > k.most || res.ReportWrong != k.missed || !k.missed && d.reads != n {
				t.Errorf("%d blocks tested the record, want %d to %d; %d reads; %+v", n, k.least, k.most, d.reads, st)
			}
			if d.offs[0] != 0 || !hasOffset(d.offs[:st.Sampled], size-bs) {
				t.Errorf("the first and the last block are not among them: %v", d.offs)
			}
			same(t, src, dst, size)
		})
	}
}

func hasOffset(l []int64, off int64) bool {
	for _, x := range l {
		if x == off {
			return true
		}
	}
	return false
}
