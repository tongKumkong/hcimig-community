package manager

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

func recordHas(j *Job, words string) int { return strings.Count(strings.Join(j.Log, "\n"), words) }

// restartWaitRig: a Windows VM of vc and its migration, copied once.
func restartWaitRig(t *testing.T, m *Manager, id, name string) (*Job, *Node) {
	t.Helper()
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, id, name, &Origin{Site: "local", Connection: "vc"})
	n.Secret = "reader-" + id
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: id, Destination: "d", Name: name})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State, j.Receiver = "synced", "r-"+id
	m.Nodes[j.Receiver] = &Node{ID: j.Receiver, Kind: "receiver", Name: "vm", LastSeen: time.Now(), JobID: j.ID}
	m.mu.Unlock()
	return j, n
}

// looked: the new VM looked at the disks a copy had written, at at.
func looked(m *Manager, j *Job, at time.Time, g *inventory.GuestLook) {
	rcv := m.Nodes[j.Receiver]
	rcv.Status, _ = json.Marshal(&transfer.Status{Phase: "idle", Guest: g, GuestAt: &at})
	m.lookStatus(rcv)
}

// A VM read through its platform: the copied disks say that its Windows waits for
// a restart. That stands beside what the reader reports of the VM, every copy is
// looked at again meanwhile, and it goes with the first look after the restart.
func TestRestartWaitOfAVMComesFromItsCopiedDisks(t *testing.T) {
	m, _ := testManager(t)
	j, n := restartWaitRig(t, m, "src", "fs01")
	m.mu.Lock()
	defer m.mu.Unlock()
	since, now := time.Date(2026, 12, 22, 7, 5, 10, 0, time.UTC), time.Now().UTC()
	win := func(w *time.Time) *inventory.GuestLook {
		return &inventory.GuestLook{Platform: "windows", OS: "Windows Server 2016 Standard", Facts: &inventory.GuestFacts{ProductType: "ServerNT"}, RestartWaitSince: w}
	}
	looked(m, j, now.Add(-3*time.Minute), win(&since))
	if got := m.cutoverCheckOf(j).RestartWaitSince; got == nil || !got.Equal(since) {
		t.Fatalf("the check before the cutover: %v", got)
	}
	if recordHas(j, "has been waiting for a restart since 2026-12-22 07:05 UTC") != 1 {
		t.Fatalf("the record:\n%s", strings.Join(j.Log, "\n"))
	}
	if !m.lookWanted(j, n, false) || m.lookWanted(j, n, true) {
		t.Fatal("while it waits every copy is looked at again, never the final one")
	}
	// The reader looks at its VM again: it knows nothing of the disks.
	fresh := *n.Machine
	fresh.RestartWaitSince, fresh.OS, fresh.MemoryMB = nil, "Microsoft Windows Server 2016 or later (64-bit)", fresh.MemoryMB+1024
	m.mu.Unlock()
	m.noteMachine(n.ID, n.Secret, &fresh)
	m.mu.Lock()
	if n.Machine.MemoryMB != fresh.MemoryMB || n.Machine.RestartWaitSince == nil || n.Machine.OS != "Windows Server 2016 Standard" {
		t.Fatalf("after the reader's own inventory: %+v", n.Machine)
	}
	// A look that could read no system this time: nothing new.
	looked(m, j, now.Add(-2*time.Minute), &inventory.GuestLook{})
	if m.restartWait(j) == nil {
		t.Fatal("a look that recognised no system took it away")
	}
	looked(m, j, now.Add(-time.Minute), win(nil))
	if m.cutoverCheckOf(j).RestartWaitSince != nil || recordHas(j, "no longer waits for a restart") != 1 {
		t.Fatalf("after the restart:\n%s", strings.Join(j.Log, "\n"))
	}
	if m.lookWanted(j, n, false) {
		t.Fatal("looked at a minute ago, nothing waits: not again")
	}
}

// Another migration of the same VM: what an earlier one's copies showed is not
// said of disks that nobody has looked at yet.
func TestRestartWaitIsNotCarriedIntoANewMigration(t *testing.T) {
	m, _ := testManager(t)
	j, n := restartWaitRig(t, m, "src", "fs01")
	since := time.Date(2026, 12, 22, 7, 5, 10, 0, time.UTC)
	m.mu.Lock()
	looked(m, j, time.Now().UTC(), &inventory.GuestLook{Platform: "windows", RestartWaitSince: &since})
	again := func() {
		t.Helper()
		delete(m.Jobs, j.ID)
		m.mu.Unlock()
		var err error
		if j, err = m.CreateJob(&Job{SourceNode: "src", Destination: "d", Name: "fs01"}); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
	}
	again()
	if m.restartWait(j) != nil || n.SeenWait != nil || recordHas(j, "waiting for a restart") != 0 {
		t.Errorf("carried over: %v %v\n%s", m.restartWait(j), n.SeenWait, strings.Join(j.Log, "\n"))
	}
	n.SeenScheduled = &inventory.Scheduled{Zone: "UTC", Jobs: []inventory.ScheduledJob{{Name: "x", Elsewhere: true}}}
	n.Machine = seenOS(n, n.Machine)
	known := m.scheduledOf(j)
	if again(); known == nil || m.scheduledOf(j) != nil || n.SeenScheduled != nil {
		t.Errorf("its jobs carried over: %v, then %v", known, m.scheduledOf(j))
	}
	m.mu.Unlock()
}

