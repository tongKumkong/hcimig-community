package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

func cmdsOf(m *Manager, n *Node) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, c := range n.queue {
		out = append(out, c.Cmd)
	}
	return out
}

func TestStopConfirmedBySource(t *testing.T) {
	m, j, src, _ := retryRig(t)
	m.stopWait = time.Hour
	rcv := m.Nodes[j.Receiver]
	if err := m.Action(j.ID, "stop", ""); err == nil || !strings.Contains(err.Error(), "no copy is running") {
		t.Fatalf("stop with nothing running: %v", err)
	}
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	pass := j.PassNo
	m.mu.Lock()
	j.Progress = &transfer.Progress{TotalSize: 100, TotalDone: 40, SentBytes: 30, Phase: "syncing"}
	m.mu.Unlock()
	if err := m.Action(j.ID, "stop", ""); err != nil {
		t.Fatal(err)
	}
	if j.Stopping == nil || j.State != "syncing" || !strings.HasPrefix(j.Detail, "stopping") {
		t.Fatalf("while stopping: %+v %s %q", j.Stopping, j.State, j.Detail)
	}
	if c := lastCmd(m, src); c.Cmd != "abort" || c.Job != j.ID || c.Pass != pass {
		t.Fatalf("source got %+v", c)
	}
	if c := lastCmd(m, rcv); c.Cmd != "drop" || c.Job != j.ID {
		t.Fatalf("destination VM got %+v", c)
	}
	// The source confirms: the pass ended with a connection error.
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: pass, Done: true, Stopped: true, Error: "stopped by the operator"}); err != nil {
		t.Fatal(err)
	}
	p := j.Passes[len(j.Passes)-1]
	if j.State != "ready" || j.Stopping != nil || j.RetryAt != nil || !p.Stopped || p.OK || p.Error != StoppedByOperator || j.FailedStep != "" {
		t.Fatalf("after the stop: state %s retry %v pass %+v failed %q", j.State, j.RetryAt, p, j.FailedStep)
	}
	// A first copy compares every block: the words for it (pausedGoesOn),
	// not "what the source wrote since the last good copy" (there is none).
	if !strings.Contains(j.Detail, "What was copied is kept: its next copy compares every block again") || strings.Contains(j.Detail, "since the last good copy") {
		t.Errorf("detail: %q", j.Detail)
	}
	// Usable again: the next copy starts, and the job can be removed.
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatalf("next copy after a stop: %v", err)
	}
	// A late repeated confirmation of the stopped pass changes nothing.
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: pass, Done: true, Error: "stopped by the operator"})
	if j.State != "syncing" {
		t.Fatalf("a late report of the stopped pass ended the new one: %s", j.State)
	}
	// A pass that had a good copy before goes back to synced.
	m.mu.Lock()
	m.passDone(j, &transfer.SendResult{}, "")
	m.mu.Unlock()
	m.Action(j.ID, "sync", "")
	m.Action(j.ID, "stop", "")
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Error: "use of closed network connection"})
	if j.State != "synced" || j.RetryAt != nil {
		t.Fatalf("stop after a good copy: %s retry %v (a closed connection after a stop is not retried)", j.State, j.RetryAt)
	}
	if err := m.Action(j.ID, "delete", ""); err != nil {
		t.Fatalf("delete after a stop: %v", err)
	}
	n := 0
	for _, e := range m.tr.Recent(5000) {
		if e.Step == "pass.stop" && e.Ph == trace.PhOK && strings.Contains(e.Msg, "confirmed") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d confirmed stops in the trail, want 2", n)
	}
}

func TestStopWithUnresponsiveSource(t *testing.T) {
	m, j, src, _ := retryRig(t)
	m.stopWait = 150 * time.Millisecond
	m.Action(j.ID, "sync", "")
	pass := j.PassNo
	if err := m.Action(j.ID, "stop", ""); err != nil {
		t.Fatal(err)
	}
	// Nothing comes back from the source.
	deadline := time.Now().Add(3 * time.Second)
	for {
		m.mu.Lock()
		st := j.State
		m.mu.Unlock()
		if st == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pass was not closed after the wait: %s", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
	m.mu.Lock()
	p := j.Passes[len(j.Passes)-1]
	ok := p.Stopped && j.Stopping == nil && j.RetryAt == nil
	m.mu.Unlock()
	if !ok {
		t.Fatalf("pass %+v", p)
	}
	found := false
	for _, e := range m.tr.Recent(5000) {
		if e.Step == "pass.stop" && e.Level == trace.Info && strings.Contains(e.Msg, "did not confirm") && strings.Contains(e.Msg, "starts when the source is free") {
			found = true
		}
	}
	if !found {
		t.Error("no trail event saying the source did not confirm")
	}
	// The source answers much later: ignored.
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: pass, Done: true, Error: "connection reset by peer"})
	if j.State != "ready" || j.RetryAt != nil {
		t.Fatalf("late answer changed the job: %s %v", j.State, j.RetryAt)
	}
}

