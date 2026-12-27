package manager

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// goneDriver is a destination that can disconnect a VM's network cards; it
// records what it is asked.
type goneDriver struct {
	mu       sync.Mutex
	calls    []string
	startErr []error // one per start, then nil
	cardsErr []error // one per SetCards, then nil
	power    string
	onStart  func() // while the platform is asked to start the new VM
}

func (*goneDriver) Check(*dest.VMSpec) error               { return nil }
func (*goneDriver) Create(*dest.VMSpec) (*dest.VM, error)  { return &dest.VM{ID: "1"}, nil }
func (*goneDriver) BootImage(*dest.VM, *dest.VMSpec) error { return nil }
func (*goneDriver) Manual() bool                           { return false }
func (d *goneDriver) did(what string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, what)
}
func next(l *[]error) error {
	if len(*l) == 0 {
		return nil
	}
	e := (*l)[0]
	*l = (*l)[1:]
	return e
}
func (d *goneDriver) BootDisk(_ *dest.VM, o dest.BootOptions) error {
	what := "switch"
	if o.Start {
		what += "+start"
	}
	if o.Disconnect {
		what += " cards-off"
	}
	d.did(what)
	return nil
}
func (d *goneDriver) Start(*dest.VM) error {
	d.did("start")
	if d.onStart != nil {
		d.onStart()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	err := next(&d.startErr)
	if err == nil {
		d.power = "running"
	}
	return err
}
func (d *goneDriver) Stop(*dest.VM) error    { d.did("stop"); return nil }
func (d *goneDriver) Reimage(*dest.VM) error { d.did("reimage"); return nil }
func (d *goneDriver) SetCards(_ *dest.VM, on bool, only []string) ([]string, error) {
	what := "cards off"
	if on {
		what = "cards on"
	}
	if only != nil {
		what += " " + strings.Join(only, ",")
	}
	d.did(what)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := next(&d.cardsErr); err != nil {
		return nil, err
	}
	return []string{"net0"}, nil
}
func (d *goneDriver) Power(*dest.VM) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.power, nil
}
func (d *goneDriver) asked() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return strings.Join(d.calls, "; ")
}

// goneRig: one machine at the end of its final copy, whose source is told
// to go off.
type goneRig struct {
	t   *testing.T
	m   *Manager
	d   *goneDriver
	j   *Job
	src *Node
	end chan struct{} // the cutover has ended (or waits)
}

const srcAt = "192.0.2.10"

// goneTimes makes the waits short, once per test: a manager of the same
// test may still be at work.
func goneTimes(t *testing.T) {
	if goneTimesOf == t {
		return
	}
	goneTimesOf = t
	vars := []*time.Duration{&SourceOffWait, &AgentWordWait, &sourceOffPoll, &offLookEvery, &offLookQuick, &offLookHeld, &offGoneAfter, &offGoneHeld, &offOrderTime, &srcHeardWait, &heldStartAgain, &cardsAgain, &heldAutoFor}
	var old []time.Duration
	for _, v := range vars {
		old = append(old, *v)
	}
	head := AgentHeadStart
	SourceOffWait, AgentWordWait, sourceOffPoll = 150*time.Millisecond, 250*time.Millisecond, time.Millisecond
	offLookEvery, offLookQuick, offLookHeld = 4*time.Millisecond, 2*time.Millisecond, 8*time.Millisecond
	offGoneAfter, offGoneHeld, offOrderTime, srcHeardWait = 15*time.Millisecond, 50*time.Millisecond, 20*time.Millisecond, 40*time.Millisecond
	heldStartAgain, cardsAgain = 2*time.Millisecond, time.Millisecond
	AgentHeadStart = map[string]time.Duration{"linux": 60 * time.Millisecond, "windows": 60 * time.Millisecond}
	t.Cleanup(func() {
		for i, v := range vars {
			*v = old[i]
		}
		AgentHeadStart, goneTimesOf = head, nil
	})
}

var goneTimesOf *testing.T

// newGoneRig: set changes the job and its source before the cutover.
func newGoneRig(t *testing.T, platform string, set func(j *Job, src *Node)) *goneRig {
	t.Helper()
	goneTimes(t)
	r := &goneRig{t: t, d: &goneDriver{power: "stopped"}}
	name := "gone-" + strings.NewReplacer("/", "-", " ", "-", ",", "").Replace(t.Name())
	dest.Register(name, func(map[string]string) (dest.Driver, error) { return r.d, nil })
	r.m, _ = collectorManager(t, t.TempDir())
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["g"] = &Destination{Name: "g", Driver: name}
	r.src = &Node{ID: "src", Name: "db1", Kind: "agent", LastSeen: time.Now(), wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Platform: platform, NICs: []inventory.NIC{{Name: "eth0", MAC: srcMAC, Addrs: []string{srcAt + "/24"}}}}}
	if platform == "linux" || platform == "windows" {
		r.src.AgentFiles = linuxFiles()
	}
	m.Nodes["src"] = r.src
	now := time.Now().UTC()
	r.j = &Job{ID: "j", Name: "db1", Destination: "g", State: "cutover", StartDest: true, SourceAfter: "shutdown", ShutdownSrc: true, SourceNode: "src", PassNo: 1,
		VM: &dest.VM{ID: "1", Name: "db1"}, Spec: &dest.VMSpec{Name: "db1"}, Passes: []Pass{{Final: true, Start: now.Add(-30 * time.Second)}},
		FinalMoment: &now, AnswerBefore: &AnswerLook{Addr: srcAt, Port: 22, How: "accepted", At: now}}
	m.Jobs["j"] = r.j
	if set != nil {
		set(r.j, r.src)
	}
	t.Cleanup(func() {
		m.mu.Lock()
		for _, j := range m.Jobs {
			j.offWatch = nil
		}
		m.mu.Unlock()
		m.offWG.Wait()
	})
	letGo(t, m)
	return r
}

// cut runs the end of the cutover. look: what the boot image saw of the
// source's address ("" no look, "clear", "source": its own card answers).
func (r *goneRig) cut(look string) {
	l := addrLog("")
	switch look {
	case "clear":
		l = addrLog("clear " + srcAt + "#0=-")
	case "source":
		l = addrLog("answered " + srcAt + "#0=" + srcMAC + "@eth0")
	}
	r.cutLog(l)
}