// An agent says it of its own Windows. After the restart it signs in again,
// or it looked again while nothing was copied: either way the word is gone.
func TestRestartWaitOfAnAgentGoesWithTheRestart(t *testing.T) {
	m, _ := testManager(t)
	since := time.Date(2026, 12, 22, 7, 5, 10, 0, time.UTC)
	mc := func(w *time.Time) *inventory.Machine {
		return &inventory.Machine{Hostname: "app1", Platform: "windows", OS: "Windows Server 2022 Standard", Firmware: "uefi", MachineID: "guid=1",
			Disks: []inventory.Disk{{Name: "PhysicalDrive0", Size: 8 << 30, Boot: true, Bootable: true}}, NICs: []inventory.NIC{{Name: "Ethernet"}}, RestartWaitSince: w}
	}
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "app1", Machine: mc(&since)}, "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: n.ID, Destination: "d", Name: "app1"})
	if err != nil {
		t.Fatal(err)
	}
	if recordHas(j, "has been waiting for a restart since 2026-12-22 07:05 UTC") != 1 {
		t.Fatalf("set up while it waits:\n%s", strings.Join(j.Log, "\n"))
	}
	m.noteMachine(n.ID, n.Secret, mc(nil))
	if recordHas(j, "no longer waits for a restart") != 1 || m.restartWait(j) != nil {
		t.Fatalf("the agent looked again:\n%s", strings.Join(j.Log, "\n"))
	}
	m.noteMachine(n.ID, n.Secret, mc(&since))
	if _, err := m.register(&RegisterReq{Kind: "agent", Name: "app1", ID: n.ID, Secret: n.Secret, Machine: mc(nil)}, "192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if recordHas(j, "no longer waits for a restart") != 2 || m.restartWait(j) != nil {
		t.Fatalf("the agent signed in again after the restart:\n%s", strings.Join(j.Log, "\n"))
	}
	// Too late for a restart: nothing to be told any more.
	n = m.Nodes[j.SourceNode]
	n.Machine.RestartWaitSince = &since
	for state, want := range map[string]bool{"synced": true, "cutover": false, "done": false} {
		if j.State = state; (m.restartWait(j) != nil) != want {
			t.Errorf("state %s: %v", state, m.restartWait(j))
		}
	}
}

// A wave and an application group name theirs, in one list.
func TestRestartWaitsOfAWaveAndAGroup(t *testing.T) {
	m, srv := testManager(t)
	since := time.Date(2026, 12, 22, 7, 5, 10, 0, time.UTC)
	js := map[string]*Job{}
	for _, name := range []string{"web2", "db1", "app1", "file1", "other"} {
		j, n := restartWaitRig(t, m, "src-"+name, name)
		js[name] = j
		under(m, func() {
			if name != "app1" {
				n.Machine.RestartWaitSince = &since
			}
			if name != "other" {
				j.Wave, j.AppGroup = "w1", "shop"
			}
		})
	}
	m.mu.Lock()
	js["file1"].State = "done"
	m.Waves, m.AppGroups = map[string]*Wave{"w1": {Name: "w1"}}, map[string]*AppGroup{"shop": {Name: "shop"}}
	group, _ := m.groupDetail(m.AppGroups["shop"], m.groupJobs("shop"))["restart_waits"].(*someJobs)
	m.mu.Unlock()
	want := &someJobs{Count: 2, Names: []string{"db1", "web2"}}
	if !reflect.DeepEqual(group, want) {
		t.Errorf("the group: %+v", group)
	}
	var w struct {
		Waits *someJobs `json:"restart_waits"`
	}
	get := func() *someJobs {
		w.Waits = nil
		if code, body := apiGet(t, m, srv.URL+"/api/waves/w1"); code != 200 || json.Unmarshal(body, &w) != nil {
			t.Fatalf("%d %s", code, body)
		}
		return w.Waits
	}
	if got := get(); !reflect.DeepEqual(got, want) {
		t.Errorf("the wave: %+v", got)
	}
	for _, j := range js {
		m.Nodes[j.SourceNode].Machine.RestartWaitSince = nil
	}
	if got := get(); got != nil {
		t.Errorf("none waits: %+v", got)
	}
}

// A VM whose platform cannot ask its system to shut down: said where that is chosen
// for its cutover, and only until then.
func TestASourceThatCannotBeAskedToShutDown(t *testing.T) {
	m, _ := testManager(t)
	js := map[string]*Job{}
	for _, name := range []string{"db1", "web1", "app1"} {
		j, n := restartWaitRig(t, m, "src-"+name, name)
		js[name], j.AppGroup, j.SourceAfter = j, "shop", "shutdown"
		n.Machine.ShutdownNeeds = "VMware Tools"
	}
	js["web1"].SourceAfter = "nothing"
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Nodes[js["app1"].SourceNode].Machine.ShutdownNeeds = ""
	m.AppGroups = map[string]*AppGroup{"shop": {Name: "shop"}}
	named := func() *someJobs {
		s, _ := m.groupDetail(m.AppGroups["shop"], m.groupJobs("shop"))["shutdown_needs"].(*someJobs)
		return s
	}
	if got := named(); !reflect.DeepEqual(got, &someJobs{Count: 1, Names: []string{"db1"}}) {
		t.Errorf("the group: %+v", got)
	}
	for name, want := range map[string]string{"db1": "VMware Tools", "web1": "", "app1": ""} {
		if got := m.cutoverCheckOf(js[name]).ShutdownNeeds; got != want {
			t.Errorf("the check before the cutover of %s: %q", name, got)
		}
	}
	js["db1"].State = "cutover"
	if got := named(); got != nil {
		t.Errorf("too late to put it right: %+v", got)
	}
}
