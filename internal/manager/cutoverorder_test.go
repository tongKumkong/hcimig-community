package manager

import (
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// orderDriver records what the cutover asks of the destination, and what
// the source had been told at that moment.
type orderDriver struct {
	calls     *[]string
	src       *Node
	switchErr error
	startErr  error
}

func (orderDriver) Check(*dest.VMSpec) error               { return nil }
func (orderDriver) Create(*dest.VMSpec) (*dest.VM, error)  { return &dest.VM{ID: "1"}, nil }
func (orderDriver) BootImage(*dest.VM, *dest.VMSpec) error { return nil }
func (orderDriver) Manual() bool                           { return false }
func (d orderDriver) note(what string) {
	told := "source not told"
	for _, c := range d.src.queue {
		if c.Cmd == "shutdown-source" {
			told = "source told"
		}
	}
	*d.calls = append(*d.calls, what+" ("+told+")")
}
func (d orderDriver) BootDisk(_ *dest.VM, o dest.BootOptions) error {
	if o.Start {
		d.note("switch+start")
	} else {
		d.note("switch")
	}
	return d.switchErr
}
func (d orderDriver) Start(*dest.VM) error { d.note("start"); return d.startErr }

// At a cutover the new VM is switched to its own disk first; the source is
// told to shut down only when that worked; the new VM is started last. A
// switch that fails leaves the source running.
func TestCutoverSwitchesBeforeTheSourceIsShutDown(t *testing.T) {
	oldWait, oldPoll, oldAgent := SourceOffWait, sourceOffPoll, AgentHeadStart
	SourceOffWait, sourceOffPoll, AgentHeadStart = 60*time.Millisecond, 2*time.Millisecond, map[string]time.Duration{"linux": 20 * time.Millisecond}
	defer func() { SourceOffWait, sourceOffPoll, AgentHeadStart = oldWait, oldPoll, oldAgent }()
	var calls []string
	var drv orderDriver
	dest.Register("order-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["o"] = &Destination{Name: "o", Driver: "order-test"}
	run := func(id string, start bool, switchErr, startErr error) (*Job, *Node) {
		calls = nil
		src := &Node{ID: "src-" + id, Name: id, Kind: "agent", LastSeen: time.Now(), tookAt: takesOrders, Machine: &inventory.Machine{Platform: "linux"}, wake: make(chan struct{}, 1)}
		m.Nodes[src.ID] = src
		drv = orderDriver{calls: &calls, src: src, switchErr: switchErr, startErr: startErr}
		j := &Job{ID: id, Name: id, Destination: "o", State: "cutover", StartDest: start, ShutdownSrc: true, SourceNode: src.ID,
			VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id}, Passes: []Pass{{Final: true, Start: time.Now()}}}
		m.Jobs[id] = j
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
		return j, src
	}
	told := func(n *Node) bool {
		for _, c := range n.queue {
			if c.Cmd == "shutdown-source" {
				return true
			}
		}
		return false
	}

	j, src := run("good", true, nil, nil)
	if got := strings.Join(calls, "; "); got != "switch (source not told); start (source told)" {
		t.Fatalf("order: %s", got)
	}
	// The new VM left the boot image when it was switched: what reported in
	// as the receiver counts as offline at once, and is online again only
	// when it reports after that.
	rcv := &Node{ID: "rcv-off", Name: "vm", Kind: "receiver", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[rcv.ID] = rcv
	j.Receiver, j.State = rcv.ID, "cutover"
	if !rcv.online() {
		t.Fatal("a receiver that just reported is online")
	}
	if err := m.switchDestination(j, false, false); err != nil || rcv.online() {
		t.Fatalf("after the switch the receiver must be offline at once: err=%v online=%v", err, rcv.online())
	}
	rcv.LastSeen = time.Now().Add(time.Millisecond)
	if !rcv.online() {
		t.Fatal("a machine that reports again is online again")
	}
	j.Receiver, j.State = "", "done"
	if j.State != "done" || !told(src) || !strings.Contains(strings.Join(j.Log, "\n"), "CUTOVER complete") {
		t.Fatalf("good: %q %q told=%v", j.State, j.Detail, told(src))
	}

	j, src = run("switch-fails", true, errors.New("HCI said no"), nil)
	if j.State != "failed" || told(src) || !strings.Contains(j.Detail, "Nothing was done to the source") {
		t.Fatalf("a failed switch must leave the source alone: %q %q told=%v calls=%v", j.State, j.Detail, told(src), calls)
	}
	if len(calls) != 1 {
		t.Fatalf("nothing is started after a failed switch: %v", calls)
	}
	// The remaining step can be asked for again and then does all of it.
	drv.switchErr = nil
	if err := m.bootDestination(j); err != nil || j.State != "done" {
		t.Fatalf("again: %v %q", err, j.State)
	}

	j, src = run("start-fails", true, nil, errors.New("no memory on the host"))
	if j.State != "failed" || j.FailedStep != "power.dest-on" || !told(src) || !strings.Contains(j.Detail, "could not be started") || j.StartRefused == "" {
		t.Fatalf("start fails: %q step=%q %q", j.State, j.FailedStep, j.Detail)
	}

	// A job that leaves the new VM off: switched, source told, nothing started.
	j, src = run("left-off", false, nil, nil)
	if got := strings.Join(calls, "; "); got != "switch (source not told)" || j.State != "done" || !told(src) {
		t.Fatalf("left off: %s %q told=%v", got, j.State, told(src))
	}
	// The VM that was left off can be started from the console later; not
	// before the migration is finished.
	calls = nil
	m.mu.Unlock()
	err := m.Action("left-off", "start-vm", "")
	m.mu.Lock()
	if err != nil || len(calls) != 1 || !strings.HasPrefix(calls[0], "start") {
		t.Fatalf("start from the console: %v %v", err, calls)
	}
	j.State = "synced"
	m.mu.Unlock()
	err = m.Action("left-off", "start-vm", "")
	m.mu.Lock()
	if err == nil {
		t.Fatal("a VM that still copies must not be started")
	}
}

// takesAndSaysNothing: a source that fetches its order and is not heard of
// again.
func takesAndSaysNothing(m *Manager, src *Node, done chan struct{}) {
	defer close(done)
	for i := 0; i < 5000; i++ {
		m.mu.Lock()
		if len(src.queue) > 0 {
			src.queue, src.tookAt = nil, time.Now()
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
}

// The new VM is started when the source's platform says the source is off;
// when no word comes, after a bounded wait and with a warning; a machine
// with the agent gets the delay of its own shutdown.
func TestNewVMStartsWhenTheSourceIsOff(t *testing.T) {
	oldWait, oldPoll, oldAgent := SourceOffWait, sourceOffPoll, AgentHeadStart
	SourceOffWait, sourceOffPoll, AgentHeadStart = 2*time.Second, 2*time.Millisecond, map[string]time.Duration{"linux": 40 * time.Millisecond}
	defer func() { SourceOffWait, sourceOffPoll, AgentHeadStart = oldWait, oldPoll, oldAgent }()
	var calls []string
	var drv orderDriver
	dest.Register("off-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.Dests["o"] = &Destination{Name: "o", Driver: "off-test"}
	agentSays := time.Duration(0) // an agent's word: off in this long
	held := false                 // the next run must end held: the new VM not started
	// run cuts one machine over; say, when not "", is the reader's word
	// ("ok" or "fail") that arrives once the source was told.
	run := func(id, platform, say string) (*Job, time.Duration) {
		m.mu.Lock()
		calls = nil
		src := &Node{ID: "src-" + id, Name: id, Kind: "agent", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: platform}, wake: make(chan struct{}, 1)}
		m.Nodes[src.ID] = src
		drv = orderDriver{calls: &calls, src: src}
		j := &Job{ID: id, Name: id, Destination: "o", State: "cutover", StartDest: true, ShutdownSrc: true, KeepAgent: true, SourceNode: src.ID, PassNo: 1,
			VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id}, Passes: []Pass{{Final: true, Start: time.Now()}}}
		m.Jobs[id] = j
		done := make(chan struct{})
		if say != "" {
			go func() {
				defer close(done)
				for {
					m.mu.Lock()
					if len(src.queue) > 0 {
						ph := trace.PhOK
						if say == "fail" {
							ph = trace.PhFail
						}
						if agentSays > 0 {
							m.sourceSaid(j, true, agentSays)
						} else if !m.sourceOffEvent(j, &trace.Event{Step: "power.source-off", Role: "source", Pass: 1, Ph: ph}) {
							t.Error("the reader's word was not taken")
						}
						m.mu.Unlock()
						return
					}
					m.mu.Unlock()
					time.Sleep(time.Millisecond)
				}
			}()
		} else {
			go takesAndSaysNothing(m, src, done)
		}
		t0 := time.Now()
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
		took := time.Since(t0)
		m.mu.Unlock()
		<-done
		m.mu.Lock()
		defer m.mu.Unlock()
		if held {
			// Not confirmed off: switched, not started, and said why.
			if j.State != "failed" || j.SourceHold == nil || len(calls) != 1 || j.FailedStep != "power.source-off" || !strings.Contains(j.Detail, "was not started") {
				t.Fatalf("%s: must be held: %q %q hold=%+v %v", id, j.State, j.Detail, j.SourceHold, calls)
			}
		} else if j.State != "done" || len(calls) != 2 || j.SourceHold != nil {
			t.Fatalf("%s: %q %q %v", id, j.State, j.Detail, calls)
		}
		return j, took
	}
	log := func(j *Job) string { return strings.Join(j.Log, "\n") }

	j, took := run("said-off", "vmware", "ok")
	if took > time.Second || !strings.Contains(log(j), "the source is off (its platform said so") {
		t.Fatalf("started when the platform said off: took %s\n%s", took, log(j))
	}
	// The platform says the shutdown failed: the new VM is not started (the
	// two would be on the network with one address). A person who has shut
	// the source down by hand starts it; the record says on whose word.
	held = true
	j, took = run("said-failed", "hyperv", "fail")
	if took > time.Second || !strings.Contains(log(j), "the source could not be shut down") || !strings.Contains(log(j), "The new VM was not started") || j.SourceHold.Why != "failed" || !j.SourceHold.Again {
		t.Fatalf("a failed shutdown holds the new VM: took %s hold=%+v\n%s", took, j.SourceHold, log(j))
	}
	calls = nil
	if err := m.Action("said-failed", "boot", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if j.State != "done" || j.SourceHold != nil || !strings.Contains(strings.Join(calls, ";"), "start") || !strings.Contains(log(j), "a person started the new VM although hcimig could not confirm") {
		t.Fatalf("started on a person's word: %q hold=%+v %v\n%s", j.State, j.SourceHold, calls, log(j))
	}
	m.mu.Unlock()
	// No word in time: held too, and started by itself when the word comes.
	SourceOffWait = 50 * time.Millisecond
	j, took = run("silent", "nutanix", "")
	if took < 50*time.Millisecond || !strings.Contains(log(j), "did not say within") || j.SourceHold.Why != "silent" {
		t.Fatalf("no word: took %s hold=%+v\n%s", took, j.SourceHold, log(j))
	}
	held = false
	calls = nil
	m.mu.Lock()
	m.sourceOffEvent(j, &trace.Event{Step: "power.source-off", Role: "source", Pass: 1, Ph: trace.PhOK})
	m.mu.Unlock()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		m.mu.Lock()
		st, hold := j.State, j.SourceHold
		m.mu.Unlock()
		if st == "done" && hold == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the late word did not start the new VM: %q hold=%+v\n%s", st, hold, log(j))
		}
	}
	m.mu.Lock()
	if !strings.Contains(log(j), "The new VM that waited for this is started") || strings.Contains(log(j), "a person started the new VM") {
		t.Fatalf("late word: %s", log(j))
	}
	// Tell the source again: it is held, told once more, answers, started.
	m.mu.Unlock()
	held = true
	SourceOffWait = 30 * time.Millisecond
	j, _ = run("again", "vmware", "")
	held = false
	SourceOffWait = 2 * time.Second
	m.mu.Lock()
	src2 := m.Nodes[j.SourceNode]
	src2.queue = nil
	m.mu.Unlock()
	go func() {
		for {
			m.mu.Lock()
			if len(src2.queue) > 0 {
				m.sourceOffEvent(j, &trace.Event{Step: "power.source-off", Role: "source", Pass: 1, Ph: trace.PhOK})
				m.mu.Unlock()
				return
			}
			m.mu.Unlock()
			time.Sleep(time.Millisecond)
		}
	}()
	if err := m.Action("again", "source-off", ""); err != nil {
		t.Fatalf("tell the source again: %v", err)
	}
	m.mu.Lock()
	if j.State != "done" || j.SourceHold != nil {
		t.Fatalf("told again: %q hold=%+v\n%s", j.State, j.SourceHold, log(j))
	}
	// An event of another pass or another step is not the word.
	if m.sourceOffEvent(j, &trace.Event{Step: "power.source-off", Role: "source", Pass: 7, Ph: trace.PhOK}) || m.sourceOffEvent(j, &trace.Event{Step: "copy.disk", Role: "source", Pass: 1, Ph: trace.PhOK}) {
		t.Fatal("a stray event was taken for the reader's word")
	}
	m.mu.Unlock()
	// A machine with the agent: one that does not say in how long it is off
	// (an older build) gets the delay such agents had; one that says gets
	// what it said, counted from its word.
	j, took = run("agent-old", "linux", "")
	if took < 40*time.Millisecond || took > time.Second || !strings.Contains(log(j), "when the source has shut itself down") {
		t.Fatalf("agent that does not say: took %s\n%s", took, log(j))
	}
	AgentHeadStart = map[string]time.Duration{"linux": 3 * time.Second}
	agentSays = 30 * time.Millisecond
	j, took = run("agent-says", "linux", "ok")
	agentSays = 0
	if took < 30*time.Millisecond || took > time.Second {
		t.Fatalf("agent that says 30 ms: took %s\n%s", took, log(j))
	}
	// The word as it comes over the network, and through the removal report.
	m.mu.Lock()
	m.sourceOffEvent(j, &trace.Event{Step: "power.source-off", Role: "source", Pass: 1, Ph: trace.PhOK, F: trace.F{"off_in_s": float64(10)}})
	if j.srcOffIn != 10*time.Second {
		t.Fatalf("off_in_s from an event: %s", j.srcOffIn)
	}
	src := m.Nodes[j.SourceNode]
	src.Removal = &Removal{Job: j.ID} // as startUninstall leaves it
	m.uninstalled(src, &UninstallResult{State: "removed", Shutdown: "requested", ShutdownIn: 7})
	if j.srcOffIn != 7*time.Second || !j.srcOffOK {
		t.Fatalf("shutdown_in_s from the removal report: %s ok=%v", j.srcOffIn, j.srcOffOK)
	}
	m.uninstalled(src, &UninstallResult{State: "removed", Shutdown: "failed: no"})
	if j.srcOffOK || !strings.Contains(log(j), "the source could not be shut down") {
		t.Fatalf("a failed shutdown after the removal: %s", log(j))
	}
	m.mu.Unlock()
}

type lineDriver struct {
	orderDriver
	at func()
}

func (d lineDriver) BootDisk(v *dest.VM, o dest.BootOptions) error {
	d.at()
	return d.orderDriver.BootDisk(v, o)
}

// While the new VM is switched to its own disk the machine's line says so, and since when
// the source's writes are paused. On SCP that is a minute, and the line went on saying that
// the final copy was running (the lab, 2026-12-26).
func TestTheLineNamesTheSwitchAfterTheFinalCopy(t *testing.T) {
	oldWait, oldPoll, oldAgent := SourceOffWait, sourceOffPoll, AgentHeadStart
	SourceOffWait, sourceOffPoll, AgentHeadStart = 60*time.Millisecond, 2*time.Millisecond, map[string]time.Duration{"linux": 20 * time.Millisecond}
	defer func() { SourceOffWait, sourceOffPoll, AgentHeadStart = oldWait, oldPoll, oldAgent }()
	var drv lineDriver
	dest.Register("line-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["l"] = &Destination{Name: "l", Driver: "line-test"}
	paused := pausedSinceText(time.Now())
	for detail, want := range map[string]string{finalRunning: toOwnDisk, finalRunning + "; " + paused: toOwnDisk + "; " + paused} {
		src := &Node{ID: "src", Name: "app01", Kind: "agent", LastSeen: time.Now(), tookAt: takesOrders, Machine: &inventory.Machine{Platform: "linux"}, wake: make(chan struct{}, 1)}
		j := &Job{ID: "app01", Name: "app01", Destination: "l", State: "cutover", Detail: detail, StartDest: true, ShutdownSrc: true, SourceNode: src.ID,
			VM: &dest.VM{ID: "1", Name: "app01"}, Spec: &dest.VMSpec{Name: "app01"}, Passes: []Pass{{Final: true, Start: time.Now()}}}
		m.Nodes[src.ID], m.Jobs[j.ID] = src, j
		var calls []string
		got := ""
		drv = lineDriver{orderDriver{calls: &calls, src: src}, func() { m.mu.Lock(); got = j.Detail; m.mu.Unlock() }}
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
		if got != want || j.State != "done" || strings.Contains(j.Detail, toOwnDisk) {
			t.Errorf("line at the switch %q, want %q; at the end %s %q", got, want, j.State, j.Detail)
		}
		j.Detail = want
		if j.finalAlone(); j.Detail != toOwnDisk {
			t.Errorf("once the source goes on: %q", j.Detail)
		}
	}
}
