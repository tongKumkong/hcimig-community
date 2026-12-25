package manager

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// pollAs is one poll of a node that says which order it took last and, for
// a reader, what it runs.
func pollAs(t *testing.T, m *Manager, n *Node, last string, runs *NodeRuns) []Command {
	t.Helper()
	q, err := m.pollCtx(context.Background(), n.ID, n.Secret, nodeWord{Order: &last, Runs: runs}, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func startFor(t *testing.T, m *Manager, j *Job, final bool) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, final); err != nil {
		t.Error(err)
	}
}

func kinds(q []Command) string {
	s := ""
	for _, c := range q {
		s += c.Cmd + " "
	}
	return s
}

// The answer to a poll is lost on its way: what it carried is given again,
// in its order and before anything new, until the node says that it has it.
func TestOrdersOfALostAnswerAreGivenAgain(t *testing.T) {
	m, j, src, _ := retryRig(t)
	pollAs(t, m, src, "", nil)
	startFor(t, m, j, false)
	lost := pollAs(t, m, src, "", nil)
	if len(lost) != 1 || lost[0].Cmd != "sync" || lost[0].Order == "" {
		t.Fatalf("the poll got %v", lost)
	}
	m.mu.Lock()
	if !m.agentPassBusy(src) {
		t.Error("an order that may not have arrived does not count as one to start")
	}
	m.enqueue(src, Command{Cmd: CmdInventoryNow})
	m.mu.Unlock()
	again := pollAs(t, m, src, "", nil)
	if kinds(again) != "sync inventory-now " || again[0].Order != lost[0].Order {
		t.Fatalf("after a lost answer the node got %q", kinds(again))
	}
	if q := pollAs(t, m, src, again[0].Order, nil); kinds(q) != "inventory-now " {
		t.Fatalf("a node that has the first order only got %q", kinds(q))
	}
	if q := pollAs(t, m, src, again[1].Order, nil); len(q) != 0 {
		t.Fatalf("a node that has everything got %q", kinds(q))
	}
	if len(src.given) != 0 {
		t.Errorf("%d order(s) are kept although the node has them", len(src.given))
	}
	// A node that names an order of another run of the manager has none of
	// this run's.
	m.mu.Lock()
	m.enqueue(src, Command{Cmd: CmdInventoryNow})
	m.mu.Unlock()
	pollAs(t, m, src, again[1].Order, nil)
	if q := pollAs(t, m, src, "another-9", nil); kinds(q) != "inventory-now " {
		t.Errorf("got %q", kinds(q))
	}
}

// A program from before the marks gets each order once, as before.
func TestAnOlderNodeGetsItsOrdersOnce(t *testing.T) {
	m, j, src, _ := retryRig(t)
	startFor(t, m, j, false)
	for i, want := range []int{1, 0, 0} {
		q, err := m.poll(src.ID, src.Secret, nil, time.Millisecond)
		if err != nil || len(q) != want {
			t.Fatalf("poll %d got %q (%v)", i+1, kinds(q), err)
		}
	}
	if len(src.given) != 0 {
		t.Error("orders are kept for a node that never says it has them")
	}
}

