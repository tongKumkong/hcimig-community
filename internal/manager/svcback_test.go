package manager

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// svcRig: a Linux machine read by an agent that knows the way back, in a
// cutover whose services are stopped.
func svcRig(t *testing.T) (*Manager, *Job, *Node) {
	t.Helper()
	m, j, src, _ := retryRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Machine = &inventory.Machine{Platform: "linux", Disks: src.Machine.Disks, NICs: src.Machine.NICs}
	src.AgentFiles = &inventory.AgentFiles{InGuest: true, Program: "/usr/local/sbin/hcimig"}
	src.Knows = []string{KnowsServices}
	j.Params = map[string]string{"stop_services": "db"}
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	c := ordersOf(src, "sync")
	if len(c) == 0 || len(c[len(c)-1].StopServices) != 1 || c[len(c)-1].ServicesAlone != 900 {
		t.Fatalf("the order of the final copy: %+v", c)
	}
	m.servicesSaid(j, &ServicesReport{Stopped: []string{"app.service", "db.service"}})
	return m, j, src
}

func reportAs(t *testing.T, m *Manager, src *Node, r *Report) {
	t.Helper()
	if err := m.report(src.ID, src.Secret, r); err != nil {
		t.Fatal(err)
	}
}

// The cutover did not happen: the order to start the services stands until
// the agent has answered it. Until 2026-12-24 it was given once; an agent
// that was just being restarted, or a manager restarted before the agent
// took it, left them stopped for good.
func TestServicesOrderStandsUntilItIsAnswered(t *testing.T) {
	m, j, src := svcRig(t)
	at := time.Now()
	func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.now = func() time.Time { return at }
		j.State = "failed"
		for i := 0; i < 3; i++ {
			m.srcServicesTick()
			src.queue = nil // taken by an agent that dies with it
			at = at.Add(20 * time.Minute)
			src.LastSeen = time.Now()
		}
		m.srcServicesTick()
		if len(ordersOf(src, "start-services")) != 1 || len(j.SrcServices) == 0 {
			t.Errorf("given up without an answer: %v, %v", src.queue, j.SrcServices)
		}
		n := 0
		for _, l := range j.Log {
			if strings.Contains(l, "the source is told to start again the services") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("said %d times", n)
		}
		src.queue = nil
	}()
	reportAs(t, m, src, &Report{Job: j.ID, Pass: j.PassNo, Services: &ServicesReport{Back: true, Started: []string{"db.service", "app.service"}, Why: "the manager said so"}})
	m.mu.Lock()
	defer m.mu.Unlock()
	at = at.Add(time.Hour)
	m.srcServicesTick()
	if len(j.SrcServices)+len(j.SrcSvcStopped)+len(src.queue) != 0 {
		t.Fatalf("after the answer: %v %v %v", j.SrcServices, j.SrcSvcStopped, src.queue)
	}
}

// A service that did not start is the machine's line.
func TestServicesThatDidNotStartAreSaid(t *testing.T) {
	m, j, src := svcRig(t)
	m.mu.Lock()
	j.State, j.Detail = "failed", "the final copy failed"
	m.mu.Unlock()
	reportAs(t, m, src, &Report{Job: j.ID, Services: &ServicesReport{Back: true, Started: []string{"db.service"}, Failed: []string{"app.service: exit status 1"}}})
	m.mu.Lock()
	defer m.mu.Unlock()
	if !strings.Contains(j.Detail, "Services are still stopped on the source") || !strings.Contains(j.Detail, "app.service: exit status 1") {
		t.Fatalf("the machine's line: %q", j.Detail)
	}
}

