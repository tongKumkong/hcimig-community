package manager

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// New VMs are created in a line per destination platform.
//
// "Save and start" for a thousand machines used to start a thousand
// creations against one HCI at the same moment (measured, scale_test.go),
// each with its own sign-in. Now the machines saved that way wait in a line
// per HCI (per destination for other drivers), oldest first, and the
// manager finds how many creations that platform takes at once: it starts
// with createStart, adds one after as many creations in a row as run at
// once came back about as fast as the fastest it has seen, and halves the
// number when one fails or takes far longer. The number in Settings is the
// ceiling (CreatesPerDestinationMax, default createCeil).
//
// Before a VM is created the datastore must have room for it and for the
// new VMs already created there whose first copy has not finished (their
// disks are thin and fill as they are copied). If not, the machine waits in
// the line with that reason instead of failing the creation.

const (
	createStart = 2
	createCeil  = 8
	// createSlow: a creation this many times slower than the fastest seen
	// means the platform is getting busy.
	createSlow = 2.5
	// capacityRecheck: how long a machine that did not fit waits before the
	// free space is asked again.
	capacityRecheck = 2 * time.Minute
)

type createPace struct {
	limit   int
	best    float64 // seconds of the fastest recent creation
	good    int
	running int
}

// createKey: the platform the VM is created on (the HCI connection, or the
// destination for other drivers). m.mu held.
func (m *Manager) createKey(j *Job) string {
	if d := m.Dests[j.Destination]; d != nil && d.Driver == "scp" {
		return "@create:scp:" + d.Params["connection"] + "/" + d.Params["pool"]
	}
	if d := m.Dests[j.Destination]; d != nil && d.Driver == "hci" {
		if c := d.Params["connection"]; c != "" {
			return "@create:" + c
		}
		if u := d.Params["url"]; u != "" {
			return "@create:" + u
		}
	}
	return "@create:" + j.Destination
}

func (m *Manager) createPaceOf(key string) *createPace {
	if m.creates == nil {
		m.creates = map[string]*createPace{}
	}
	cp := m.creates[key]
	if cp == nil {
		cp = &createPace{limit: createStart}
		m.creates[key] = cp
	}
	return cp
}

func (m *Manager) createCeil() int { return orDefault(m.Options.CreatesPerDestinationMax, createCeil) }

func (cp *createPace) at(ceil int) int {
	if cp.limit > ceil {
		return ceil
	}
	if cp.limit < 1 {
		return 1
	}
	return cp.limit
}

// observe adjusts the number at once after one creation.
func (cp *createPace) observe(took time.Duration, failed bool, ceil int) {
	s := took.Seconds()
	if failed {
		cp.limit, cp.good = (cp.at(ceil)+1)/2, 0
		return
	}
	if cp.best == 0 || s < cp.best {
		cp.best = s
	} else {
		cp.best *= 1.05 // an old best fades: the platform's normal may change
	}
	if s > createSlow*cp.best {
		cp.limit, cp.good = (cp.at(ceil)+1)/2, 0
		return
	}
	cp.good++
	if cp.good >= cp.at(ceil) && cp.at(ceil) < ceil {
		cp.limit, cp.good = cp.at(ceil)+1, 0
	}
}

// autoStartTick starts the creation of the new VMs of machines saved with
// "Save and start", in their line per platform. m.mu held.
func (m *Manager) autoStartTick() {
	now := time.Now()
	var line []*Job
	for _, j := range m.Jobs {
		if !j.AutoStart || j.State != "new" || j.autoRunning || j.busy != "" || j.Paused {
			continue
		}
		if d := m.Dests[j.Destination]; d == nil || d.Driver == "manual" {
			continue // a person creates that VM
		}
		line = append(line, j)
	}
	if len(line) == 0 {
		return
	}
	sort.Slice(line, func(a, b int) bool {
		if !line[a].Created.Equal(line[b].Created) {
			return line[a].Created.Before(line[b].Created)
		}
		return line[a].ID < line[b].ID
	})
	waiting := map[string][]*Job{}
	var order []string
	for _, j := range line {
		k := m.createKey(j)
		cp := m.createPaceOf(k)
		if now.Before(j.capHeldUntil) || cp.running >= cp.at(m.createCeil()) {
			if _, ok := waiting[k]; !ok {
				order = append(order, k)
			}
			waiting[k] = append(waiting[k], j)
			continue
		}
		cp.running++
		j.autoRunning = true
		j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey = "", 0, 0, ""
		go m.autoProvision(j.ID, k)
	}
	for _, k := range order {
		js := waiting[k]
		cp := m.createPaceOf(k)
		for i, j := range js {
			if j.QueuePos == i+1 && j.QueueLen == len(js) {
				continue
			}
			j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey = "the creation of new VMs on "+j.Destination, i+1, len(js), k
			if now.After(j.capHeldUntil) {
				j.Detail = fmt.Sprintf("waits for its new VM to be created: place %d of %d in the line for %s, which takes %d creations at once", i+1, len(js), j.Destination, cp.at(m.createCeil()))
			}
			m.save()
		}
	}
}

