package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
)

const movedVM = "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a"

// hostWith enrols a Hyper-V host and lets it say which VMs it has.
func hostWith(t *testing.T, m *Manager, name, ip string, vms ...collector.HostVM) *Node {
	t.Helper()
	m.mu.Lock()
	var n *Node
	for _, e := range m.Nodes {
		if e.Kind == "hyperv-host" && e.Name == name {
			n = e
		}
	}
	m.mu.Unlock()
	if n == nil {
		var err error
		if n, err = m.register(&RegisterReq{Kind: "hyperv-host", Name: name, Version: "test"}, ip); err != nil {
			t.Fatal(err)
		}
	}
	saysVMs(t, m, n, "", vms...)
	return n
}

// saysVMs is a report of the host with its list; its readers run.
func saysVMs(t *testing.T, m *Manager, n *Node, listErr string, vms ...collector.HostVM) []Command {
	t.Helper()
	st := collector.Status{Collector: true, Host: &collector.HostInfo{Name: n.Name, ListedAt: time.Now(), ListError: listErr, VMs: vms}}
	if n.Name == "HV01" {
		st.VMs = []collector.VMStatus{{VM: movedVM, Connection: n.Name, Running: true}}
	}
	b, _ := json.Marshal(st)
	return pollCmds(t, m, n, b)
}

// movedJob: a migration whose VM is read through HV01, with its new VM there
// and a first copy made.
func movedJob(t *testing.T, m *Manager) (*Job, *Node) {
	t.Helper()
	src := hvReader(t, m, "erp-hv", movedVM, "00:15:5d:00:00:01")
	j, err := m.CreateJob(&Job{SourceNode: src.ID})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rcv := &Node{ID: "rcv1", Kind: "receiver", Name: "new-vm", LastSeen: time.Now(), JobID: j.ID, wake: make(chan struct{}, 1)}
	m.Nodes[rcv.ID] = rcv
	j.Receiver, j.State = rcv.ID, "synced"
	m.Conns["HV01"].Collector.VMs = []CollectorVM{{VM: movedVM, Name: "erp-hv"}}
	return j, src
}

// A cluster moves a VM while its migration is open. The next copy goes on from
// the new node: the same source, the same migration, the same new VM.
func TestMigrationFollowsItsVMToAnotherHost(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	vm := collector.HostVM{ID: strings.ToUpper(movedVM), Name: "erp-hv", State: "Running", Generation: 2}
	hv1 := hostWith(t, m, "HV01", "192.0.2.5", vm)
	hv2 := hostWith(t, m, "HV02", "198.51.100.6")
	j, src := movedJob(t, m)
	m.mu.Lock()
	old := src.Secret
	m.mu.Unlock()

	// It moves. The reader's copy says so, waits for a minute, and the hosts
	// are asked where the VM is.
	m.mu.Lock()
	j.State, j.PassNo, j.Passes = "failed", 2, []Pass{{OK: true}, {}}
	m.scheduleRetry(j, false, "opening the source: hyperv: the VM is not on this host any more: its cluster runs it on HV02 now")
	detail, at, why := j.Detail, j.RetryAt, j.RetryWhy
	m.mu.Unlock()
	if at == nil || why != retryWhyMoved || !strings.HasPrefix(detail, movedWaits) || !strings.Contains(detail, "runs it on HV02 now") {
		t.Fatalf("after the copy: %q, tried again %v (%s)", detail, at, why)
	}
	for _, h := range []struct {
		n   *Node
		vms []collector.HostVM
	}{{hv1, nil}, {hv2, []collector.HostVM{vm}}} {
		if cmds := saysVMs(t, m, h.n, "", h.vms...); len(cmds) != 1 || cmds[0].Cmd != "list-vms" {
			t.Fatalf("%s was sent %+v", h.n.Name, cmds)
		}
	}

	// The try that is due finds it.
	m.mu.Lock()
	due := m.now().Add(-time.Second)
	j.RetryAt = &due
	m.runRetry(j)
	via, conn, waits, log := src.Via, src.Conn, j.ReaderWait != nil, j.Log
	m.mu.Unlock()
	if via != "HV02" || conn != "HV02" || !waits || !loggedIn(j, `the VM is on the Hyper-V host "HV02" now (it was on "HV01")`) {
		t.Fatalf("read through %s (%s), waits %v: %v", via, conn, waits, log)
	}
	// The old host stops its reader and keeps what it knows; the new one
	// starts one.
	if cmds := saysVMs(t, m, hv1, ""); len(cmds) != 1 || cmds[0].Cmd != "detach" || !strings.EqualFold(cmds[0].VM, movedVM) || cmds[0].Options["moved"] != "1" {
		t.Fatalf("HV01 was sent %+v", cmds)
	}
	if cmds := saysVMs(t, m, hv2, "", vm); len(cmds) != 1 || cmds[0].Cmd != "attach" || cmds[0].Attach.VM != movedVM {
		t.Fatalf("HV02 was sent %+v", cmds)
	}
	// Whatever the old reader still says is not the source's word.
	if _, err := m.poll(src.ID, old, nil, time.Millisecond); err == nil {
		t.Fatal("the reader on the old host still counts as the source")
	}
	// The new reader comes with a code of its host, from another network.
	code, _, err := m.childCode(hv2, movedVM)
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.registerWith(&RegisterReq{Kind: "agent", Name: "erp-hv", Via: "HV02", VMRef: movedVM, Machine: &inventory.Machine{Platform: "hyperv", Firmware: "uefi",
		Disks: []inventory.Disk{{Name: "Hard disk SCSI 0:0", Size: 1 << 30, Boot: true}}, NICs: []inventory.NIC{{MAC: "00:15:5d:00:00:01"}}}}, "198.51.100.6", code, false)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if got.ID != src.ID || got.JobID != j.ID || got.Conn != "HV02" || got.VMRef != movedVM {
		t.Fatalf("the reader on the new host is node %s of job %q (%s, %s), want %s of %s", got.ID, got.JobID, got.Conn, got.VMRef, src.ID, j.ID)
	}
	m.readerWaitTick()
	if j.State != "syncing" && !strings.Contains(j.Detail, "turn") || j.Receiver != "rcv1" {
		t.Fatalf("the copy did not start: %s %q", j.State, j.Detail)
	}
}

