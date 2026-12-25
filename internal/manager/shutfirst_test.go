package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// A VMware VM read through its platform, with "shut the source down"
// chosen: the final copy's command tells the reader to shut it down first;
// the reader's word that it is off is kept; the cutover then neither tells
// the source again nor waits for it; and an end that is not the cutover
// says that the source is still off.
func TestShutdownBeforeTheFinalCopy(t *testing.T) {
	m, j, src, _ := retryRig(t)
	logged := func(text string) int {
		n := 0
		for _, l := range j.Log {
			if strings.Contains(l, text) {
				n++
			}
		}
		return n
	}
	m.mu.Lock()
	src.Machine = &inventory.Machine{Platform: "vmware", Disks: src.Machine.Disks, NICs: src.Machine.NICs}
	src.AgentFiles = nil
	if err := j.setAfter("shutdown"); err != nil {
		t.Fatal(err)
	}
	// A copy that is not the final one never shuts anything down.
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	if lastCmd(m, src).ShutdownFirst {
		t.Fatal("a copy pass tells the reader to shut the source down")
	}
	m.mu.Lock()
	m.passDone(j, nil, "")
	if err := m.startCutoverPass(j, m.now()); err != nil {
		t.Fatal(err)
	}
	if j.ThenCutover { // a copy came first (compare or catch-up): end it, the final one follows
		m.passDone(j, nil, "")
	}
	m.mu.Unlock()
	c := lastCmd(m, src)
	if !c.Final || !c.ShutdownFirst || j.srcShutUntil.IsZero() || !strings.Contains(j.Detail, "shutting the source down") {
		t.Fatalf("final command: final %v, shutdown first %v, allowance %v, detail %q", c.Final, c.ShutdownFirst, j.srcShutUntil, j.Detail)
	}
	// While the guest may still be shutting down, the copy is not called dead.
	m.mu.Lock()
	if why := m.passDeadCause(j, m.now().Add(10*60*1e9)); why != "" {
		t.Fatalf("called dead during the shutdown: %s", why)
	}
	m.mu.Unlock()
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, SourceOff: true}); err != nil {
		t.Fatal(err)
	}
	if !j.SrcOffFirst || !j.srcShutUntil.IsZero() || !strings.Contains(j.Detail, "the source is off") {
		t.Fatalf("after the reader's word: off first %v, allowance %v, detail %q", j.SrcOffFirst, j.srcShutUntil, j.Detail)
	}
	// The final copy fails for good (not a network failure: no automatic
	// try): the source is started again, and the record says so.
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Error: "the guest could not be adapted"}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if !j.SrcOffFirst || j.RetryAt != nil || j.State != "failed" {
		t.Fatalf("after the failed final copy: off first %v, retry %v, state %s", j.SrcOffFirst, j.RetryAt, j.State)
	}
	m.srcBackOnTick()
	m.mu.Unlock()
	if c := lastCmd(m, src); c.Cmd != "start-source" || j.SrcOffFirst || logged("is asked to start again") != 1 {
		t.Fatalf("after the tick: last command %q, off first %v, %d line(s)\n%s", c.Cmd, j.SrcOffFirst, logged("is asked to start again"), strings.Join(j.Log, "\n"))
	}
	m.mu.Lock()
	m.srcBackOnTick() // once only
	m.mu.Unlock()
	if logged("is asked to start again") != 1 {
		t.Fatal("the source is started again a second time")
	}
}

