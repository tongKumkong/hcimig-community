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
		if w := j.RoomWait; j.State == "new" && (w == nil || w.Kind != "cpu" || w.Need != 1) {
			t.Fatalf("the figures for the page: %+v", w)
		}
	}
	cs := m.Dests["h"].Capacity
	if cs == nil || !cs.Known || cs.Healthy != 4 || cs.PlannedVMs < 1 || cs.Fits > cs.PlannedVMs || cs.VCPUTotal != 1000 {
		t.Fatalf("capacity: %+v", cs)
	}
	// Manual "create the VM": it waits for the same reason, and the order stands.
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
	if err != nil || held.State != "new" || !held.ordered() || !strings.Contains(held.Detail, "waits for room") {
		t.Fatalf("manual creation: %v; %s %q", err, held.State, held.Detail)
	}
}

// The datastore's case says whose sizes it counts, and that they are the
// worst case.
func TestRoomWaitText(t *testing.T) {
	w := &RoomWait{Kind: "disk", Datastore: "ds", Need: 500 << 30, Free: 3 << 40, Reserved: 16 << 40, ReservedVMs: 2}
	got := w.text("h")
	for _, want := range []string{"waits for room on h", "up to 500.0 GiB", "ds has 3.0 TiB free", "(2) may still write up to 16.0 TiB", "full disk sizes", "Nothing has failed"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not in %q", want, got)
		}
	}
	if strings.Contains(got, "ahead of it") {
		t.Errorf("no machine is ahead: %q", got)
	}
}

// storeRoom is a platform with a datastore of its own per machine.
type storeRoom struct {
	slowCreate
	name string
	free int64
}

func (d *storeRoom) FreeSpace() (string, int64, error) { return d.name, d.free, nil }

// A big VM on one datastore does not hold back the VMs of another one, and
// still does on its own (a site, 2026-12-23).
func TestRoomIsCountedPerDatastore(t *testing.T) {
	const g = int64(1) << 30
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "hci", Params: map[string]string{"connection": "c", "storage": "ARRAY-A"}}
	spec := func(gb int64) *dest.VMSpec { return &dest.VMSpec{CPUs: 1, MemoryMB: 1024, DiskMB: []int64{gb << 10}} }
	big := &Job{ID: "big", Name: "big", Destination: "h", State: "provisioned", VM: &dest.VM{ID: "1"}, Spec: spec(16000)}
	line := &Job{ID: "line", Name: "line", Destination: "h", State: "new", AutoStart: true, roomTaken: true, Spec: spec(9000)}
	j := &Job{ID: "j", Name: "j", Destination: "h", State: "new", Spec: spec(500)}
	m.Jobs["big"], m.Jobs["line"], m.Jobs["j"] = big, line, j
	look := func() error {
		j.roomTaken, j.RoomWait = false, nil
		return m.checkRoom(j, &storeRoom{slowCreate{vcpuFree: 100}, "ARRAY-A", 3700 * g})
	}
	for name, put := range map[string]func(*Job){
		"its target":             func(o *Job) { o.Target = &Target{Datastore: "ARRAY-B"} },
		"its own setting":        func(o *Job) { o.Params = map[string]string{"storage": "ARRAY-B"} },
		"where it was looked at": func(o *Job) { o.Store = "ARRAY-B" },
	} {
		for _, o := range []*Job{big, line} {
			o.Target, o.Params, o.Store = nil, nil, ""
			put(o)
		}
		if err := look(); err != nil {
			t.Errorf("%s: held back by another datastore's VM: %v", name, err)
		}
	}
	line.Target, line.Params, line.Store = &Target{Datastore: "ARRAY-B"}, nil, ""
	big.Target, big.Params, big.Store = nil, nil, ""
	if err := look(); err == nil || j.RoomWait == nil || j.RoomWait.ReservedVMs != 1 || j.RoomWait.Reserved != 16000*g || j.RoomWait.AheadVMs != 0 {
		t.Errorf("on the same datastore it waits: %v %+v", err, j.RoomWait)
	}
}

// What a new VM may still write shrinks while its first copy runs.
func TestLeftToWrite(t *testing.T) {
	const g = int64(1) << 30
	m, _ := testManager(t)
	src := vmWithDisks(t, m, "Hard disk 1", "Hard disk 2")
	src.Machine.Disks[1].Size = 40 * g
	m.mu.Lock()
	defer m.mu.Unlock()
	j := &Job{State: "provisioned", SourceNode: src.ID, Spec: &dest.VMSpec{DiskMB: []int64{60 << 10, 40 << 10}}}
	for _, c := range []struct {
		why, state string
		p          *transfer.Progress
		want       int64
	}{
		{"not started: the full size", "provisioned", nil, 100 * g},
		{"half gone over", "syncing", &transfer.Progress{TotalSize: 100 * g, TotalDone: 50 * g}, 50 * g},
		{"the platform says what was never written", "syncing", &transfer.Progress{TotalSize: 100 * g, TotalDone: 50 * g, ReadLeft: 5 * g}, 5 * g},
		{"a plan of a part: not by its rest", "syncing", &transfer.Progress{TotalSize: 20 * g, TotalDone: 10 * g, ReadLeft: 5 * g}, 90 * g},
		{"an old report of a pass that ended", "failed", &transfer.Progress{TotalSize: 100 * g, TotalDone: 50 * g}, 100 * g},
	} {
		j.State, j.Progress = c.state, c.p
		if got := m.leftToWrite(j); got != c.want {
			t.Errorf("%s: %d GiB, want %d", c.why, got/g, c.want/g)
		}
	}
	j.Disks, j.EmptyDisks = []string{"Hard disk 1", "Hard disk 2"}, []string{"Hard disk 2"}
	if got := m.leftToWrite(j); got != 60*g {
		t.Errorf("one of its disks is to be new and empty: %d GiB, want 60", got/g)
	}
	j.State, j.Progress = "syncing", &transfer.Progress{TotalSize: 60 * g, TotalDone: 50 * g, ReadLeft: 5 * g}
	if got := m.leftToWrite(j); got != 5*g {
		t.Errorf("the copy of the other: %d GiB, want 5", got/g)
	}
}

// The console's fingerprint does not change with the polls of idle nodes,
// whatever the clock says: with the minute of the last poll in it, sixty
// idle machines changed it about once a second. It does change when a node
// goes offline.
func TestFingerprintIgnoresPolls(t *testing.T) {
	m, _ := gateRig(t, 1)
	m.mu.Lock()
	n := m.Nodes["s-a"]
	n.LastSeen = time.Now().Add(-70 * time.Second)
	m.mu.Unlock()
	w := newStateLook()
	m.changedSince(w)
	m.mu.Lock()
	n.LastSeen = time.Now() // 70 s later: another minute, however the clock stands
	m.mu.Unlock()
	if m.changedSince(w) {
		t.Fatal("a poll of an idle node changed the fingerprint")
	}
	m.mu.Lock()
	n.LastSeen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if !m.changedSince(w) {
		t.Fatal("a node going offline must change the fingerprint")
	}
}