// Nothing is followed on less than the word of both hosts.
func TestVMThatOnlyMayHaveMovedStaysWhereItIsRead(t *testing.T) {
	vm := collector.HostVM{ID: movedVM, Name: "erp-hv", State: "Running"}
	repl := func(mode string, notes ...string) collector.HostVM {
		v := vm
		v.ReplicaMode, v.Notes = mode, notes
		return v
	}
	const set = "Hyper-V Replica is set up (Replicating)"
	for _, c := range []struct {
		what    string
		one     []collector.HostVM
		oneErr  string
		oneOff  bool
		two     []collector.HostVM
		three   []collector.HostVM
		account bool
		want    string
	}{
		{what: "moved", two: []collector.HostVM{vm}, want: "HV02"},
		{what: "the primary of a replica moved", two: []collector.HostVM{repl("Primary", set)}, three: []collector.HostVM{repl("Replica", set)}, want: "HV02"},
		{what: "still there", one: []collector.HostVM{vm}, two: []collector.HostVM{vm}, want: "HV01"},
		{what: "the old host's list failed", oneErr: "access denied", two: []collector.HostVM{vm}, want: "HV01"},
		{what: "the old host does not report", oneOff: true, two: []collector.HostVM{vm}, want: "HV01"},
		{what: "only its replica is left", two: []collector.HostVM{repl("Replica", set)}, want: "HV01"},
		{what: "a replica, or not: an older agent does not say", two: []collector.HostVM{repl("", set)}, want: "HV01"},
		{what: "two hosts have it", two: []collector.HostVM{vm}, three: []collector.HostVM{vm}, want: "HV01"},
		{what: "nobody has it", want: "HV01"},
		{what: "a host the migration's account may not use", two: []collector.HostVM{vm}, account: true, want: "HV01"},
	} {
		m, _ := collectorManager(t, t.TempDir())
		hv1 := hostWith(t, m, "HV01", "192.0.2.5", vm)
		hostWith(t, m, "HV02", "192.0.2.6")
		hostWith(t, m, "HV03", "192.0.2.7")
		j, src := movedJob(t, m)
		saysVMs(t, m, hv1, c.oneErr, c.one...)
		hostWith(t, m, "HV02", "", c.two...)
		hostWith(t, m, "HV03", "", c.three...)
		m.mu.Lock()
		if c.oneOff {
			hv1.LastSeen = time.Now().Add(-time.Hour)
		}
		if c.account {
			m.Accounts = map[string]*Account{"somchai": {Name: "somchai", Role: RoleOperator, Scope: Scope{Connections: []string{"HV01"}}}}
			j.Account = "somchai"
		}
		// Looked at again and again while the copy waits: said once.
		for i := 0; i < 3; i++ {
			m.followVM(src)
		}
		got, said, want := src.Via, strings.Count(strings.Join(m.fullLog(j), "\n"), "an administrator gives it that connection"), 0
		m.mu.Unlock()
		if c.account {
			want = 1
		}
		if got != c.want || said != want {
			t.Errorf("%s: read through %s, want %s (said %d times, want %d)", c.what, got, c.want, said, want)
		}
	}
}