// The connection of a poll broke without a word, and the node polls again:
// an order goes to the poll it waits at.
func TestAnOrderGoesToTheNewestPoll(t *testing.T) {
	m, _ := testManager(t)
	n := addAgent(t, m, "web01", "00:11:22:33:44:55")
	old, now := make(chan []Command, 1), make(chan []Command, 1)
	ask := func(to chan []Command) {
		q, _ := m.pollCtx(context.Background(), n.ID, n.Secret, nodeWord{}, 5*time.Second)
		to <- q
	}
	waits := func(polls int64) {
		for i := 0; i < 1000; i++ {
			m.mu.Lock()
			at := n.pollNo
			m.mu.Unlock()
			if at == polls {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Error("the poll did not begin")
	}
	go ask(old)
	waits(1)
	go ask(now)
	waits(2)
	time.Sleep(20 * time.Millisecond)
	m.mu.Lock()
	m.enqueue(n, Command{Cmd: CmdInventoryNow})
	m.mu.Unlock()
	select {
	case q := <-now:
		if len(q) != 1 {
			t.Errorf("the newest poll got %q", kinds(q))
		}
	case <-time.After(2 * time.Second):
		t.Error("the newest poll got nothing")
	}
	m.mu.Lock()
	n.wake <- struct{}{} // whatever waits still ends now
	m.mu.Unlock()
	if q := <-old; len(q) != 0 {
		t.Errorf("a poll whose node has polled again took %q", kinds(q))
	}
}

// An order whose reason is over is not carried out late.
func TestAnOrderThatNoLongerStandsIsNotGivenAgain(t *testing.T) {
	for _, c := range []struct {
		name  string
		cmd   Command
		then  func(j *Job)
		stays bool
	}{
		{"a copy that was given up", Command{Cmd: "sync", Pass: 3}, func(j *Job) { j.State = "failed" }, false},
		{"a copy that is being stopped", Command{Cmd: "sync", Pass: 3}, func(j *Job) { j.Stopping = &StopState{} }, false},
		{"the copy that runs", Command{Cmd: "sync", Pass: 3}, func(j *Job) {}, true},
		{"a source beside the new VM that took over", Command{Cmd: "start-source", Pass: 3}, func(j *Job) { j.State = "done" }, false},
		{"a source during the next cutover", Command{Cmd: "reconnect-source", Pass: 3}, func(j *Job) { j.State, j.PassNo = "cutover", 4 }, false},
		{"a source after a cutover that failed", Command{Cmd: "start-source", Pass: 3}, func(j *Job) { j.State = "failed" }, true},
		{"services after the cutover", Command{Cmd: "start-services", Pass: 3}, func(j *Job) { j.State = "done" }, false},
		{"services the next final copy stops again", Command{Cmd: "start-services", Pass: 3}, func(j *Job) { j.State, j.SrcServices = "cutover", []string{"db"} }, false},
		{"services during a copy", Command{Cmd: "start-services", Pass: 3}, func(j *Job) {}, true},
		{"services held for a machine that is not this one", Command{Cmd: "start-services", Pass: 3}, func(j *Job) { j.State, j.SourceNode = "done", "another" }, true},
		{"services that stay stopped after the cutover", Command{Cmd: CmdKeepServices}, func(j *Job) {}, true},
		{"services that were to stay stopped, and a person went back", Command{Cmd: CmdKeepServices}, func(j *Job) { j.State, j.FailedStep, j.Back = "failed", stepGoBack, &WentBack{} }, false},
		{"the session of an earlier copy", Command{Cmd: "drop", Pass: 2}, func(j *Job) { j.PassNo = 3 }, false},
		{"a turn in a group", Command{Cmd: CmdMomentGo, Pass: 3}, func(j *Job) {}, true},
		{"a turn of a copy that broke off", Command{Cmd: CmdMomentGo, Pass: 3}, func(j *Job) { j.PassNo = 4 }, false},
		{"a stop", Command{Cmd: "abort", Pass: 3}, func(j *Job) { j.State = "synced" }, true},
		{"off, for a cutover", Command{Cmd: "shutdown-source", Pass: 3}, func(j *Job) { j.State = "done" }, true},
		{"off, and a person went back", Command{Cmd: "shutdown-source", Pass: 3}, func(j *Job) { j.State, j.FailedStep, j.Back = "failed", stepGoBack, &WentBack{} }, false},
		{"hcimig leaves the machine", Command{Cmd: "uninstall"}, func(j *Job) { j.State = "done" }, true},
	} {
		m, j, src, _ := retryRig(t)
		pollAs(t, m, src, "", nil)
		m.mu.Lock()
		j.State, j.PassNo = "syncing", 3
		if c.cmd.Cmd == "start-source" || c.cmd.Cmd == "reconnect-source" {
			j.State = "failed"
		}
		if c.cmd.Cmd == CmdKeepServices {
			j.State = "done"
		}
		if c.cmd.Cmd == "drop" {
			j.PassNo = 2
		}
		if c.cmd.Cmd == CmdMomentGo {
			j.State = "cutover"
		}
		c.cmd.Job = j.ID
		m.enqueue(src, c.cmd)
		m.mu.Unlock()
		first := pollAs(t, m, src, "", nil)
		if len(first) != 1 {
			t.Errorf("%s: not given at all", c.name)
		}
		m.mu.Lock()
		c.then(j)
		m.mu.Unlock()
		if again := pollAs(t, m, src, "", nil); (len(again) == 1) != c.stays {
			t.Errorf("%s: first %q, given again %q, want again: %v", c.name, kinds(first), kinds(again), c.stays)
		}
	}
}

// The order to go off was given and never confirmed, and the cutover waits
// for a person by now: carried out an hour later, it would take a source off
// that people went back to.
func TestAnOffOrderOfAHeldCutoverIsNotGivenAgain(t *testing.T) {
	m, j, src, _ := retryRig(t)
	pollAs(t, m, src, "", nil)
	m.mu.Lock()
	j.State, j.srcToldAt = "cutover", time.Now()
	m.enqueue(src, Command{Cmd: "shutdown-source", Job: j.ID, Pass: j.PassNo})
	m.mu.Unlock()
	if q := pollAs(t, m, src, "", nil); kinds(q) != "shutdown-source " {
		t.Fatalf("got %q", kinds(q))
	}
	m.mu.Lock()
	back := m.offOrderBack(j, src)
	m.mu.Unlock()
	if back {
		t.Error("an order that may have arrived counts as taken back")
	}
	if q := pollAs(t, m, src, "", nil); len(q) != 0 {
		t.Errorf("given again after the cutover was held: %q", kinds(q))
	}
}

// The program of a source is started anew before it took its orders: what
// is for the machine stays, what was for the program goes.
func TestOrdersForTheMachineOutliveItsProgram(t *testing.T) {
	m, j, src, _ := retryRig(t)
	pollAs(t, m, src, "", nil)
	m.mu.Lock()
	j.State = "failed"
	m.enqueue(src, Command{Cmd: "start-services", Job: j.ID, Services: []string{"db"}})
	m.mu.Unlock()
	pollAs(t, m, src, "", nil) // its answer never arrives
	m.mu.Lock()
	m.enqueue(src, Command{Cmd: "abort", Job: j.ID})
	src.Removal = &Removal{State: "removing"}
	m.enqueue(src, Command{Cmd: "uninstall"})
	m.enqueue(src, Command{Cmd: "uninstall", Shutdown: true})
	id, secret, mach := src.ID, src.Secret, src.Machine
	m.mu.Unlock()
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "web01", ID: id, Secret: secret, Machine: mach}, "10.0.0.5")
	if err != nil || n.ID != id {
		t.Fatalf("enrolled as %v: %v", n, err)
	}
	if q := pollAs(t, m, n, "", nil); kinds(q) != "start-services uninstall " || q[1].Shutdown {
		t.Errorf("after its program was started anew it got %q", kinds(q))
	}
}