// While an automatic try of the final copy is pending the source stays off
// for it; a cutover that went on past the point where the source used to be
// shut down leaves it off; a stopped cutover starts it again.
func TestSourceOffFirstWhatFollows(t *testing.T) {
	rig := func() (*Manager, *Job, *Node) {
		m, j, src, _ := retryRig(t)
		m.mu.Lock()
		src.Machine = &inventory.Machine{Platform: "vmware", Disks: src.Machine.Disks, NICs: src.Machine.NICs}
		src.AgentFiles = nil
		j.setAfter("shutdown")
		if err := m.startPass(j, true); err != nil {
			t.Fatal(err)
		}
		m.mu.Unlock()
		m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, SourceOff: true})
		return m, j, src
	}
	// A lost connection: a try is pending, nothing is started.
	m, j, src := rig()
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Error: "giving up after 21 attempts: connection reset by peer"})
	m.mu.Lock()
	m.srcBackOnTick()
	if j.RetryAt == nil || !j.SrcOffFirst || lastCmdLocked(src).Cmd == "start-source" {
		t.Fatalf("with a try pending: retry %v, off first %v, last command %q", j.RetryAt, j.SrcOffFirst, lastCmdLocked(src).Cmd)
	}
	m.mu.Unlock()
	// The cutover goes on: the source is not told anything and stays off.
	m, j, src = rig()
	m.mu.Lock()
	told := m.sourceOff(j, src)
	m.srcBackOnTick()
	if told || j.SrcOffFirst || lastCmdLocked(src).Cmd == "start-source" || lastCmdLocked(src).Cmd == "shutdown-source" {
		t.Fatalf("at the cutover: told %v, off first %v, last command %q", told, j.SrcOffFirst, lastCmdLocked(src).Cmd)
	}
	m.mu.Unlock()
	// A person stops the final copy: started again.
	m, j, src = rig()
	m.stopWait = time.Hour
	m.Action(j.ID, "stop", "")
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Stopped: true, Error: "stopped by the operator"})
	m.mu.Lock()
	if !strings.Contains(j.Detail, "is started again through its platform") {
		t.Fatalf("detail after the stop: %q", j.Detail)
	}
	m.srcBackOnTick()
	if lastCmdLocked(src).Cmd != "start-source" {
		t.Fatalf("after a stopped cutover: last command %q", lastCmdLocked(src).Cmd)
	}
	m.mu.Unlock()
	// Its reader is gone: said in capitals, nothing queued.
	m, j, src = rig()
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Error: "the guest could not be adapted"})
	m.mu.Lock()
	src.LastSeen, m.upSince = time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
	n := len(src.queue)
	m.srcBackOnTick()
	said := false
	for _, l := range j.Log {
		said = said || strings.Contains(l, stillOff)
	}
	if !said || len(src.queue) != n {
		t.Fatalf("with a silent reader: said %v, %d new command(s)", said, len(src.queue)-n)
	}
	m.mu.Unlock()
}

func lastCmdLocked(n *Node) Command {
	if len(n.queue) == 0 {
		return Command{}
	}
	return n.queue[len(n.queue)-1]
}

