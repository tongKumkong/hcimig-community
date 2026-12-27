package manager

import (
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// F2: the order of a pass says when and how the pass before it ended
// unfinished, so that the reader can say what became of it.
func TestOrderSaysTheUnfinishedPassBefore(t *testing.T) {
	start := time.Date(2026, 12, 11, 7, 50, 0, 0, time.UTC)
	for _, c := range []struct {
		p   Pass
		how string
	}{
		{Pass{Start: start, Seconds: 222, Compared: 1 << 30, Stopped: true, Paused: true}, "paused"},
		{Pass{Start: start, Seconds: 222, Compared: 1 << 30, Stopped: true}, "stopped"},
		{Pass{Start: start, Seconds: 222, Compared: 1 << 30}, "broke off"},
		{Pass{Start: start, Seconds: 222, Compared: 1 << 30, OK: true}, ""},
		{Pass{Start: start, Seconds: 222, Stopped: true}, ""},
	} {
		e := earlierPass(&Job{Passes: []Pass{c.p}})
		switch {
		case c.how == "" && e != nil:
			t.Errorf("%+v: %+v", c.p, e)
		case c.how != "" && (e == nil || e.How != c.how || !e.At.Equal(start.Add(222*time.Second))):
			t.Errorf("%+v: %+v, want %s", c.p, e, c.how)
		}
	}
}

// A copy that broke off ends without a result: how far it had come is known
// from its last word on the way, and stands in its record, in the report and
// in the order of the next one. Until 2026-12-25 it said "0 B compared, 0 B
// sent" after 25 hours, and the next copy never said why it began at the first
// block.
func TestCopyThatBrokeOffSaysHowFarItGot(t *testing.T) {
	m, j, src, clk := retryRig(t)
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	pass := j.PassNo
	say := func(r *Report) {
		t.Helper()
		if err := m.report(src.ID, src.Secret, r); err != nil {
			t.Fatal(err)
		}
	}
	say(&Report{Job: j.ID, Pass: pass, Progress: &transfer.Progress{Phase: "syncing", TotalSize: 100 << 30, TotalDone: 40 << 30, SentBytes: 30 << 30, WireBytes: 20 << 30}})
	say(&Report{Job: j.ID, Pass: pass, Done: true, Error: "giving up after 21 attempts: connection reset by peer"})
	m.mu.Lock()
	p := j.Passes[len(j.Passes)-1]
	rep := m.reportOf(j)
	clk.add(time.Hour)
	src.LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
	m.runRetry(j)
	c := lastCmdLocked(src)
	m.mu.Unlock()
	if p.OK || p.Compared != 40<<30 || p.Changed != 30<<30 || p.Wire != 20<<30 {
		t.Errorf("the record of the copy that broke off: %+v", p)
	}
	if n := len(rep.Copies); n != 1 || rep.Copies[0].Compared != 40<<30 || rep.Wire != 20<<30 {
		t.Errorf("the report: %+v, on the wire %d", rep.Copies, rep.Wire)
	}
	if c.Pass != pass+1 || c.Earlier == nil || c.Earlier.How != "broke off" {
		t.Errorf("the order of the next copy: pass %d, earlier %+v", c.Pass, c.Earlier)
	}
	// Its last word is not that of the copy before it, which can come late.
	say(&Report{Job: j.ID, Pass: pass, Progress: &transfer.Progress{Phase: "syncing", TotalSize: 100 << 30, TotalDone: 41 << 30}})
	say(&Report{Job: j.ID, Pass: pass + 1, Done: true, Error: "connection reset by peer"})
	if p := j.Passes[len(j.Passes)-1]; p.Compared != 0 {
		t.Errorf("a copy that ended before it read anything has the figures of the one before: %+v", p)
	}
	// It was through with a disk, and nothing had been said on the way yet: the
	// new VM does hold something of this copy (goodCopy goes by that).
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	j.Progress, j.progPass = &transfer.Progress{Phase: "syncing", TotalSize: 100 << 30}, j.PassNo
	m.passDone(j, &transfer.SendResult{Disks: []transfer.DiskStats{{Size: 1 << 30, SentBytes: 1 << 20, WireBytes: 1 << 19}}}, "the new VM cannot write its disk")
	if p := j.Passes[len(j.Passes)-1]; p.Compared != 1<<30 || p.Changed != 1<<20 || p.Wire != 1<<19 {
		t.Errorf("a copy that ended after its first disk: %+v", p)
	}
}

// A copy whose source went silent counts as failed with what it had said last.
// When it was only the line and the copy ran on, its result stands alone.
func TestCopyThatWentOnIsNotCountedTwice(t *testing.T) {
	m, j, _, _ := retryRig(t)
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.Progress, j.progPass = &transfer.Progress{Phase: "syncing", TotalSize: 100 << 30, TotalDone: 40 << 30, SentBytes: 30 << 30, WireBytes: 20 << 30}, j.PassNo
	m.passDone(j, nil, "the source stopped reporting")
	lost := j.Passes[len(j.Passes)-1]
	j.LostPass = j.PassNo
	took := m.resumeLost(j, &Report{Pass: j.PassNo})
	m.passDone(j, &transfer.SendResult{Disks: []transfer.DiskStats{{Size: 100 << 30, SentBytes: 80 << 30, WireBytes: 50 << 30}}}, "")
	p := j.Passes[len(j.Passes)-1]
	m.mu.Unlock()
	if lost.Compared != 40<<30 || !took {
		t.Fatalf("given up at 40 GiB: %+v; taken up again: %v", lost, took)
	}
	if !p.OK || p.Compared != 100<<30 || p.Changed != 80<<30 || p.Wire != 50<<30 {
		t.Fatalf("the copy that went on and ended well: %+v", p)
	}
}