// A final copy that failed, and the services of the source run again: the
// machine's line says so, once, beside what went wrong.
func TestAFailedCutoverSaysThatTheServicesRunAgain(t *testing.T) {
	m, j, src := svcRig(t)
	m.mu.Lock()
	j.State, j.Detail = "failed", "pass FAILED: the reader was restarted while the pass ran"
	m.mu.Unlock()
	for i := 0; i < 2; i++ {
		reportAs(t, m, src, &Report{Job: j.ID, Services: &ServicesReport{Back: true, Started: []string{"db.service", "app.service"}, Why: "the hcimig that stopped them for a final copy ended before that copy did"}})
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if want := "pass FAILED: the reader was restarted while the pass ran. The services stopped for the final copy run again on the source (db.service; app.service)"; j.Detail != want {
		t.Fatalf("the machine's line: %q\nwant %q", j.Detail, want)
	}
}

// With each poll the agent says what is stopped; the manager's answer is
// what fits its job now, whatever was lost before.
func TestServicesHeldAreAnswered(t *testing.T) {
	m, j, src := svcRig(t)
	at := time.Now()
	say := func(job, stage string) string {
		m.noteServicesHeld(src.ID, src.Secret, &ServicesHeld{Job: job, Services: []string{"db.service"}, Stage: stage})
		m.mu.Lock()
		defer m.mu.Unlock()
		out := ""
		for _, c := range src.queue {
			if c.Cmd == "start-services" || c.Cmd == CmdKeepServices {
				out += c.Cmd + " " + c.Job + ";"
			}
		}
		src.queue = nil
		at = at.Add(time.Hour)
		return out
	}
	set := func(f func()) { m.mu.Lock(); f(); m.mu.Unlock() }
	set(func() { m.now = func() time.Time { return at }; src.queue = nil })
	if got := say(j.ID, ServicesCopied); got != "" {
		t.Errorf("the cutover goes on: %q", got)
	}
	set(func() { j.State, j.SourceHold = "failed", &SourceHold{} })
	if got := say(j.ID, ServicesCopied); got != "" {
		t.Errorf("a person decides: %q", got)
	}
	set(func() { j.SourceHold = nil })
	if got := say(j.ID, ServicesCopied); got != "start-services "+j.ID+";" {
		t.Errorf("the cutover did not happen: %q", got)
	}
	set(func() { j.State = "done" })
	if got := say(j.ID, ServicesCopied); got != CmdKeepServices+" "+j.ID+";" {
		t.Errorf("the new VM took over: %q", got)
	}
	for _, stage := range []string{ServicesKept, ""} {
		if got := say(j.ID, stage); got != "" {
			t.Errorf("stage %q: %q", stage, got)
		}
	}
	// A migration this manager does not know (removed, or its data is of an
	// earlier day) has no cutover that could still happen.
	if got := say("gone", ServicesCopied); got != "start-services gone;" {
		t.Errorf("an unknown job: %q", got)
	}
	// The same poll a moment later: not again.
	at = at.Add(-time.Hour + time.Second)
	if got := say("gone", ServicesCopied); got != "" {
		t.Errorf("again at once: %q", got)
	}
	if got := say("gone", ""); got != "" {
		t.Errorf("an unknown job in the record of an older release: %q", got)
	}
}

// The cutover is still open: whether the new VM runs is not known (the manager
// was stopped while it was being started), or its hand-over to SCP failed and
// waits for a person. The source's services are neither started, beside a new
// VM that may serve already, nor left stopped for good.
func TestServicesStayStoppedWhileTheCutoverIsOpen(t *testing.T) {
	now := time.Now()
	for name, set := range map[string]func(*Job){
		"the platform is asked whether the new VM runs": func(j *Job) { j.State, j.StartOrdered = "failed", &now },
		"the hand-over to SCP failed":                   func(j *Job) { j.State, j.SCP = "done", &Handover{State: "failed", Pending: true} },
	} {
		m, j, src := svcRig(t)
		orders := func(set func()) (out []string) {
			m.mu.Lock()
			src.queue = nil
			set()
			m.srcServicesTick()
			m.mu.Unlock()
			m.noteServicesHeld(src.ID, src.Secret, &ServicesHeld{Job: j.ID, Services: []string{"db.service"}, Stage: ServicesCopied})
			m.mu.Lock()
			defer m.mu.Unlock()
			for _, c := range src.queue {
				if c.Cmd == "start-services" || c.Cmd == CmdKeepServices {
					out = append(out, c.Cmd)
				}
			}
			return out
		}
		if got := orders(func() { set(j) }); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
		m.mu.Lock()
		m.servicesBackAtRemoval(j)
		if len(ordersOf(src, "start-services")) != 1 {
			t.Errorf("%s, and the machine is removed from hcimig: %v", name, src.queue)
		}
		m.mu.Unlock()
		// The cutover is given up: they come back.
		if got := orders(func() { j.State, j.StartOrdered, j.SCP = "failed", nil, nil }); len(got) == 0 || got[0] != "start-services" {
			t.Errorf("%s, then given up: %v", name, got)
		}
	}
}

// The new VM took over: the source is told before anything else is asked of
// it; one that does not report is named, because it starts them by itself.
func TestServicesKeptWhenTheNewVMTookOver(t *testing.T) {
	for _, online := range []bool{true, false} {
		m, j, src := svcRig(t)
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			src.queue = nil
			j.AgentLater, j.SrcSvcStay = true, svcStaySaid
			if !online {
				src.LastSeen, j.SrcSvcStay = time.Now().Add(-time.Hour), svcStayAsked
			}
			j.VM = &dest.VM{ID: "vm1", Name: "db"}
			drv, err := m.driverFor(j)
			if err != nil {
				t.Error(err)
				return
			}
			m.cutoverDone(j, drv, true)
			if len(src.queue) < 1 || src.queue[0].Cmd != CmdKeepServices {
				t.Errorf("online %v: the orders %+v", online, src.queue)
			}
			if said := loggedIn(j, "has not confirmed that the services stopped on it for the final copy stay stopped (app.service, db.service): its agent starts them again at "); said == online || (j.SvcUnsure == nil) != online {
				t.Errorf("online %v: said that the source has not confirmed: %v, %+v", online, said, j.SvcUnsure)
			}
			// Started although they ran again before that.
			if loggedIn(j, "the source is at work again") {
				t.Errorf("online %v: %v", online, j.Log)
			}
			j.SrcSvcAgain = "the manager was not heard for 15m0s"
			m.cutoverDone(j, drv, true)
			if !loggedIn(j, "the source is at work again beside the new VM") {
				t.Errorf("online %v: nobody is told that both serve: %v", online, j.Log)
			}
		}()
	}
}