// Where the order does not apply.
func TestShutdownFirstOnlyWhereItFits(t *testing.T) {
	vm := &Node{Machine: &inventory.Machine{Platform: "vmware"}}
	for _, c := range []struct {
		name string
		j    *Job
		src  *Node
		want bool
	}{
		{"VMware, shut down", &Job{SourceAfter: "shutdown"}, vm, true},
		{"VMware, an older job that says it by the old field", &Job{ShutdownSrc: true}, vm, true},
		{"VMware, kept", &Job{SourceAfter: "keep"}, vm, false},
		{"VMware, disconnected", &Job{SourceAfter: "disconnect"}, vm, false},
		{"VMware, the old order by the job's setting", &Job{SourceAfter: "shutdown", Params: map[string]string{"shutdown_order": "after"}}, vm, false},
		{"a machine with the agent", &Job{SourceAfter: "shutdown"}, &Node{Machine: &inventory.Machine{Platform: "linux"}, AgentFiles: &inventory.AgentFiles{}}, false},
		{"Hyper-V, shut down", &Job{SourceAfter: "shutdown"}, &Node{Machine: &inventory.Machine{Platform: "hyperv"}}, true},
		{"Hyper-V, kept", &Job{SourceAfter: "keep"}, &Node{Machine: &inventory.Machine{Platform: "hyperv"}}, false},
		{"Hyper-V, the old order by the job's setting", &Job{SourceAfter: "shutdown", Params: map[string]string{"shutdown_order": "after"}}, &Node{Machine: &inventory.Machine{Platform: "hyperv"}}, false},
		{"Nutanix, shut down", &Job{SourceAfter: "shutdown"}, &Node{Machine: &inventory.Machine{Platform: "nutanix", OffFirst: true}}, true},
		{"Nutanix, kept", &Job{SourceAfter: "keep"}, &Node{Machine: &inventory.Machine{Platform: "nutanix", OffFirst: true}}, false},
		{"Nutanix, a reader of an earlier release, which could not start it again", &Job{SourceAfter: "shutdown"}, &Node{Machine: &inventory.Machine{Platform: "nutanix"}}, false},
		{"SCP, shut down", &Job{SourceAfter: "shutdown"}, &Node{Machine: &inventory.Machine{Platform: "scp"}}, true},
		{"SCP, kept", &Job{SourceAfter: "keep"}, &Node{Machine: &inventory.Machine{Platform: "scp"}}, false},
		{"no source", &Job{SourceAfter: "shutdown"}, nil, false},
	} {
		if got := shutdownFirst(c.j, c.src); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A VM read through VMware or Hyper-V with "disconnect" chosen: the final
// copy's command tells the reader to take it off the network first; the
// cards the reader names are kept (a second try that names none loses
// nothing); the cutover then tells the source nothing more; and an end
// that is not the cutover has exactly those cards connected again.
func TestDisconnectBeforeTheFinalCopy(t *testing.T) {
	cards := []NetCard{{ID: "nic-1", Name: "Network Adapter", Net: "Prod vSwitch"}, {ID: "nic-2", Name: "Network Adapter", Net: "Backup"}}
	rig := func(platform string) (*Manager, *Job, *Node) {
		m, j, src, _ := retryRig(t)
		m.mu.Lock()
		src.Machine = &inventory.Machine{Platform: platform, Disks: src.Machine.Disks, NICs: src.Machine.NICs}
		src.AgentFiles = nil
		if err := j.setAfter("disconnect"); err != nil {
			t.Fatal(err)
		}
		// A copy that is not the final one never disconnects anything.
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		if lastCmdLocked(src).DisconnectFirst {
			t.Fatal("a copy pass tells the reader to take the source off the network")
		}
		m.passDone(j, nil, "")
		if err := m.startPass(j, true); err != nil {
			t.Fatal(err)
		}
		c := lastCmdLocked(src)
		if !c.Final || !c.DisconnectFirst || c.ShutdownFirst || !strings.Contains(j.Detail, "off the network") {
			t.Fatalf("%s final command: final %v, disconnect first %v, shutdown first %v, detail %q", platform, c.Final, c.DisconnectFirst, c.ShutdownFirst, j.Detail)
		}
		m.mu.Unlock()
		if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, SourceNetOff: &NetOff{Cards: cards}}); err != nil {
			t.Fatal(err)
		}
		if !j.SrcNetOffFirst || len(j.SrcNetCards) != 2 || !strings.Contains(j.Detail, "off the network") {
			t.Fatalf("after the reader's word: %v, cards %+v, detail %q", j.SrcNetOffFirst, j.SrcNetCards, j.Detail)
		}
		return m, j, src
	}
	logged := func(j *Job, text string) int {
		n := 0
		for _, l := range j.Log {
			if strings.Contains(l, text) {
				n++
			}
		}
		return n
	}
	for _, platform := range []string{"vmware", "hyperv", "scp"} {
		// The final copy fails for good: the cards are connected again, once.
		m, j, src := rig(platform)
		m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Error: "the guest could not be adapted"})
		m.mu.Lock()
		m.srcBackOnTick()
		c := lastCmdLocked(src)
		if c.Cmd != "reconnect-source" || len(c.Cards) != 2 || c.Cards[1].Net != "Backup" || j.SrcNetOffFirst || logged(j, "connected again") != 1 {
			t.Fatalf("%s after the tick: last command %q with %+v, flag %v\n%s", platform, c.Cmd, c.Cards, j.SrcNetOffFirst, strings.Join(j.Log, "\n"))
		}
		n := len(src.queue)
		m.srcBackOnTick()
		if len(src.queue) != n {
			t.Fatal("the cards are connected again a second time")
		}
		m.mu.Unlock()
	}
	// A lost connection: a try is pending, the source stays off the network
	// for it; the second try finds nothing to disconnect and names no card,
	// and the first try's cards are still the ones to connect again.
	m, j, src := rig("hyperv")
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Error: "giving up after 21 attempts: connection reset by peer"})
	m.mu.Lock()
	m.srcBackOnTick()
	if j.RetryAt == nil || !j.SrcNetOffFirst || lastCmdLocked(src).Cmd == "reconnect-source" {
		t.Fatalf("with a try pending: retry %v, flag %v, last command %q", j.RetryAt, j.SrcNetOffFirst, lastCmdLocked(src).Cmd)
	}
	m.mu.Unlock()
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, SourceNetOff: &NetOff{}})
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, SourceNetOff: &NetOff{Cards: cards[:1]}})
	if len(j.SrcNetCards) != 2 {
		t.Fatalf("cards after a second word: %+v", j.SrcNetCards)
	}
	// The cutover goes on: the source is told nothing more and stays off the network.
	m, j, src = rig("vmware")
	m.mu.Lock()
	told := m.sourceOff(j, src)
	m.srcBackOnTick()
	if told || j.SrcNetOffFirst || lastCmdLocked(src).Cmd == "disconnect-source" || lastCmdLocked(src).Cmd == "reconnect-source" || logged(j, "disconnected before the final copy") != 1 {
		t.Fatalf("at the cutover: told %v, flag %v, last command %q", told, j.SrcNetOffFirst, lastCmdLocked(src).Cmd)
	}
	m.mu.Unlock()
	// A person stops the final copy: connected again, and the job says so.
	m, j, src = rig("hyperv")
	m.stopWait = time.Hour
	m.Action(j.ID, "stop", "")
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Stopped: true, Error: "stopped by the operator"})
	m.mu.Lock()
	if !strings.Contains(j.Detail, "network cards connected again") {
		t.Fatalf("detail after the stop: %q", j.Detail)
	}
	m.srcBackOnTick()
	if lastCmdLocked(src).Cmd != "reconnect-source" {
		t.Fatalf("after a stopped cutover: last command %q", lastCmdLocked(src).Cmd)
	}
	m.mu.Unlock()
	// Its reader is gone: said in capitals, nothing queued.
	m, j, src = rig("vmware")
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Error: "the guest could not be adapted"})
	m.mu.Lock()
	src.LastSeen, m.upSince = time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
	n := len(src.queue)
	m.srcBackOnTick()
	if logged(j, "The source is still off the network") != 1 || len(src.queue) != n {
		t.Fatalf("with a silent reader: %d line(s), %d new command(s)", logged(j, "The source is still off the network"), len(src.queue)-n)
	}
	m.mu.Unlock()
}

