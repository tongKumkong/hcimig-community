package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
)

// hvReader enrols the reader of one VM of the Hyper-V host HV01.
func hvReader(t *testing.T, m *Manager, name, ref, mac string) *Node {
	t.Helper()
	src, err := m.register(&RegisterReq{Kind: "agent", Name: name, Via: "HV01", Machine: &inventory.Machine{Platform: "hyperv", Firmware: "uefi",
		Disks: []inventory.Disk{{Name: "Hard disk SCSI 0:0", Size: 1 << 30, Boot: true}}, NICs: []inventory.NIC{{MAC: mac}}}}, "10.1.1.5")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	src.Conn, src.VMRef = "HV01", ref
	m.mu.Unlock()
	return src
}

// N2, the lab 2026-12-11 (release 142): a Hyper-V guest whose reader was
// offline for 3 days while its host reported in was set up with no word,
// got a new VM, and "copy now" said "start it again on the source". Now its
// host is asked to start the reader, the copy goes on when it reports in,
// and a host that does not report in either is named.
func TestReaderOfAHostVMStartedAgain(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	const vm = "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a"
	host, err := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test"}, "10.1.1.5")
	if err != nil {
		t.Fatal(err)
	}
	pollCmds(t, m, host, hostStatus(time.Now()))
	src := hvReader(t, m, "erp-hv", vm, "00:15:5d:00:00:01")
	m.mu.Lock()
	src.LastSeen = time.Now().Add(-72 * time.Hour) // offline for 3 days
	col := m.Conns["HV01"].Collector
	col.VMs = nil // as after a new install of the host, for a VM with no open job
	m.mu.Unlock()

	// Set up: said before the new VM is made, and the host is asked.
	j, err := m.CreateJob(&Job{SourceNode: src.ID})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	said := loggedIn(j, `the reader of erp-hv is started on the Hyper-V host "HV01" again: it was not reporting in`)
	wants := col.wants(vm)
	m.mu.Unlock()
	if !said || !wants {
		t.Fatalf("set up: said=%v, the host's list has the VM=%v; record %v", said, wants, j.Log)
	}
	cmds := pollCmds(t, m, host, hostStatus(time.Now()))
	if len(cmds) != 1 || cmds[0].Cmd != "attach" || cmds[0].Attach == nil || cmds[0].Attach.VM != vm {
		t.Fatalf("the host was sent %+v, want the attach of the VM", cmds)
	}

	// Copy now, before the reader reports in: waits for it, not refused.
	m.mu.Lock()
	rcv := &Node{ID: "rcv1", Kind: "receiver", Name: "new-vm", LastSeen: time.Now(), JobID: j.ID, wake: make(chan struct{}, 1)}
	m.Nodes[rcv.ID] = rcv
	j.Receiver, j.State = rcv.ID, "ready"
	err = m.startPass(j, false)
	waits := j.ReaderWait != nil && strings.Contains(j.Detail, "the copy starts when it reports in")
	ferr := m.startPass(j, true)
	m.mu.Unlock()
	if err != nil || !waits {
		t.Fatalf("copy now: %v, waits=%v (%q)", err, waits, j.Detail)
	}
	if ferr == nil || strings.Contains(ferr.Error(), "start it again on the source") {
		t.Fatalf("final copy: %v", ferr)
	}
	// Not handed again at every ask.
	if cmds := pollCmds(t, m, host, hostStatus(time.Now())); len(cmds) != 0 {
		t.Fatalf("handed again at once: %+v", cmds)
	}
	// The reader reports in: the copy starts by itself.
	m.mu.Lock()
	src.LastSeen = time.Now()
	m.readerWaitTick()
	started := j.ReaderWait == nil && loggedIn(j, "the reader reported in: the copy that waited for it starts")
	state, detail, log := j.State, j.Detail, j.Log
	m.mu.Unlock()
	if !started || state != "syncing" && !strings.Contains(detail, "turn") {
		t.Fatalf("after the reader reported in: %s %q %v", state, detail, log)
	}

	// The host does not report in either: named, never "on the source".
	m.mu.Lock()
	j.State, j.ReaderWait = "ready", nil
	src.LastSeen = time.Now().Add(-time.Hour)
	host.LastSeen = time.Now().Add(-time.Hour)
	err = m.startPass(j, false)
	m.mu.Unlock()
	const named = `the reader of this VM runs on the Hyper-V host "HV01", which is not reporting in: check that it is on and that hcimig runs there`
	if err == nil || err.Error() != named {
		t.Fatalf("copy with the host away: %v", err)
	}
	// ... and at set-up (another VM), before anything is made.
	other := hvReader(t, m, "old-app", "11111111-2222-3333-4444-555555555555", "00:15:5d:00:00:02")
	m.mu.Lock()
	other.LastSeen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	j2, err := m.CreateJob(&Job{SourceNode: other.ID})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !loggedIn(j2, named+". Its new VM can be made all the same") {
		t.Fatalf("set up with the host away: %v", j2.Log)
	}
}

