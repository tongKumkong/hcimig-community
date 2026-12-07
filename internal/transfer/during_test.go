package transfer

import (
	"errors"
	"sync"
	"testing"
)

// duringView is a live memView whose record can be asked again after the
// read (DuringTracker); fail makes that second answer unavailable.
type duringView struct {
	*memView
	fail  bool
	asked int
}

func (d *duringView) WrittenSinceCut() ([]Extent, error) {
	d.asked++
	if d.fail {
		return nil, errors.New("tracking stopped")
	}
	s := d.src
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++ // a new cut, as the trackers make
	var out []Extent
	for _, w := range s.log {
		if w.gen >= d.cut && w.gen < s.gen {
			out = append(out, Extent{w.off, w.len})
		}
	}
	return out, nil
}

// L: a compare-everything copy of a running source while the guest writes.
// A block written while the copy ran, before it was read, is "written
// during this copy", not "missed by the record"; a block changed behind the
// record's back is still a miss; without the second answer every
// difference counts as a miss (as before).
func TestAuditWriterDuringCompare(t *testing.T) {
	const bs = 64 << 10
	const blocks = 64
	run := func(fail, realMiss bool) (DiskStats, *SendResult, *duringView) {
		s := &memSource{data: make([]byte, blocks*bs)}
		for b := int64(0); b < blocks; b++ {
			s.write(b*bs, []byte{byte(b + 1)})
		}
		tg := &memTarget{name: "/dev/vda", data: make([]byte, blocks*bs)}
		r := &Receiver{Disks: []TargetDisk{tg}}
		v := s.open("disk0", 0, func() {}, "t")
		res, err := memPass(t, r, []SourceDisk{&duringView{memView: v}}, SendOptions{BlockSize: bs, Workers: 1})
		if err != nil || res.Memo == nil {
			t.Fatalf("first pass: %v %+v", err, res)
		}
		s.write(5*bs, []byte{0xaa}) // between the passes, in the record
		if realMiss {
			s.mu.Lock()
			s.data[9*bs] = 0xbb // behind the record's back
			s.mu.Unlock()
		}
		// The guest writes block 40 at the copy's first read, so before
		// block 40 is read (one worker).
		var once sync.Once
		v2 := s.open("disk0", 0, nil, "t")
		v2.state = ""
		v2.live = func() { once.Do(func() { s.write(40*bs, []byte{0xcc}) }) }
		dv := &duringView{memView: v2, fail: fail}
		res, err = memPass(t, r, []SourceDisk{dv}, SendOptions{BlockSize: bs, Workers: 1, Last: res.Memo, Audit: true})
		if err != nil {
			t.Fatal(err)
		}
		if string(tg.snapshot()) != string(s.data) {
			t.Fatal("the destination differs from the source")
		}
		return res.Disks[0], res, dv
	}

	st, res, dv := run(false, false)
	if st.RecordMissed != 0 || st.WrittenDuring != 1 || res.ReportWrong || dv.asked != 1 {
		t.Fatalf("a write during the copy: missed %d during %d wrong %v asked %d", st.RecordMissed, st.WrittenDuring, res.ReportWrong, dv.asked)
	}
	st, res, _ = run(false, true)
	if st.RecordMissed != 1 || st.WrittenDuring != 1 || !res.ReportWrong || len(st.MissedAt) != 1 || st.MissedAt[0] != 9*bs {
		t.Fatalf("a real miss and a write during: %+v", st)
	}
	st, res, _ = run(true, false)
	if st.RecordMissed != 1 || st.WrittenDuring != 0 || !res.ReportWrong {
		t.Fatalf("no second answer: %+v", st)
	}
}