func (m *Manager) autoProvision(id, key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.createPaceOf(key)
	j := m.Jobs[id]
	started := time.Now()
	failed, counted := false, true
	defer func() {
		cp.running--
		if counted {
			cp.observe(time.Since(started), failed, m.createCeil())
		}
		if j != nil {
			j.autoRunning = false
		}
		if counted {
			// A creation ended: the room changed (and the figures no
			// longer count it twice); those waiting for room look again.
			for _, o := range m.Jobs {
				if o != j && !o.capHeldUntil.IsZero() && m.createKey(o) == key {
					o.capHeldUntil = time.Time{}
				}
			}
		}
		m.autoStartTick() // the next in the line, now
	}()
	if j == nil || j.State != "new" {
		counted = false
		return
	}
	j.logStep(trace.Info, "job.auto-start", trace.PhStart, "Save and start: the new VM is created now, and the first copy starts when it reports in", nil)
	if err := m.provision(j); err != nil {
		if m.Jobs[id] != j {
			counted = false
			return // removed meanwhile
		}
		var room errNoRoom
		if errors.As(err, &room) {
			// Not a failure of the platform: the machine waits for room.
			counted = false
			j.capHeldUntil = time.Now().Add(capacityRecheck)
			if j.Detail != room.Error() {
				j.Detail = room.Error()
				j.logStep(trace.Warn, "provision.check", trace.PhSkip, room.Error(), nil)
			}
			m.save()
			return
		}
		failed = true
		m.provisionFailed(j, err)
		m.save()
	}
}

// errNoRoom: the datastore has no room for one more new VM now.
type errNoRoom struct{ msg string }

func (e errNoRoom) Error() string { return e.msg }

// committedOn: what the new VMs on datastore key that exist but whose first
// copy has not finished may still write (MiB), other than j. m.mu held.
func (m *Manager) committedOn(key string, j *Job) (mb int64, n int) {
	for _, o := range m.Jobs {
		if o == j || o.VM == nil || o.Spec == nil || o.State == "done" || m.storeKey(o) != key {
			continue
		}
		copied := false
		for _, p := range o.Passes {
			if p.OK {
				copied = true
				break
			}
		}
		if copied {
			continue // its data is on the datastore already: in the free space
		}
		for _, d := range o.Spec.DiskMB {
			mb += d
		}
		n++
	}
	return mb, n
}

// CapacityState is what a destination offered at the last look before a
// creation, and what is planned for it. Known false: the platform could
// not say (another version, no such call): nothing is held back for it.
type CapacityState struct {
	Checked time.Time `json:"checked"`
	Known   bool      `json:"known"`
	Note    string    `json:"note,omitempty"`
	*dest.Cluster
	Datastore string `json:"datastore,omitempty"`
	DiskFree  int64  `json:"disk_free,omitempty"`
	// Planned: the machines in the line to be created on this platform and
	// those being created now, and what they ask for.
	PlannedVMs    int   `json:"planned_vms"`
	PlannedVCPU   int64 `json:"planned_vcpu"`
	PlannedMemory int64 `json:"planned_memory"`
	PlannedDisk   int64 `json:"planned_disk"`
	// Fits: how many of them, in the order of the line, the nodes and the
	// datastore have room for now.
	Fits int `json:"fits"`
}

// planned: the machines that will be created on j's platform, the ones
// being created first, then the line in its order. m.mu held.
func (m *Manager) planned(j *Job) []*Job {
	key := m.createKey(j)
	// Those that passed this check and are being created now come first:
	// the platform's figures do not show them yet.
	var passed, run, line []*Job
	for _, o := range m.Jobs {
		if o.State != "new" || o.Spec == nil || m.createKey(o) != key {
			continue
		}
		switch {
		case o.roomTaken && o != j:
			passed = append(passed, o)
		case o.autoRunning || o.busy != "" || o == j:
			run = append(run, o)
		case o.AutoStart:
			line = append(line, o)
		}
	}
	sort.Slice(run, func(a, b int) bool { return run[a] == j || run[b] != j && run[a].ID < run[b].ID })
	run = append(passed, run...)
	sort.Slice(line, func(a, b int) bool {
		if !line[a].Created.Equal(line[b].Created) {
			return line[a].Created.Before(line[b].Created)
		}
		return line[a].ID < line[b].ID
	})
	return append(run, line...)
}