// The new VM took over, and the program of its source is started anew before it has read
// that, or with that answer in its hands. It hears it before it is told to remove itself:
// else it would start the stopped services first, beside those of the new VM
// (servicesBeforeRemoval in cmd/hcimig).
func TestAProgramStartedAnewHearsThatTheNewVMTookOver(t *testing.T) {
	for _, given := range []bool{false, true} {
		m, j, src := svcRig(t)
		pollAs(t, m, src, "", nil)
		m.mu.Lock()
		j.State = "done"
		m.servicesKeep(j)
		m.startUninstall(src, j, "", false)
		m.mu.Unlock()
		if given {
			pollAs(t, m, src, "", nil)
		}
		n, err := m.register(&RegisterReq{Kind: "agent", Name: "web01", ID: src.ID, Secret: src.Secret, Machine: src.Machine, AgentFiles: src.AgentFiles, Knows: src.Knows}, "192.0.2.5")
		if err != nil {
			t.Fatal(err)
		}
		m.noteServicesHeld(n.ID, n.Secret, &ServicesHeld{Job: j.ID, Services: []string{"db.service"}, Stage: ServicesCopied})
		if q := pollAs(t, m, n, "", nil); kinds(q) != "keep-services uninstall " {
			t.Errorf("the orders had reached the one before: %v: it got %q", given, kinds(q))
		}
	}
}

