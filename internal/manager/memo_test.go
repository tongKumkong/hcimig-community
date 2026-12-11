package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// What a good pass leaves (transfer.PassMemo: the destination's seal, the
// source's state and change ids) is kept with the job and sent with the
// next pass, so that a restart of the source's process or of the manager
// does not cost a full comparison, which is what makes a cutover long. A
// pass that failed keeps the memo of the last good one (the seal decides).
func TestMemoTravelsWithTheJob(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now()}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), IPs: []string{"192.0.2.9"}}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t"}
	m.Jobs["j1"] = j
	syncCmd := func() Command {
		t.Helper()
		src.queue = nil
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		for _, c := range src.queue {
			if c.Cmd == "sync" {
				return c
			}
		}
		t.Fatalf("no sync command queued: %+v", src.queue)
		return Command{}
	}
	if c := syncCmd(); c.Last != nil {
		t.Fatalf("first pass was given a memo: %+v", c.Last)
	}
	memo := &transfer.PassMemo{Seal: "seal-1", BlockSize: 1 << 20, Tokens: []string{""}, Sizes: []int64{64 << 20}, Changes: []string{"52 aa/7"}}
	// The source reports the pass as JSON: the memo must survive that.
	raw, _ := json.Marshal(&transfer.SendResult{Disks: []transfer.DiskStats{{Size: 64 << 20, Blocks: 64, Written: 3, NotRead: 40, Sampled: 21, SentBytes: 2 << 20}}, Memo: memo})
	var res transfer.SendResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	m.passDone(j, &res, "")
	if j.State != "synced" || j.Memo == nil || j.Memo.Seal != "seal-1" || j.Memo.Changes[0] != "52 aa/7" {
		t.Fatalf("after a good pass: state %q, memo %+v", j.State, j.Memo)
	}
	p := j.Passes[len(j.Passes)-1]
	if p.Written != 3<<20 || p.NotRead != 40<<20 || !strings.Contains(passLine(&p), "3.0 MiB were written on the source since the last pass") {
		t.Fatalf("pass record: written %d, not read %d, line %q", p.Written, p.NotRead, passLine(&p))
	}
	// What was read besides the writes is said too, so the figures add up
	// to the disk: 3 written, 21 checked, 40 not read, of 64.
	if p.Checked != 21<<20 || !strings.Contains(passLine(&p), "only that and a check sample of 21.0 MiB were read") {
		t.Fatalf("check sample: %d, line %q", p.Checked, passLine(&p))
	}
	if q := (Pass{Written: 3 << 20, NotRead: 61 << 20}); !strings.Contains(passLine(&q), "; only that was read, ") {
		t.Fatalf("a pass without a check sample: %q", passLine(&q))
	}
	// The job is saved and read back (a restarted manager).
	saved, _ := json.Marshal(j)
	var back Job
	if err := json.Unmarshal(saved, &back); err != nil || back.Memo == nil || back.Memo.Seal != "seal-1" {
		t.Fatalf("the memo is not saved with the job: %v %+v", err, back.Memo)
	}
	if c := syncCmd(); c.Last == nil || c.Last.Seal != "seal-1" || c.Last.Changes[0] != "52 aa/7" {
		t.Fatalf("the next pass was not given the memo: %+v", c.Last)
	}
	// That pass fails: nothing to rely on next time.
	// That pass fails (here: refused before it sent anything, the lab's
	// case of 2026-12-10). The memo of the last good pass stays and goes
	// with the next one: the new VM's seal decides whether it still holds
	// (it is dropped at the first block written, transfer's
	// TestFailedPassLeavesTheSealOnlyWhenNothingWasWritten).
	m.passDone(j, nil, transfer.DiskSetChanged+" (new: Hard disk 2)")
	if j.Memo == nil || j.Memo.Seal != "seal-1" {
		t.Fatalf("a failed pass dropped the memo of the last good one: %+v", j.Memo)
	}
	j.State = "ready"
	if c := syncCmd(); c.Last == nil || c.Last.Seal != "seal-1" {
		t.Fatalf("the pass after a failed one was not given the memo: %+v", c.Last)
	}
	m.passDone(j, nil, "connection lost")
	if j.Memo == nil {
		t.Fatal("a failed pass dropped the memo of the last good one")
	}
	// A pass that caught the source's report being wrong: complete, but
	// no pass of this job is given a memo again, whatever the source sends.
	j.State = "ready"
	syncCmd()
	m.passDone(j, &transfer.SendResult{ReportWrong: true}, "")
	if j.State != "synced" || !j.NoMemo || j.Memo != nil {
		t.Fatalf("after a wrong report: state %q, no_memo %v, memo %+v", j.State, j.NoMemo, j.Memo)
	}
	syncCmd()
	m.passDone(j, &res, "")
	if j.Memo != nil {
		t.Fatalf("a job whose source was caught kept a later memo: %+v", j.Memo)
	}
	if c := syncCmd(); c.Last != nil {
		t.Fatalf("a job whose source was caught was given a memo: %+v", c.Last)
	}
	// A pass in which one disk had no record (compared whole) says so,
	// and does not claim that only the writes were read.
	m.passDone(j, &transfer.SendResult{Disks: []transfer.DiskStats{
		{Size: 64 << 20, Blocks: 64, Written: 3, NotRead: 40, Sampled: 21, SentBytes: 2 << 20},
		{Disk: 1, Size: 32 << 20, Blocks: 32, SentBytes: 8 << 20}}}, "")
	mp := j.Passes[len(j.Passes)-1]
	if mp.WholeDisks != 1 || mp.Whole != 32<<20 || !strings.Contains(passLine(&mp), "1 disk(s) of 32.0 MiB had no record of it and were compared in full; on the others only that and a check sample of 21.0 MiB were read") {
		t.Fatalf("mixed pass: %d disk(s), %d bytes, line %q", mp.WholeDisks, mp.Whole, passLine(&mp))
	}
}

