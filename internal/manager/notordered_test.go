package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/proto"
	"hcimig/internal/transfer"
)

// strayJob: a source and a new VM with a job that is ready for its first copy.
func strayJob(t *testing.T) (*Manager, *Job, *Node, *Node) {
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1)}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: proto.NewToken(), Spec: &dest.VMSpec{Name: "j1"}}
	m.Jobs["j1"] = j
	return m, j, src, rcv
}

// Which copies are over, along the ways that their numbers take.
func TestWhichCopiesAreOver(t *testing.T) {
	m, j, src, _ := strayJob(t)
	over := func(when string, want int) {
		t.Helper()
		if o := m.copiesOver("r"); o == nil || o.Job != "j1" || o.Pass != want {
			t.Fatalf("%s: %+v, want %d", when, o, want)
		}
	}
	start := func() {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()
		src.LastSeen = time.Now()
		if err := m.startPass(j, false); err != nil || j.State != "syncing" {
			t.Fatalf("%v, job %s", err, j.State)
		}
	}
	report := func(r Report) {
		t.Helper()
		r.Job = "j1"
		if err := m.report("s", "a", &r); err != nil {
			t.Fatal(err)
		}
	}
	over("before the first copy", 0)
	start()
	over("the first one runs", 0)
	report(Report{Pass: 1, Done: true, Result: &transfer.SendResult{}})
	over("the first one ended", 1)

	// The second is refused by a busy source: its number is used again.
	start()
	over("the second was ordered", 1)
	report(Report{Pass: 2, Done: true, Error: SourceBusy})
	over("the source did not take it", 1)
	m.mu.Lock()
	j.SourceWait, src.ending = nil, nil
	m.mu.Unlock()
	start()
	over("ordered again", 1)

	// It is given up while the source is silent, which may be at it still.
	m.mu.Lock()
	src.LastSeen = time.Now().Add(-m.silentAfter - time.Second)
	m.mu.Unlock()
	m.schedulerTick()
	over("the second was given up", 1)
	start()
	over("the third was ordered: the source may still be at the second", 1)
	report(Report{Pass: 3, Progress: &transfer.Progress{Phase: "opening"}})
	over("the source reads for the third", 2)
	report(Report{Pass: 3, Done: true, Error: "the source disk could not be read"})
	over("the third failed", 3)

	// A person stops one.
	start()
	over("the fourth runs", 3)
	m.mu.Lock()
	m.passStopped(j, false, "")
	m.mu.Unlock()
	over("the fourth was stopped, and the source did not answer", 4)
	if o := m.copiesOver("s"); o != nil {
		t.Errorf("a source is told %+v", o)
	}
}

// The new VM hears it with every answer to its poll.
func TestANewVMIsToldWhichCopiesAreOver(t *testing.T) {
	defer func(d time.Duration) { PollWait = d }(PollWait)
	PollWait = 0
	m, j, _, _ := strayJob(t)
	m.mu.Lock()
	j.PassNo, j.State, j.Passes = 2, "synced", []Pass{{OK: true, Seconds: 1}, {OK: true, Seconds: 1}}
	m.mu.Unlock()
	poll := func(id, secret string) (out struct{ Over *CopiesOver }) {
		t.Helper()
		req, _ := http.NewRequest("POST", "/api/node/poll", strings.NewReader("{}"))
		req.Header.Set("X-Hcimig-Node", id+":"+secret)
		w := &answerTo{h: http.Header{}}
		m.hPoll(w, req)
		if err := json.Unmarshal(w.b.Bytes(), &out); err != nil {
			t.Fatalf("%v: %s", err, w.b.String())
		}
		return out
	}
	if o := poll("r", "b").Over; o == nil || *o != (CopiesOver{"j1", 2}) {
		t.Errorf("the new VM is told %+v", o)
	}
	if o := poll("s", "a").Over; o != nil {
		t.Errorf("the source is told %+v", o)
	}
}

type answerTo struct {
	h http.Header
	b bytes.Buffer
}

func (a *answerTo) Header() http.Header         { return a.h }
func (a *answerTo) Write(p []byte) (int, error) { return a.b.Write(p) }
func (a *answerTo) WriteHeader(int)             {}

