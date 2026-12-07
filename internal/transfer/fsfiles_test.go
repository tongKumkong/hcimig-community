package transfer

import (
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"

	"hcimig/internal/trace"
)

// pfView is a Windows volume read through a shadow copy whose page file
// reads differently in every view while no write to it is recorded (VSS
// does not keep it), next to free space that does the same. The page file's
// ranges are a part of FreeAreas and named by FreeFileAreas. It can name
// what holds a block (ClusterOwnerNamer): the page file, or "\data.db"
// elsewhere.
type pfView struct {
	*fsView
	page   []Extent
	pfOnly []Extent // the page file alone, for the noise
	omu    sync.Mutex
	asked  [][]int64
}

func (v *pfView) FreeFileAreas() []Extent { return v.page }
func (v *pfView) ReadAt(p []byte, off int64) (int, error) {
	n, err := v.fsView.ReadAt(p, off)
	// The page file outside what FreeAreas says (to prove the reader is
	// not asked there at all, its bytes differ per view anyway).
	for _, e := range v.pfOnly {
		for a := e.Offset; a < e.Offset+e.Length; a++ {
			if a >= off && a < off+int64(n) {
				p[a-off] = byte(a*7+v.noise) | 2
			}
		}
	}
	return n, err
}
func (v *pfView) ClusterOwners(offs []int64, bs int64) []string {
	v.omu.Lock()
	v.asked = append(v.asked, append([]int64(nil), offs...))
	v.omu.Unlock()
	var out []string
	for _, o := range offs {
		if overlaps(v.pfOnly, o, bs) {
			out = append(out, `\pagefile.sys`)
		} else {
			out = append(out, `\data.db`)
		}
	}
	return out
}

var (
	_ FreeFileHinter    = (*pfView)(nil)
	_ ClusterOwnerNamer = (*pfView)(nil)
)

// The lab's case: a page file whose content changes between shadow copies
// with no write recorded. Its clusters are not read and are zeros on the
// destination; a pass on the record and a compare-everything copy send
// nothing for it and do not call the record wrong; a write the record
// really missed elsewhere is still caught, and named.
func TestPageFileIsNotEvidenceAgainstTheRecord(t *testing.T) {
	for _, live := range []bool{false, true} {
		const bs = 64 << 10
		size := int64(8 << 20) // 128 blocks: every block is a check block
		src := fsSource(size, 7)
		tg := &memTarget{name: "/dev/vda", data: make([]byte, size)}
		r := &Receiver{Disks: []TargetDisk{tg}}
		page := []Extent{{2<<20 + 4096, 1<<20 + 8192}, {5 << 20, 512 << 10}} // two fragments, unaligned
		freeSp := []Extent{{3<<20 + 12288, 100 << 10}, {7 << 20, 1 << 20}}   // the first touches the page file
		all := append(append([]Extent(nil), page...), freeSp...)
		all = normExtents(all, size)
		view := func(noise int64) *pfView {
			var lf func()
			if live {
				lf = func() {}
			}
			fv := &fsView{memView: src.open("disk0", 0, lf, "pf"), free: all, noise: noise}
			return &pfView{fsView: fv, page: page, pfOnly: page}
		}
		v1 := view(1)
		res, err := memPass(t, r, []SourceDisk{v1}, SendOptions{BlockSize: bs, Workers: 2})
		if err != nil {
			t.Fatal(err)
		}
		checkFSCopy(t, src, all, tg) // zeros in the page file and free space
		st := res.Disks[0]
		// Not read: blocks 33..47 lie in the page file (2 MiB+4K .. 3 MiB+12K),
		// 48 partly in it and partly in the free space that follows (100 KiB),
		// 80..87 in its second fragment: 24 blocks with page file bytes;
		// 112..127 are free space alone.
		if st.FSFiles != 24 || st.FSFree != 16 {
			t.Fatalf("live=%v: stats %+v", live, st)
		}
		for _, rd := range v1.reads {
			if coveredBy(all, rd.Offset, rd.Length) {
				t.Fatalf("live=%v: read at %d lies wholly in the page file or free space", live, rd.Offset)
			}
		}
		// Pass 2 on the record: the page file reads otherwise, nothing was
		// written; nothing differs, the record stands.
		src.write(100<<10, []byte("file system records"))
		res, err = memPass(t, r, []SourceDisk{view(2)}, SendOptions{BlockSize: bs, Workers: 2, Last: res.Memo, Sample: 50})
		if err != nil {
			t.Fatal(err)
		}
		if st := res.Disks[0]; res.ReportWrong || st.RecordMissed != 0 || len(st.CheckPending) != 0 || st.SentBlocks+st.ZeroBlocks > 1 {
			t.Fatalf("live=%v: a pass on the record: %+v (report wrong %v)", live, st, res.ReportWrong)
		}
		// Pass 3: whatever the pass before left pending is decided, then the
		// compare before a cutover.
		res, err = memPass(t, r, []SourceDisk{view(3)}, SendOptions{BlockSize: bs, Workers: 2, Last: res.Memo})
		if err != nil {
			t.Fatal(err)
		}
		if st := res.Disks[0]; res.ReportWrong || st.RecordMissed != 0 || st.SentBlocks+st.ZeroBlocks != 0 {
			t.Fatalf("live=%v: pass 3: %+v", live, st)
		}
		res, err = memPass(t, r, []SourceDisk{view(4)}, SendOptions{BlockSize: bs, Workers: 2, Last: res.Memo, Audit: true})
		if err != nil {
			t.Fatal(err)
		}
		if st := res.Disks[0]; res.ReportWrong || st.RecordMissed != 0 || st.SentBlocks+st.ZeroBlocks != 0 {
			t.Fatalf("live=%v: the compare: %+v", live, st)
		}
		checkFSCopy(t, src, all, tg)
		memTableMatches(t, r, tg, size)

		// A write behind the record's back, in used space: caught, and the
		// warning names what holds it.
		src.mu.Lock()
		copy(src.data[4<<20+1000:], "written behind the record's back")
		src.mu.Unlock()
		tl := trace.New(trace.Options{Stderr: io.Discard})
		v5 := view(5)
		res, err = memPass(t, r, []SourceDisk{v5}, SendOptions{BlockSize: bs, Workers: 2, Last: res.Memo, Trace: tl})
		if err != nil {
			t.Fatal(err)
		}
		if live {
			// A running source: pending, decided by the next pass.
			if len(res.Disks[0].CheckPending) != 1 || res.Disks[0].CheckPending[0] != 4<<20 {
				t.Fatalf("live: pending %v", res.Disks[0].CheckPending)
			}
			tl2 := trace.New(trace.Options{Stderr: io.Discard})
			res, err = memPass(t, r, []SourceDisk{view(6)}, SendOptions{BlockSize: bs, Workers: 2, Last: res.Memo, Trace: tl2})
			if err != nil {
				t.Fatal(err)
			}
			if !res.ReportWrong {
				t.Fatalf("live: the missed write was not caught: %+v", res.Disks[0])
			}
			named := false
			for _, e := range tl2.Recent(200) {
				if e.Step == "source.record-wrong" && strings.Contains(e.Msg, `(they lie in: \data.db)`) {
					named = true
				}
			}
			if !named {
				t.Fatalf("live: the record-wrong warning names nothing: %v", tl2.Recent(200))
			}
		} else {
			if !res.ReportWrong {
				t.Fatalf("a missed write in used space was not caught: %+v", res.Disks[0])
			}
			named := false
			for _, e := range tl.Recent(200) {
				if e.Step == "disk.send" && e.Level == trace.Warn && strings.Contains(e.Msg, `differ (they lie in: \data.db): comparing everything`) {
					named = true
				}
			}
			if !named {
				t.Fatalf("the warning names nothing: %v", tl.Recent(200))
			}
			v5.omu.Lock()
			if len(v5.asked) != 1 || !reflect.DeepEqual(v5.asked[0], []int64{4 << 20}) {
				t.Fatalf("asked %v", v5.asked)
			}
			v5.omu.Unlock()
		}
		checkFSCopy(t, src, all, tg)
	}
}

