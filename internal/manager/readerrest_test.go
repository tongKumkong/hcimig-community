package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
)

// restRig: a VMware VM read through a collector, whose migration was finished
// two hours ago.
func restRig(t *testing.T) (m *Manager, c *Connection, col, src *Node, j *Job) {
	t.Helper()
	m, _ = testManager(t)
	letGo(t, m)
	col, _ = m.register(&RegisterReq{Kind: "collector", Name: "hcimig-collector-ab12"}, "192.0.2.9")
	src, err := m.register(&RegisterReq{Kind: "agent", Name: "web01", Via: "hcimig-collector-ab12", Machine: &inventory.Machine{Platform: "vmware",
		Disks: []inventory.Disk{{Name: "disk0", Size: 1 << 30}}, NICs: []inventory.NIC{{MAC: "00:50:56:00:00:01"}}}}, "192.0.2.9")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c = &Connection{Name: "vc", Kind: "vsphere", URL: "https://192.0.2.10", User: "u", password: "p", Thumbprint: strings.Repeat("AA:", 19) + "AA",
		Collector: &Collector{Name: col.Name, State: "ready", NodeID: col.ID, VMs: []CollectorVM{{VM: "vm-1", Name: "web01"}, {VM: "vm-2", Name: "db01"}}}}
	m.Conns["vc"] = c
	j = &Job{ID: "j1", Name: "web01", State: "done", SourceNode: src.ID, Passes: []Pass{{Start: time.Now().Add(-2 * time.Hour), Final: true}}}
	m.Jobs["j1"] = j
	src.Conn, src.VMRef, src.JobID = "vc", "vm-1", "j1"
	src.startedAt = time.Now().Add(-48 * time.Hour)
	return m, c, col, src, j
}

func restTick(m *Manager, col *Node) (cmds []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	col.LastSeen = time.Now()
	m.readerRestTick()
	for _, c := range col.queue {
		vm := c.VM
		if c.Attach != nil {
			vm = c.Attach.VM
		}
		cmds = append(cmds, c.Cmd+" "+vm)
	}
	col.queue = nil
	return cmds
}

// A reader ran until its machine was removed, also when the migration was long
// finished: after some waves the collector was full of them.
func TestTheReaderOfAFinishedMigrationEnds(t *testing.T) {
	m, c, col, src, j := restRig(t)
	m.mu.Lock()
	src.LastSeen = time.Now()
	m.mu.Unlock()
	if got := restTick(m, col); len(got) != 1 || got[0] != "detach vm-1" {
		t.Fatalf("orders %v", got)
	}
	m.mu.Lock()
	if src.online() || src.Rest == nil || len(c.Collector.VMs) != 1 || c.Collector.VMs[0].VM != "vm-2" {
		t.Errorf("online %v, rest %v, list %v", src.online(), src.Rest, c.Collector.VMs)
	}
	if n := logCount(j, "its reader was ended"); n != 1 {
		t.Errorf("said %d times", n)
	}
	m.mu.Unlock()
	if got := restTick(m, col); len(got) != 0 {
		t.Fatalf("a second time: %v", got)
	}
	// A person goes back: the reader is there again without anybody's help, but
	// not through a connection that was removed meanwhile.
	m.mu.Lock()
	j.State, j.FailedStep = "failed", stepGoBack
	delete(m.Conns, "vc")
	if started, off := m.readerBack(src); started != "" || !strings.Contains(off, "has been removed") {
		t.Errorf("without its connection: %q %q", started, off)
	}
	m.Conns["vc"] = c
	started, off := m.readerBack(src)
	m.mu.Unlock()
	if off != "" || !strings.Contains(started, "is started again") {
		t.Fatalf("%q %q", started, off)
	}
	restTick(m, col)
	var got []string
	for end := time.Now().Add(5 * time.Second); len(got) == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		m.mu.Lock()
		for _, c := range col.queue {
			if c.Attach != nil {
				got = append(got, c.Cmd+" "+c.Attach.VM)
			}
		}
		m.mu.Unlock()
	}
	if len(got) != 1 || got[0] != "attach vm-1" {
		t.Fatalf("orders %v", got)
	}
	m.mu.Lock()
	id, secret := src.ID, src.Secret
	if src.online() {
		t.Error("reports before its new reader did")
	}
	m.mu.Unlock()
	if _, err := m.register(&RegisterReq{Kind: "agent", ID: id, Secret: secret, Name: "web01", Via: col.Name, Machine: src.Machine}, "192.0.2.9"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !src.online() || src.Rest != nil {
		t.Fatalf("online %v, rest %v", src.online(), src.Rest)
	}
}