// cutLog: with this record of the adaptation.
func (r *goneRig) cutLog(l string) {
	r.end = make(chan struct{})
	go func() {
		defer close(r.end)
		r.m.mu.Lock()
		defer r.m.mu.Unlock()
		r.m.passDone(r.j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: l}, "")
	}()
}

func (r *goneRig) wait(what string, ok func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		r.m.mu.Lock()
		yes := ok()
		st, det, log := r.j.State, r.j.Detail, strings.Join(r.j.Log, "\n")
		r.m.mu.Unlock()
		if yes {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("%s: never. state %s, %s\nasked: %s\n%s", what, st, det, r.d.asked(), log)
		}
	}
}

func (r *goneRig) ended() {
	r.t.Helper()
	select {
	case <-r.end:
	case <-time.After(10 * time.Second):
		r.t.Fatalf("the cutover does not end; asked: %s", r.d.asked())
	}
}

// fetches: the source's agent takes its orders, as its poll does.
func (r *goneRig) fetches() {
	r.t.Helper()
	r.wait("the order", func() bool { return len(r.src.queue) > 0 })
	r.m.mu.Lock()
	r.src.queue, r.src.tookAt, r.src.LastSeen = nil, time.Now(), time.Now()
	r.m.mu.Unlock()
}

// loses: the source's agent polls, and the way to it breaks: the answer with the orders
// never arrives.
func (r *goneRig) loses(cmd string) {
	r.t.Helper()
	r.wait("the order "+cmd, func() bool { return told(r.src, cmd) != nil })
	r.poll("")
}

