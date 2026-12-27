package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

func watchSetup(t *testing.T, final bool) (*Manager, *Job, *Node, *Node) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", JobID: "j1", wake: make(chan struct{}, 1)}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "synced", Destination: "manual", Path: "auto", Token: "t", Spec: &dest.VMSpec{Name: "j1"}}
	m.Jobs["j1"] = j
	if err := m.startPass(j, final); err != nil {
		t.Fatal(err)
	}
	return m, j, src, rcv
}

func rcvSays(rcv *Node, phase, lastErr string) {
	rcv.Status, _ = json.Marshal(transfer.Status{Phase: phase, LastError: lastErr, Updated: time.Now()})
}

// The reader enrolls again during a cutover's final pass: the pass ends
// with the cause and is tried again by itself.
func TestPassWatchReaderRestarted(t *testing.T) {
	m, j, src, _ := watchSetup(t, true)
	pollAs(t, m, src, "", &NodeRuns{}) // it has the order
	if _, err := m.register(&RegisterReq{ID: "s", Secret: "a", Kind: "agent", Name: "src"}, "192.0.2.77"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	log := strings.Join(j.Log, "\n")
	if j.State != "failed" || j.RetryAt == nil || !j.RetryFinal || !strings.Contains(log, "reader was restarted") || !strings.Contains(log, "the final copy is started again by itself") {
		t.Fatalf("%s retry %v final %v\n%s", j.State, j.RetryAt, j.RetryFinal, log)
	}
}

// The receiver ended its session and the reader is silent: ended after the
// adaptive limit, not before; never while the guest is adapted.
func TestPassWatchReceiverFailedAndReaderSilent(t *testing.T) {
	m, j, _, rcv := watchSetup(t, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	start := time.Now().Add(-90 * time.Second)
	j.Passes[len(j.Passes)-1].Start = start
	rcvSays(rcv, "failed", "disk 0: write: i/o timeout")
	m.passWatchTick()
	if j.State != "syncing" {
		t.Fatalf("ended before the limit: %s", j.State)
	}
	// Reports came every 2 minutes in this pass: the limit is 8.
	j.Passes[len(j.Passes)-1].Start = time.Now().Add(-20 * time.Minute)
	j.progressSeen(time.Now().Add(-11 * time.Minute))
	j.progressSeen(time.Now().Add(-9 * time.Minute))
	j.progressSeen(time.Now().Add(-7 * time.Minute))
	m.passWatchTick()
	if l := j.silenceLimit(); j.State != "syncing" || l < 8*time.Minute-time.Second || l > 8*time.Minute+time.Second {
		t.Fatalf("ended within the adaptive limit: %s %s", j.State, j.silenceLimit())
	}
	j.progAt = time.Now().Add(-9 * time.Minute)
	m.passWatchTick()
	if j.State != "failed" || j.RetryAt == nil || !strings.Contains(j.Detail, "connection lost") {
		t.Fatalf("not ended: %s %q", j.State, j.Detail)
	}
	// The source was still at it and reports on that pass again: the pass
	// is taken up, nothing is started anew (on the lab, 2026-12-05, the
	// reports were ignored because the pass was not marked as lost).
	if j.LostPass != j.PassNo {
		t.Fatalf("the ended pass is not marked as lost: LostPass %d, pass %d", j.LostPass, j.PassNo)
	}
	if !m.resumeLost(j, &Report{Pass: j.PassNo}) || j.State != "syncing" || j.RetryAt != nil || j.LostPass != 0 {
		t.Fatalf("a report on the lost pass did not take it up: %s retry %v lost %d", j.State, j.RetryAt, j.LostPass)
	}
}

func TestPassWatchLeavesTheAdaptationAlone(t *testing.T) {
	m, j, _, rcv := watchSetup(t, true)
	m.mu.Lock()
	j.Passes[len(j.Passes)-1].Start = time.Now().Add(-30 * time.Minute)
	rcvSays(rcv, "finalizing", "")
	m.passWatchTick()
	m.mu.Unlock()
	if _, err := m.register(&RegisterReq{ID: "s", Secret: "a", Kind: "agent", Name: "src"}, "192.0.2.77"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "cutover" {
		t.Fatalf("a pass in the guest adaptation was ended: %s", j.State)
	}
	// A receiver idle since before the pass says nothing about it.
	j.Passes[len(j.Passes)-1].Start = time.Now().Add(time.Second)
	rcvSays(rcv, "idle", "")
	m.passWatchTick()
	if j.State != "cutover" {
		t.Fatalf("ended on an older receiver status: %s", j.State)
	}
}

// O (lab): the reader keeps reporting the same numbers every 2 s while it
// is stuck, and the new VM's session ended with EOF. Those reports are not
// progress: the job says what it last heard, the machine is a problem, and
// the pass is ended and tried again by the existing machinery.
func TestPassWatchStuckReaderThatStillReports(t *testing.T) {
	m, j, src, rcv := watchSetup(t, false)
	m.mu.Lock()
	start := time.Now().Add(-35 * time.Minute)
	j.Passes[len(j.Passes)-1].Start = start
	m.mu.Unlock()
	same := &transfer.Progress{Disk: 0, Disks: 1, TotalDone: 360 << 10, ReadBytes: 360 << 10, Phase: "syncing"}
	report := func() {
		p := *same
		if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Progress: &p, Pass: j.PassNo}); err != nil {
			t.Fatal(err)
		}
	}
	report() // the first report: the copy moved once
	m.mu.Lock()
	j.progAt = start.Add(time.Minute) // its last advance, long ago
	m.mu.Unlock()
	report() // the same numbers again, now
	m.mu.Lock()
	defer m.mu.Unlock()
	if !j.progAt.Equal(start.Add(time.Minute)) {
		t.Fatal("a report with the same numbers counted as progress")
	}
	// The session has not ended yet: the job says what it last heard.
	rcvSays(rcv, "syncing", "")
	m.passWatchTick()
	if j.State != "syncing" || j.Heard == nil || !strings.Contains(j.Heard.Text, "no progress from the source since") || j.Heard.SessionOver {
		t.Fatalf("heard: %s %+v", j.State, j.Heard)
	}
	if r := m.jobRow(j, m.rowContext()); r.Cause == "pass-session-ended" {
		t.Fatalf("a problem before the session ended: %+v", r)
	}
	// The session ended with EOF: a problem, then ended and tried again.
	rcvSays(rcv, "failed", "EOF")
	j.progAt = time.Now().Add(-90 * time.Second) // within the 2-minute floor
	m.passWatchTick()
	if j.Heard == nil || !j.Heard.SessionOver || !strings.Contains(j.Heard.Text, "the new VM's session ended at") || !strings.Contains(j.Heard.Text, "with EOF") {
		t.Fatalf("heard after EOF: %+v", j.Heard)
	}
	if r := m.jobRow(j, m.rowContext()); r.Group != "problem" || r.Cause != "pass-session-ended" {
		t.Fatalf("row: %+v", r)
	}
	j.progAt = start.Add(time.Minute)
	m.passWatchTick()
	if j.State != "failed" || j.RetryAt == nil || j.Heard != nil && j.Heard.SessionOver && passRunning(j) {
		t.Fatalf("not ended and retried: %s %v", j.State, j.RetryAt)
	}
}

// The lab, 2026-12-25: SCP did not close a disk's port for minutes after all of a
// copy was on the new VM. The reader reports the end only after that, and the copy
// was called lost and tried again, without end. (A snapshot that VMware takes long
// to remove is the same.)
func TestPassWatchLeavesAReaderThatGivesTheSourceFree(t *testing.T) {
	m, j, src, rcv := watchSetup(t, false)
	set := func(f func()) { m.mu.Lock(); defer m.mu.Unlock(); f() }
	set(func() { j.Passes[len(j.Passes)-1].Start = time.Now().Add(-40 * time.Minute) })
	says := func(p transfer.Progress) {
		t.Helper()
		if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Progress: &p, Pass: j.PassNo}); err != nil {
			t.Fatal(err)
		}
	}
	whole := transfer.Progress{Disks: 1, TotalSize: 1 << 30, TotalDone: 1 << 30, Phase: "done"}
	says(whole)
	set(func() {
		rcvSays(rcv, "idle", "")
		j.progAt = time.Now().Add(-30 * time.Minute)
		m.passWatchTick()
		if h := j.Heard; j.State != "syncing" || h == nil || !h.Freeing || h.SessionOver || !strings.Contains(h.Text, "all of this copy is on the new VM") {
			t.Fatalf("%s %+v", j.State, h)
		}
		if r := m.jobRow(j, m.rowContext()); r.Group == "problem" {
			t.Fatalf("shown as a problem: %+v", r)
		}
	})
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Done: true, Pass: j.PassNo, Result: &transfer.SendResult{}}); err != nil {
		t.Fatal(err)
	}
	set(func() {
		if j.State != "synced" || j.RetryAt != nil {
			t.Fatalf("its end: %s, retry %v", j.State, j.RetryAt)
		}
	})
	// The word of another copy, a session that failed after it, and a reader that
	// never ends say nothing of the kind.
	for what, f := range map[string]func(){
		"an earlier copy":  func() { j.progPass-- },
		"a failed session": func() { rcvSays(rcv, "failed", "EOF") },
		"not all of it":    func() { j.Progress.Phase = "syncing" },
		"stands for a day": func() { j.progAt = time.Now().Add(-24 * time.Hour) },
		"an older new VM":  func() { rcv.Status = nil; rcvSays(rcv, "failed", "") },
	} {
		set(func() {
			j.State, j.Heard, j.RetryAt = "synced", nil, nil
			if err := m.startPass(j, false); err != nil {
				t.Fatal(what, err)
			}
			j.Passes[len(j.Passes)-1].Start = time.Now().Add(-40 * time.Minute)
		})
		says(whole)
		set(func() {
			rcvSays(rcv, "idle", "")
			j.progAt = time.Now().Add(-30 * time.Minute)
			f()
			m.passWatchTick()
			if j.State != "failed" || j.RetryAt == nil {
				t.Errorf("%s: %s, retry %v", what, j.State, j.RetryAt)
			}
		})
	}
}