// The relay hands on a session of the copy that is under way, and no other: the
// sender is told why, the new VM hears nothing of it and keeps its place, and
// the machine's record says it once.
func TestTheRelayTakesOnlyTheCopyThatIsUnderWay(t *testing.T) {
	m, j, _, _ := strayJob(t)
	r := newRelayEnds(t, m)
	m.mu.Lock()
	j.PassNo, j.State, j.Passes = 2, "synced", []Pass{{OK: true, Seconds: 1}, {OK: true, Seconds: 1}}
	m.mu.Unlock()
	session := func(pass int) (atVM, atSource string, waits bool) {
		t.Helper()
		vm, vc, err := r.join(proto.RoleReceiver, "j1", j.Token)
		if err != nil {
			t.Fatal(err)
		}
		snd, sc, err := r.join(proto.RoleSender, "j1", j.Token)
		if err != nil {
			t.Fatal(err)
		}
		defer sc.Close()
		defer vc.Close()
		type said struct{ m, err string }
		vmGot := make(chan said, 1)
		go func() {
			var h transfer.Msg
			if err := vm.ReadJSON(&h); err != nil {
				vmGot <- said{err: err.Error()}
				return
			}
			vm.WriteJSON(transfer.Msg{Op: "hello_ok"})
			vmGot <- said{m: h.Op}
		}()
		snd.WriteJSON(transfer.Msg{Op: "hello", Pass: pass})
		sc.SetReadDeadline(time.Now().Add(5 * time.Second))
		var a transfer.Msg
		if err := snd.ReadJSON(&a); err != nil {
			t.Fatalf("copy %d: the source got no answer: %v", pass, err)
		}
		m.locked(func() { waits = m.parked["j1"] != nil })
		sc.Close()
		vc.Close()
		return (<-vmGot).m, a.Op + a.Error, waits
	}
	refused := func(when string, passes ...int) {
		t.Helper()
		for _, p := range passes {
			if vm, src, waits := session(p); vm != "" || !waits || !transfer.IsNotOrdered(src) {
				t.Errorf("%s: copy %d: the new VM got %q (still waits: %v), the source %q", when, p, vm, waits, src)
			}
		}
	}
	taken := func(when string, passes ...int) {
		t.Helper()
		for _, p := range passes {
			if vm, src, waits := session(p); vm != "hello" || waits || src != "hello_ok" {
				t.Errorf("%s: copy %d: the new VM got %q (still waits: %v), the source %q", when, p, vm, waits, src)
			}
		}
	}
	refused("nothing is under way", 1, 1, 2, 3, 0)
	m.mu.Lock()
	n := 0
	for _, l := range j.Log {
		if strings.Contains(l, "copy 1 of this machine is not under way") {
			n++
		}
	}
	if n != 1 || j.State != "synced" {
		t.Errorf("said %d times, job %s:\n%s", n, j.State, strings.Join(j.Log, "\n"))
	}
	j.PassNo, j.State, j.Passes = 3, "syncing", append(j.Passes, Pass{Start: time.Now()})
	m.mu.Unlock()
	taken("the third copy runs", 3, 0)
	refused("the third copy runs", 2, 4)
	m.mu.Lock()
	j.State, j.LostPass, j.Passes[2].Seconds = "failed", 3, 1
	m.mu.Unlock()
	taken("the third copy was given up, and its source may be at it still", 3)
	refused("the third copy was given up", 2)
}