// poll: the agent's poll, which says that it took the order with this mark last. last:
// the mark of the last one it gets now.
func (r *goneRig) poll(took string) (last string) {
	r.t.Helper()
	q, err := r.m.pollCtx(context.Background(), "src", r.src.Secret, nodeWord{Order: &took}, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, c := range q {
		took = c.Order
	}
	return took
}

func (r *goneRig) says(ok bool, in time.Duration) {
	r.m.mu.Lock()
	r.m.sourceSaid(r.j, ok, in)
	r.m.mu.Unlock()
}

// see runs f, which reads the job or its source, under the lock.
func (r *goneRig) see(f func()) {
	r.t.Helper()
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	f()
}

func (r *goneRig) logged(want string) bool {
	return strings.Contains(strings.Join(r.j.Log, "\n"), want)
}

func (r *goneRig) want(state, asked string, lines ...string) {
	r.t.Helper()
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	if r.j.State != state || r.d.asked() != asked {
		r.t.Fatalf("want %s with %q, have %s with %q\n%s\n%s", state, asked, r.j.State, r.d.asked(), r.j.Detail, strings.Join(r.j.Log, "\n"))
	}
	for _, l := range lines {
		no := strings.HasPrefix(l, "!")
		if r.logged(strings.TrimPrefix(l, "!")) == no {
			r.t.Fatalf("the record and %q:\n%s", l, strings.Join(r.j.Log, "\n"))
		}
	}
}

func (r *goneRig) held(why string, lines ...string) *SourceHold {
	r.t.Helper()
	r.ended()
	r.want("failed", "switch", lines...)
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	h := r.j.SourceHold
	if h == nil || h.Why != why || r.j.FailedStep != "power.source-off" || !strings.Contains(r.j.Detail, "was not started") {
		r.t.Fatalf("held for %q: %+v, step %s, %s", why, h, r.j.FailedStep, r.j.Detail)
	}
	now := *h
	return &now // as it is at this moment
}

func (r *goneRig) row(key string) CheckRow {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	if r.j.Check == nil {
		return CheckRow{}
	}
	if x := r.j.Check.row(key); x != nil {
		return *x
	}
	return CheckRow{}
}

// copyTree copies a manager's data folder: the state as a manager that is
// stopped at this moment leaves it.
func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func answering(how string) map[string]string { return map[string]string{srcAt + ":22": how} }

func TestOffHold(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name, mode, after string
		said, ok          bool
		s                 srcSigns
		want              string
	}{
		{"said off", "agent", "shutdown", true, true, srcSigns{}, ""},
		{"said off, on the same network, silent", "agent", "shutdown", true, true, srcSigns{same: true}, ""},
		{"said off, still there, networks not known", "agent", "shutdown", true, true, srcSigns{there: "x"}, ""},
		{"said off, still there, same network", "agent", "shutdown", true, true, srcSigns{same: true, there: "x"}, "answers"},
		{"the platform says off: its word stands", "reader", "shutdown", true, true, srcSigns{same: true, there: "x"}, ""},
		{"could not", "agent", "shutdown", true, false, srcSigns{}, "failed"},
		{"could not, but the networks are apart", "agent", "shutdown", true, false, srcSigns{apart: true}, ""},
		{"no word, took the order, nothing known", "agent", "shutdown", false, false, srcSigns{}, ""},
		{"no word, the order still waits", "agent", "shutdown", false, false, srcSigns{untaken: true}, "silent"},
		{"no word, the order still waits, apart", "agent", "shutdown", false, false, srcSigns{untaken: true, apart: true}, ""},
		{"no word, same network", "agent", "shutdown", false, false, srcSigns{same: true}, "silent"},
		{"no word, still there", "agent", "shutdown", false, false, srcSigns{there: "x"}, "silent"},
		{"no word, gone", "agent", "shutdown", false, false, srcSigns{same: true, gone: now}, ""},
		{"no word on the network cards", "agent", "disconnect", false, false, srcSigns{}, "silent"},
		{"no word on the network cards, gone", "agent", "disconnect", false, false, srcSigns{gone: now}, ""},
		{"no word from the platform", "reader", "shutdown", false, false, srcSigns{}, "silent"},
		{"no word from the platform, apart", "reader", "shutdown", false, false, srcSigns{apart: true}, ""},
		{"no word from the platform, gone", "reader", "shutdown", false, false, srcSigns{gone: now}, ""},
	} {
		if got := offHold(c.mode, c.after, c.said, c.ok, c.s); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A source that was never told is not started beside, whatever time has
// passed: the order waits for an agent that does not fetch it. It is taken
// back, and given again when a person starts the new VM all the same.
func TestNewVMWaitsForASourceThatWasNeverTold(t *testing.T) {
	for _, c := range []struct {
		name, after string
		seen        time.Duration
	}{{"online", "shutdown", 0}, {"not reporting", "shutdown", 10 * time.Minute}, {"disconnect", "disconnect", 0}} {
		t.Run(c.name, func(t *testing.T) {
			r := newGoneRig(t, "linux", func(j *Job, src *Node) {
				src.LastSeen = time.Now().Add(-c.seen)
				j.SourceAfter, j.ShutdownSrc, j.AnswerBefore = c.after, c.after == "shutdown", nil
			})
			r.cut("")
			h := r.held("silent", "the order never reached the source", "taken back")
			r.see(func() {
				if !h.Untaken || !h.Again || len(r.src.queue) != 0 || r.src.Removal != nil || r.j.CutSrc != "" {
					t.Fatalf("hold %+v, queue %v, removal %+v, cut %q", h, r.src.queue, r.src.Removal, r.j.CutSrc)
				}
			})
			if err := r.m.Action("j", "boot", ""); err != nil {
				t.Fatal(err)
			}
			r.want("done", "switch; switch; start", "a person started the new VM although hcimig could not confirm")
			r.see(func() {
				if len(r.src.queue) != 1 || !offOrder(r.j, &r.src.queue[0]) {
					t.Fatalf("the order is not given again: %v", r.src.queue)
				}
			})
			if row := r.row(rowSource); row.State != rowUnknown {
				t.Fatalf("the check: %+v", row)
			}
			// It comes back, does as it is told and says so.
			r.says(true, 0)
			row := r.row(rowSource)
			r.see(func() {
				if row.State != rowChecked || !r.logged("said so after the new VM was started") {
					t.Fatalf("after its word: %+v\n%s", row, strings.Join(r.j.Log, "\n"))
				}
			})
		})
	}
}

func TestGivenUpTakesTheOrderBack(t *testing.T) {
	// giveUp stops the cutover and reads what the record says of it: the
	// machine's line goes on to the restart of the new VM.
	giveUp := func(r *goneRig, want string) {
		t.Helper()
		if err := r.m.Action("j", "stop", ""); err != nil {
			t.Fatal(err)
		}
		r.wait("the image again", func() bool { return strings.HasSuffix(r.d.asked(), "reimage") })
		r.see(func() {
			if !r.logged(want) || r.logged("till off") || len(r.src.queue) != 0 {
				t.Fatalf("want %q, queue %v\n%s", want, r.src.queue, strings.Join(r.j.Log, "\n"))
			}
		})
	}
	unseen := func(j *Job, _ *Node) { j.AnswerBefore = nil }
	r := newGoneRig(t, "linux", unseen)
	r.cut("")
	r.held("silent")
	giveUp(r, "Nothing was done to the source: the order had not reached it and is taken back")
	// One that took the order and is not heard of: not called off, and not
	// called on.
	r = newGoneRig(t, "linux", unseen)
	r.cut("source")
	r.fetches()
	r.held("silent")
	giveUp(r, "did not say whether it was: look at it, and start it yourself if it is off. hcimig removed itself from it")
	// One that said that it could not go off is on: nothing to bring back.
	r = newGoneRig(t, "linux", unseen)
	r.cut("")
	r.fetches()
	r.says(false, 0)
	r.held("failed", "the source could not be shut down")
	giveUp(r, "could not be shut down for this cutover: it works on. hcimig removed itself from it")
}

// The two are on networks that do not meet: nothing is held back, whatever
// the source says or does not say.
func TestNetworksThatDoNotMeetHoldNothingBack(t *testing.T) {
	setDial(t, answering("accepted"))
	r := newGoneRig(t, "linux", nil)
	r.cut("clear")
	r.fetches()
	r.ended()
	r.want("done", "switch; start", "do not meet", "did not say that it is off. The new VM was started all the same", "!was not started")
	r.see(func() {
		if r.j.NetApart != "look" || r.j.SrcUnsure == nil || !r.j.SrcUnsure.On {
			t.Fatalf("apart %q, %+v", r.j.NetApart, r.j.SrcUnsure)
		}
	})
	if row := r.row(rowSource); row.State != rowLook {
		t.Fatalf("a source that still answers needs a look: %+v", row)
	}
	// Also where its platform says that the shutdown failed.
	r = newGoneRig(t, "vmware", nil)
	r.cut("clear")
	r.fetches()
	r.says(false, 0)
	r.ended()
	r.want("done", "switch; start", "the source could not be shut down. The new VM was started all the same")
	// Its word comes: the usual end, and nothing to look at.
	r = newGoneRig(t, "linux", nil)
	r.cut("clear")
	r.fetches()
	r.says(true, 5*time.Millisecond)
	r.ended()
	r.want("done", "switch; start", "that the source is off in 0s", "!all the same")
	r.see(func() {
		if r.j.SrcUnsure != nil {
			t.Fatalf("%+v", r.j.SrcUnsure)
		}
	})
}

func TestNetworksApart(t *testing.T) {
	r := newGoneRig(t, "linux", nil)
	m, j, src := r.m, r.j, r.src
	m.mu.Lock()
	defer m.mu.Unlock()
	is := func(want, why, log string, set func(), back func()) {
		t.Helper()
		if set != nil {
			set()
			defer back()
		}
		res, _ := addrlook.LastResult(addrLog(log))
		if got := m.networksApart(j, res, src); got != want {
			t.Errorf("%s: %q, want %q", why, got, want)
		}
	}
	clear := "clear " + srcAt + "#0=-"
	is("look", "nobody answered while the source was on its network", clear, nil, nil)
	is("", "no look", "", nil, nil)
	is("", "it answered", "answered "+srcAt+"#0="+srcMAC+"@eth0", nil, nil)
	is("", "another address was looked for", "clear 192.0.2.99#0=-", nil, nil)
	is("", "the source was off for the look", clear, func() { j.SrcOffFirst = true }, func() { j.SrcOffFirst = false })
	is("", "the source was off the network", clear, func() { j.SrcNetOffFirst = true }, func() { j.SrcNetOffFirst = false })
	is("", "it was off before", clear, func() { j.SrcWasOff = true }, func() { j.SrcWasOff = false })
	is("", "it runs the boot image", clear, func() { src.Machine.BootImage = true }, func() { src.Machine.BootImage = false })
	is("", "it goes on to SCP", clear, func() { j.Target = &Target{Pool: "p"} }, func() { j.Target = nil })
	nics := src.Machine.NICs
	is("", "it named no address", clear, func() { src.Machine.NICs = nil }, func() { src.Machine.NICs = nics })
}

// The word got lost, the source did go off: its address says so.
func TestSourceThatStopsAnsweringIsOff(t *testing.T) {
	setDial(t, answering("accepted"))
	r := newGoneRig(t, "linux", nil)
	AgentWordWait = 5 * time.Second // it is not time that ends this wait
	r.cut("source")
	r.fetches()
	r.wait("a look", func() bool { return r.j.offWatch != nil && r.j.offWatch.ans != nil })
	setDial(t, nil)
	r.ended()
	r.want("done", "switch; start", "the source is off the network: it did not say so itself", "!was not started", "!all the same")
	r.see(func() {
		if r.j.RanOn == nil || r.j.SrcUnsure != nil {
			t.Fatalf("ran on %+v, unsure %+v", r.j.RanOn, r.j.SrcUnsure)
		}
	})
}

// The way to the source breaks while its poll waits here: the order to go off goes into
// an answer that never arrives, and from then on its address does not answer either. The
// source is at work. That silence is no word of it, also not to a manager that is
// restarted meanwhile.
func TestOrderToGoOffThatNeverArrived(t *testing.T) {
	defer func(d time.Duration) { svcLookWait = d }(svcLookWait)
	svcLookWait = 20 * time.Millisecond
	services := func(j *Job, src *Node) {
		src.Knows = []string{KnowsServices, KnowsServicesLook, KnowsServicesStay}
		j.SrcServices, j.SrcSvcStopped, j.SrcSvcHeard = []string{"db.service"}, []string{"db.service"}, true
	}
	for _, c := range []struct {
		name, look string
		after      string
		set        func(*Job, *Node)
		lost       string
	}{
		{"one network", "source", "shutdown", nil, "uninstall"},
		{"nothing known of the networks", "", "shutdown", nil, "uninstall"},
		{"off the network", "source", "disconnect", nil, "uninstall"},
		{"services were stopped: the question before the order is what gets lost", "source", "shutdown", services, CmdServicesLook},
	} {
		t.Run(c.name, func(t *testing.T) {
			setDial(t, answering("accepted"))
			r := newGoneRig(t, "linux", func(j *Job, src *Node) {
				src.Secret, j.SourceAfter, j.ShutdownSrc = "x", c.after, c.after == "shutdown"
				if c.set != nil {
					c.set(j, src)
				}
			})
			r.cut(c.look)
			r.loses(c.lost)
			setDial(t, nil)
			h := r.held("silent", map[bool]string{true: "nothing says that it got there", false: "the order never reached the source"}[c.set == nil])
			if h.Taken || h.Lost == h.Untaken || !h.Again {
				t.Fatalf("%+v", h)
			}
			quiet := func() bool { return r.j.offWatch != nil && r.j.offWatch.misses > 20 }
			r.wait("looks without an answer", quiet)
			r.want("failed", "switch", "it may be the way there that broke")
			// The manager is restarted: the source had an hour to come back.
			r.see(func() {
				ago := time.Now().Add(-2 * time.Hour)
				r.j.offWatch, r.src.given, r.src.queue, r.src.tookAt, r.j.srcToldAt = nil, nil, nil, time.Time{}, time.Time{}
				r.j.SourceHold.At, r.src.LastSeen, r.j.SourceHold.QuietSince, r.m.upSince = ago, ago, nil, time.Now().Add(-time.Hour)
				r.m.offWatchTick()
			})
			r.wait("looks without an answer after the restart", quiet)
			r.want("failed", "switch")
			// A person has the new VM started: the source finds the order when it is back.
			if err := r.m.Action("j", "boot", ""); err != nil {
				t.Fatal(err)
			}
			r.wait("started", func() bool { return r.j.State == "done" })
			r.see(func() {
				if o := told(r.src, "uninstall"); o == nil || !o.Shutdown && !o.Disconnect {
					t.Fatalf("the order is not given again: %+v", r.src.queue)
				}
			})
		})
	}
	// An agent that got the order says so with its next poll, and then goes off.
	setDial(t, answering("accepted"))
	r := newGoneRig(t, "linux", func(_ *Job, src *Node) { src.Secret = "x" })
	r.cut("source")
	r.wait("the order", func() bool { return told(r.src, "uninstall") != nil })
	r.poll(r.poll(""))
	setDial(t, nil)
	r.ended()
	r.want("done", "switch; start", "the source is off the network: it did not say so itself", "!was not started")
}

// The source took the order, said nothing and is still there: the new VM
// waits, and starts by itself when the source stops answering.
func TestNewVMStartsByItselfWhenTheSourceStopsAnswering(t *testing.T) {
	setDial(t, answering("accepted"))
	r := newGoneRig(t, "linux", nil)
	r.cut("source")
	r.fetches()
	h := r.held("silent", "accepted a connection on port 22")
	if !h.SameNet || !h.Watched || !h.Taken || h.Untaken || h.Answers == nil || h.Final == nil || !h.CardsOff {
		t.Fatalf("%+v", h)
	}
	r.see(func() {
		if !strings.Contains(r.j.Detail, "It starts by itself when") || !strings.Contains(r.j.Detail, "has not answered for") {
			t.Fatal(r.j.Detail)
		}
	})
	setDial(t, nil)
	r.wait("started", func() bool { return r.j.State == "done" })
	r.want("done", "switch; switch; start", "has not answered since", "The new VM that waited for this is started", "!a person started")
	r.see(func() {
		if r.j.SourceHold != nil {
			t.Fatalf("%+v", r.j.SourceHold)
		}
	})
}

// It said that it goes off, and is still there: a Windows that takes its
// time is waited for, one that hangs holds the new VM back.
func TestSourceThatSaysOffAndStays(t *testing.T) {
	setDial(t, answering("accepted"))
	r := newGoneRig(t, "windows", nil)
	r.cut("source")
	r.fetches()
	r.says(true, 5*time.Millisecond)
	time.Sleep(40 * time.Millisecond)
	r.want("cutover", "switch")
	setDial(t, nil)
	r.ended()
	r.want("done", "switch; start", "that the source is off in 0s", "!was not started")

	setDial(t, answering("accepted"))
	r = newGoneRig(t, "windows", nil)
	r.cut("source")
	r.fetches()
	r.says(true, 5*time.Millisecond)
	r.held("answers", "said that it goes off, but it is still on")
	setDial(t, nil)
	r.wait("started", func() bool { return r.j.State == "done" })

	// Nothing says that they are on one network: started, with a word.
	setDial(t, answering("accepted"))
	r = newGoneRig(t, "windows", nil)
	r.cut("")
	r.fetches()
	r.says(true, 5*time.Millisecond)
	r.ended()
	r.want("done", "switch; start", "said that it goes off, and was still on")
}

// A firewall that answers for every port says nothing about the source.
func TestAnswersOfAFirewallAreNotTheSource(t *testing.T) {
	tab := answering("accepted")
	tab[srcAt+":47"] = "accepted"
	setDial(t, tab)
	r := newGoneRig(t, "windows", nil)
	r.cut("source")
	r.wait("seen through", func() bool { return r.j.offWatch != nil && r.j.offWatch.blind })
	r.fetches()
	r.says(true, 5*time.Millisecond)
	r.ended()
	r.want("done", "switch; start", "!was still on", "!was not started")
	// Nor does a refusal that goes on, where the port had refused before.
	setDial(t, answering("refused"))
	r = newGoneRig(t, "windows", func(j *Job, _ *Node) { j.AnswerBefore.How = "refused" })
	r.cut("source")
	r.fetches()
	r.says(true, 5*time.Millisecond)
	r.ended()
	r.want("done", "switch; start", "!was still on", "!was not started")
}

// The source worked on for too long after the final copy: a person decides.
func TestSourceThatWorkedOnTooLong(t *testing.T) {
	setDial(t, answering("accepted"))
	r := newGoneRig(t, "linux", func(j *Job, _ *Node) {
		long := time.Now().Add(-2 * time.Hour).UTC()
		j.FinalMoment = &long
	})
	r.cut("source")
	r.fetches()
	r.held("silent")
	setDial(t, nil)
	r.wait("too late", func() bool { return r.j.SourceHold != nil && r.j.SourceHold.TooLate != nil })
	time.Sleep(3 * offGoneHeld)
	r.want("failed", "switch", "does not go on by itself")
	r.see(func() {
		if !strings.Contains(r.j.Detail, "worked on for 2 h after the final copy") {
			t.Fatal(r.j.Detail)
		}
	})
	// It is started again: the wait is as before.
	setDial(t, answering("accepted"))
	r.wait("on again", func() bool { return r.j.SourceHold.TooLate == nil })
	setDial(t, nil)
	r.wait("too late again", func() bool { return r.j.SourceHold.TooLate != nil })
	if err := r.m.Action("j", "boot", ""); err != nil {
		t.Fatal(err)
	}
	r.want("done", "switch; switch; start", "a person started the new VM from the final copy, although the source worked on for 2 h")
	r.see(func() {
		if r.j.SrcUnsure != nil {
			t.Fatalf("the source is off: %+v", r.j.SrcUnsure)
		}
	})
}

// The services stopped for the final copy ran again on a source that was out
// of reach, before it went off: the new VM does not start by itself from a
// copy that lacks what they wrote.
func TestSourceWhoseServicesRanAgain(t *testing.T) {
	setDial(t, answering("accepted"))
	r := newGoneRig(t, "linux", func(j *Job, src *Node) {
		j.SrcSvcStopped, src.Knows = []string{"db.service"}, []string{KnowsServices}
	})
	r.cut("source")
	r.fetches()
	r.held("silent")
	r.see(func() {
		r.m.servicesBackSaid(r.j, &ServicesReport{Back: true, Started: []string{"db.service"}, Why: "the manager was not heard for 15m0s"})
	})
	setDial(t, nil)
	r.wait("a person decides", func() bool { return r.j.SourceHold != nil && r.j.SourceHold.TooLate != nil })
	r.want("failed", "switch", "does not go on by itself")
}

// A person starts the new VM without its network; the cards are connected
// by themselves when the source is off, or on the person's word.
func TestStartWithoutTheNetwork(t *testing.T) {
	hold := func(set func(*Job, *Node)) *goneRig {
		setDial(t, answering("accepted"))
		r := newGoneRig(t, "linux", set)
		r.cut("source")
		r.fetches()
		r.held("silent")
		return r
	}
	r := hold(nil)
	if err := r.m.Action("j", "boot", "cards-off"); err != nil {
		t.Fatal(err)
	}
	r.want("failed", "switch; cards off; start", "a person started the new VM with its network cards disconnected (net0)")
	r.see(func() {
		if n := r.j.VMCardsOff; n == nil || !n.Runs || len(n.Cards) != 1 || r.j.SourceHold == nil || r.j.SourceHold.CardsOff || r.j.StartOrdered != nil ||
			!strings.Contains(r.j.Detail, "runs without its network") || !strings.Contains(r.j.Detail, "It is connected by itself when") {
			t.Fatalf("%+v %+v %s", n, r.j.SourceHold, r.j.Detail)
		}
	})
	if err := r.m.Action("j", "boot", "cards-off"); err == nil {
		t.Fatal("twice")
	}
	r.says(true, 0)
	r.wait("connected", func() bool { return r.j.State == "done" })
	r.want("done", "switch; cards off; start; cards on net0; start", "gets its network", "the network cards of the new VM are connected")
	r.see(func() {
		if r.j.VMCardsOff != nil || r.j.SourceHold != nil {
			t.Fatalf("%+v %+v", r.j.VMCardsOff, r.j.SourceHold)
		}
	})
	if row := r.row(rowAddr); row.State != rowUnknown || !strings.Contains(row.Text, "without its network") {
		t.Fatalf("%+v", row)
	}

	// On a person's word, on a platform that refuses it at first.
	r = hold(nil)
	if err := r.m.Action("j", "boot", "cards-off"); err != nil {
		t.Fatal(err)
	}
	r.d.mu.Lock()
	r.d.cardsErr = []error{errors.New("not while it runs"), errors.New("not while it runs")}
	r.d.mu.Unlock()
	if err := r.m.Action("j", "connect-cards", ""); err == nil || !strings.Contains(err.Error(), "not while it runs") {
		t.Fatal(err)
	}
	r.see(func() {
		if r.j.State != "failed" || r.j.SourceHold == nil || r.j.VMCardsOff == nil || r.j.VMCardsOff.Error == "" || !strings.Contains(r.j.Detail, "not while it runs") {
			t.Fatalf("%s %+v %+v %s", r.j.State, r.j.SourceHold, r.j.VMCardsOff, r.j.Detail)
		}
	})
	if err := r.m.Action("j", "connect-cards", ""); err != nil {
		t.Fatal(err)
	}
	r.want("done", "switch; cards off; start; cards on net0; cards on net0; cards on net0; start", "a person had the new VM's network cards connected although")
	if row := r.row(rowSource); row.State != rowLook { // its address still answered
		t.Fatalf("%+v", row)
	}

	// The platform does not start it: the cards are as they were.
	r = hold(nil)
	r.d.mu.Lock()
	r.d.startErr = []error{errors.New("no memory on the host")}
	r.d.mu.Unlock()
	if err := r.m.Action("j", "boot", "cards-off"); err == nil || !strings.Contains(err.Error(), "no memory") {
		t.Fatal(err)
	}
	r.want("failed", "switch; cards off; start; cards on net0", "It stays off")
	r.see(func() {
		if r.j.VMCardsOff != nil || r.j.SourceHold == nil {
			t.Fatalf("%+v %+v", r.j.VMCardsOff, r.j.SourceHold)
		}
	})

	// Given up: its cards are connected again while it is off, for the
	// boot image to reach the manager.
	r = hold(nil)
	if err := r.m.Action("j", "boot", "cards-off"); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Action("j", "stop", ""); err != nil {
		t.Fatal(err)
	}
	r.wait("the image again", func() bool { return strings.HasSuffix(r.d.asked(), "reimage") && r.j.busy == "" })
	r.want("provisioned", "switch; cards off; start; stop; cards on net0; reimage", "ran with its network cards disconnected and is taken back",
		"was told to be shut down for this cutover and was still on at", "!STILL OFF")
	r.see(func() {
		if r.j.VMCardsOff != nil {
			t.Fatalf("%+v", r.j.VMCardsOff)
		}
	})

	// Not a domain controller: its directory would go on by itself.
	r = hold(func(j *Job, _ *Node) { j.GuestRoles = &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RoleDC}}} })
	r.see(func() {
		if r.j.SourceHold.CardsOff {
			t.Fatal("offered for a domain controller")
		}
	})
	if err := r.m.Action("j", "boot", "cards-off"); err == nil {
		t.Fatal("a domain controller was started")
	}
}