// The final copy is stored and adapted, and the source's platform still removes the
// snapshot (the lab, 2026-12-25: ten minutes on an SCP): the page says so, and
// a stop is refused for that reason, not for an adaptation that is over.
func TestPassWatchSaysThatAFinalCopyWaitsForItsSource(t *testing.T) {
	m, j, src, rcv := watchSetup(t, false)
	m.mu.Lock()
	j.State, j.final = "cutover", true
	j.Passes[len(j.Passes)-1].Final = true
	j.Passes[len(j.Passes)-1].Start = time.Now().Add(-40 * time.Minute)
	m.mu.Unlock()
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Progress: &transfer.Progress{Disks: 1, TotalSize: 1 << 30, TotalDone: 1 << 30, Phase: "finalizing"}, Pass: j.PassNo}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	j.progAt = time.Now().Add(-10 * time.Minute)
	rcvSays(rcv, "finalizing", "")
	m.passWatchTick()
	if h := j.Heard; h == nil || h.Freeing {
		t.Fatalf("while the system is adapted: %+v", h)
	}
	if err := m.stopPass(j); err != errAdapting {
		t.Fatalf("a stop while the system is adapted: %v", err)
	}
	rcvSays(rcv, "finalized", "")
	m.passWatchTick()
	if h := j.Heard; j.State != "cutover" || h == nil || !h.Freeing {
		t.Fatalf("%s %+v", j.State, h)
	}
	if err := m.stopPass(j); err != errReleasing || j.Stopping != nil {
		t.Fatalf("a stop while the source is released: %v", err)
	}
}