func TestOverlapBytes(t *testing.T) {
	ext := []Extent{{100, 50}, {200, 100}}
	for _, c := range []struct{ off, ln, want int64 }{
		{0, 100, 0}, {0, 1000, 150}, {120, 10, 10}, {140, 70, 20}, {290, 20, 10}, {300, 5, 0},
	} {
		if got := overlapBytes(ext, c.off, c.ln); got != c.want {
			t.Errorf("overlapBytes(%d,%d) = %d, want %d", c.off, c.ln, got, c.want)
		}
	}
}

// The names that end a warning: distinct (case ignored), bounded in number
// and length, no control characters; at most ownerLookups blocks asked, the
// first by offset.
func TestOwnerNamesBounded(t *testing.T) {
	long := `\Program Files\` + strings.Repeat("Vendor\\", 40) + "service.log"
	got := ownerList([]string{`\pagefile.sys`, `\PAGEFILE.SYS`, "", " \t", "\\a\x01b", long, `\c`, `\d`, `\e`, `\f`, `\g`, `\h`, `\i`})
	if len(got) != ownerNames {
		t.Fatalf("kept %d names: %q", len(got), got)
	}
	if got[0] != `\pagefile.sys` || got[1] != `\ab` {
		t.Fatalf("got %q", got)
	}
	if !strings.HasPrefix(got[2], "…") || !strings.HasSuffix(got[2], `\service.log`) || len(got[2]) > ownerNameLen+len("…") {
		t.Fatalf("long name: %q (%d bytes)", got[2], len(got[2]))
	}
	if s := ownersText(got[:2]); s != ` (they lie in: \pagefile.sys, \ab)` {
		t.Fatalf("text %q", s)
	}
	if ownersText(nil) != "" {
		t.Fatal("text without names")
	}

	var offs []int64
	for i := int64(100); i > 0; i-- {
		offs = append(offs, i<<16)
	}
	v := &pfView{fsView: &fsView{memView: (&memSource{data: make([]byte, 128<<16)}).open("d", 0, nil, "x")}}
	if names := ownersOf(v, offs, 1<<16); !reflect.DeepEqual(names, []string{`\data.db`}) {
		t.Fatalf("names %q", names)
	}
	if len(v.asked) != 1 || len(v.asked[0]) != ownerLookups || v.asked[0][0] != 1<<16 || v.asked[0][ownerLookups-1] != ownerLookups<<16 {
		t.Fatalf("asked %v", v.asked)
	}
	// A disk that cannot say: nothing, and no failure.
	if ownersOf(v.fsView, offs, 1<<16) != nil {
		t.Fatal("names from a disk that cannot name")
	}
}