func newVMSays(m *Manager, j *Job, phase string, at time.Time) {
	b, _ := json.Marshal(transfer.Status{Phase: phase, Finalized: phase == "finalized", Updated: at})
	m.mu.Lock()
	m.Nodes[j.Receiver].Status, m.Nodes[j.Receiver].LastSeen = b, time.Now()
	m.mu.Unlock()
}

func jobState(m *Manager, j *Job) (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return j.State, j.Detail
}

// A reader that says twice in a row that it runs nothing has lost the copy:
// it is ordered again, a final one with the number it had.
func TestACopyItsReaderDoesNotRunIsOrderedAgain(t *testing.T) {
	m, j, src, clk := retryRig(t)
	pollAs(t, m, src, "", &NodeRuns{})
	startFor(t, m, j, true)
	first := pollAs(t, m, src, "", &NodeRuns{})[0]
	runs := &NodeRuns{Job: j.ID, Pass: first.Pass}
	for i := 0; i < 10; i++ { // it runs, and says so
		clk.add(20 * time.Second)
		pollAs(t, m, src, first.Order, runs)
		m.schedulerTick()
	}
	if st, d := jobState(m, j); st != "cutover" {
		t.Fatalf("a copy that runs was ended: %s %s", st, d)
	}
	pollAs(t, m, src, first.Order, &NodeRuns{})
	m.schedulerTick()
	if st, d := jobState(m, j); st != "cutover" {
		t.Fatalf("ended after one word: %s %s", st, d)
	}
	pollAs(t, m, src, first.Order, &NodeRuns{})
	m.schedulerTick() // ends it
	m.schedulerTick() // and orders it again
	q := pollAs(t, m, src, first.Order, &NodeRuns{})
	if len(q) != 1 || q[0].Cmd != "sync" || !q[0].Final || !q[0].Resume || q[0].FinalID != first.FinalID || q[0].Pass != first.Pass+1 {
		st, d := jobState(m, j)
		t.Fatalf("job %s (%s); ordered %+v, the first was %s", st, d, q, first.FinalID)
	}
	// While the rest of a cutover runs, the reader is through as well.
	m.mu.Lock()
	j.Passes[len(j.Passes)-1].Seconds = 12
	m.mu.Unlock()
	for i := 0; i < 3; i++ {
		pollAs(t, m, src, q[0].Order, &NodeRuns{})
		m.schedulerTick()
	}
	if st, d := jobState(m, j); st != "cutover" {
		t.Errorf("a cutover whose copy was reported was ended: %s %s", st, d)
	}
}