// What still needs the reader keeps it.
func TestTheReaderStaysWhileItIsNeeded(t *testing.T) {
	for name, change := range map[string]func(m *Manager, c *Connection, src *Node, j *Job){
		"finished a moment ago":    func(_ *Manager, _ *Connection, _ *Node, j *Job) { j.Passes[0].Start = time.Now().Add(-time.Minute) },
		"added again a moment ago": func(_ *Manager, _ *Connection, src *Node, _ *Job) { src.startedAt = time.Now() },
		"a snapshot is left on the source": func(_ *Manager, _ *Connection, _ *Node, j *Job) {
			j.SourceLeft = &SourceLeft{Names: "snapshot hcimig-1"}
		},
		"not handed over to SCP yet": func(_ *Manager, _ *Connection, _ *Node, j *Job) { j.SCP = &Handover{State: "failed"} },
		"it has another migration": func(m *Manager, _ *Connection, src *Node, _ *Job) {
			m.Jobs["j2"] = &Job{ID: "j2", State: "synced", SourceNode: src.ID}
		},
		"not finished":        func(_ *Manager, _ *Connection, _ *Node, j *Job) { j.State = "synced" },
		"an agent in it":      func(_ *Manager, _ *Connection, src *Node, _ *Job) { src.AgentFiles = &inventory.AgentFiles{} },
		"no migration at all": func(_ *Manager, _ *Connection, src *Node, _ *Job) { src.JobID = "" },
	} {
		m, c, col, src, j := restRig(t)
		m.mu.Lock()
		change(m, c, src, j)
		m.mu.Unlock()
		if got := restTick(m, col); len(got) != 0 || src.Rest != nil {
			t.Errorf("%s: %v", name, got)
		}
	}
	// Without room for it, that is what a copy says, and what helps.
	m, c, col, src, j := restRig(t)
	m.mu.Lock()
	why := "no memory for another reader on the collector hcimig-collector-ab12: 900 of 3921 MiB are free"
	j.State, src.LastSeen, col.Status = "synced", time.Now().Add(-time.Hour), statusJSON(collector.VMStatus{VM: "vm-1", Error: why})
	if started, off := m.readerBack(src); started != "" || off != "the reader of this VM does not run: "+why {
		t.Errorf("%q %q", started, off)
	}
	if got := m.readerSays(c, "vm-1"); got != why {
		t.Errorf("%q", got)
	}
	m.mu.Unlock()

	// Its collector does not report: nobody could end it.
	m, _, col, src, _ = restRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	col.LastSeen = time.Now().Add(-time.Hour)
	m.readerRestTick()
	if src.Rest != nil {
		t.Error("marked as ended, and it runs on")
	}
}

// The manager starts no more readers than it has memory for: those that did
// not find room after a restart wait, and are said once.
func TestTheManagersOwnReadersWaitForMemory(t *testing.T) {
	m, _ := testManager(t)
	starts := localReaderRig(t, m, "ends")
	full := "no memory for another reader on the manager: 100 of 2048 MiB are free"
	room := func(f func(int, string) string) {
		conns.mu.Lock()
		readerRoom = f
		conns.mu.Unlock()
	}
	was := readerRoom
	room(func(int, string) string { return full })
	t.Cleanup(func() { room(was) })
	conns.mu.Lock()
	conns.fullSaid = time.Time{}
	if conns.children == nil {
		conns.children = map[string]*child{}
	}
	conns.children["other/vm-9"] = &child{conn: "other", vm: "vm-9", started: time.Now()}
	conns.mu.Unlock()
	t.Cleanup(func() { conns.mu.Lock(); delete(conns.children, "other/vm-9"); conns.mu.Unlock() })
	m.ResumeLocal("")
	time.Sleep(300 * time.Millisecond)
	conns.mu.Lock()
	ch := conns.children["vc-lr/vm-1"]
	said, tries := ch.err, ch.tries
	conns.mu.Unlock()
	room(func(int, string) string { return "" })
	if said != full || tries < 2 || len(starts()) != 0 {
		t.Fatalf("%q, %d tries, %d starts", said, tries, len(starts()))
	}
	startsReach(t, starts, 1)
}