// A final copy that stands still under a reader of an older release, which does not
// say what it runs: a person is told how to go on. Nobody is told so while the copy
// is young, while the system is adapted, or where the reader's word would end it.
func TestPassWatchSaysHowToEndACopyWhoseEndWasLost(t *testing.T) {
	for name, c := range map[string]struct {
		final  bool
		still  time.Duration
		reader func(j *Job, src *Node)
		told   bool
	}{
		"an older reader":                       {true, 20 * time.Minute, nil, true},
		"not for long":                          {true, 5 * time.Minute, nil, false},
		"a copy before the cutover":             {false, 20 * time.Minute, nil, false},
		"a reader that says what it runs":       {true, 20 * time.Minute, func(j *Job, src *Node) { src.runs = &NodeRuns{Job: j.ID, Pass: j.PassNo} }, false},
		"the new VM prepares the copied system": {true, 20 * time.Minute, func(j *Job, _ *Node) { j.Progress = &transfer.Progress{Phase: "finalizing"} }, false},
	} {
		m, j, src, rcv := watchSetup(t, c.final)
		m.mu.Lock()
		j.Passes[len(j.Passes)-1].Start = time.Now().Add(-c.still)
		rcvSays(rcv, "syncing", "")
		if c.reader != nil {
			c.reader(j, src)
		}
		m.passWatchTick()
		if h := j.Heard; h == nil || h.Stop != c.told || strings.Contains(h.Text, "stop this copy and cut over again") != c.told {
			t.Errorf("%s: %+v", name, h)
		}
		if c.told {
			if err := m.stopPass(j); err != nil {
				t.Errorf("%s: it cannot be done: %v", name, err)
			}
		}
		m.mu.Unlock()
	}
}
