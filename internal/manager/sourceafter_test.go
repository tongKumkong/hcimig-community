package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// What happens to the source at cutover is a person's choice and never a
// default: the source is a production machine. A job where nobody chose
// leaves it running and on the network; "disconnect" disables its network
// cards (it keeps running, nothing is unplugged); "shutdown" shuts it down.
func TestSourceAtCutoverIsAChoice(t *testing.T) {
	m, _ := testManager(t)

	// Nobody chose: nothing is done to the source beyond removing hcimig.
	src := agentWithFiles(t, m, "web01", "00:50:56:00:00:01", linuxFiles())
	j, _ := readyJob(t, m, src, &Job{})
	if j.SourceAfter != "" || j.ShutdownSrc || j.after() != "keep" {
		t.Fatalf("a new job must not choose for the person: %q %v", j.SourceAfter, j.ShutdownSrc)
	}
	cutover(t, m, src, j, finalizeLogWithCleanup)
	cmds := pollCmds(t, m, src, nil)
	if len(cmds) != 1 || cmds[0].Cmd != "uninstall" || cmds[0].Shutdown || cmds[0].Disconnect {
		t.Fatalf("nothing chosen: %+v", cmds)
	}
	if !strings.Contains(strings.Join(j.Log, "\n"), "nothing is done to the source") {
		t.Fatalf("the record must say that the source was left alone:\n%s", strings.Join(j.Log, "\n"))
	}

	// "disconnect": one removal that disables the cards afterwards; never a shutdown.
	src = agentWithFiles(t, m, "web02", "00:50:56:00:00:02", linuxFiles())
	j, _ = readyJob(t, m, src, &Job{SourceAfter: "disconnect"})
	if j.ShutdownSrc || j.after() != "disconnect" {
		t.Fatalf("disconnect: %+v", j)
	}
	cutover(t, m, src, j, finalizeLogWithCleanup)
	cmds = pollCmds(t, m, src, nil)
	if len(cmds) != 1 || cmds[0].Cmd != "uninstall" || cmds[0].Shutdown || !cmds[0].Disconnect {
		t.Fatalf("disconnect with an agent: %+v", cmds)
	}

	// A request from an older console or script says it by shutdown_source alone.
	src = agentWithFiles(t, m, "web03", "00:50:56:00:00:03", linuxFiles())
	j, _ = readyJob(t, m, src, &Job{ShutdownSrc: true})
	if j.SourceAfter != "shutdown" || j.after() != "shutdown" {
		t.Fatalf("shutdown_source alone: %q", j.SourceAfter)
	}
	// The two never disagree: the choice wins.
	src = agentWithFiles(t, m, "web04", "00:50:56:00:00:04", linuxFiles())
	j, _ = readyJob(t, m, src, &Job{ShutdownSrc: true, SourceAfter: "keep"})
	if j.ShutdownSrc || j.after() != "keep" {
		t.Fatalf("keep chosen: %+v", j)
	}

	// It can be changed until the cutover, by a person.
	if err := m.Action(j.ID, "source-after", "disconnect"); err != nil || j.after() != "disconnect" || j.ShutdownSrc {
		t.Fatalf("source-after disconnect: %v %q", err, j.after())
	}
	if err := m.Action(j.ID, "source-after", "shutdown"); err != nil || !j.ShutdownSrc {
		t.Fatalf("source-after shutdown: %v", err)
	}
	if err := m.Action(j.ID, "source-after", "off"); err == nil {
		t.Fatal("an unknown choice was taken")
	}
	if err := m.Action(j.ID, "source-after", ""); err != nil || j.SourceAfter != "" || j.ShutdownSrc {
		t.Fatalf("taking the choice back: %v %+v", err, j)
	}

	// Unknown words and what this build cannot do are refused when the job is made.
	src = agentWithFiles(t, m, "web05", "00:50:56:00:00:05", linuxFiles())
	if _, err := m.CreateJob(&Job{SourceNode: src.ID, SourceAfter: "poweroff"}); err == nil {
		t.Fatal("an unknown choice made a job")
	}
	src.Machine.Platform = "nutanix"
	if _, err := m.CreateJob(&Job{SourceNode: src.ID, SourceAfter: "disconnect"}); err == nil || !strings.Contains(err.Error(), "is older and cannot take it off the network") || !strings.Contains(err.Error(), "Prism") {
		t.Fatalf("a Nutanix reader of an earlier release has no call for it: %v", err)
	}
	if why := cannotDisconnect(&Node{Machine: &inventory.Machine{Platform: "nutanix", OffFirst: true}}); why != "" {
		t.Fatalf("a Nutanix source is refused: %s", why)
	}
	// A VM read through SCP can be (since 2026-12-10: SCP's own "connect"
	// setting of each card).
	if why := cannotDisconnect(&Node{Machine: &inventory.Machine{Platform: "scp"}}); why != "" {
		t.Fatalf("an SCP source is refused: %s", why)
	}
	// The Nutanix refusal holds when the job is made, when a person changes
	// it, and a wave that says so is not followed.
	js, err := m.CreateJob(&Job{SourceNode: src.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Action(js.ID, "source-after", "disconnect"); err == nil || !strings.Contains(err.Error(), "Prism") {
		t.Fatalf("source-after disconnect on a Nutanix source: %v", err)
	}
	if err := m.Action(js.ID, "source-after", "shutdown"); err != nil {
		t.Fatalf("shutdown stays possible: %v", err)
	}
	if err := m.Action(js.ID, "source-after", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if m.Waves == nil {
		m.Waves = map[string]*Wave{}
	}
	m.Waves["w-off"] = &Wave{Name: "w-off", SourceAfter: "disconnect"}
	err = m.joinWave(js, "w-off")
	after, said := js.after(), false
	for _, e := range js.Log {
		said = said || strings.Contains(e, "left as it is until someone chooses")
	}
	m.mu.Unlock()
	if err != nil || after != "keep" || !said {
		t.Fatalf("a wave's disconnect on a Nutanix source: err %v, after %q, said %v", err, after, said)
	}
}

// With "disconnect" the new VM is started when the source's platform says
// the cards are off; the record says "off the network", and says in
// capitals when it could not be done. A source that runs the hcimig image
// has nothing to disable. An agent too old to know the order says nothing:
// that is said, not assumed to have worked.
func TestNewVMStartsWhenTheSourceIsOffTheNetwork(t *testing.T) {
	oldWait, oldPoll, oldAgent := SourceOffWait, sourceOffPoll, AgentHeadStart
	SourceOffWait, sourceOffPoll, AgentHeadStart = 2*time.Second, 2*time.Millisecond, map[string]time.Duration{"linux": 40 * time.Millisecond}
	defer func() { SourceOffWait, sourceOffPoll, AgentHeadStart = oldWait, oldPoll, oldAgent }()
	var calls []string
	var drv orderDriver
	dest.Register("net-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.Dests["o"] = &Destination{Name: "o", Driver: "net-test"}
	held := false // the next run must end held: the new VM not started
	run := func(id, platform, after, say string, bootImage bool) (*Job, *Node, time.Duration) {
		m.mu.Lock()
		calls = nil
		src := &Node{ID: "src-" + id, Name: id, Kind: "agent", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: platform, BootImage: bootImage}, wake: make(chan struct{}, 1)}
		m.Nodes[src.ID] = src
		drv = orderDriver{calls: &calls, src: src}
		j := &Job{ID: id, Name: id, Destination: "o", State: "cutover", StartDest: true, SourceAfter: after, KeepAgent: true, SourceNode: src.ID, PassNo: 1,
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
						if !m.sourceOffEvent(j, &trace.Event{Step: "power.source-off", Role: "source", Pass: 1, Ph: ph}) {
							t.Error("the reader's word was not taken")
						}
						m.mu.Unlock()
						return
					}
					m.mu.Unlock()
					time.Sleep(time.Millisecond)
				}
			}()
		} else if held {
			go takesAndSaysNothing(m, src, done)
		} else {
			close(done)
		}
		t0 := time.Now()
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
		took := time.Since(t0)
		m.mu.Unlock()
		<-done
		m.mu.Lock()
		defer m.mu.Unlock()
		if held {
			if j.State != "failed" || j.SourceHold == nil || j.SourceHold.After != "disconnect" || len(calls) != 1 {
				t.Fatalf("%s: must be held: %q %q hold=%+v %v", id, j.State, j.Detail, j.SourceHold, calls)
			}
		} else if j.State != "done" {
			t.Fatalf("%s: %q %q %v", id, j.State, j.Detail, calls)
		}
		return j, src, took
	}
	log := func(j *Job) string { return strings.Join(j.Log, "\n") }
	queued := func(n *Node) string {
		var c []string
		for _, q := range n.queue {
			c = append(c, q.Cmd)
		}
		return strings.Join(c, ",")
	}

	j, src, took := run("net-off", "vmware", "disconnect", "ok", false)
	if took > time.Second || queued(src) != "disconnect-source" || !strings.Contains(log(j), "the source is off the network (its platform said so") {
		t.Fatalf("disconnect, said: took %s queue %q\n%s", took, queued(src), log(j))
	}
	held = true
	j, src, _ = run("net-failed", "hyperv", "disconnect", "fail", false)
	if !strings.Contains(log(j), "the source could not be taken off the network") || !strings.Contains(log(j), "take it off the network yourself") || strings.Contains(log(j), "could not be shut down") ||
		!strings.Contains(j.Detail, "not confirmed off the network") {
		t.Fatalf("disconnect, failed: %q\n%s", j.Detail, log(j))
	}
	held = false
	// Left alone: no order, no wait, and the record says so.
	j, src, took = run("kept", "vmware", "keep", "", false)
	if queued(src) != "" || took > time.Second || !strings.Contains(log(j), "nothing is done to the source") {
		t.Fatalf("keep: took %s queue %q\n%s", took, queued(src), log(j))
	}
	j, src, took = run("nobody-chose", "vmware", "", "", false)
	if queued(src) != "" || took > time.Second || !strings.Contains(log(j), "nothing is done to the source") {
		t.Fatalf("nothing chosen: took %s queue %q\n%s", took, queued(src), log(j))
	}
	// The hcimig image is not the machine's own system.
	j, src, _ = run("iso", "linux", "disconnect", "", true)
	if queued(src) != "" || !strings.Contains(log(j), "runs the hcimig image") {
		t.Fatalf("boot image: queue %q\n%s", queued(src), log(j))
	}
	// An agent that never says it disabled its cards.
	// It is still on the network: the new VM is held. It can be told again
	// while it reports, not when it does not any more.
	held = true
	j, src, _ = run("old-agent", "linux", "disconnect", "", false)
	if !strings.Contains(log(j), "source told to disconnect its network cards") || !strings.Contains(log(j), "did not say that it disabled its network cards") || !strings.Contains(log(j), "was not started") || !j.SourceHold.Again || !j.SourceHold.Taken {
		t.Fatalf("old agent: hold=%+v\n%s", j.SourceHold, log(j))
	}
	src.LastSeen = time.Now().Add(-10 * time.Minute)
	if err := m.Action("old-agent", "source-off", ""); err == nil || !strings.Contains(err.Error(), "yourself") {
		t.Fatalf("an agent that does not report cannot be told again: %v", err)
	}
}