// N2c: a batch that finds the VM already added, with its reader not
// reporting in, says so and starts the reader.
func TestBatchAlreadyThereStartsTheReader(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.hostListWait = time.Second
	const vm = "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a"
	host, err := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test"}, "10.1.1.5")
	if err != nil {
		t.Fatal(err)
	}
	pollCmds(t, m, host, hostStatus(time.Now()))
	src := hvReader(t, m, "erp-hv", vm, "00:15:5d:00:00:01")
	j, err := m.CreateJob(&Job{SourceNode: src.ID})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	src.LastSeen = time.Now().Add(-72 * time.Hour)
	m.Conns["HV01"].Collector.VMs = nil
	m.mu.Unlock()
	b, _, err := m.startBatch(BatchReq{Connection: "HV01", Refs: []string{vm}})
	if err != nil {
		t.Fatal(err)
	}
	m.bt.mu.Lock()
	it := b.Items[0]
	m.bt.mu.Unlock()
	if it.State != "skipped" || it.Job != j.ID || !strings.Contains(it.Reason, `already added; the reader of erp-hv is started on the Hyper-V host "HV01" again`) {
		t.Fatalf("batch item: %+v", it)
	}
	cmds := pollCmds(t, m, host, hostStatus(time.Now()))
	if len(cmds) != 1 || cmds[0].Cmd != "attach" || cmds[0].Attach.VM != vm {
		t.Fatalf("the host was sent %+v", cmds)
	}
}

// A VM this manager reads itself: its reader is started again by itself, so
// nobody is told to add the VM again; only a sign-in or the connection can be
// missing. Its silence during a copy names no agent on the VM either.
func TestOwnReaderSaysWhatIsMissing(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "r1", Kind: "agent", Name: "erp", VMRef: "vm-7", Conn: "vc-own"}
	m.Nodes["r1"] = src
	if s := m.ownReaderOff(src); s != readerNoConn {
		t.Errorf("without its connection: %s", s)
	}
	c := &Connection{Name: "vc-own", Kind: "vsphere", password: "x"}
	m.Conns["vc-own"] = c
	if s := m.ownReaderOff(src); !strings.Contains(s, "starts it again by itself") || strings.Contains(s, "add the") {
		t.Errorf("started again by itself: %s", s)
	}
	c.password = ""
	if s := m.ownReaderOff(src); !strings.Contains(s, "sign in again on that connection's card") {
		t.Errorf("without a sign-in: %s", s)
	}
	j := &Job{ID: "j1", SourceNode: "r1", State: "syncing"}
	if s := m.silentText(j); !strings.HasPrefix(s, "the reader of this VM stopped reporting") || !networkFailure(s) {
		t.Errorf("silent during a copy: %s", s)
	}
	src.VMRef, src.Conn = "", ""
	if s := m.silentText(j); !strings.Contains(s, "check that it is on and that hcimig still runs on it") || !networkFailure(s) {
		t.Errorf("a source with the agent: %s", s)
	}
}

// A collector's report is taken apart once, however many copies wait for it, and anew when the next
// one comes in.
func TestAReportOfReadersIsReadOnce(t *testing.T) {
	report := func(why string) []byte {
		b, err := json.Marshal(collector.Status{Collector: true, VMs: []collector.VMStatus{{VM: "vm-1", Error: why}, {VM: "vm-2"}}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	n := &Node{ID: "col", Kind: "collector", Status: report(collector.NoRoomWords + "it")}
	was := n.readersSaid()
	was["seen"] = "before"
	if again := n.readersSaid(); again["seen"] == "" || again["vm-1"] != collector.NoRoomWords+"it" || len(again) != 3 {
		t.Errorf("asked twice: %v", again)
	}
	n.Status = report("")
	if now := n.readersSaid(); now["seen"] != "" || now["vm-1"] != "" || len(now) != 2 {
		t.Errorf("after the next report: %v", now)
	}
	if n.Status = nil; n.readersSaid() != nil {
		t.Error("a collector that never reported said something")
	}
}
