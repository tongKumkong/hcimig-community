package manager

import (
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// gateRig: n machines on different hosts, all writing to destination "d1".
func gateRig(t *testing.T, n int) (*Manager, []*Job) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["d1"] = &Destination{Name: "d1", Driver: "manual"}
	var js []*Job
	for i := 0; i < n; i++ {
		id := string(rune('a' + i))
		m.Nodes["s-"+id] = &Node{ID: "s-" + id, Kind: "agent", Name: id, LastSeen: time.Now(), wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Platform: "vmware", Host: "esx-" + id, Hostname: id}}
		m.Nodes["r-"+id] = &Node{ID: "r-" + id, Kind: "receiver", Name: "vm-" + id, LastSeen: time.Now(), IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
		j := &Job{ID: id, Name: id, SourceNode: "s-" + id, Receiver: "r-" + id, State: "ready", Destination: "d1", Path: "auto", Token: "t",
			VM: &dest.VM{Name: id}, Spec: &dest.VMSpec{Name: id}, Created: time.Now().Add(time.Duration(i) * time.Second)}
		m.Jobs[id] = j
		js = append(js, j)
	}
	return m, js
}

// Copies writing to one datastore take turns too: it starts with 4 at once;
// the fifth and sixth wait with what they wait for and their place in line;
// a cutover does not wait; the total ceiling holds them as well.
func TestCopiesToOneDatastoreTakeTurns(t *testing.T) {
	m, js := gateRig(t, 7)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range js[:6] {
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, j := range js[:4] {
		if j.State != "syncing" {
			t.Fatalf("%s: %s", j.ID, j.State)
		}
	}
	e, f := js[4], js[5]
	m.queueTick()
	if e.State != "ready" || !strings.HasPrefix(e.QueueFor, "datastore ") || e.QueuePos != 1 || e.QueueLen != 2 || f.QueuePos != 2 {
		t.Fatalf("e waits: %s for %q place %d of %d; f place %d", e.State, e.QueueFor, e.QueuePos, e.QueueLen, f.QueuePos)
	}
	if !strings.Contains(e.Detail, "place 1 of 2") || !strings.Contains(strings.Join(e.Log, "\n"), "waits its turn") {
		t.Fatalf("e says why: %q", e.Detail)
	}
	// A cutover never waits for the datastore.
	g := js[6]
	g.State = "synced"
	if err := m.startPass(g, true); err != nil || g.State != "cutover" {
		t.Fatalf("cutover: %v %s", err, g.State)
	}
	// One finishes: the first in line starts, the second moves up.
	m.passDone(js[0], &transfer.SendResult{}, "")
	g.State = "done"
	m.queueTick()
	if e.State != "syncing" || e.QueueFor != "" || f.State != "ready" || f.QueuePos != 1 || f.QueueLen != 1 {
		t.Fatalf("after one ended: e %s %q, f %s place %d of %d", e.State, e.QueueFor, f.State, f.QueuePos, f.QueueLen)
	}
	// A total of 4 in Settings: nothing more starts even with room on the
	// datastore raised.
	m.Options.CopiesPerDatastoreMax, m.Options.CopiesTotalMax = 16, 4
	m.pace[m.storeKey(f)] = &hostPace{Limit: 10}
	m.queueTick()
	if f.State != "ready" || f.QueueFor != "this manager (all copies together)" {
		t.Fatalf("total ceiling: f %s waits for %q", f.State, f.QueueFor)
	}
	m.Options.CopiesTotalMax = 0
	m.queueTick()
	if f.State != "syncing" {
		t.Fatalf("f starts once the total allows: %s %q", f.State, f.QueueFor)
	}
}

// slowCreate creates VMs slowly and counts how many at once, with room
// for a given number of vCPUs on its nodes.
type slowCreate struct {
	mu                  sync.Mutex
	inFlight, maxFlight int
	created             int
	vcpuFree            int64
}

func (*slowCreate) Check(*dest.VMSpec) error { return nil }
func (d *slowCreate) Create(s *dest.VMSpec) (*dest.VM, error) {
	d.mu.Lock()
	d.inFlight++
	if d.inFlight > d.maxFlight {
		d.maxFlight = d.inFlight
	}
	d.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	d.mu.Lock()
	d.inFlight--
	d.created++
	d.vcpuFree -= int64(s.CPUs)
	d.mu.Unlock()
	return &dest.VM{ID: s.Name, Name: s.Name}, nil
}
func (*slowCreate) BootImage(*dest.VM, *dest.VMSpec) error    { return nil }
func (*slowCreate) BootDisk(*dest.VM, dest.BootOptions) error { return nil }
func (*slowCreate) Manual() bool                              { return false }
func (d *slowCreate) Cluster() (*dest.Cluster, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return &dest.Cluster{Nodes: 4, Healthy: 4, VCPUTotal: 1000, VCPUUsed: 1000 - d.vcpuFree, MemTotal: 1 << 40}, nil
}

func autoJobs(t *testing.T, m *Manager, destName string, n int) []*Job {
	t.Helper()
	var js []*Job
	for i := 0; i < n; i++ {
		id := destName + "-" + string(rune('a'+i))
		m.mu.Lock()
		m.Nodes[id] = &Node{ID: id, Kind: "agent", Name: id, LastSeen: time.Now(), wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Hostname: id, Platform: "vmware", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 1, MemoryMB: 1024,
				Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}
		m.mu.Unlock()
		j, err := m.CreateJob(&Job{SourceNode: id, Destination: destName, AutoStart: true})
		if err != nil {
			t.Fatal(err)
		}
		js = append(js, j)
		time.Sleep(time.Millisecond) // a clear order in the line
	}
	return js
}

func waitUntil(t *testing.T, m *Manager, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		m.mu.Lock()
		done := ok()
		m.mu.Unlock()
		if done {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.mu.Lock()
	for _, j := range m.Jobs {
		t.Logf("%s %s %q", j.ID, j.State, j.Detail)
	}
	m.mu.Unlock()
	t.Fatalf("timed out waiting for: %s", what)
}

// "Save and start" for many machines: the new VMs are created in a line,
// a few at once (2 at first, more as creations come back fast), and the
// ones waiting say their place.
func TestNewVMsAreCreatedInALine(t *testing.T) {
	d := &slowCreate{vcpuFree: 1000}
	dest.Register("line-test", func(map[string]string) (dest.Driver, error) { return d, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "line-test"}
	m.mu.Unlock()
	js := autoJobs(t, m, "h", 12)
	m.mu.Lock()
	last := js[len(js)-1]
	if last.State == "new" && (last.QueuePos < 1 || last.QueueLen < 1 || !strings.Contains(last.QueueFor, "creation of new VMs on h")) {
		t.Errorf("the last in line says nothing: %q %d of %d (%s)", last.QueueFor, last.QueuePos, last.QueueLen, last.Detail)
	}
	m.mu.Unlock()
	waitUntil(t, m, "all created", func() bool {
		for _, j := range js {
			if j.State != "provisioned" {
				return false
			}
		}
		return true
	})
	if d.maxFlight > createCeil || d.maxFlight < 2 {
		t.Fatalf("at most %d at once", d.maxFlight)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cp := m.creates[m.createKey(js[0])]; cp.limit <= createStart {
		t.Fatalf("fast creations should raise the number at once: %d", cp.limit)
	}
	for _, j := range js {
		if j.QueuePos != 0 || j.QueueFor != "" {
			t.Fatalf("%s still shows a place: %d", j.ID, j.QueuePos)
		}
	}
}

// Room on the nodes: when the vCPUs left fit only some of the planned
// VMs, the others wait with a plain reason instead of failing, and the
// destination shows the figures.
func TestCreationWaitsForRoom(t *testing.T) {
	d := &slowCreate{vcpuFree: 3} // room for three 1-vCPU VMs
	dest.Register("room-test", func(map[string]string) (dest.Driver, error) { return d, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "room-test"}
	m.mu.Unlock()
	js := autoJobs(t, m, "h", 5)
	waitUntil(t, m, "three created, two waiting for room", func() bool {
		n, held := 0, 0
		for _, j := range js {
			if j.State == "provisioned" {
				n++
			}
			if j.State == "new" && strings.Contains(j.Detail, "waits for room") && !j.capHeldUntil.IsZero() {
				held++
			}
		}
		return n == 3 && held == 2
	})
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range js {
		if j.State == "failed" {
			t.Fatalf("%s failed: %s", j.ID, j.Detail)
		}
		if j.State == "new" && !strings.Contains(j.Detail, "vCPUs") {
			t.Fatalf("the reason names vCPUs: %q", j.Detail)
		}
	}
	cs := m.Dests["h"].Capacity
	if cs == nil || !cs.Known || cs.Healthy != 4 || cs.PlannedVMs < 1 || cs.Fits > cs.PlannedVMs || cs.VCPUTotal != 1000 {
		t.Fatalf("capacity: %+v", cs)
	}
	// Manual "create the VM": refused with the same reason.
	var held *Job
	for _, j := range js {
		if j.State == "new" {
			held = j
		}
	}
	held.capHeldUntil = time.Time{}
	m.mu.Unlock()
	err := m.Action(held.ID, "provision", "")
	m.mu.Lock()
	if err == nil || !strings.Contains(err.Error(), "waits for room") {
		t.Fatalf("manual creation: %v", err)
	}
}

// The console's fingerprint does not change with every poll of an idle
// node, but does when a node goes offline.
func TestFingerprintIgnoresPolls(t *testing.T) {
	m, js := gateRig(t, 1)
	_ = js
	m.mu.Lock()
	n := m.Nodes["s-a"]
	n.LastSeen = time.Now().Truncate(time.Minute).Add(5 * time.Second)
	m.mu.Unlock()
	a := m.stateSum()
	m.mu.Lock()
	n.LastSeen = n.LastSeen.Add(20 * time.Second)
	m.mu.Unlock()
	if m.stateSum() != a {
		t.Fatal("a poll within the minute changed the fingerprint")
	}
	m.mu.Lock()
	n.LastSeen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if m.stateSum() == a {
		t.Fatal("a node going offline must change the fingerprint")
	}
}