// The platform of a source that is a VM is asked while the cutover waits:
// off lets it go on, on is kept as seen.
func TestThePlatformsLookEndsTheWait(t *testing.T) {
	r := newGoneRig(t, "vmware", func(j *Job, src *Node) {
		src.Knows, src.VMRef, j.AnswerBefore = []string{KnowsSourceLook}, "vm-1", nil
	})
	r.cut("")
	r.fetches()
	r.held("silent", "did not say within")
	m := r.m
	look := func(on bool, state string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		r.src.LastSeen = time.Now()
		r.j.srcWatchAt = time.Time{}
		m.srcWatchTick()
		if len(r.src.queue) != 1 || r.src.queue[0].Cmd != CmdSourceLook {
			t.Fatalf("not asked: %v", r.src.queue)
		}
		id := r.src.queue[0].Options["id"]
		r.src.queue = nil
		m.sourceLookSaid(r.j, &SourceLook{ID: id, On: on, State: state})
	}
	look(true, "poweredOn")
	r.see(func() {
		if r.j.State != "failed" || r.j.SourceHold.SeenOn == nil {
			t.Fatalf("%s %+v", r.j.State, r.j.SourceHold)
		}
	})
	look(false, "poweredOff")
	r.wait("started", func() bool { return r.j.State == "done" })
	r.want("done", "switch; switch; start", "its platform says so (poweredOff). The new VM that waited for this is started")
}