// A person who finds the VM on its new host and adds it there means the same
// machine: no second migration, one at a time or picked from the host's list.
// And a copy that runs at that moment through the old host is not stopped.
func TestAddingAMovedVMGoesOnWithItsMigration(t *testing.T) {
	one := func(m *Manager) (string, error) { return "", m.attachVM(m.Conns["HV02"], movedVM, "erp-hv") }
	picked := func(m *Manager) (string, error) {
		b, _, err := m.startBatch(BatchReq{Connection: "HV02", Refs: []string{movedVM}, Setup: &BatchSetup{Destination: "d"}})
		if err != nil {
			return "", err
		}
		m.bt.mu.Lock()
		defer m.bt.mu.Unlock()
		if it := b.Items[0]; it.State != "skipped" || it.Job == "" || !strings.HasPrefix(it.Reason, "already added; ") {
			return "", fmt.Errorf("the list says %q of it: %q", it.State, it.Reason)
		}
		return b.Items[0].Reason, nil
	}
	const later = `its copy runs through the Hyper-V host "HV01" at this moment, and the migration goes on here with the next one`
	for _, c := range []struct {
		how  string
		add  func(m *Manager) (string, error)
		runs bool
	}{{"one VM", one, false}, {"picked from the list", picked, false}, {"one VM, its copy runs", one, true}, {"picked, its copy runs", picked, true}} {
		m, _ := collectorManager(t, t.TempDir())
		vm := collector.HostVM{ID: movedVM, Name: "erp-hv", State: "Running"}
		hv1 := hostWith(t, m, "HV01", "192.0.2.5", vm)
		hv2 := hostWith(t, m, "HV02", "192.0.2.6")
		j, src := movedJob(t, m)
		m.mu.Lock()
		m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
		want := "HV02"
		if c.runs {
			j.State, want = "syncing", "HV01"
		}
		m.mu.Unlock()
		saysVMs(t, m, hv1, "")
		saysVMs(t, m, hv2, "", vm)
		said, err := c.add(m)
		if err != nil {
			said = err.Error()
		}
		if strings.Contains(said, later) != c.runs || err != nil && !strings.Contains(said, later) {
			t.Errorf("%s: %q", c.how, said)
		}
		m.mu.Lock()
		if src.Via != want || src.JobID != j.ID || m.Conns["HV02"].Collector.wants(movedVM) == c.runs || m.Conns["HV01"].Collector.wants(movedVM) != c.runs {
			t.Errorf("%s: source via %s, job %q", c.how, src.Via, src.JobID)
		}
		m.mu.Unlock()
	}
}

// The VM moved to a host that the migration's account may not use. The account keeps the
// machine in its list, which says where the VM is now and what an administrator can do.
func TestAMovedVMStaysInSightOfItsAccount(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	vm := collector.HostVM{ID: movedVM, Name: "erp-hv", State: "Running"}
	hv1 := hostWith(t, m, "HV01", "192.0.2.5", vm)
	hv2 := hostWith(t, m, "HV02", "192.0.2.6")
	j, src := movedJob(t, m)
	saysVMs(t, m, hv1, "")
	saysVMs(t, m, hv2, "", vm)
	a := &Account{Name: "somchai", Role: RoleOperator, Scope: Scope{Connections: []string{"HV01"}, Destinations: []string{j.Destination}}}
	for _, name := range []string{"HV02", "HV01", "HV02"} {
		m.mu.Lock()
		c := m.Conns[name]
		m.mu.Unlock()
		if _, err := m.listConn(c, 0); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if o := src.Origin; !m.seesJob(a, j) || o == nil || o.Gone || o.Host != "HV02" {
			t.Errorf("after the list of %s: in sight %v, its place %+v", name, m.seesJob(a, j), o)
		}
		m.mu.Unlock()
	}
}

// The VM of a finished migration moved to another node while nobody read it.
// A person goes back: its reader is started where the VM is now, not where it
// cannot be found and started.
func TestAnEndedReaderIsStartedWhereItsVMIsNow(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	vm := collector.HostVM{ID: strings.ToUpper(movedVM), Name: "erp-hv", State: "Off", Generation: 2}
	hostWith(t, m, "HV01", "192.0.2.5")
	hv2 := hostWith(t, m, "HV02", "198.51.100.6", vm)
	j, src := movedJob(t, m)
	m.mu.Lock()
	at := time.Now().Add(-3 * time.Hour)
	m.Conns["HV01"].Collector.VMs, src.Rest, src.LastSeen = nil, &at, at
	j.State, j.FailedStep = "failed", stepGoBack
	m.readerRestTick()
	m.mu.Unlock()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		m.mu.Lock()
		on, n := src.Conn, 0
		for _, c := range hv2.queue {
			if c.Cmd == "attach" && c.Attach.VM == movedVM {
				n++
			}
		}
		m.mu.Unlock()
		if on == "HV02" && n > 0 {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("read on %s, %d order(s) for the host that has the VM", on, n)
		}
	}
}