// The reader's program is started anew while the new VM adapts the copied
// system: when that is through, the same final copy is asked for again, and
// the new VM's answer counts for the moment of the first.
func TestAReaderStartedAnewWhileTheNewVMAdapts(t *testing.T) {
	for _, newer := range []bool{true, false} {
		m, j, src, clk := retryRig(t)
		say := func(last string, runs NodeRuns) []Command {
			if newer {
				return pollAs(t, m, src, last, &runs)
			}
			q, err := m.poll(src.ID, src.Secret, nil, time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			return q
		}
		say("", NodeRuns{})
		startFor(t, m, j, true)
		first := say("", NodeRuns{})[0]
		moment := clk.now().UTC()
		m.mu.Lock()
		j.FinalMoment = &moment
		m.mu.Unlock()
		say(first.Order, NodeRuns{Job: j.ID, Pass: first.Pass})
		newVMSays(m, j, "finalizing", clk.now())
		m.mu.Lock()
		id, secret, mach := src.ID, src.Secret, src.Machine
		m.mu.Unlock()
		if n, err := m.register(&RegisterReq{Kind: "agent", Name: "web01", ID: id, Secret: secret, Machine: mach}, "10.0.0.5"); err != nil || n != src {
			t.Fatalf("enrolled as %v: %v", n, err)
		}
		for i := 0; i < 20; i++ { // the adaptation takes its time
			clk.add(20 * time.Second)
			newVMSays(m, j, "finalizing", clk.now())
			say("", NodeRuns{})
			m.schedulerTick()
		}
		if st, d := jobState(m, j); st != "cutover" {
			t.Fatalf("newer %v: ended while the new VM adapts: %s %s", newer, st, d)
		}
		var q []Command
		for i := 0; i < 8 && len(q) == 0; i++ {
			clk.add(15 * time.Second)
			newVMSays(m, j, "finalized", clk.now())
			m.schedulerTick()
			q = say("", NodeRuns{})
		}
		if len(q) != 1 || !q[0].Resume || q[0].FinalID != first.FinalID {
			st, d := jobState(m, j)
			t.Fatalf("newer %v: job %s (%s); ordered %+v", newer, st, d, q)
		}
		m.mu.Lock()
		later := clk.now().UTC()
		j.FinalMoment = &later // the second try looked at the source as well
		m.passDone(j, &transfer.SendResult{AlreadyFinal: true, FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
		if j.FinalMoment == nil || !j.FinalMoment.Equal(moment) {
			t.Errorf("newer %v: what the new VM holds is of %v, said %v", newer, moment, j.FinalMoment)
		}
		m.mu.Unlock()
	}
}

// "Still busy" is repeated until it is heard, and pass numbers are used
// again: heard twice, it does not withdraw the copy ordered since.
func TestARefusalOfAnEarlierOrderWithdrawsNothing(t *testing.T) {
	m, j, src, clk := retryRig(t)
	pollAs(t, m, src, "", &NodeRuns{})
	startFor(t, m, j, false)
	first := pollAs(t, m, src, "", &NodeRuns{})[0]
	no := &Report{Job: j.ID, Done: true, Pass: first.Pass, Order: first.Order, Error: SourceBusy + ": it still ends an earlier copy"}
	if err := m.report(src.ID, src.Secret, no); err != nil {
		t.Fatal(err)
	}
	if st, d := jobState(m, j); st == "syncing" {
		t.Fatalf("the refused copy still counts: %s %s", st, d)
	}
	clk.add(sourceAskAgain + time.Second)
	m.schedulerTick()
	q := pollAs(t, m, src, first.Order, &NodeRuns{})
	if len(q) != 1 || q[0].Pass != first.Pass {
		t.Fatalf("asked again with %+v", q)
	}
	if err := m.report(src.ID, src.Secret, no); err != nil {
		t.Fatal(err)
	}
	if st, d := jobState(m, j); st != "syncing" {
		t.Errorf("the refusal of the first order withdrew the second: %s %s", st, d)
	}
}

// Nothing is told twice to a machine whose order is on its way: the wait for
// a collector's readers counts from when it has the order.
func TestAnOrderOnItsWayIsNotTaken(t *testing.T) {
	n := &Node{given: []Command{{Cmd: "detach"}}, queue: []Command{{Cmd: "attach"}}, Machine: &inventory.Machine{}}
	if !n.ordered("detach") || !n.ordered("sync", "attach") || n.ordered("sync") {
		t.Error("ordered does not see what is on its way and what waits")
	}
}