// They run again although the cutover is not over, or is done: a warning
// with what it means.
func TestServicesBackByThemselves(t *testing.T) {
	for state, want := range map[string]string{"cutover": "what they write from now on is not on the new VM", "done": "the source is at work again"} {
		m, j, src := svcRig(t)
		m.mu.Lock()
		j.State = state
		m.mu.Unlock()
		reportAs(t, m, src, &Report{Job: j.ID, Services: &ServicesReport{Back: true, Started: []string{"db.service"}, Why: "the manager was not heard for 15m0s"}})
		m.mu.Lock()
		if !loggedIn(j, want) || !loggedIn(j, "not heard for 15m0s") {
			t.Errorf("%s: %v", state, j.Log)
		}
		m.mu.Unlock()
	}
}

// The services ran again on the source before the new VM was started: it is
// not started from a copy that lacks what they wrote, and the source is not
// told to go off.
func TestNewVMNotStartedWhenTheServicesRanAgain(t *testing.T) {
	var calls []string
	var drv orderDriver
	dest.Register("svc-order-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["o"] = &Destination{Name: "o", Driver: "svc-order-test"}
	for name, c := range map[string]struct {
		do      func(*Job, *Node)
		started bool
		say     string
	}{
		"stopped still": {func(j *Job, _ *Node) { j.SrcSvcStay = svcStaySaid }, true, ""},
		"it said so": {func(j *Job, _ *Node) {
			m.servicesBackSaid(j, &ServicesReport{Back: true, Started: []string{"db.service"}, Why: "the manager was not heard for 15m0s"})
		}, false, "the manager was not heard for 15m0s"},
		"it said so to the manager before this one": {func(j *Job, _ *Node) {
			m.servicesBackSaid(j, &ServicesReport{Back: true, Started: []string{"db.service"}, Why: "the manager was not heard for 15m0s"})
			b, err := json.Marshal(j)
			if *j = (Job{}); err != nil || json.Unmarshal(b, j) != nil {
				t.Error("the job is not read back")
			}
		}, false, "the manager was not heard for 15m0s"},
		"silent for too long": {func(_ *Job, n *Node) { n.LastSeen = time.Now().Add(-16 * time.Minute) }, false, "has not reported for 16m"},
	} {
		calls = nil
		src := &Node{ID: "src-" + name, Name: name, Kind: "agent", LastSeen: time.Now(), tookAt: takesOrders, Knows: []string{KnowsServices}, Machine: &inventory.Machine{Platform: "linux"}, wake: make(chan struct{}, 1)}
		m.Nodes[src.ID] = src
		drv = orderDriver{calls: &calls, src: src}
		j := &Job{ID: name, Name: name, Destination: "o", State: "cutover", StartDest: true, SourceNode: src.ID, SrcServices: []string{"db"}, SrcSvcStopped: []string{"db.service"},
			VM: &dest.VM{ID: "1", Name: name}, Spec: &dest.VMSpec{Name: name}, Passes: []Pass{{Final: true, Start: time.Now()}}}
		m.Jobs[name] = j
		c.do(j, src)
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
		if got := strings.Contains(strings.Join(calls, ";"), "start"); got != c.started || !strings.Contains(j.Detail, c.say) || c.started != (j.State == "done") {
			t.Errorf("%s: %v, state %s, %q", name, calls, j.State, j.Detail)
		}
	}
}

// A cutover waits for a person: the record says that the services stopped on
// the source stay stopped meanwhile, not that nothing was done to it.
func TestAWaitingCutoverSaysThatTheServicesAreStopped(t *testing.T) {
	m, j, _ := svcRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	for what, say := range map[string]func() string{
		"its hook, or a start that was refused":    func() string { return m.heldSrcState(j) },
		"an address, or a system that may not run": func() string { return srcHeldText(j, "Nothing was done to the source") },
		"its hand-over to SCP":                     func() string { return handOverSrc(j) },
	} {
		if s := say(); !strings.Contains(s, "are still stopped (app.service, db.service), so nobody can use them") || !strings.Contains(s, "give") || strings.Contains(strings.ToLower(s), "nothing was done") {
			t.Errorf("%s: %s", what, s)
		}
	}
	// They run again: the line says that instead.
	j.State, j.SourceHold, j.Detail = "failed", &SourceHold{}, "it waits. "+sentenceStart(m.heldSrcState(j))
	m.servicesBackSaid(j, &ServicesReport{Back: true, Started: []string{"db.service"}, Why: "the manager was not heard for 15m0s"})
	if j.Detail != "it waits. The source runs, and the chosen services run again on the source: what they write from now on is not on the new VM" {
		t.Errorf("run again: %q", j.Detail)
	}
	if s := m.heldSrcState(j) + srcHeldText(j, "Nothing was done to the source") + handOverSrc(j); strings.Contains(s, "are still stopped") {
		t.Errorf("without them: %s", s)
	}
}

func TestStartServicesBy(t *testing.T) {
	for want, c := range map[string][]string{
		`net start "A" & net start "B"`:            {"windows", "A", "B"},
		`systemctl start 'a\x2db.service' c.timer`: {"linux", `a\x2db.service`, "c.timer"},
		`service oracle start; service app start`:  {"linux", "oracle", "app"},
	} {
		if got := StartServicesBy(c[0], c[1:]); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

// They ran again while the new VM waited for a person: who starts it is told
// first, and then has it, with a line that both serve.
func TestAPersonIsToldThatTheServicesRanAgain(t *testing.T) {
	f := newGroupFix(t)
	j := f.add("db", "", 0, "keep", "linux", "")
	f.drv.startErr["db"], f.drv.power["db"] = errors.New("no memory on the host"), "stopped"
	if err := f.m.Action("db", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	f.with(func(m *Manager) { m.servicesSaid(j, &ServicesReport{Stopped: []string{"db.service"}}) })
	f.finish("db", "")
	f.with(func(m *Manager) {
		if j.StartRefused == "" || !strings.Contains(j.Detail, "are still stopped (db.service)") {
			t.Fatalf("while it waits: %s %q", j.State, j.Detail)
		}
		m.servicesBackSaid(j, &ServicesReport{Back: true, Started: []string{"db.service"}, Why: "the manager was not heard for 15m0s"})
	})
	f.drv.mu.Lock()
	delete(f.drv.startErr, "db")
	f.drv.mu.Unlock()
	if err := f.m.Action("db", "boot", ""); err == nil || !strings.Contains(err.Error(), "run again on the source (the manager was not heard for 15m0s)") || len(f.drv.did("start")) != 0 {
		t.Fatalf("nobody is told: %v, %v", err, f.drv.did("start"))
	}
	if err := f.m.Action("db", "boot", ""); err != nil {
		t.Fatal(err)
	}
	f.with(func(m *Manager) {
		if j.State != "done" || !loggedIn(j, "the source is at work again beside the new VM") {
			t.Fatalf("%s %q\n%s", j.State, j.Detail, strings.Join(j.Log, "\n"))
		}
	})
}

// An agent dies in the middle of a final copy, and the next one starts what that
// copy had stopped. Its word on it comes when the next try is on its way already,
// which stops them again. They count as stopped then: the source keeps them so
// beside the new VM, and starts them when the cutover does not happen.
func TestServicesThatAreStoppedAgainCountAsStopped(t *testing.T) {
	for end, want := range map[string]string{"": CmdKeepServices, adaptFailed: "start-services"} {
		a := newAgain(t, "linux")
		withServices(a)
		a.with(func(*Manager) {
			a.j.setAfter("keep")
			a.src.Knows = append(a.src.Knows, KnowsServicesLook, KnowsServicesStay)
		})
		a.answersServices("db", func() *ServicesHeld { return &ServicesHeld{Services: []string{"db.service"}} })
		a.do("cutover", "")
		if err := a.m.report("s-db", "ss-db", &Report{Job: "db", Services: &ServicesReport{Back: true, Started: []string{"db.service"}, Why: "hcimig was started again"}}); err != nil {
			t.Fatal(err)
		}
		a.says(Report{Services: &ServicesReport{Stopped: []string{"db.service"}}})
		r := Report{Done: true, Error: end}
		if end == "" {
			r.Result = goodFinal()
		}
		a.says(r)
		a.with(func(m *Manager) {
			m.srcServicesTick()
			if len(ordersOf(a.src, want)) != 1 {
				t.Errorf("%s %q: not told %s: %+v", a.j.State, a.j.Detail, want, a.src.queue)
			}
			if end == "" && strings.Join(a.j.SvcLeftStopped, " ") != "db.service" {
				t.Errorf("not said that they stay stopped: %q", a.j.SvcLeftStopped)
			}
		})
	}
}