func TestStopCancelsRetries(t *testing.T) {
	m, j, _, _ := retryRig(t)
	m.Action(j.ID, "sync", "")
	m.mu.Lock()
	m.passDone(j, nil, "connection reset by peer")
	m.mu.Unlock()
	if j.RetryAt == nil {
		t.Fatal("no retry scheduled")
	}
	// Stop while only an automatic retry is pending: it is cancelled.
	if err := m.Action(j.ID, "stop", ""); err != nil {
		t.Fatalf("stop with a pending retry: %v", err)
	}
	if j.RetryAt != nil || j.RetryNo != 0 {
		t.Fatal("stop did not cancel the pending retry")
	}
	// During a retried pass: stopping it ends the retries too.
	m.mu.Lock()
	m.passDone(j, nil, "connection reset by peer")
	j.RetryAt = func() *time.Time { x := m.now().Add(-time.Second); return &x }()
	m.Nodes[j.SourceNode].LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
	m.runRetry(j)
	m.mu.Unlock()
	if j.State != "syncing" || j.RetryNo == 0 {
		t.Fatalf("retry did not start: %s %d", j.State, j.RetryNo)
	}
	m.stopWait = time.Hour
	m.Action(j.ID, "stop", "")
	src := m.Nodes[j.SourceNode]
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Stopped: true, Error: "giving up after 3 attempts: connection reset"})
	if j.RetryAt != nil || j.RetryNo != 0 || j.State == "failed" {
		t.Fatalf("a stopped retry is retried again: %s %v %d", j.State, j.RetryAt, j.RetryNo)
	}
}

func TestStopRefusedDuringAdaptation(t *testing.T) {
	m, j, src, _ := retryRig(t)
	m.stopWait = time.Hour
	atOnce(m, j)
	if err := m.Action(j.ID, "cutover", ""); err != nil {
		t.Fatal(err)
	}
	// The final copy runs: stopping is allowed.
	if err := m.Action(j.ID, "stop", ""); err != nil {
		t.Fatalf("stop during the final copy: %v", err)
	}
	if c := lastCmd(m, m.Nodes[j.Receiver]); c.Cmd == "drop" {
		t.Fatal("during the cutover's last copy the destination VM is told to drop only when the source does not answer")
	}
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Stopped: true, Error: "stopped by the operator"})
	if j.State != "ready" || !strings.Contains(j.Detail, "stopped before anything was switched") {
		t.Fatalf("after stopping the cutover copy: %s %q", j.State, j.Detail)
	}
	// Again; this time the data is in and the guest is being adapted.
	m.Action(j.ID, "cutover", "")
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Progress: &transfer.Progress{TotalSize: 1, TotalDone: 1, Phase: "finalizing"}})
	if err := m.Action(j.ID, "stop", ""); err == nil || !strings.Contains(err.Error(), "cannot be stopped") {
		t.Fatalf("stop during the adaptation: %v", err)
	}
	if v := viewJob(t, m, j.ID); v["adapting"] != true {
		t.Errorf("the state does not say the adaptation runs: %v", v["adapting"])
	}
	if j.Stopping != nil || cmdsOf(m, src)[len(cmdsOf(m, src))-1] == "abort" {
		t.Fatal("an abort was sent during the adaptation")
	}
	// The destination VM's own word counts too (the source's progress may lag).
	m.mu.Lock()
	j.Progress = nil
	m.Nodes[j.Receiver].Status = json.RawMessage(`{"phase":"finalizing"}`)
	m.mu.Unlock()
	if err := m.Action(j.ID, "stop", ""); err == nil {
		t.Fatal("stop allowed while the destination VM adapts the guest")
	}
	// The source refuses a stop that arrives after the adaptation began.
	m.mu.Lock()
	m.Nodes[j.Receiver].Status = nil
	m.mu.Unlock()
	if err := m.Action(j.ID, "stop", ""); err != nil {
		t.Fatal(err)
	}
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, StopRefused: "the destination VM is already adapting the guest"})
	if j.Stopping != nil || j.State != "cutover" || j.Detail != finalRunning {
		t.Fatalf("after the source refused: %+v %s %q", j.Stopping, j.State, j.Detail)
	}
}

func viewJob(t *testing.T, m *Manager, id string) map[string]interface{} {
	b, _ := json.Marshal(m.View())
	var v struct {
		Jobs []map[string]interface{} `json:"jobs"`
	}
	json.Unmarshal(b, &v)
	for _, j := range v.Jobs {
		if j["id"] == id {
			return j
		}
	}
	t.Fatal("job not in the view")
	return nil
}