// The platform of the new VM does not answer at the moment the source is
// off: it is asked again.
func TestStartOfAHeldVMIsTriedAgain(t *testing.T) {
	setDial(t, answering("accepted"))
	r := newGoneRig(t, "linux", nil)
	r.cut("source")
	r.fetches()
	r.held("silent")
	if err := r.m.Action("j", "boot", "cards-off"); err != nil {
		t.Fatal(err)
	}
	r.d.mu.Lock()
	for i := 0; i < 5; i++ {
		r.d.cardsErr = append(r.d.cardsErr, errors.New("HTTP 502"))
	}
	r.d.mu.Unlock()
	r.says(true, 0)
	r.wait("connected", func() bool { return r.j.State == "done" })
	r.want("done", r.d.asked(), "It is tried again every", "HTTP 502")
}

// restartedWhileItGoesOff: a manager that was started again while a cutover waited for its
// source to go off (the first one goes on with its own and ends).
func restartedWhileItGoesOff(t *testing.T) *goneRig {
	setDial(t, answering("accepted"))
	r := newGoneRig(t, "linux", nil)
	AgentWordWait = 3 * time.Second
	r.cut("source")
	r.fetches()
	r.wait("the wait", func() bool { return r.j.SrcWaitSince != nil })
	r2 := r.nextManager()
	setDial(t, nil)
	r.says(true, 0) // the first manager's cutover ends
	r.ended()
	r.want("done", "switch; start")
	r2.see(func() {
		h := r2.j.SourceHold
		if r2.j.State != "failed" || h == nil || h.Why != "silent" || !h.SameNet || !h.Again || r2.j.SrcWaitSince != nil || !strings.Contains(r2.j.Detail, "It starts by itself when") {
			t.Fatalf("after the restart: %s %+v %s", r2.j.State, h, r2.j.Detail)
		}
	})
	return r2
}