// A copy that the new VM refused as over is made again: the source was at an
// earlier one, and no person has anything to do first.
func TestARefusedEarlierCopyIsMadeAgain(t *testing.T) {
	m, j, _, _ := strayJob(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	m.passDone(j, nil, "waiting for the destination to accept the disks: receiver: "+transfer.NotOrdered(1).Error())
	if j.State != "failed" || j.RetryAt == nil || strings.Contains(j.Detail, "connection lost") {
		t.Fatalf("job %s (%s), a try planned: %v", j.State, j.Detail, j.RetryAt != nil)
	}
}

// says has the new VM poll with what it says of itself; what it is told to do.
func says(t *testing.T, m *Manager, run string, passes int, written int64) []Command {
	t.Helper()
	b, _ := json.Marshal(transfer.Status{Run: run, Passes: passes, Written: written, Phase: "idle"})
	cmds, err := m.poll("r", "b", b, 0)
	if err != nil {
		t.Fatal(err)
	}
	return cmds
}

// A new VM of an older build, which the source reaches directly, took a session
// of a copy that was over. The migration does not count as copied any more, the
// new VM is not tested, and the copy that compares everything is made at once.
func TestAStrayCopyOnAnOlderNewVM(t *testing.T) {
	setup := func() (*Manager, *Job, *Node) {
		m, j, src, _ := strayJob(t)
		m.mu.Lock()
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		m.mu.Unlock()
		says(t, m, "run1", 1, 100)
		if err := m.report("s", "a", &Report{Job: "j1", Pass: 1, Done: true, Result: &transfer.SendResult{Memo: &transfer.PassMemo{Seal: "x"}}}); err != nil {
			t.Fatal(err)
		}
		says(t, m, "run1", 2, 150) // its own second session, after a broken connection
		says(t, m, "run1", 2, 150)
		if j.State != "synced" || j.RecordLost != nil {
			t.Fatalf("job %s, %+v", j.State, j.RecordLost)
		}
		return m, j, src
	}

	m, j, src := setup()
	says(t, m, "run1", 3, 150) // a session that wrote nothing
	if j.State != "synced" {
		t.Fatalf("job %s", j.State)
	}
	var token string
	m.locked(func() { src.queue, token = nil, j.Token })
	told := says(t, m, "run1", 3, 175)
	m.mu.Lock()
	if j.State != "syncing" || j.PassNo != 2 || j.Memo != nil || j.RecordLost == nil || !j.RecordLost.Stray {
		t.Fatalf("job %s at copy %d, record %+v", j.State, j.PassNo, j.RecordLost)
	}
	if c := src.queue[len(src.queue)-1]; c.Cmd != "sync" || !c.NoRecord || c.Last != nil {
		t.Errorf("the copy ordered: %+v", c)
	}
	dropped, served := false, ""
	for _, c := range told {
		dropped = dropped || c.Cmd == "drop"
		if c.Cmd == "serve" {
			served = c.Token
		}
	}
	if !dropped || served == token || served != j.Token || src.queue[len(src.queue)-1].Token != served {
		t.Errorf("the machine that sent it is let in again: dropped %v, another token %v", dropped, served != token)
	}
	if log := strings.Join(j.Log, "\n"); !strings.Contains(log, "that this manager did not order wrote to the new VM") {
		t.Errorf("not said:\n%s", log)
	}
	// A person pauses the machine and lets it go on, then stops the copy: its
	// disks are not right before one has ended well.
	m.mu.Unlock()
	act := func(what string) {
		t.Helper()
		if err := m.Action("j1", what, ""); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	ends := func(pass int) {
		t.Helper()
		if err := m.report("s", "a", &Report{Job: "j1", Pass: pass, Done: true, Stopped: true, Error: StoppedByOperator}); err != nil {
			t.Fatal(err)
		}
		if j.State != "failed" || j.FailedStep != "pass.done" || !strings.Contains(j.Detail, "a mixture of two states") {
			t.Errorf("copy %d ended by a person: job %s at %q: %s", pass, j.State, j.FailedStep, j.Detail)
		}
	}
	act("pause")
	ends(2)
	act("resume")
	if j.State != "syncing" || j.PassNo != 3 {
		t.Fatalf("resumed: job %s at copy %d (%s)", j.State, j.PassNo, j.Detail)
	}
	act("stop")
	ends(3)
	act("sync")
	m.mu.Lock()
	if c := src.queue[len(src.queue)-1]; c.Pass != 4 || !c.NoRecord {
		t.Errorf("the copy ordered by a person: %+v", c)
	}
	m.mu.Unlock()
	if err := m.report("s", "a", &Report{Job: "j1", Pass: 4, Done: true, Result: &transfer.SendResult{}}); err != nil {
		t.Fatal(err)
	}
	if j.State != "synced" || j.strayWrote() != nil {
		t.Fatalf("after the copy that puts it right: job %s, %v", j.State, j.strayWrote())
	}

	// Its source is not there: nothing is started from the new VM meanwhile.
	m, j, src = setup()
	m.locked(func() { src.LastSeen = time.Now().Add(-time.Hour) })
	says(t, m, "run1", 3, 175)
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "failed" || j.RetryAt == nil {
		t.Fatalf("job %s (%s), a try planned: %v", j.State, j.Detail, j.RetryAt != nil)
	}
	for what, err := range map[string]error{"a test": m.testStart(j), "Boot from own disk": m.startByHand(j, ""), "the end of a cutover": m.switchDestination(j, true, true)} {
		if err == nil || !strings.Contains(err.Error(), "mixture") {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// A new VM that was restarted, or whose own copy is under way, is no stray one.
func TestWhatIsNoStrayCopy(t *testing.T) {
	m, j, src, _ := strayJob(t)
	m.mu.Lock()
	j.PassNo, j.State, j.Passes = 1, "synced", []Pass{{OK: true, Seconds: 1}}
	src.LastSeen = time.Now().Add(-time.Hour) // nothing starts
	m.mu.Unlock()
	says(t, m, "run1", 1, 100)
	says(t, m, "run2", 2, 200)
	if j.RecordLost == nil || j.RecordLost.Stray {
		t.Fatalf("after a restart: %+v", j.RecordLost)
	}
	m.mu.Lock()
	j.RecordLost, j.State, j.PassNo, j.LostPass = nil, "failed", 2, 2
	j.Passes = append(j.Passes, Pass{Seconds: 1, Error: "the source has not reported"})
	m.mu.Unlock()
	says(t, m, "run2", 2, 200)
	says(t, m, "run2", 3, 300) // the source is at it still
	if j.RecordLost != nil {
		t.Fatalf("a copy that goes on: %+v", j.RecordLost)
	}
}
