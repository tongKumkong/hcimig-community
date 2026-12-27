package manager

import (
	"errors"
	"fmt"
	"sort"
	"strings"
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
	// silentUntil: the platform does not answer; when it is asked again
	// (zero: it answers; askedvm.go).
	silentUntil time.Time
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

// ordered: j's new VM is to be made without another word of a person: saved
// with "Save and start", or its creation was ordered and has not ended.
func (j *Job) ordered() bool { return j.State == "new" && (j.AutoStart || j.Creating != nil) }

// mayProvision: whether j's new VM can be made. A second one is never made beside
// it, nor beside what a creation that failed may have left. One that somebody
// deleted on the platform before it ever reported in counts no more. m.mu held;
// released while the platform is asked.
func (m *Manager) mayProvision(j *Job) error {
	if j.State != "new" && j.State != "failed" {
		return fmt.Errorf("no new VM can be created now: this machine is %s", stateWords(j.State))
	}
	if j.HalfMadeVM != "" && j.VM == nil {
		return fmt.Errorf("the last try may have left a half-made VM (id %s, named %q) on %s. Delete it first (Delete the half-made VM, on the machine's page), then create the VM again",
			j.HalfMadeVM, specName(j), platformWord(m.driverName(j)))
	}
	if j.State == "new" || j.VM == nil || m.manualDest(j) {
		return nil // new: a VM it has was made and not started before the manager ended
	}
	vm := *j.VM
	if drv, err := m.driverFor(j); err == nil && j.Receiver == "" && len(j.Passes) == 0 && m.newVMGone(j, drv) {
		return nil
	}
	// Until 2026-12-26 another one was made beside it, and the first
	// with all that was copied stayed on the platform unnoticed.
	return fmt.Errorf("this machine has its new VM already (%s, id %s). To have it report in again, start it from the boot image again. For another VM, remove the machine together with this one and set it up anew", orText(vm.Name, j.Name), vm.ID)
}

// provisionNow carries out a person's order to make j's new VM: at once, not in
// the line. The order stands (Creating) until the VM is made or its creation has
// failed: one that only has to wait is no error, and goes on by itself
// (autoStartTick), also after a restart of the manager. m.mu held.
func (m *Manager) provisionNow(j *Job) error {
	at := time.Now().UTC()
	j.Creating, j.autoRunning = &at, true
	defer func() { j.autoRunning = false }()
	if j.State == "failed" && j.VM == nil {
		j.State, j.Detail, j.FailedStep = "new", "", ""
	}
	m.save()
	err := m.provision(j)
	if err == nil || m.notCreated(j, m.createPaceOf(m.createKey(j)), err) {
		return nil
	}
	return err
}

// notCreated writes down why j's new VM is not there yet. waits: the machine has
// not failed, and it goes on by itself: the platform is still making the VM, does
// not answer, or has no room for it. m.mu held.
func (m *Manager) notCreated(j *Job, cp *createPace, err error) (waits bool) {
	var making errMaking
	var room errNoRoom
	switch {
	case errors.As(err, &making):
		j.Detail = making.msg
	case errors.Is(err, dest.ErrNoAnswer) && j.State == "new":
		m.destSilent(j, cp, err)
	case errors.As(err, &room):
		j.capHeldUntil = time.Now().Add(capacityRecheck)
		if j.Detail != room.Error() {
			j.Detail = room.Error()
			j.logStep(trace.Warn, "provision.check", trace.PhSkip, room.Error(), nil)
		}
	default:
		j.Creating = nil
		m.provisionFailed(j, err)
		m.save()
		return false
	}
	m.save()
	return true
}

// autoStartTick starts the creation of the new VMs that are to be made without
// another word (ordered), in their line per platform. One that was asked for
// already is looked for meanwhile, without a place in that line. m.mu held.
func (m *Manager) autoStartTick() {
	now := time.Now()
	var line []*Job
	for _, j := range m.Jobs {
		if !j.ordered() || j.autoRunning || j.busy != "" || j.Paused || j.Creating == nil && m.srcPutBack(j) {
			continue
		}
		if d := m.Dests[j.Destination]; d == nil || d.Driver == "manual" {
			continue // a person creates that VM
		}
		if j.AskedVM != nil && now.Before(j.AskedVM.next) {
			continue // looked for a moment ago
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
		look := j.AskedVM != nil && j.VM == nil && cp.silentUntil.IsZero()
		if !look && (now.Before(j.capHeldUntil) || now.Before(cp.silentUntil) || cp.running >= cp.at(m.createCeil())) {
			if _, ok := waiting[k]; !ok {
				order = append(order, k)
			}
			waiting[k] = append(waiting[k], j)
			continue
		}
		if !look {
			cp.running++
		}
		j.autoRunning = true
		j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey = "", 0, 0, ""
		go m.autoProvision(j.ID, k, !look)
	}
	for _, k := range order {
		js := waiting[k]
		cp := m.createPaceOf(k)
		silent := !cp.silentUntil.IsZero()
		for i, j := range js {
			what := "the creation of new VMs on " + j.Destination
			if silent {
				what += ", which does not answer at the moment"
			}
			if j.QueuePos == i+1 && j.QueueLen == len(js) && j.QueueFor == what {
				continue
			}
			j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey = what, i+1, len(js), k
			switch {
			case strings.HasPrefix(j.Detail, silentWaits) && silent:
				// says it itself, with the platform's words
			case silent:
				j.Detail = fmt.Sprintf("waits for its new VM to be created: place %d of %d in the line for %s, which does not answer at the moment. Nothing has failed: it goes on by itself", i+1, len(js), j.Destination)
			case now.After(j.capHeldUntil):
				j.Detail = fmt.Sprintf("waits for its new VM to be created: place %d of %d in the line for %s, which takes %d creations at once", i+1, len(js), j.Destination, cp.at(m.createCeil()))
			}
			m.save()
		}
	}
}

// autoProvision makes the new VM of job id, or goes on with one that was asked
// for or made before. placed: it has a place among those created at once.
func (m *Manager) autoProvision(id, key string, placed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.createPaceOf(key)
	j := m.Jobs[id]
	started := time.Now()
	failed, counted := false, true
	defer func() {
		if placed {
			cp.running--
		}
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
	taken := j.AskedVM != nil || j.VM != nil
	switch {
	case taken:
		// It goes on with that VM: findAsked and provision say so.
	case j.AutoStart:
		j.logStep(trace.Info, "job.auto-start", trace.PhStart, "Save and start: the new VM is created now, and the first copy starts when it reports in", nil)
	case j.Creating != nil:
		j.logStep(trace.Info, "provision.create", trace.PhStart, "the new VM that was ordered at "+clockAt(*j.Creating)+" is created now", nil)
	}
	err := m.provision(j)
	if !errors.Is(err, dest.ErrNoAnswer) || m.Jobs[id] != j || j.State != "new" {
		cp.silentUntil = time.Time{} // it answers
	}
	if err == nil {
		counted = !taken // how long a creation takes is not known from it
		return
	}
	if m.Jobs[id] != j {
		counted = false
		return // removed meanwhile
	}
	// Waiting says nothing of the platform's pace.
	waits := m.notCreated(j, cp, err)
	counted, failed = !waits, !waits
}

// errNoRoom: the datastore has no room for one more new VM now.
type errNoRoom struct{ msg string }

func (e errNoRoom) Error() string { return e.msg }

// roomWaits: how the Detail of a machine held back for room begins. The
// console knows it by these words too (app.js roomWait).
const roomWaits = "waits for room"

// RoomWait is why a new VM is not created yet. Bytes, or a number of vCPUs
// for Kind "cpu". Need and Ahead of a disk are its full size, the most
// it can take, not the data in it; Reserved is that less what is copied.
type RoomWait struct {
	Kind        string `json:"kind"` // disk | memory | cpu
	Datastore   string `json:"datastore,omitempty"`
	Need        int64  `json:"need"`
	Free        int64  `json:"free"`
	Reserved    int64  `json:"reserved,omitempty"` // new VMs whose first copy has not finished (disk)
	ReservedVMs int    `json:"reserved_vms,omitempty"`
	Ahead       int64  `json:"ahead,omitempty"` // machines created before this one
	AheadVMs    int    `json:"ahead_vms,omitempty"`
}

// text says it in English, for the record, the API and the command line.
func (w *RoomWait) text(dest string) string {
	amount := humanBytes
	if w.Kind == "cpu" {
		amount = func(n int64) string { return fmt.Sprintf("%d vCPUs", n) }
	}
	var s string
	switch w.Kind {
	case "disk":
		s = fmt.Sprintf("%s on %s: this VM may need up to %s, and datastore %s has %s free", roomWaits, dest, amount(w.Need), w.Datastore, amount(w.Free))
		if w.ReservedVMs > 0 {
			s += fmt.Sprintf(", but new VMs whose first copy has not finished (%d) may still write up to %s there", w.ReservedVMs, amount(w.Reserved))
		}
	case "memory":
		s = fmt.Sprintf("%s on %s: this VM needs %s of memory, and the healthy nodes have %s left", roomWaits, dest, amount(w.Need), amount(w.Free))
	default:
		s = fmt.Sprintf("%s on %s: this VM needs %s, and the healthy nodes have %s left", roomWaits, dest, amount(w.Need), amount(w.Free))
	}
	if w.AheadVMs > 0 {
		s += fmt.Sprintf("; machines ahead of it in the line (%d) need %s", w.AheadVMs, amount(w.Ahead))
	}
	if w.Kind == "disk" {
		s += ". This counts full disk sizes, less what a running copy has done: the most the VMs can write. The real data is often less"
	}
	return s + ". Nothing has failed: the VM is created by itself once there is enough room"
}

// committedOn: what the new VMs on a datastore (same) that exist but whose first
// copy has not finished may still write (MiB), other than j. m.mu held.
func (m *Manager) committedOn(same func(*Job) bool, j *Job) (mb int64, n int) {
	for _, o := range m.Jobs {
		if o == j || o.VM == nil || o.Spec == nil || o.State == "done" || !same(o) {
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
		mb += (m.leftToWrite(o) + 1<<20 - 1) >> 20
		n++
	}
	return mb, n
}

// leftToWrite: the most j's first copy may still write on its new disks, in
// bytes. What the running pass has gone over is on the datastore already
// (and so no longer in its free space): counting the full size until the
// copy ended counted it twice. Where the source's platform says which areas
// were never written (ReadLeft), only the rest can still come. Without a
// running pass it is the full size: the safe side. No copy writes on the
// disks that are to be new and empty. m.mu held.
func (m *Manager) leftToWrite(j *Job) int64 {
	full := diskOf(j.Spec)<<20 - m.emptySize(j)
	p := j.Progress
	if p == nil || j.State != "syncing" || p.TotalSize <= 0 || p.TotalDone < 0 {
		return full
	}
	left := full - p.TotalDone
	// ReadLeft counts the disks after this one by the plan of the pass:
	// of use only when that plan is the whole of the disks.
	if p.ReadLeft > 0 && p.ReadLeft < left && p.TotalSize>>20 >= full>>20-int64(len(j.Spec.DiskMB))<<10 {
		left = p.ReadLeft
	}
	if left < 0 {
		left = 0
	}
	return left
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
		case o.ordered():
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
	// Only what goes to the same datastore counts: machines of one
	// destination can have datastores of their own.
	j.Store = cs.Datastore
	mine := m.storeKey(j)
	j.roomTaken = true
	named := m.storeKey(j) // the same place by the name the platform gave
	j.roomTaken = false
	same := func(o *Job) bool {
		k := m.storeKey(o)
		return o == j || strings.EqualFold(k, mine) || strings.EqualFold(k, named)
	}
	promised, created := m.committedOn(same, j)
	freeDisk := cs.DiskFree - promised<<20
	var freeCPU, freeMem int64
	if cs.Cluster != nil {
		freeCPU, freeMem = cs.VCPUTotal-cs.VCPUUsed, cs.MemTotal-cs.MemUsed
	}
	// Walk the machines in their order: those being created (this one among
	// them) first, then the line. Each takes its share of the room.
	var short string
	jFits, before := true, true
	var aheadCPU, aheadMem, aheadDisk int64
	ahead, aheadHere := 0, 0
	for _, o := range m.planned(j) {
		cpu, mem, disk := int64(o.Spec.CPUs), o.Spec.MemoryMB<<20, diskOf(o.Spec)<<20
		if !same(o) {
			disk = 0 // on another datastore
		}
		cs.PlannedVMs++
		cs.PlannedVCPU += cpu
		cs.PlannedMemory += mem
		cs.PlannedDisk += disk
		if o == j {
			before = false
		} else if before {
			ahead, aheadCPU, aheadMem, aheadDisk = ahead+1, aheadCPU+cpu, aheadMem+mem, aheadDisk+disk
			if disk > 0 {
				aheadHere++
			}
		}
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
		j.RoomWait = nil
		if strings.HasPrefix(j.Detail, roomWaits) {
			j.Detail = ""
		}
		return nil
	}
	w := &RoomWait{AheadVMs: ahead}
	switch short {
	case "datastore space":
		w.Kind, w.Datastore, w.Need, w.Free, w.Ahead = "disk", cs.Datastore, diskOf(j.Spec)<<20, cs.DiskFree, aheadDisk
		w.Reserved, w.ReservedVMs, w.AheadVMs = promised<<20, created, aheadHere
	case "memory":
		w.Kind, w.Need, w.Free, w.Ahead = "memory", j.Spec.MemoryMB<<20, cs.MemTotal-cs.MemUsed, aheadMem
	default:
		w.Kind, w.Need, w.Free, w.Ahead = "cpu", int64(j.Spec.CPUs), cs.VCPUTotal-cs.VCPUUsed, aheadCPU
	}
	j.RoomWait = w
	return errNoRoom{w.text(j.Destination)}
}