// A reader that ran before does not wait for memory like one that is added: a
// manager that was updated reads what it read, and one that ended by itself in
// a cutover comes back; the source may be off.
func TestAReaderThatRanBeforeDoesNotWaitForMemory(t *testing.T) {
	m, c, _, src, j := restRig(t)
	m.mu.Lock()
	for ref, want := range map[string]bool{"vm-1": true, "vm-2": false} {
		if a := m.attachSpec(c, ref, "x"); a.Ran != want || a.VM != ref {
			t.Errorf("%s: %+v", ref, a)
		}
	}
	// One that was ended with its migration: when somebody goes back, not when
	// its machine is removed from the list.
	ended := time.Now()
	src.Rest, j.State = &ended, "failed"
	if !m.attachSpec(c, "vm-1", "x").Ran {
		t.Error("its migration goes back, and its reader waits for memory")
	}
	delete(m.Jobs, j.ID)
	if m.attachSpec(c, "vm-1", "x").Ran {
		t.Error("nobody needs it, and it does not wait for memory")
	}
	m.mu.Unlock()

	m, _ = testManager(t)
	starts := localReaderRig(t, m, "ends")
	conns.mu.Lock()
	was := readerRoom
	readerRoom = func(int, string) string { return "no memory for another reader on the manager" }
	if conns.children == nil {
		conns.children = map[string]*child{}
	}
	conns.children["other/vm-9"] = &child{conn: "other", vm: "vm-9", started: time.Now()}
	conns.mu.Unlock()
	t.Cleanup(func() {
		conns.mu.Lock()
		readerRoom = was
		delete(conns.children, "other/vm-9")
		conns.mu.Unlock()
	})
	m.mu.Lock()
	m.Nodes["s1"] = &Node{ID: "s1", Kind: "agent", Name: "web01", Conn: "vc-lr", VMRef: "vm-1"}
	m.mu.Unlock()
	m.ResumeLocal("")
	startsReach(t, starts, 1)
}

// The order to end a reader was lost: it runs on and never enrols anew, so
// nothing would ever take the mark from it, and its source could not be
// switched on again.
func TestAReaderThatDidNotEndIsUsed(t *testing.T) {
	m, _, col, src, j := restRig(t)
	restTick(m, col)
	m.mu.Lock()
	if src.Rest == nil {
		t.Fatal("not ended")
	}
	early := src.Rest.Add(-readerEnds - time.Minute)
	src.Rest, src.LastSeen = &early, time.Now()
	m.mu.Unlock()
	if restTick(m, col); src.online() {
		t.Fatal("nobody needs it")
	}
	m.mu.Lock()
	j.State, j.FailedStep = "failed", stepGoBack
	m.mu.Unlock()
	if got := restTick(m, col); len(got) != 0 || !src.online() || src.Rest != nil {
		t.Fatalf("orders %v, online %v", got, src.online())
	}
}

// A VM that was added once more under another name while its first reader rested: a
// migration of the first source waited for a reader that is never started, for ever.
func TestAMigrationGoesOnWithTheReaderThatRuns(t *testing.T) {
	rig := func(t *testing.T) (m *Manager, c *Connection, col, src, again *Node, next *Job) {
		m, c, col, src, _ = restRig(t)
		again, err := m.register(&RegisterReq{Kind: "agent", Name: "web01-old", Via: col.Name, Machine: src.Machine}, "192.0.2.9")
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		rests, waits := time.Now().Add(-time.Hour), time.Now()
		src.Rest, src.LastSeen = &rests, rests
		again.Conn, again.VMRef = src.Conn, src.VMRef
		next = &Job{ID: "j2", Name: "web01-again", State: "ready", SourceNode: src.ID, ReaderWait: &waits}
		m.Jobs["j2"], src.JobID = next, "j2"
		return m, c, col, src, again, next
	}
	m, _, col, src, again, next := rig(t)
	if got := restTick(m, col); len(got) != 0 {
		t.Errorf("a second reader for one VM is asked for: %v", got)
	}
	m.mu.Lock()
	if next.SourceNode != again.ID || again.JobID != "j2" || src.JobID != "j1" || logCount(next, "read already as \"web01-old\"") != 1 {
		t.Errorf("source %s of %s, jobs %q %q, the record: %q", next.SourceNode, again.ID, again.JobID, src.JobID, next.Log)
	}
	m.mu.Unlock()
	if got := restTick(m, col); len(got) != 0 || logCount(next, "read already as") != 1 {
		t.Errorf("again: %v, said %d times", got, logCount(next, "read already as"))
	}
	// The one that is read has a migration of its own: that is what to look at.
	m, c, col, src, again, next := rig(t)
	m.mu.Lock()
	m.Jobs["j3"] = &Job{ID: "j3", Name: "web01-move", State: "synced", SourceNode: again.ID}
	again.JobID = "j3"
	m.mu.Unlock()
	restTick(m, col)
	m.mu.Lock()
	want := `the reader of this VM could not be started again: this VM is read as "web01-old" for another migration, "web01-move". Finish or delete that one first`
	if _, off := m.readerBack(src); off != want || next.SourceNode != src.ID {
		t.Errorf("%q, source %s", off, next.SourceNode)
	}
	// That one is gone, and its reader too: the first one's is started as before.
	delete(m.Jobs, "j3")
	delete(m.Nodes, again.ID)
	c.Collector.VMs = c.Collector.VMs[1:]
	m.mu.Unlock()
	restTick(m, col)
	started := func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(col.queue) == 1 && col.queue[0].Attach != nil && col.queue[0].Attach.VM == "vm-1"
	}
	for end := time.Now().Add(5 * time.Second); !started() && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	if !started() {
		t.Error("its own reader is not started")
	}
}