// Where the order does not apply.
func TestDisconnectFirstOnlyWhereItFits(t *testing.T) {
	vm := &Node{Machine: &inventory.Machine{Platform: "vmware"}}
	hv := &Node{Machine: &inventory.Machine{Platform: "hyperv"}}
	for _, c := range []struct {
		name string
		j    *Job
		src  *Node
		want bool
	}{
		{"VMware, disconnect", &Job{SourceAfter: "disconnect"}, vm, true},
		{"Hyper-V, disconnect", &Job{SourceAfter: "disconnect"}, hv, true},
		{"SCP, disconnect", &Job{SourceAfter: "disconnect"}, &Node{Machine: &inventory.Machine{Platform: "scp"}}, true},
		{"VMware, shut down", &Job{SourceAfter: "shutdown"}, vm, false},
		{"VMware, kept", &Job{SourceAfter: "keep"}, vm, false},
		{"nothing chosen", &Job{}, hv, false},
		{"the old order by the job's setting", &Job{SourceAfter: "disconnect", Params: map[string]string{"shutdown_order": "after"}}, hv, false},
		{"a machine with the agent", &Job{SourceAfter: "disconnect"}, &Node{Machine: &inventory.Machine{Platform: "windows"}, AgentFiles: &inventory.AgentFiles{}}, false},
		{"a machine on the boot image", &Job{SourceAfter: "disconnect"}, &Node{Machine: &inventory.Machine{Platform: "linux", BootImage: true}}, false},
		{"Nutanix, disconnect", &Job{SourceAfter: "disconnect"}, &Node{Machine: &inventory.Machine{Platform: "nutanix", OffFirst: true}}, true},
		{"Nutanix, a reader of an earlier release", &Job{SourceAfter: "disconnect"}, &Node{Machine: &inventory.Machine{Platform: "nutanix"}}, false},
		{"no source", &Job{SourceAfter: "disconnect"}, nil, false},
	} {
		if got := disconnectFirst(c.j, c.src); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