// Seen on the lab (Windows 7, release 63): the agent needed 33 s to remove
// itself, its word came three seconds after the 30 s the cutover waited,
// and the record said "the source did not say ... The new VM was NOT
// started" one line before it started it. While the agent is removing
// itself the cutover waits for its word; an agent that answers without one
// (a build older than the choice) is not waited for any longer.
func TestCutoverWaitsForTheWordOfAnAgentThatIsStillRemovingItself(t *testing.T) {
	oldPoll, oldAgent, oldWord := sourceOffPoll, AgentHeadStart, AgentWordWait
	sourceOffPoll, AgentHeadStart, AgentWordWait = 2*time.Millisecond, map[string]time.Duration{"windows": 40 * time.Millisecond}, 5*time.Second
	defer func() { sourceOffPoll, AgentHeadStart, AgentWordWait = oldPoll, oldAgent, oldWord }()
	var calls []string
	var drv orderDriver
	dest.Register("word-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.Dests["o"] = &Destination{Name: "o", Driver: "word-test"}
	run := func(id string, answer func(src *Node)) (*Job, time.Duration) {
		m.mu.Lock()
		calls = nil
		src := &Node{ID: "src-" + id, Name: id, Kind: "agent", LastSeen: time.Now(), wake: make(chan struct{}, 1),
			Machine:    &inventory.Machine{Platform: "windows"},
			AgentFiles: &inventory.AgentFiles{OS: "windows", Program: `C:\Program Files\hcimig\hcimig.exe`, InGuest: true}}
		m.Nodes[src.ID] = src
		drv = orderDriver{calls: &calls, src: src}
		j := &Job{ID: id, Name: id, Destination: "o", State: "cutover", StartDest: true, SourceAfter: "disconnect", SourceNode: src.ID, PassNo: 1,
			VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id}, Passes: []Pass{{Final: true, Start: time.Now()}}}
		m.Jobs[id] = j
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				m.mu.Lock()
				if src.Removal != nil && len(src.queue) > 0 {
					src.queue, src.tookAt = nil, time.Now()
					m.mu.Unlock()
					break
				}
				m.mu.Unlock()
				time.Sleep(time.Millisecond)
			}
			if answer == nil {
				return
			}
			time.Sleep(150 * time.Millisecond) // longer than the head start of an older build
			m.mu.Lock()
			answer(src)
			m.mu.Unlock()
		}()
		t0 := time.Now()
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
		took := time.Since(t0)
		m.mu.Unlock()
		<-done
		return j, took
	}
	log := func(j *Job) string { return strings.Join(j.Log, "\n") }

	// The word comes after the old limit: waited for, then the time it names.
	j, took := run("slow", func(src *Node) {
		m.uninstalled(src, &UninstallResult{State: "removed", Program: "after-exit", Then: "disconnect", Shutdown: "requested", ShutdownIn: 1})
	})
	m.mu.Lock()
	if j.State != "done" || j.SourceHold != nil || took < time.Second || took > 4*time.Second || strings.Contains(log(j), "was not started") || !strings.Contains(strings.Join(calls, ";"), "start") {
		t.Fatalf("slow removal: %q hold=%+v took %s %v\n%s", j.State, j.SourceHold, took, calls, log(j))
	}
	m.mu.Unlock()
	if !strings.Contains(log(j), "the hcimig on the source said, ") || !strings.Contains(log(j), "that the source is off the network in 1s") {
		t.Fatalf("slow removal: the record does not say whose word it was:\n%s", log(j))
	}
	// The word, and then that the cards are still enabled (seen on the lab:
	// they were, and nobody said so): the new VM is not started.
	j, took = run("still-on", func(src *Node) {
		m.uninstalled(src, &UninstallResult{State: "removed", Then: "disconnect", Shutdown: "requested", ShutdownIn: 1})
		m.uninstalled(src, &UninstallResult{State: "removed", Then: "disconnect", Shutdown: "failed: 1 network card(s) of this machine are still enabled"})
	})
	m.mu.Lock()
	if j.SourceHold == nil || j.SourceHold.Why != "failed" || strings.Contains(strings.Join(calls, ";"), "start") || !strings.Contains(log(j), "the source could not be taken off the network") || !strings.Contains(log(j), "was not started") {
		t.Fatalf("cards still enabled: hold=%+v %v took %s\n%s", j.SourceHold, calls, took, log(j))
	}
	m.mu.Unlock()
	// An answer without the word: a build that does not know the order. Held
	// at once, not after the long wait.
	j, took = run("old", func(src *Node) { m.uninstalled(src, &UninstallResult{State: "removed"}) })
	m.mu.Lock()
	if j.SourceHold == nil || j.SourceHold.Why != "silent" || took > 2*time.Second || !strings.Contains(log(j), "did not say that it disabled its network cards") {
		t.Fatalf("an agent that answers without the word: hold=%+v took %s\n%s", j.SourceHold, took, log(j))
	}
	m.mu.Unlock()
	// No answer at all: held when the long wait is over.
	AgentWordWait = 200 * time.Millisecond
	j, took = run("gone", nil)
	m.mu.Lock()
	if j.SourceHold == nil || took < 200*time.Millisecond || took > 3*time.Second {
		t.Fatalf("an agent that never answers: hold=%+v took %s\n%s", j.SourceHold, took, log(j))
	}
	// Its word after all: the new VM is started when the time it names has
	// passed, and the record says who said so.
	calls = nil
	m.uninstalled(m.Nodes[j.SourceNode], &UninstallResult{State: "removed", Then: "disconnect", Shutdown: "requested", ShutdownIn: 1})
	if !strings.Contains(log(j), "the source is off the network: the hcimig on it said that it is in 1s. The new VM that waited for this is started then") {
		t.Fatalf("late word: %s", log(j))
	}
	m.mu.Unlock()
	t1 := time.Now()
	for deadline := time.Now().Add(6 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		m.mu.Lock()
		st, hold := j.State, j.SourceHold
		m.mu.Unlock()
		if st == "done" && hold == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the late word did not start the new VM: %q hold=%+v", st, hold)
		}
	}
	if d := time.Since(t1); d < 900*time.Millisecond {
		t.Fatalf("the held VM was started %s after the word, before the source was off", d)
	}
}

// Choosing what is done to the source is not an order about the copy: a
// copy that the manager is about to try again by itself still is.
func TestChoosingForTheSourceKeepsAPendingRetry(t *testing.T) {
	m, _ := testManager(t)
	src := agentWithFiles(t, m, "web09", "00:50:56:00:00:09", linuxFiles())
	j, _ := readyJob(t, m, src, &Job{})
	at := time.Now().Add(time.Minute)
	j.RetryAt = &at
	if err := m.Action(j.ID, "source-after", "disconnect"); err != nil || j.RetryAt == nil {
		t.Fatalf("the pending retry was dropped: err=%v retry=%v", err, j.RetryAt)
	}
}
