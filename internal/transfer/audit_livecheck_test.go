package transfer

import (
	"flag"
	"sync"
	"testing"
)

// auditOpen runs the audit tests of findings that are not fixed yet (they
// fail): go test -run TestAudit -args -audit.open
var auditOpen = flag.Bool("audit.open", false, "run the audit tests of open findings")

// Audit (trust, not data): a source that runs while it is read (the Linux
// and Windows agents' block trace, no snapshot of the raw areas) and writes
// a check block after the pass's cut and before the check block is read.
// The record is right (that write belongs to the next pass's answer), but
// the check block differs from the destination, so the pass calls the record
// wrong: ReportWrong, and the manager compares everything for the rest of the
// job (Job.NoMemo), and its cutover compares every block with the source
// paused. Nothing is lost (the block is sent); a busy first block (file
// system superblock, journal) makes this likely on every pass.
func TestAuditLiveWriteToACheckBlockIsNotAWrongRecord(t *testing.T) {
	// Fixed (round 10): on a running source the differing check blocks are
	// sent and decided at the next pass (PassMemo.Pending).
	const bs = 64 << 10
	s := &memSource{data: make([]byte, 4<<20)}
	s.write(0, []byte("superblock v1"))
	s.write(40*bs, []byte("data"))
	tg := &memTarget{name: "/dev/vda", data: make([]byte, len(s.data))}
	r := &Receiver{Disks: []TargetDisk{tg}}
	v := s.open("disk0", 0, func() {}, "lc")
	res, err := memPass(t, r, []SourceDisk{v}, SendOptions{BlockSize: bs, Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Between passes: a write the record will report.
	s.write(20*bs+7, []byte("reported"))
	// The next pass: right after its cut the guest updates its superblock
	// (block 0, a check block), before the pass reads it.
	var once sync.Once
	v = s.open("disk0", 0, func() {
		once.Do(func() { s.write(100, []byte("superblock v2")) })
	}, "lc")
	res, err = memPass(t, r, []SourceDisk{v}, SendOptions{BlockSize: bs, Workers: 1, Last: res.Memo})
	if err != nil {
		t.Fatal(err)
	}
	if res.ReportWrong {
		t.Fatalf("a right record was called wrong because the running source wrote a check block during the pass (stats %+v)", res.Disks[0])
	}
	if res.Memo == nil || len(res.Memo.Pending) != 1 || len(res.Memo.Pending[0]) != 1 {
		t.Fatalf("the differing check block is not pending: %+v", res.Memo)
	}
	// The next pass: the record names that write (after the cut): right.
	v = s.open("disk0", 0, func() {}, "lc")
	res, err = memPass(t, r, []SourceDisk{v}, SendOptions{BlockSize: bs, Workers: 1, Last: res.Memo})
	if err != nil || res.ReportWrong {
		t.Fatalf("the record was right: %v %+v", err, res.Disks[0])
	}
	if a, b := string(s.data), string(tg.data); a != b {
		t.Fatal("destination differs")
	}
}

// The other half: a write the record never names (it missed it) makes a
// check block differ on a running source; the next pass finds that the
// record does not name it and compares everything.
func TestLiveCheckBlockMissedByTheRecordIsFoundNextPass(t *testing.T) {
	const bs = 64 << 10
	s := &memSource{data: make([]byte, 4<<20)}
	s.write(40*bs, []byte("data"))
	tg := &memTarget{name: "/dev/vda", data: make([]byte, len(s.data))}
	r := &Receiver{Disks: []TargetDisk{tg}}
	res, err := memPass(t, r, []SourceDisk{s.open("disk0", 0, func() {}, "lm")}, SendOptions{BlockSize: bs, Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Missed by the record: written behind its back, at a check block and
	// somewhere no check block looks.
	s.mu.Lock()
	copy(s.data[0:], "missed write")
	copy(s.data[33*bs+9:], "also missed")
	s.mu.Unlock()
	res, err = memPass(t, r, []SourceDisk{s.open("disk0", 0, func() {}, "lm")}, SendOptions{BlockSize: bs, Workers: 1, Last: res.Memo})
	if err != nil || res.ReportWrong || res.Memo == nil || len(res.Memo.Pending) == 0 {
		t.Fatalf("pass 2: %v wrong=%v memo=%+v", err, res.ReportWrong, res.Memo)
	}
	res, err = memPass(t, r, []SourceDisk{s.open("disk0", 0, func() {}, "lm")}, SendOptions{BlockSize: bs, Workers: 1, Last: res.Memo})
	if err != nil || !res.ReportWrong {
		t.Fatalf("pass 3 did not find the record wrong: %v %+v", err, res.Disks[0])
	}
	if string(s.data) != string(tg.data) {
		t.Fatal("pass 3 compared everything but the destination differs")
	}
}