func diskOf(s *dest.VMSpec) (mb int64) {
	for _, d := range s.DiskMB {
		mb += d
	}
	return mb
}

// checkRoom asks the platform what its nodes and its datastore still offer
// and holds the creation back with a plain reason when this VM, together
// with the others being created now, does not fit. The lock is let go
// during the questions (the job is busy). An HCI that cannot answer is not
// held back: its room is unknown. m.mu held.
func (m *Manager) checkRoom(j *Job, drv dest.Driver) error {
	if j.Spec == nil {
		return nil
	}
	cs := &CapacityState{Checked: time.Now()}
	if cr, ok := drv.(dest.ClusterReporter); ok {
		var cl *dest.Cluster
		if err := m.platform(j, "asking what the destination's nodes still offer", func() (e error) { cl, e = cr.Cluster(); return }); err != nil {
			cs.Note = "the room on the nodes is unknown: " + err.Error()
		} else {
			cs.Cluster, cs.Known = cl, true
		}
	}
	if sr, ok := drv.(dest.SpaceReporter); ok {
		var name string
		var free int64
		if err := m.platform(j, "asking the datastore's free space", func() (e error) { name, free, e = sr.FreeSpace(); return }); err == nil && free > 0 {
			cs.Datastore, cs.DiskFree = name, free
		}
	}
	if m.Jobs[j.ID] != j {
		return fmt.Errorf("the machine was removed meanwhile")
	}
	// Disks of VMs already created there but not yet copied are thin: what
	// they will still write is not in the free space yet.
	promised, created := m.committedOn(m.storeKey(j), j)
	freeDisk := cs.DiskFree - promised<<20
	var freeCPU, freeMem int64
	if cs.Cluster != nil {
		freeCPU, freeMem = cs.VCPUTotal-cs.VCPUUsed, cs.MemTotal-cs.MemUsed
	}
	// Walk the machines in their order: those being created (this one among
	// them) first, then the line. Each takes its share of the room.
	var short string
	jFits := true
	for _, o := range m.planned(j) {
		cpu, mem, disk := int64(o.Spec.CPUs), o.Spec.MemoryMB<<20, diskOf(o.Spec)<<20
		cs.PlannedVMs++
		cs.PlannedVCPU += cpu
		cs.PlannedMemory += mem
		cs.PlannedDisk += disk
		if short != "" {
			if o == j {
				jFits = false
			}
			continue
		}
		switch {
		case cs.Cluster != nil && mem > freeMem:
			short = "memory"
		case cs.Cluster != nil && cpu > freeCPU:
			short = "vCPUs"
		case cs.DiskFree > 0 && disk > freeDisk:
			short = "datastore space"
		}
		if short != "" {
			if o == j {
				jFits = false
			}
			continue
		}
		freeMem, freeCPU, freeDisk = freeMem-mem, freeCPU-cpu, freeDisk-disk
		cs.Fits++
	}
	if d := m.Dests[j.Destination]; d != nil {
		d.Capacity = cs
	}
	if jFits {
		j.roomTaken = true // until its creation ended (provision)
		return nil
	}
	var why string
	switch short {
	case "datastore space":
		why = fmt.Sprintf("datastore %s has %s free, and the %d new VMs already created there and not yet copied may still write %s", cs.Datastore, humanBytes(cs.DiskFree), created, humanBytes(promised<<20))
	case "memory":
		why = fmt.Sprintf("its %d healthy nodes have %s of memory left to give", cs.Healthy, humanBytes(cs.MemTotal-cs.MemUsed))
	default:
		why = fmt.Sprintf("its %d healthy nodes have %d vCPUs left to give", cs.Healthy, cs.VCPUTotal-cs.VCPUUsed)
	}
	return errNoRoom{fmt.Sprintf("waits for room: %s has room for %d of the %d new VMs planned there (%s): %s. It is created by itself once there is room (copies finish, VMs are removed, or the ceiling is raised on the platform)",
		j.Destination, cs.Fits, cs.PlannedVMs, short, why)}
}