// The sender reads a sample of the areas the source platform calls unused.
// When one holds data the copy goes on and reads everything, and says so.
// The manager then keeps that for the job, over restarts of the source's
// process and of itself, and every later copy is told not to ask the
// platform. An older source ends the copy with the error instead: the same
// decision, and the copy is repeated by itself.
func TestWrongListOfUnusedAreasIsRememberedForTheJob(t *testing.T) {
	for _, old := range []bool{false, true} {
		m, _ := collectorManager(t, t.TempDir())
		m.mu.Lock()
		src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now()}
		rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), IPs: []string{"192.0.2.9"}}
		m.Nodes["s"], m.Nodes["r"] = src, rcv
		j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t"}
		m.Jobs["j1"] = j
		syncCmd := func() Command {
			t.Helper()
			src.queue = nil
			if err := m.startPass(j, false); err != nil {
				t.Fatal(err)
			}
			for _, c := range src.queue {
				if c.Cmd == "sync" {
					return c
				}
			}
			t.Fatalf("no sync command queued: %+v", src.queue)
			return Command{}
		}
		if c := syncCmd(); c.NoAlloc {
			t.Fatal("the first copy was told not to ask the platform")
		}
		if old {
			m.passDone(j, nil, "giving up after 21 attempts: disk 0 (Hard disk 1): "+(&transfer.AllocWrongError{Disk: 0, Offset: 13181648896}).Error())
			if j.RetryAt == nil {
				t.Fatalf("old source: the copy is not repeated by itself: state %q detail %q", j.State, j.Detail)
			}
		} else {
			m.passDone(j, &transfer.SendResult{AllocWrong: true, Disks: []transfer.DiskStats{{Size: 64 << 20, Blocks: 64, AllocWrong: 3}}}, "")
			if j.State != "synced" {
				t.Fatalf("the copy that read everything is complete, state %q (%s)", j.State, j.Detail)
			}
		}
		if !j.NoAlloc {
			t.Fatalf("old=%v: not remembered for the job", old)
		}
		said := false
		for _, l := range j.Log {
			if strings.Contains(l, "list of unused disk areas was caught being wrong") && (old || strings.Contains(l, "3 block(s)")) {
				said = true
			}
		}
		if !said {
			t.Fatalf("old=%v: the job's log does not say it: %v", old, j.Log)
		}
		saved, _ := json.Marshal(j)
		var back Job
		if err := json.Unmarshal(saved, &back); err != nil || !back.NoAlloc {
			t.Fatalf("not kept over a manager restart: %v %s", err, saved)
		}
		j.State, j.RetryAt = "ready", nil
		if c := syncCmd(); !c.NoAlloc {
			t.Fatalf("old=%v: the next copy was not told", old)
		}
		m.mu.Unlock()
	}
}