// After a stop, the Hyper-V host (and a collector: same rule) can be removed
// and so can the job; during the copy both are refused.
func TestRemovalWorksAfterStop(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	m.stopWait = time.Hour
	files := &inventory.AgentFiles{OS: "windows", Program: `C:\hcimig.exe`, SystemDrive: "C:"}
	host, _ := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test", AgentFiles: files}, "10.1.1.5")
	pollCmds(t, m, host, hostStatus(time.Now()))
	vm := agentWithFiles(t, m, "erp-hv", "00:15:5d:00:00:01", nil)
	m.mu.Lock()
	vm.Via = "HV01"
	m.mu.Unlock()
	j, _ := readyJob(t, m, vm, &Job{})
	m.Action(j.ID, "sync", "")
	if code, _ := api(t, m, srv, "DELETE", "/api/connections/HV01", nil); code != 400 {
		t.Fatalf("host removal during a copy: %d", code)
	}
	if err := m.Action(j.ID, "delete", ""); err == nil {
		t.Fatal("job removal during a copy")
	}
	if code, _ := api(t, m, srv, "POST", "/api/jobs/"+j.ID+"/stop", nil); code != 200 {
		t.Fatalf("stop through the API: %d", code)
	}
	m.report(vm.ID, vm.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Stopped: true, Error: "stopped by the operator"})
	if code, out := api(t, m, srv, "DELETE", "/api/connections/HV01", nil); code != 200 {
		t.Fatalf("host removal after the stop: %d %v", code, out)
	}
	if err := m.Action(j.ID, "delete", ""); err != nil {
		t.Fatalf("job removal after the stop: %v", err)
	}
}

// A compare of everything that a person asked for and then stopped is not
// done again by itself: the next copy and the cutover are ordinary ones
// (the lab, 2026-12-05: the cutover re-read everything). One the tool
// needs for its own reason stays.
func TestStoppedVerifyIsNotRepeated(t *testing.T) {
	m, j, src, _ := retryRig(t)
	m.stopWait = time.Hour
	if err := m.Action(j.ID, "verify", ""); err != nil {
		t.Fatal(err)
	}
	if !j.RehashNext || !j.RehashAsked || !j.Passes[len(j.Passes)-1].Rehash {
		t.Fatalf("verify: next %v asked %v pass %+v", j.RehashNext, j.RehashAsked, j.Passes[len(j.Passes)-1])
	}
	m.Action(j.ID, "stop", "")
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Stopped: true, Error: "stopped by the operator"})
	if j.RehashNext || j.RehashAsked {
		t.Fatalf("after the stop: next %v asked %v, want neither", j.RehashNext, j.RehashAsked)
	}
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	if j.Passes[len(j.Passes)-1].Rehash {
		t.Fatal("the copy after a stopped verify compares everything again")
	}
	m.Action(j.ID, "stop", "")
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Stopped: true, Error: "stopped by the operator"})
	// The tool's own reason: a stop does not take it away.
	m.mu.Lock()
	j.RehashNext = true
	m.mu.Unlock()
	m.Action(j.ID, "verify", "")
	m.Action(j.ID, "stop", "")
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Stopped: true, Error: "stopped by the operator"})
	if !j.RehashNext {
		t.Fatal("a compare the tool itself needs was dropped by a stop")
	}
}

// The lab, 2026-12-11: a person paused a machine while its copy ran, and
// the manager's lines said the copy was stopped by the operator. They say
// what it was: a pause.
func TestPersonsPauseIsSaidAsAPause(t *testing.T) {
	m, j, src, _ := retryRig(t)
	m.stopWait = time.Hour
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	pass := j.PassNo
	if err := m.Action(j.ID, "pause", ""); err != nil {
		t.Fatal(err)
	}
	// The source and the new VM are told that it is a person's pause, so
	// that they say paused as the manager does.
	if c := lastCmd(m, src); c.Cmd != "abort" || !c.PersonPause || c.Paused {
		t.Fatalf("the source's order: %+v", c)
	}
	if c := lastCmd(m, m.Nodes[j.Receiver]); c.Cmd != "drop" || !c.PersonPause || c.Paused {
		t.Fatalf("the new VM's order: %+v", c)
	}
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: pass, Done: true, Stopped: true, Error: "stopped by the operator"}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.Passes[len(j.Passes)-1].Compared = 1 << 20
	e := earlierPass(j)
	m.mu.Unlock()
	if e == nil || e.How != "paused" {
		t.Fatalf("the next copy's word for it: %+v", e)
	}
	var said []string
	for _, e := range m.tr.Recent(5000) {
		if e.Step == "pass.stop" || e.Step == "pass.done" {
			said = append(said, e.Msg)
		}
	}
	all := strings.Join(said, "\n")
	if !strings.Contains(all, "pause asked by the operator (nothing starts by itself until it is resumed): the source ends copy") ||
		!strings.Contains(all, "copy paused by the operator; the source confirmed") || !strings.Contains(all, "copy paused by the operator (what was copied is kept)") ||
		strings.Contains(all, "stopped by the operator") || !strings.HasPrefix(j.Detail, "the copy was paused by a person") {
		t.Fatalf("lines:\n%s\ndetail: %q", all, j.Detail)
	}
	// A person's stop is still said as a stop.
	m.Action(j.ID, "resume", "")
	m.Action(j.ID, "sync", "")
	m.Action(j.ID, "stop", "")
	if c := lastCmd(m, src); c.Cmd != "abort" || c.PersonPause {
		t.Fatalf("a stop's order: %+v", c)
	}
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Stopped: true, Error: "stopped by the operator"})
	if !strings.HasPrefix(j.Detail, "the copy was stopped by a person") {
		t.Fatalf("a stop: %q", j.Detail)
	}
}