// nextManager is another manager on what r's has on disk.
func (r *goneRig) nextManager() *goneRig {
	t, data := r.t, r.m.cfg.DataDir
	r.m.Flush()
	copyTree(t, data, data+"-2")
	m, err := New(Config{DataDir: data + "-2", Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	d := &goneDriver{}
	r2 := &goneRig{t: t, m: m, d: d, j: m.Jobs["j"], src: m.Nodes["src"]}
	dest.Register(m.Dests["g"].Driver, func(map[string]string) (dest.Driver, error) { return d, nil })
	t.Cleanup(func() {
		m.mu.Lock()
		r2.j.offWatch = nil
		m.mu.Unlock()
		m.offWG.Wait()
	})
	return r2
}

// The manager is restarted while a cutover waits for its source: it waits
// on, and goes on by itself.
func TestRestartWhileTheSourceGoesOff(t *testing.T) {
	r2 := restartedWhileItGoesOff(t)
	r2.see(func() {
		r2.m.upSince = time.Now().Add(-time.Hour) // the source had an hour to come back, and did not
		r2.src.LastSeen = time.Now().Add(-2 * time.Hour)
		h := r2.j.SourceHold
		h.At = time.Now().Add(-90 * time.Minute)
		f := h.At
		h.Final = &f
		r2.m.offWatchTick()
	})
	r2.wait("started", func() bool { return r2.j.State == "done" })
	r2.want("done", "switch; start", "goes on waiting", "The new VM that waited for this is started")
}

// reports: r's source, whose final copy ended that long ago, still reports to a manager that was
// started again a minute ago.
func (r *goneRig) reports(final time.Duration) {
	r.see(func() {
		r.m.upSince, r.src.LastSeen = time.Now().Add(-time.Minute), time.Now()
		f := time.Now().Add(-final)
		r.j.SourceHold.Final = &f
		r.m.offWatchTick()
		r.m.offWatchTick()
	})
}

// Its source runs on and reports: the order was lost with the first manager's memory. It is
// told again by itself, once, and the new VM starts when it says that it goes off.
func TestASourceIsToldAgainAfterARestart(t *testing.T) {
	r := restartedWhileItGoesOff(t)
	r.see(func() {
		booted := time.Now().Add(-time.Hour)
		r.src.Booted = &booted
	})
	r.reports(time.Second)
	r.wait("the order", func() bool { return len(r.src.queue) > 0 })
	r.see(func() {
		if len(r.src.queue) != 1 || !offOrder(r.j, &r.src.queue[0]) || r.d.asked() != "" {
			t.Errorf("told %+v, the platform was asked %q", r.src.queue, r.d.asked())
		}
	})
	r.fetches()
	r.says(true, 0)
	r.wait("started", func() bool { return r.j.State == "done" })
	r.want("done", "start", "it is told again")
}

// Not one that has worked on for longer than a cutover goes on by itself after, or that is the
// machine in use again: its services were started again, or it had gone off and somebody
// started it (an agent says that once, at its own start: maybe to a manager that was started
// again since). Nor one that had answered. And where the new VM runs without its network, a
// person decides: how old the copy is stays known.
func TestASourceInUseIsNotToldAgain(t *testing.T) {
	for what, c := range map[string]struct {
		final  time.Duration
		change func(r *goneRig)
	}{
		"it worked on for long":              {heldAutoFor + time.Minute, func(*goneRig) {}},
		"its services were started again":    {5 * time.Minute, (*goneRig).servicesAgain},
		"it said that it stays on":           {5 * time.Minute, func(r *goneRig) { r.j.SourceHold.Why = "failed" }},
		"it was kept on":                     {5 * time.Minute, func(r *goneRig) { r.j.SourceHold.Why = "answers" }},
		"the new VM runs without a network":  {5 * time.Minute, func(r *goneRig) { r.j.VMCardsOff = &VMCardsOff{At: time.Now(), Runs: true} }},
		"somebody started it since its copy": {5 * time.Minute, nil},
	} {
		r := restartedWhileItGoesOff(t)
		if c.change != nil {
			r.see(func() { c.change(r) })
		} else {
			r.see(func() {
				booted := time.Now().Add(-2 * time.Minute)
				r.src.Booted = &booted
				r.m.save()
			})
			r = r.nextManager()
		}
		r.reports(c.final)
		time.Sleep(30 * time.Millisecond)
		r.see(func() {
			if len(r.src.queue) != 0 || r.j.State != "failed" || r.j.SourceHold == nil || r.j.SourceHold.Final == nil || r.j.srcSvcTold {
				t.Errorf("%s: %s, told %+v, held %+v, a person knows %v", what, r.j.State, r.src.queue, r.j.SourceHold, r.j.srcSvcTold)
			}
		})
	}
}

// servicesAgain: the service that was stopped for the final copy runs again on r's source, by its
// own word. m.mu held.
func (r *goneRig) servicesAgain() {
	const s = "postgresql.service"
	r.src.Knows = []string{KnowsServices, KnowsServicesLook, KnowsServicesStay}
	r.j.SrcServices, r.j.SrcSvcStopped = []string{s}, []string{s}
	r.j.Passes[len(r.j.Passes)-1].OK = true
	r.m.servicesHeldSaid(r.src, &ServicesHeld{Job: r.j.ID, Stage: ServicesStay, Services: []string{s}, Again: "something on this machine started them again: " + s})
	r.src.queue = nil
	if r.j.SrcSvcAgain == "" {
		r.t.Error("the case: the word was not taken")
	}
}

// The manager was stopped while the new VM was being started without its
// network: the cutover waits on, whatever the platform says of the VM.
func TestRestartWhileStartedWithoutTheNetwork(t *testing.T) {
	setDial(t, answering("accepted"))
	r := newGoneRig(t, "linux", nil)
	r.cut("source")
	r.fetches()
	r.held("silent")
	m, j := r.m, r.j
	for _, c := range []struct {
		power string
		runs  bool
	}{{"running", true}, {"stopped", false}} {
		m.mu.Lock()
		now := time.Now().UTC()
		j.VMCardsOff, j.StartOrdered, j.startAskedAt = &VMCardsOff{At: now}, &now, time.Time{}
		r.d.mu.Lock()
		r.d.power = c.power
		r.d.mu.Unlock()
		m.startLookTick()
		m.mu.Unlock()
		r.wait("the platform was asked", func() bool { return j.StartOrdered == nil })
		if j.State != "failed" || j.SourceHold == nil || j.VMCardsOff == nil || j.VMCardsOff.Runs != c.runs {
			t.Fatalf("%s: %s %+v %+v", c.power, j.State, j.SourceHold, j.VMCardsOff)
		}
	}
	r.says(true, 0)
	r.wait("started", func() bool { return j.State == "done" })
	r.want("done", "switch; cards on; start") // never started before: connected, then started
}

// Told again while the new VM runs without its network.
func TestSourceToldAgainWhileTheNewVMRuns(t *testing.T) {
	r := newGoneRig(t, "vmware", func(j *Job, _ *Node) { j.AnswerBefore = nil })
	r.cut("source")
	r.fetches()
	r.held("silent")
	if err := r.m.Action("j", "boot", "cards-off"); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Action("j", "source-off", ""); err != nil {
		t.Fatal(err)
	}
	r.see(func() {
		if told(r.src, "shutdown-source") == nil || r.j.SourceHold == nil || r.j.State != "failed" {
			t.Fatalf("%v %+v", r.src.queue, r.j.SourceHold)
		}
	})
	r.m.mu.Lock()
	r.m.sourceOffEvent(r.j, &trace.Event{Step: "power.source-off", Role: "source", Pass: 1, Ph: trace.PhOK})
	r.m.mu.Unlock()
	r.wait("connected", func() bool { return r.j.State == "done" })
	r.want("done", "switch; cards off; start; cards on net0; start")
}

func TestLookDue(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	w := &offWatch{last: at}
	j := &Job{}
	is := func(what string, held bool, want time.Duration) {
		t.Helper()
		if got := w.lookDue(j, held).Sub(at); got != want {
			t.Errorf("%s: after %s, want %s", what, got, want)
		}
	}
	is("nothing said", false, offLookEvery)
	w.misses = 1
	is("it did not answer", false, offGoneAfter)
	w.misses = 0
	j.srcOffAt, j.srcOffOK, j.srcOffIn = at.Add(3*time.Second), true, 10*time.Second
	is("off in ten seconds, said three seconds ago", false, 13*time.Second)
	w.last = at.Add(13 * time.Second)
	is("it should be off", false, 13*time.Second+offLookQuick)
	w.last = at
	j.SourceHold = &SourceHold{Why: "silent"}
	is("held", true, offLookHeld)
	j.SourceHold.Why = "answers"
	j.srcOffAt = time.Time{}
	is("held, on its way off", true, offLookEvery)
	if (&offWatch{}).lookDue(j, false) != (time.Time{}) {
		t.Error("the first look is at once")
	}
	// Few enough for the guards of an SSH port (offLookEvery).
	if offLookEvery < 20*time.Second || offLookHeld < 2*time.Minute+time.Second {
		t.Errorf("too often: %s, %s", offLookEvery, offLookHeld)
	}
}

// The report of a machine whose new VM was started without knowing that its
// source is off says so, and what a cutover that waits needs a person for.
func TestReportOfASourceThatWasNotKnownToBeOff(t *testing.T) {
	at := time.Date(2026, 12, 24, 20, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		on, off bool
		k, has  string
	}{{false, false, rsWarn, "nothing had confirmed that"}, {true, false, rsBad, "it was still on"}, {true, true, rsWarn, "The source stayed on during the final copy"}} {
		r := newGoneRig(t, "linux", nil)
		var rep *reportMachine
		r.see(func() {
			r.j.State, r.j.SourceAfter, r.j.ShutdownSrc = "done", "shutdown", true
			r.j.Passes = []Pass{{OK: true, Final: true, Finalized: true, Start: at.Add(-time.Minute), Seconds: 30}}
			r.j.SrcUnsure = &SrcUnsure{At: at, Text: "x", On: c.on}
			if c.off {
				r.j.SrcUnsure.Off = &at
			}
			rep = r.m.reportOf(r.j)
			rep.TrailRead = true
		})
		if row := sourceRow(rep); row.K != c.k || !strings.Contains(row.Ev, c.has) {
			t.Errorf("on %v, off %v: %+v", c.on, c.off, row)
		}
	}
	r := newGoneRig(t, "linux", nil)
	r.see(func() {
		r.j.State, r.j.SourceHold = "failed", &SourceHold{Why: "silent"}
		if k := r.m.reportOf(r.j).holdNeed(); k != "p.need.hold.source" {
			t.Errorf("%s", k)
		}
		r.j.SourceHold.TooLate = &SrcTooLate{Off: at, Seconds: 7200}
		if k := r.m.reportOf(r.j).holdNeed(); k != "p.need.hold.source.late" || reportWords["en"][k] == "" || reportWords["th"][k] == "" {
			t.Errorf("%s", k)
		}
	})
}

// The source was silent when its cutover was held, so that it could not be told again. It reports after
// a restart of the manager: the record said "it is told again", and the order was refused.
func TestASourceThatReportsAgainIsReallyTold(t *testing.T) {
	r := restartedWhileItGoesOff(t)
	r.see(func() {
		r.j.SourceHold.Again = false
		r.m.upSince, r.src.LastSeen = time.Now().Add(-time.Minute), time.Now()
		f := time.Now().Add(-5 * time.Minute)
		r.j.SourceHold.Final = &f
		r.m.offWatchTick()
	})
	for i := 0; ; i++ {
		told := false
		r.see(func() {
			for i := range r.src.queue {
				told = told || offOrder(r.j, &r.src.queue[i])
			}
		})
		if told {
			break
		}
		if i == 500 {
			r.see(func() { t.Fatalf("said %v, and not told: %q", r.logged("it is told again"), r.j.Log[len(r.j.Log)-1]) })
		}
		time.Sleep(2 * time.Millisecond)
	}
}
