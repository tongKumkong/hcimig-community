package manager

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// offRig: two hundred machines that were cut over with their source left running, each
// a VM that is read through one connection.
type offRig struct {
	*oldVMRig
	col *Node
}

func newOffRig(t *testing.T, n int) *offRig {
	t.Helper()
	r := &offRig{oldVMRig: newOldVMRig(t)}
	m := r.m
	var err error
	if r.col, err = m.register(&RegisterReq{Kind: "collector", Name: "hcimig-collector-ab12"}, "192.0.2.9"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Conns["vc"].Collector = &Collector{Name: r.col.Name, State: "ready", NodeID: r.col.ID}
	m.mu.Unlock()
	for i := 0; i < n; i++ {
		_, src := r.done(fmt.Sprintf("web%03d", i), "", 3*time.Hour)
		m.mu.Lock()
		src.Via, src.startedAt = r.col.Name, time.Now().Add(-5*time.Hour)
		at := time.Now().Add(-2 * time.Hour)
		src.Rest = &at // its reader ended with the migration
		m.mu.Unlock()
	}
	return r
}

func (r *offRig) at(i int) (*Job, *Node) {
	id := fmt.Sprintf("web%03d", i)
	return r.m.Jobs[id], r.m.Nodes["src-"+id]
}

// tick is a round of the scheduler for these orders. The collector takes what it is
// told: how many readers it starts, and how many it ends.
func (r *offRig) tick() (started, ended int) {
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	r.col.LastSeen = time.Now()
	m.oldOrderTick()
	was := map[string]time.Time{}
	for id, n := range m.Nodes {
		was[id] = n.woken
	}
	m.readerRestTick()
	asked := 0
	for id, n := range m.Nodes {
		if !n.woken.IsZero() && !n.woken.Equal(was[id]) {
			asked++ // beside the tick
		}
	}
	for i := 0; i < 400; i++ {
		started, ended = 0, 0
		for _, c := range r.col.queue {
			switch c.Cmd {
			case "attach":
				started++
			case "detach":
				ended++
			}
		}
		if started >= asked {
			break
		}
		m.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		m.mu.Lock()
	}
	r.col.queue = nil
	return started, ended
}

// starts: the reader of machine i reports, as one that was just started.
func (r *offRig) starts(i int) {
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	_, src := r.at(i)
	src.LastSeen, src.startedAt, src.Rest, src.queue = time.Now(), m.now(), nil, nil
}

// says: the reader of machine i, or the hcimig on it, says how its order ended.
func (r *offRig) says(i int, err string, f trace.F) {
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j, src := r.at(i)
	src.queue, src.tookAt = nil, time.Now()
	e := &trace.Event{T: time.Now(), Step: "power.source-off", Role: "source", Ph: trace.PhOK, Pass: j.PassNo, F: f}
	if err != "" {
		e.Ph, e.Err = trace.PhFail, err
	}
	if !m.sourceOffEvent(j, e) {
		r.t.Fatal("the word was not taken")
	}
}

func (r *offRig) order(i int) error {
	j, _ := r.at(i)
	return r.m.Action(j.ID, CmdOldOff, "")
}

// The old VMs of a wave are shut down with one order: their readers are started for it,
// a few at a time, and end again right after.
func TestOldVMsAreShutDownTogether(t *testing.T) {
	const n = 45
	r := newOffRig(t, n)
	m := r.m
	for i := 0; i < n; i++ {
		if err := r.order(i); err != nil {
			t.Fatal(err)
		}
		m.noteCutoverBy(fmt.Sprintf("web%03d", i), CmdOldOff, "", "ann")
	}
	j, src := r.at(0)
	if s := r.state(j); s != "going" {
		t.Fatalf("ordered: %q", s)
	}
	started, ended := 0, 0
	for left, round := n, 1; left > 0; round++ {
		a, b := r.tick()
		started, ended = started+a, ended+b
		want := left
		if want > oldOrdersMost {
			want = oldOrdersMost
		}
		if a != want {
			t.Fatalf("round %d: %d readers were started, want %d (%d machines left)", round, a, want, left)
		}
		if a, b := r.tick(); a+b != 0 {
			t.Fatalf("while they start: %d started, %d ended", a, b)
		}
		at := n - left
		for i := at; i < at+want; i++ {
			r.starts(i)
		}
		if a, b := r.tick(); a+b != 0 {
			t.Fatalf("a reader ended before it had done anything: %d started, %d ended", a, b)
		}
		for i := at; i < at+want; i++ {
			_, s := r.at(i)
			if c := told(s, "shutdown-source"); c == nil || c.Job != fmt.Sprintf("web%03d", i) || c.OffWait != offWaitAny {
				t.Fatalf("%s was told %+v", s.Name, s.queue)
			}
			r.says(i, "", nil)
		}
		left -= want
	}
	if a, b := r.tick(); a != 0 || ended+b != n || started != n {
		t.Fatalf("%d readers were started and %d ended again, want %d each", started+a, ended+b, n)
	}
	if r.state(j) != "off" || j.Old.ShutBy != "ann" || j.Old.Order != nil || src.Rest == nil || r.logged(j, "nothing is deleted") != 1 || r.logged(j, "the source is off since ") != 1 || r.told(j.ID) != "" {
		t.Fatalf("afterwards: %s %+v, told %q\n%s", r.state(j), j.Old, r.told(j.ID), strings.Join(j.Log, "\n"))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.oldOrders) != 0 {
		m.oldOrderTick()
	}
	if len(m.oldOrders) != 0 {
		t.Fatalf("orders that are carried out are kept: %v", m.oldOrders)
	}
}

// With the filter of the list, and what is off already is no failure.
func TestOldVMsAreShutDownByAFilter(t *testing.T) {
	r := newOffRig(t, 3)
	m := r.m
	off, _ := r.at(1)
	running := func(want int) {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()
		if _, c := m.waveStateFor("W1", nil); c.OldOn != want || m.waveCountsAll()["W1"].OldOn != want {
			t.Fatalf("the wave says that %d of its old machines run, want %d", c.OldOn, want)
		}
	}
	m.mu.Lock()
	for _, j := range m.Jobs {
		j.Wave = "W1"
	}
	m.mu.Unlock()
	running(3)
	m.mu.Lock()
	off.CutSrc = "net-off" // it runs, and disturbs nobody
	m.mu.Unlock()
	running(2)
	m.mu.Lock()
	off.CutSrc = "off"
	m.mu.Unlock()
	running(2)
	res, code, err := m.act(httptest.NewRequest("POST", "/api/machines/act", nil), ActReq{Action: CmdOldOff, IDs: []string{"web000", "web001"}})
	if err != nil || code != 200 || len(res.Refused) != 0 || len(res.Done) != 2 || res.Done[0].Note != "" || res.Done[1].Note != "unchanged" {
		t.Fatalf("%d %v %+v", code, err, res)
	}
	m.mc.mu.Lock()
	m.mc.set = nil // the list is a second old at most
	m.mc.mu.Unlock()
	one := 1
	res, code, err = m.act(httptest.NewRequest("POST", "/api/machines/act", nil), ActReq{Action: CmdOldOff, Filter: map[string][]string{"old": {"on"}}, Expect: &one})
	if err != nil || code != 200 || len(res.Done) != 1 || res.Done[0].ID != "web002" {
		t.Fatalf("%d %v %+v", code, err, res)
	}
	j, _ := r.at(2)
	if r.state(j) != "going" || j.Old.Order.By != "admin" {
		t.Fatalf("%s %+v", r.state(j), j.Old)
	}
	running(0)
}

// What is refused, and why.
func TestOldVMIsNotShutDown(t *testing.T) {
	for _, x := range []struct {
		name    string
		set     func(r *offRig, j *Job, src *Node)
		want    string
		nothing bool // it needs nothing: of many chosen ones, not each has something to do
	}{
		{"not cut over", func(r *offRig, j *Job, src *Node) { j.State = "synced" }, "once this machine is cut over", false},
		{"its new VM is still off", func(r *offRig, j *Job, src *Node) {
			j.SCP = &Handover{State: "failed", Pending: true}
		}, "the new VM is not started yet (its hand-over to SCP failed)", false},
		{"removed", func(r *offRig, j *Job, src *Node) { delete(r.m.Nodes, src.ID) }, "was removed from hcimig", false},
		{"off", func(r *offRig, j *Job, src *Node) { j.CutSrc = "off" }, "is off already", true},
		{"ordered", func(r *offRig, j *Job, src *Node) { j.Old = &OldMachine{Order: &OldOrder{At: time.Now()}} }, "is being shut down already", true},
		{"deleted", func(r *offRig, j *Job, src *Node) { j.Origin.Gone = true }, "is no longer on its platform", true},
		{"a disk image", func(r *offRig, j *Job, src *Node) {
			src.Machine = &inventory.Machine{Platform: "image"}
		}, "is a disk image file", true},
		{"in work again", func(r *offRig, j *Job, src *Node) {
			r.m.Jobs["again"] = &Job{ID: "again", Name: "web000 again", State: "synced", SourceNode: src.ID}
			src.JobID = "again"
		}, "is being migrated once more (web000 again)", false},
		{"cut over twice", func(r *offRig, j *Job, src *Node) {
			r.m.Jobs["again"] = &Job{ID: "again", Name: "web000 again", State: "done", SourceNode: src.ID}
			src.JobID = "again"
		}, "on the page of web000 again", false},
		{"the collector is off", func(r *offRig, j *Job, src *Node) { r.col.LastSeen = time.Now().Add(-time.Hour) }, `the collector "hcimig-collector-ab12", through which the source is read, does not report`, false},
		{"no sign-in", func(r *offRig, j *Job, src *Node) { r.m.Conns["vc"].password = "" }, "hcimig has no sign-in that vc takes", false},
		{"the connection was removed", func(r *offRig, j *Job, src *Node) { delete(r.m.Conns, "vc") }, "was removed from hcimig", false},
		{"HCI without the boot image", func(r *offRig, j *Job, src *Node) { r.m.Conns["vc"].Kind = "hci" }, "does not run the hcimig image any more", false},
		{"its agent was removed", func(r *offRig, j *Job, src *Node) {
			src.VMRef, src.AgentFiles, src.Conn = "", linuxFiles(), ""
			src.Removal = &Removal{Job: j.ID, State: "removed"}
		}, "hcimig was removed from the source at the cutover", false},
		{"its agent is silent", func(r *offRig, j *Job, src *Node) {
			src.VMRef, src.AgentFiles, src.Conn = "", linuxFiles(), ""
		}, "the hcimig on the source does not report (last heard ", false},
	} {
		t.Run(x.name, func(t *testing.T) {
			r := newOffRig(t, 1)
			j, src := r.at(0)
			r.m.mu.Lock()
			x.set(r, j, src)
			r.m.mu.Unlock()
			err := r.order(0)
			if err == nil || !strings.Contains(err.Error(), x.want) || errors.As(err, new(nothingToStop)) != x.nothing {
				t.Fatalf("%v (nothing to do: %v)", err, errors.As(err, new(nothingToStop)))
			}
			r.m.mu.Lock()
			defer r.m.mu.Unlock()
			if x.name != "ordered" && j.Old.ordered() != nil {
				t.Fatal("ordered all the same")
			}
			// Nor is it offered: on its page, in the list, or as one that still runs in its wave.
			row, off := r.m.oldRow(j, r.m.Nodes[j.SourceNode], r.m.rowContext())
			if o := r.m.oldNow(j); off || o != nil && o.CanShut {
				t.Fatalf("offered all the same: %q, %+v", row, o)
			}
			if x.name == "not cut over" || x.name == "its new VM is still off" {
				if o := r.m.oldNow(j); o != nil || row != "" || r.m.oldState(j) != "" {
					t.Fatalf("its source counts as an old machine already: %q, %+v", row, o)
				}
			}
		})
	}
}

// Each way it can end without the source being off: it is said on the page and in the
// record, and a second order starts from the beginning.
func TestOldVMThatCouldNotBeShutDown(t *testing.T) {
	at := func(r *offRig, d time.Duration) { // time passes
		r.m.mu.Lock()
		defer r.m.mu.Unlock()
		base := r.m.now()
		r.m.now = func() time.Time { return base.Add(d) }
	}
	for _, x := range []struct {
		name string
		run  func(r *offRig, j *Job, src *Node)
		want string
	}{
		{"its reader says so", func(r *offRig, j *Job, src *Node) {
			r.tick()
			r.starts(0)
			r.tick()
			r.says(0, "the guest does not react. ", nil)
		}, "the source could not be shut down: the guest does not react"},
		{"its reader does not start", func(r *offRig, j *Job, src *Node) {
			r.tick()
			at(r, readerWaitMax+time.Second)
			r.tick()
			src.woken = r.m.now() // it was tried again a moment ago
		}, "the source could not be shut down: its reader could not be started"},
		{"its collector has no memory left", func(r *offRig, j *Job, src *Node) {
			r.tick()
			r.m.mu.Lock()
			r.col.Status = statusJSON(collector.VMStatus{VM: src.VMRef, Error: collector.NoRoomWords + r.col.Name + ": 3 of 2048 MiB are free"})
			r.m.mu.Unlock()
			at(r, 3*readerWaitMax)
			r.tick()
			if j.Old.ordered() == nil {
				r.t.Fatal("given up, although other readers end and leave theirs")
			}
			at(r, readerWaitMax+time.Second)
			r.tick()
		}, "the source could not be shut down: no memory for another reader on hcimig-collector-ab12"},
		{"its collector went off meanwhile", func(r *offRig, j *Job, src *Node) {
			r.tick()
			at(r, readerWaitMax+time.Second)
			r.m.mu.Lock()
			r.col.LastSeen = time.Now().Add(-time.Hour)
			r.m.oldOrderTick()
			r.m.mu.Unlock()
		}, `the source could not be shut down: the collector "hcimig-collector-ab12", through which the source is read, does not report`},
		{"it does not take the order", func(r *offRig, j *Job, src *Node) {
			r.tick()
			r.starts(0)
			r.tick()
			at(r, readerWaitMax+time.Second)
			r.tick()
		}, "the source could not be shut down: it did not take the order"},
		{"nothing comes back", func(r *offRig, j *Job, src *Node) {
			r.tick()
			r.starts(0)
			for i := 0; i < oldOffTries; i++ {
				r.tick()
				r.m.mu.Lock()
				if told(src, "shutdown-source") == nil {
					r.t.Fatalf("try %d: not told", i+1)
				}
				src.queue, src.tookAt = nil, time.Now().Add(time.Second)
				r.m.mu.Unlock()
				at(r, oldOffQuiet-time.Second)
				r.tick()
				if len(src.queue) != 0 {
					r.t.Fatalf("try %d: told again too soon", i+1)
				}
				at(r, 2*time.Second)
				r.tick()
			}
		}, "the source could not be shut down: nothing came back on the order"},
		{"the source was removed from hcimig", func(r *offRig, j *Job, src *Node) {
			r.m.mu.Lock()
			delete(r.m.Nodes, src.ID)
			r.m.mu.Unlock()
			r.tick()
		}, "the source could not be shut down: it was removed from hcimig"},
	} {
		t.Run(x.name, func(t *testing.T) {
			r := newOffRig(t, 1)
			j, src := r.at(0)
			if err := r.order(0); err != nil {
				t.Fatal(err)
			}
			x.run(r, j, src)
			r.m.mu.Lock()
			if j.Old.Order != nil || j.Old.Failed == "" || !strings.HasPrefix("the source could not be shut down: "+j.Old.Failed, x.want) {
				t.Fatalf("%+v\n%s", j.Old, strings.Join(j.Log, "\n"))
			}
			rowIs(t, j, rowSource, rowLook, x.want)
			rowIs(t, j, rowSource, rowLook, ". What is written on it is not on the new VM: try again, or shut it down on its own platform")
			if logCount(j, "Try again, or shut it down on its own platform") != 1 {
				t.Fatalf("%s", strings.Join(j.Log, "\n"))
			}
			if told(src, "shutdown-source") != nil {
				t.Error("the order still waits")
			}
			r.m.mu.Unlock()
			if x.name == "the source was removed from hcimig" {
				return
			}
			// Once more, and it works.
			r.m.mu.Lock()
			r.col.LastSeen = time.Now()
			r.m.mu.Unlock()
			if err := r.order(0); err != nil {
				t.Fatal(err)
			}
			want := 0
			if src.Rest != nil {
				want = 1
			}
			if n, _ := r.tick(); n != want {
				t.Fatalf("%d readers were started for the second order, want %d", n, want)
			}
			r.starts(0)
			r.tick()
			r.says(0, "", nil)
			r.row(j, rowChecked, "the source is off: known since ")
			if r.state(j) != "off" || j.Old.Failed != "" || r.logged(j, "had been on again") != 0 {
				t.Fatalf("%s %+v", r.state(j), j.Old)
			}
		})
	}
}

// One that is on again and could not be shut down is still the one that is on again, also
// when it is off in the end.
func TestOldVMThatIsOnAgainCouldNotBeShutDown(t *testing.T) {
	r := newOffRig(t, 1)
	j, _ := r.at(0)
	r.m.mu.Lock()
	j.CutSrc, j.CutAfter = "off", "shutdown"
	r.m.mu.Unlock()
	r.look(map[string]string{"web000": "poweredOn"})
	if err := r.order(0); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.starts(0)
	r.tick()
	r.says(0, "the guest does not react", nil)
	r.row(j, rowLook, "the source could not be shut down: the guest does not react. What is written on it is not on the new VM: shut it down, or go back to it")
	if r.told("web000") != oldBackKind {
		t.Fatalf("told %q", r.told("web000"))
	}
	r.look(map[string]string{"web000": "poweredOff"})
	r.row(j, rowChecked, ", and had been on again after the cutover")
}

// It takes long to go off, and a person has its power cut. An order that was given to a
// manager that is started again is given again.
func TestOldVMThatTakesLongToGoOff(t *testing.T) {
	r := newOffRig(t, 1)
	m := r.m
	j, src := r.at(0)
	if err := r.order(0); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.starts(0)
	r.tick()
	m.mu.Lock()
	src.queue, src.tookAt = nil, time.Now()
	m.offWaitSaid(j, &Report{OffWait: &OffWait{S: 700, Works: true}})
	if s := j.SrcShutting; s == nil || s.Then != "old" {
		t.Fatalf("%+v", s)
	}
	// Far longer than the time after which an order is given again.
	was := m.now
	m.now = func() time.Time { return time.Now().Add(oldOffQuiet + time.Minute) }
	j.SrcShutting.Heard = m.now()
	m.oldOrderTick()
	if len(src.queue) != 0 || j.Old.Order.Tries != 1 {
		t.Fatalf("told again while it shuts down: %+v", src.queue)
	}
	m.now = was
	m.mu.Unlock()
	if err := m.Action(j.ID, "cut-power", ""); err != nil {
		t.Fatal(err)
	}
	r.says(0, "", trace.F{"cut": map[string]interface{}{"why": platform.CutOrdered, "after_s": 720}})
	m.mu.Lock()
	if m.oldState(j) != "off" || j.SrcShutting != nil || j.SrcCut != nil {
		t.Fatalf("%s %+v %+v", m.oldState(j), j.SrcShutting, j.SrcCut)
	}
	m.mu.Unlock()

	// The manager is started again just after it gave the order.
	r = newOffRig(t, 1)
	m = r.m
	j, src = r.at(0)
	if err := r.order(0); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.starts(0)
	r.tick()
	m.mu.Lock()
	src.queue, src.tookAt, j.srcToldAt = nil, time.Time{}, time.Time{}
	m.oldOrders = nil // it is found by itself
	m.upSince = time.Now()
	m.oldOrderTick()
	if len(src.queue) != 0 {
		t.Fatal("told again at once")
	}
	before := time.Now().Add(-offWaitHeard - time.Second)
	m.upSince = before
	at := before.Add(-time.Second).UTC()
	j.Old.Order.Told = &at
	src.startedAt = at.Add(-time.Minute) // its reader ran before that, and runs on
	m.oldOrderTick()
	m.oldOrderTick()
	if told(src, "shutdown-source") == nil || j.Old.Order.Tries != 2 {
		t.Fatalf("not told again: %+v %+v", src.queue, j.Old.Order)
	}
	m.mu.Unlock()
}

// What a list says while an order is under way: one from before it is no answer to it,
// and that the source still runs is no news.
func TestAListWhileAnOldVMIsShutDown(t *testing.T) {
	r := newOffRig(t, 1)
	m := r.m
	j, _ := r.at(0)
	m.mu.Lock()
	j.SrcUnsure = &SrcUnsure{At: time.Now().Add(-2 * time.Hour), Text: "nothing has said that the source is off"}
	m.srcUnsureRow(j, time.Now())
	m.mu.Unlock()
	if err := r.order(0); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	at := j.Old.Order.At
	for _, x := range []struct {
		after time.Duration
		says  string
		want  string
	}{{-time.Minute, "off", "going"}, {2 * time.Minute, "on", "going"}, {4 * time.Minute, "off", "off"}} {
		m.oldSays(j, x.says, at.Add(x.after-30*time.Second), at.Add(x.after), oldSettles)
		if s := m.oldState(j); s != x.want || j.SrcUnsure.On {
			t.Fatalf("a list %s after the order has it %s: %q %+v", x.after, x.says, s, j.SrcUnsure)
		}
	}
	if j.Old.ShutAt == nil || !j.Old.ShutAt.Equal(at.Add(4*time.Minute)) {
		t.Fatalf("%+v", j.Old)
	}
}

// Going back after such an order: a VM that is read through its platform is started
// again, one that was left running and only listed for it stays as it is.
func TestGoBackAfterTheOldVMWasShutDown(t *testing.T) {
	back := func(r *offRig) *Job {
		r.t.Helper()
		j, _ := r.at(0)
		r.m.mu.Lock()
		vm := j.VM
		r.m.mu.Unlock()
		if err := r.m.Action(j.ID, "go-back", vm.Name); err != nil {
			r.t.Fatal(err)
		}
		return j
	}
	agent := func(r *offRig) *Node {
		r.m.mu.Lock()
		defer r.m.mu.Unlock()
		j, src := r.at(0)
		src.VMRef, src.Conn, src.Via, src.Rest, src.AgentFiles, j.Origin = "", "", "", nil, linuxFiles(), nil
		src.LastSeen, src.startedAt = time.Now(), time.Now().Add(-50*time.Hour)
		return src
	}
	for _, x := range []struct {
		name string
		run  func(r *offRig)
		said string // of the source, on the machine's page
		told string // to its reader, or the hcimig on it
	}{
		{"shut down", func(r *offRig) { r.order(0); r.tick(); r.starts(0); r.tick(); r.says(0, "", nil) }, "The source VM is started again through its platform", "start-source"},
		{"ordered, and not begun", func(r *offRig) { r.order(0) }, "Nothing was done to the source at the cutover", ""},
		{"told, and not taken", func(r *offRig) { r.order(0); r.tick(); r.starts(0); r.tick() }, "Nothing was done to the source at the cutover", ""},
		{"told, and nothing heard yet", func(r *offRig) {
			r.order(0)
			r.tick()
			r.starts(0)
			r.tick()
			r.m.mu.Lock()
			_, src := r.at(0)
			src.queue, src.tookAt = nil, time.Now().Add(time.Second)
			r.m.mu.Unlock()
		}, "The source VM is started again through its platform", "start-source"},
		{"shut down by somebody", func(r *offRig) {
			r.look(map[string]string{"web000": "poweredOff"})
			r.look(map[string]string{"web000": "poweredOff"})
			r.starts(0)
		}, "The source VM is started again through its platform", "start-source"},
		{"off before the cutover, and shut down after somebody had started it", func(r *offRig) {
			r.m.mu.Lock()
			j, _ := r.at(0)
			j.CutSrc, j.CutAfter, j.SrcWasOff = "was-off", "shutdown", true
			r.m.mu.Unlock()
			r.look(map[string]string{"web000": "poweredOn"})
			if err := r.order(0); err != nil {
				r.t.Fatal(err)
			}
			r.tick()
			r.starts(0)
			r.tick()
			r.says(0, "", nil)
		}, leftOffSaid, ""},
		{"an agent's machine", func(r *offRig) {
			agent(r)
			r.order(0)
			r.tick()
			r.says(0, "", trace.F{"off_in_s": 10})
		}, "The source is still off: it was shut down from inside, and hcimig cannot start a machine that is off. Start it yourself", ""},
	} {
		t.Run(x.name, func(t *testing.T) {
			r := newOffRig(t, 1)
			x.run(r)
			j := back(r)
			r.m.mu.Lock()
			defer r.m.mu.Unlock()
			_, src := r.at(0)
			if !strings.HasPrefix(j.Back.Source, x.said) || j.Old != nil {
				t.Fatalf("said %q, want %q (%+v)", j.Back.Source, x.said, j.Old)
			}
			var cmds []string
			for _, c := range src.queue {
				cmds = append(cmds, c.Cmd)
			}
			if got := strings.Join(cmds, " "); got != x.told {
				t.Fatalf("told %q, want %q", got, x.told)
			}
		})
	}
}

// A machine that hcimig runs on shuts itself down, so many seconds after it said so.
func TestAgentShutsItsOldMachineDown(t *testing.T) {
	r := newOffRig(t, 1)
	m := r.m
	j, src := r.at(0)
	m.mu.Lock()
	src.VMRef, src.Conn, src.Via, src.Rest, src.AgentFiles, j.Origin = "", "", "", nil, linuxFiles(), nil
	src.LastSeen, src.startedAt = time.Now(), time.Now().Add(-50*time.Hour)
	m.mu.Unlock()
	if err := r.order(0); err != nil {
		t.Fatal(err)
	}
	r.tick()
	m.mu.Lock()
	if told(src, "shutdown-source") == nil {
		t.Fatalf("told %+v", src.queue)
	}
	m.mu.Unlock()
	r.says(0, "", trace.F{"off_in_s": 30})
	m.mu.Lock()
	defer m.mu.Unlock()
	if in := time.Until(*j.Old.ShutAt); in < 20*time.Second || in > 31*time.Second || m.oldState(j) != "off" {
		t.Fatalf("off in %s, %s", in, m.oldState(j))
	}
	// It reports on for a moment: that is no machine that is on again.
	m.oldAt = time.Time{}
	m.oldTick()
	if j.SrcUnsure != nil {
		t.Fatalf("%+v", j.SrcUnsure)
	}
}
