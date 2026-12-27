package manager

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// silentDest is a platform that may stop answering in the middle of a
// creation, with or without having made the VM.
type silentDest struct {
	slowCreate
	lock   sync.Mutex
	silent bool
	made   map[string]int // VM name -> how many of them the platform has
	first  bool           // the first creation is carried out although its answer is lost
	once   bool           // only one creation goes without an answer
	hang   chan struct{}  // the first call named hangAt waits here ("": a creation, after the VM was made)
	hangAt string
	hangs  bool
	refuse bool // the platform does not take the order
	booted int
	slow   bool // the first creation takes longer than it is waited for
	// The look for the VM that shows it, and the one that shows it complete
	// (0: none does).
	shown, whole int
	looked       int
	says         error // what it says of its work on the VM (dest.AskedFinder)
	shows        time.Duration
	odd          error // its answer to the first order, which may be carried out all the same (first)
}

// ShowsWithin: its list of the VMs is that much behind (dest.SlowToShow).
func (d *silentDest) ShowsWithin() time.Duration { return d.shows }

func (d *silentDest) Create(s *dest.VMSpec) (*dest.VM, error) {
	vm := &dest.VM{Name: s.Name, MACs: []string{"fe:fc:fe:00:00:01"}}
	s.Asked(*vm)
	d.lock.Lock()
	defer d.lock.Unlock()
	if d.silent {
		if d.first {
			d.first = false
			d.made[s.Name]++
		}
		d.silent = !d.once
		return vm, fmt.Errorf("no answer to the order: %w", dest.ErrNoAnswer)
	}
	if d.refuse {
		return nil, fmt.Errorf("the platform refused the new VM")
	}
	if err := d.odd; err != nil {
		if d.odd = nil; d.first {
			d.first = false
			d.made[s.Name]++
		}
		return nil, err
	}
	d.made[s.Name]++
	vm.ID = "id-" + s.Name
	if d.slow {
		d.slow = false
		s.Asked(*vm)
		return vm, fmt.Errorf("the platform has not finished the new VM: %w", dest.ErrStillMaking)
	}
	d.wait("")
	return vm, nil
}

// wait holds the first call named at until hang is closed. d.lock held.
func (d *silentDest) wait(at string) {
	if d.hang == nil || d.hangAt != at || d.hangs {
		return
	}
	d.hangs = true
	d.lock.Unlock()
	<-d.hang
	d.lock.Lock()
}

func (d *silentDest) Check(*dest.VMSpec) error {
	d.lock.Lock()
	defer d.lock.Unlock()
	d.wait("check")
	return nil
}

func (d *silentDest) BootImage(*dest.VM, *dest.VMSpec) error {
	d.lock.Lock()
	defer d.lock.Unlock()
	d.wait("boot")
	d.booted++
	return nil
}

func (d *silentDest) FindAsked(asked *dest.VM, disks int) (*dest.VM, bool, error) {
	d.lock.Lock()
	defer d.lock.Unlock()
	d.looked++
	if d.silent {
		return nil, false, fmt.Errorf("no answer to the question: %w", dest.ErrNoAnswer)
	}
	if d.made[asked.Name] == 0 || d.looked < d.shown {
		return nil, false, d.says
	}
	if d.says != nil {
		return &dest.VM{ID: "id-" + asked.Name, Name: asked.Name, MACs: asked.MACs}, false, d.says
	}
	return &dest.VM{ID: "id-" + asked.Name, Name: asked.Name, MACs: asked.MACs}, d.whole > 0 && d.looked >= d.whole && disks == 1, nil
}

func (d *silentDest) set(silent bool) {
	d.lock.Lock()
	defer d.lock.Unlock()
	d.silent = silent
}

// A platform that does not answer fails no machine: the line waits, says
// so, and goes on by itself. The VM whose creation went unanswered is
// looked for before one is asked for again: there is one of each name.
func TestCreationWaitsForASilentPlatform(t *testing.T) {
	show := askedShows
	t.Cleanup(func() { askedShows = show })
	askedShows = 0 // the order is older than that
	d := &silentDest{slowCreate: slowCreate{vcpuFree: 1000}, silent: true, first: true, whole: 1, made: map[string]int{}}
	dest.Register("silent-test", func(map[string]string) (dest.Driver, error) { return d, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "silent-test"}
	m.mu.Unlock()
	js := autoJobs(t, m, "h", 6)
	waitUntil(t, m, "the line waits", func() bool {
		n := 0
		for _, j := range js {
			if j.State != "new" {
				t.Errorf("%s: %s %q", j.ID, j.State, j.Detail)
			}
			if strings.HasSuffix(j.QueueFor, "which does not answer at the moment") && !j.autoRunning {
				n++
			}
		}
		return n >= 4 && js[0].AskedVM != nil && !js[0].autoRunning && !js[1].autoRunning
	})
	m.mu.Lock()
	if !strings.HasPrefix(js[0].Detail, "waits until the platform answers (h)") || !strings.Contains(js[0].Detail, "Nothing has failed") {
		t.Errorf("the reason: %q", js[0].Detail)
	}
	cp := m.creates[m.createKey(js[0])]
	if cp.limit != 1 || time.Until(cp.silentUntil) <= 0 {
		t.Errorf("the line's pace while nobody answers: %+v", cp)
	}
	m.mu.Unlock()

	d.set(false)
	m.mu.Lock()
	cp.silentUntil = time.Time{} // the minute is over
	m.autoStartTick()
	m.mu.Unlock()
	waitUntil(t, m, "all created", func() bool {
		for _, j := range js {
			if j.State == "failed" {
				t.Errorf("%s: %q", j.ID, j.Detail)
				return true
			}
			if j.State != "provisioned" || j.AskedVM != nil || j.QueueFor != "" {
				return false
			}
		}
		return true
	})
	d.lock.Lock()
	defer d.lock.Unlock()
	if len(d.made) != 6 {
		t.Fatalf("made: %v", d.made)
	}
	for name, n := range d.made {
		if n != 1 {
			t.Fatalf("%d VMs named %s", n, name)
		}
	}
}

// SCP answered an order for a new VM not at all, said for minutes that it has no
// such VM, and then had it (2026-12-25): no second one is asked for meanwhile, the
// other machines in the line get theirs, and the VM is used once it is there. A
// person who creates such a machine by hand has it looked for as long.
func TestAPlatformThatShowsAVMLate(t *testing.T) {
	show, look, away := askedShows, askedLook, createAway
	t.Cleanup(func() { askedShows, askedLook, createAway = show, look, away })
	askedShows, askedLook, createAway = 0, time.Millisecond, time.Millisecond
	d := &silentDest{slowCreate: slowCreate{vcpuFree: 1000}, silent: true, first: true, once: true, shown: 1 << 30, whole: 1, shows: time.Hour, made: map[string]int{}}
	dest.Register("late-test", func(map[string]string) (dest.Driver, error) { return d, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "late-test"}
	m.mu.Unlock()
	js := autoJobs(t, m, "h", 3)
	var lost *Job
	waitUntil(t, m, "the others have their VMs", func() bool {
		m.autoStartTick()
		made := 0
		for _, j := range js {
			if j.State == "provisioned" {
				made++
			} else if strings.HasPrefix(j.Detail, "waits until the platform shows the new VM it was asked for at ") {
				lost = j
			}
		}
		return made == 2 && lost != nil
	})
	m.mu.Lock()
	if lost.State != "new" || lost.AskedVM == nil || lost.VM != nil || !strings.Contains(lost.Detail, "Nothing has failed") {
		t.Errorf("the one that waits: %s %q %+v", lost.State, lost.Detail, lost.AskedVM)
	}
	if r := m.jobRow(lost, m.rowContext()); strings.Contains(r.Cause, "full") || r.Group == "problem" {
		t.Errorf("in the list: %s, %q", r.Group, r.Cause)
	}
	m.mu.Unlock()
	d.lock.Lock()
	d.shown = 0
	d.lock.Unlock()
	waitUntil(t, m, "the VM is there and used", func() bool { m.autoStartTick(); return lost.State == "provisioned" })
	m.mu.Lock()
	defer m.mu.Unlock()
	if lost.VM == nil || lost.VM.ID != "id-"+lost.Spec.Name {
		t.Errorf("its VM: %+v", lost.VM)
	}
	for name, n := range d.made {
		if n != 1 {
			t.Errorf("%d VMs named %s", n, name)
		}
	}
}

// A manager that ends in the middle of a creation finds the VM after its
// restart and uses it, also when the platform still makes it and shows it, or
// all of it, only a little later. One that stays incomplete, or that was made
// where the machine does not go any more, is left for a person.
func TestCreationInterruptedByARestart(t *testing.T) {
	show, look, made := askedShows, askedLook, askedMade
	t.Cleanup(func() { askedShows, askedLook, askedMade = show, look, made })
	askedShows, askedLook = time.Hour, time.Millisecond
	for _, c := range []struct {
		name         string
		shown, whole int
		moved, used  bool
	}{
		{"complete", 0, 1, false, true},
		{"shown late", 3, 3, false, true},
		{"complete late", 1, 3, false, true},
		{"incomplete", 1, 0, false, false},
		{"moved", 1, 1, true, false},
	} {
		d := &silentDest{slowCreate: slowCreate{vcpuFree: 1000}, shown: c.shown, whole: c.whole, made: map[string]int{}, hang: make(chan struct{})}
		name := "restart-test-" + c.name
		dest.Register(name, func(map[string]string) (dest.Driver, error) { return d, nil })
		dir := t.TempDir()
		m, _ := collectorManager(t, dir)
		m.mu.Lock()
		m.Dests["h"] = &Destination{Name: "h", Driver: name}
		m.mu.Unlock()
		j := autoJobs(t, m, "h", 1)[0]
		waitUntil(t, m, "the VM made and not yet said", func() bool {
			d.lock.Lock()
			defer d.lock.Unlock()
			return len(d.made) == 1
		})
		m.Close()

		if askedMade = time.Hour; c.whole == 0 {
			askedMade = 0
		}
		m2, _ := collectorManager(t, dir)
		m2.mu.Lock()
		again := m2.Jobs[j.ID]
		if again == nil || again.State != "new" || again.VM != nil || again.AskedVM == nil || len(again.AskedVM.MACs) != 1 {
			m2.mu.Unlock()
			t.Fatalf("%s: after the restart: %+v", c.name, again)
		}
		if c.moved {
			again.Target = &Target{Destination: "h", Datastore: "DS2"}
		}
		m2.mu.Unlock()
		waitUntil(t, m2, "taken up again", func() bool {
			m2.autoStartTick()
			return again.State != "new"
		})
		m2.mu.Lock()
		switch {
		case c.used && (again.State != "provisioned" || again.VM == nil || again.VM.ID == ""):
			t.Errorf("%s: %s %q %+v", c.name, again.State, again.Detail, again.VM)
		case !c.used && (again.State != "failed" || again.HalfMadeVM == "" || !strings.Contains(again.Detail, "may have kept a half-made VM")):
			t.Errorf("%s: %s %q half-made %q", c.name, again.State, again.Detail, again.HalfMadeVM)
		}
		m2.mu.Unlock()
		d.lock.Lock()
		if len(d.made) != 1 || d.made[again.Spec.Name] != 1 {
			t.Errorf("%s: VMs made: %v", c.name, d.made)
		}
		d.lock.Unlock()
		close(d.hang)
		m2.Close()
	}
}

// The platform has not finished the new VM within the time for it (large disks): the
// machine fails and says so, and nobody is told to delete a half-made VM. Created
// again, that VM is used once it is complete, and there is only one.
func TestACreationThatThePlatformHasNotFinished(t *testing.T) {
	d := &silentDest{slowCreate: slowCreate{vcpuFree: 1000}, slow: true, whole: 1, made: map[string]int{}}
	dest.Register("not-finished-test", func(map[string]string) (dest.Driver, error) { return d, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "not-finished-test"}
	m.mu.Unlock()
	j := autoJobs(t, m, "h", 1)[0]
	waitUntil(t, m, "the creation has ended", func() bool { return j.State == "failed" && !j.autoRunning })
	m.mu.Lock()
	if j.AskedVM == nil || j.AskedVM.ID == "" || j.HalfMadeVM != "" || strings.Contains(j.Detail, halfMark) || !strings.Contains(j.Detail, "has not finished the new VM") {
		t.Errorf("asked for: %+v, half-made %q: %s", j.AskedVM, j.HalfMadeVM, j.Detail)
	}
	m.mu.Unlock()
	if err := m.Action(j.ID, "provision", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if d.lock.Lock(); j.State != "provisioned" || j.VM == nil || j.VM.ID != "id-"+j.Spec.Name || j.AskedVM != nil || d.made[j.Spec.Name] != 1 {
		t.Errorf("created again: %s %q %+v, VMs made: %v", j.State, j.Detail, j.VM, d.made)
	}
	d.lock.Unlock()
}

// A person removes a machine while the platform still makes its new VM. What is
// there goes with the machine; nobody waits until it is complete.
func TestRemovalWhileItsVMIsMade(t *testing.T) {
	look, made := askedLook, askedMade
	t.Cleanup(func() { askedLook, askedMade = look, made })
	askedLook, askedMade = 10*time.Millisecond, 3*time.Second
	d := &silentDest{slowCreate: slowCreate{vcpuFree: 1000}, silent: true, first: true, made: map[string]int{}}
	dest.Register("removal-test", func(map[string]string) (dest.Driver, error) { return d, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "removal-test"}
	m.mu.Unlock()
	j := autoJobs(t, m, "h", 1)[0]
	waitUntil(t, m, "a creation without an answer", func() bool { return j.AskedVM != nil && j.busy == "" && !j.autoRunning })
	d.set(false)
	began := time.Now()
	err := m.Action(j.ID, "delete", "with-vm")
	if took := time.Since(began); took >= askedMade || err == nil || !strings.Contains(err.Error(), "delete VM id-") {
		t.Fatalf("after %s: %v", took, err)
	}
	// It was not removed: nothing has changed, and no second VM is made beside it.
	waitUntil(t, m, "looked for again", func() bool {
		if strings.Contains(j.Detail, "waits until the platform has finished the new VM") && !j.autoRunning {
			return true
		}
		m.createPaceOf(m.createKey(j)).silentUntil = time.Time{}
		m.autoStartTick()
		return false
	})
	d.lock.Lock()
	defer d.lock.Unlock()
	if j.State != "new" || j.AskedVM == nil || j.HalfMadeVM != "" || d.made[j.Spec.Name] != 1 {
		t.Errorf("%s, asked for %+v, half-made %q; VMs made: %v", j.State, j.AskedVM, j.HalfMadeVM, d.made)
	}
	for _, e := range m.tr.Recent(200) {
		if strings.Contains(e.Msg, "does not show it yet") {
			t.Errorf("said of a VM that was found: %q", e.Msg)
		}
	}
}

// A machine is removed with its new VM while the platform does not show that VM yet:
// it is removed, and the record says that the VM may still come, and where.
func TestRemovalBeforeThePlatformShowsTheVM(t *testing.T) {
	d := &silentDest{slowCreate: slowCreate{vcpuFree: 1000}, silent: true, first: true, shown: 5, whole: 5, shows: time.Hour, made: map[string]int{}}
	dest.Register("removed-early-test", func(map[string]string) (dest.Driver, error) { return d, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "removed-early-test"}
	m.mu.Unlock()
	j := autoJobs(t, m, "h", 1)[0]
	waitUntil(t, m, "a creation without an answer", func() bool { return j.AskedVM != nil && j.busy == "" && !j.autoRunning })
	d.lock.Lock()
	d.silent, d.looked = false, 0
	d.lock.Unlock()
	if err := m.Action(j.ID, "delete", "with-vm"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	l := ""
	for _, e := range m.tr.Recent(200) {
		l += e.Msg + "\n"
	}
	if m.Jobs[j.ID] != nil || !strings.Contains(l, fmt.Sprintf("was asked for its new VM %q at ", j.Spec.Name)) || !strings.Contains(l, "does not show it yet: when it comes, delete it there (destination h)") {
		t.Errorf("still listed: %v; the record:\n%s", m.Jobs[j.ID] != nil, l)
	}
}

// The platform answers the order for a new VM with an error of its own and does not
// show the VM: the machine has failed. SCP was seen carrying out such orders, so
// ordered again the VM is looked for once more, and used when it is there. When it
// is not, a new one is made at once.
func TestAnOrderThatEndedInAnErrorOfThePlatformsOwn(t *testing.T) {
	for _, made := range []bool{true, false} {
		t.Run(fmt.Sprintf("carried out %v", made), func(t *testing.T) {
			d := &silentDest{slowCreate: slowCreate{vcpuFree: 1000}, first: made, whole: 1, shows: time.Hour, made: map[string]int{},
				odd: fmt.Errorf("an error of its own, and the VM is not shown: %w", dest.ErrNotShown)}
			dest.Register(t.Name(), func(map[string]string) (dest.Driver, error) { return d, nil })
			m, _ := collectorManager(t, t.TempDir())
			m.mu.Lock()
			m.Dests["h"] = &Destination{Name: "h", Driver: t.Name()}
			m.mu.Unlock()
			j := autoJobs(t, m, "h", 1)[0]
			waitUntil(t, m, "the creation has ended", func() bool { return j.State == "failed" && !j.autoRunning })
			if err := m.Action(j.ID, "provision", ""); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			d.lock.Lock()
			defer d.lock.Unlock()
			if j.State != "provisioned" || j.AskedVM != nil || d.made[j.Spec.Name] != 1 {
				t.Errorf("%s %q, asked for %+v, VMs made: %v", j.State, j.Detail, j.AskedVM, d.made)
			}
		})
	}
}

// savedJob is a machine that was saved without "start": a person orders its new
// VM.
func savedJob(t *testing.T, m *Manager, destName string) *Job {
	t.Helper()
	m.mu.Lock()
	m.Nodes["saved"] = &Node{ID: "saved", Kind: "agent", Name: "saved", LastSeen: time.Now(), wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Hostname: "saved", Platform: "vmware", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 1, MemoryMB: 1024,
			Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "saved", Destination: destName})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// The creation that a person ordered (not "Save and start") goes on by itself
// after a restart of the manager, wherever that cut it: there is one new VM, it
// is started, the lists say meanwhile that it is being created, and a second
// order is no error. Nobody asked for a copy, so none starts. The lab,
// 2026-12-25: a creation of 9 TB, cut after a minute, was forgotten.
func TestAnOrderedCreationGoesOnAfterARestart(t *testing.T) {
	look := askedLook
	t.Cleanup(func() { askedLook = look })
	askedLook = time.Millisecond
	for _, c := range []struct {
		name, at string
		failed   bool // a first order had failed
		old      bool // the manager that ended did not write down that it was ordered
		auto     bool // "Save and start"
	}{
		{"in the check", "check", false, false, false},
		{"in the creation", "", false, false, false},
		{"in the creation, ordered again", "", true, false, false},
		{"before the first start", "boot", false, false, false},
		{"before the first start, of an older manager", "boot", false, true, false},
		{"before the first start, Save and start", "boot", false, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &silentDest{slowCreate: slowCreate{vcpuFree: 1000}, whole: 1, made: map[string]int{}, refuse: c.failed}
			driver := "ordered-test-" + c.name
			dest.Register(driver, func(map[string]string) (dest.Driver, error) { return d, nil })
			dir := t.TempDir()
			m, srv := collectorManager(t, dir)
			m.mu.Lock()
			m.Dests["h"] = &Destination{Name: "h", Driver: driver}
			m.mu.Unlock()
			var j *Job
			if !c.auto {
				j = savedJob(t, m, "h")
			}
			if c.failed {
				if err := m.Action(j.ID, "provision", ""); err == nil || j.State != "failed" {
					t.Fatalf("the first order: %v, %s", err, j.State)
				}
			}
			hang := make(chan struct{})
			d.lock.Lock()
			d.refuse, d.hang, d.hangAt = false, hang, c.at
			d.lock.Unlock()
			if c.auto {
				j = autoJobs(t, m, "h", 1)[0]
			} else {
				go m.Action(j.ID, "provision", "")
			}
			waitUntil(t, m, "the middle of the creation", func() bool {
				d.lock.Lock()
				defer d.lock.Unlock()
				return d.hangs
			})
			being := func(m *Manager, when string) {
				t.Helper()
				m.mu.Lock()
				status := m.jobRow(m.Jobs[j.ID], m.rowContext()).Status
				m.mu.Unlock()
				if status != "vm-starting" {
					t.Errorf("%s: the list says %q", when, status)
				}
			}
			being(m, "while it runs")
			if code, b := callAs(t, srv.URL+"/api/jobs/"+j.ID+"/provision", "POST", m.Admin, ""); code != 200 || !strings.Contains(b, `"creating":true`) {
				t.Errorf("a second order while it runs: %d %s", code, b)
			}
			if c.old {
				m.mu.Lock()
				j.Creating = nil
				m.save()
				m.mu.Unlock()
			}
			m.Close()
			defer close(hang)

			m2, _ := collectorManager(t, dir)
			if !c.old {
				being(m2, "after the restart")
			}
			again := m2.Jobs[j.ID]
			if c.old {
				if err := m2.Action(j.ID, "provision", ""); err != nil { // ordered again by hand
					t.Fatal(err)
				}
			}
			waitUntil(t, m2, "gone on by itself", func() bool {
				m2.autoStartTick()
				return again.State == "provisioned" && !again.autoRunning
			})
			m2.mu.Lock()
			defer m2.mu.Unlock()
			d.lock.Lock()
			defer d.lock.Unlock()
			if again.VM == nil || again.AskedVM != nil || again.Creating != nil || again.AutoStart != c.auto || len(d.made) != 1 || d.made[again.Spec.Name] != 1 || d.booted == 0 {
				t.Errorf("%+v, asked for %+v, copies by itself %v; VMs made: %v, started %d", again.VM, again.AskedVM, again.AutoStart, d.made, d.booted)
			}
		})
	}
}

// An order that the platform does not answer, or has no room for, stands: the VM
// is created by itself later, as the words say, and there is one.
func TestAnOrderedCreationThatHasToWaitGoesOn(t *testing.T) {
	for _, c := range []struct {
		name, words string
		silent      bool
	}{
		{"no answer", silentWaits, true},
		{"no room", roomWaits, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &silentDest{silent: c.silent, first: true, whole: 1, made: map[string]int{}}
			if c.silent {
				d.vcpuFree = 1000
			}
			driver := "waits-test-" + c.name
			dest.Register(driver, func(map[string]string) (dest.Driver, error) { return d, nil })
			m, _ := collectorManager(t, t.TempDir())
			m.mu.Lock()
			m.Dests["h"] = &Destination{Name: "h", Driver: driver}
			m.mu.Unlock()
			j := savedJob(t, m, "h")
			if err := m.Action(j.ID, "provision", ""); err != nil {
				t.Fatalf("the order stands, and that is no error: %v", err)
			}
			m.mu.Lock()
			if s := m.jobRow(j, m.rowContext()).Status; j.State != "new" || s != "vm-starting" || !strings.HasPrefix(j.Detail, c.words) || !strings.Contains(j.Detail, "by itself") {
				t.Errorf("%s, the list says %q: %s", j.State, s, j.Detail)
			}
			m.mu.Unlock()
			d.mu.Lock()
			d.vcpuFree = 1000
			d.mu.Unlock()
			d.set(false)
			waitUntil(t, m, "created by itself", func() bool {
				j.capHeldUntil = time.Time{}
				m.createPaceOf(m.createKey(j)).silentUntil = time.Time{}
				m.autoStartTick()
				return j.State == "provisioned" && !j.autoRunning
			})
			d.lock.Lock()
			defer d.lock.Unlock()
			if d.made[j.Spec.Name] != 1 {
				t.Errorf("VMs made: %v", d.made)
			}
		})
	}
}

// "Start" of a machine whose creation left a half-made VM makes no second VM
// beside it, as "create the VM" does not.
func TestStartMakesNoSecondVMBesideAHalfMadeOne(t *testing.T) {
	dest.Register("half-start-test", func(map[string]string) (dest.Driver, error) { return halfDriver{}, nil })
	halfState.fail, halfState.creates, halfState.deleted, halfState.name = true, 0, 0, ""
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "half-start-test"}
	m.mu.Unlock()
	j := savedJob(t, m, "h")
	if err := m.Action(j.ID, "provision", ""); err == nil {
		t.Fatal("the creation should fail")
	}
	halfState.fail = false
	if err := m.Action(j.ID, "start", ""); err == nil || !strings.Contains(err.Error(), "Delete it first") {
		t.Errorf("start: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "failed" || j.HalfMadeVM == "" || halfState.creates != 1 {
		t.Errorf("%s, half-made %q, asked for %d times", j.State, j.HalfMadeVM, halfState.creates)
	}
}

// The platform is still making the VM whose creation a restart cut. The machine
// waits and says how far it is; it is not busy meanwhile and holds up no other. It is
// waited for as long as the platform gets further, then a person looks at it, and an
// order given again waits again. The platform's word that it failed ends it, in the
// usual words.
func TestACutCreationThatThePlatformIsStillAt(t *testing.T) {
	look, made, away := askedLook, askedMade, createAway
	t.Cleanup(func() { askedLook, askedMade, createAway = look, made, away })
	askedLook, askedMade, createAway = time.Millisecond, time.Hour, time.Millisecond
	at := func(p int) error { return fmt.Errorf("its task is at %d %%%w", p, still{}) }
	d := &silentDest{slowCreate: slowCreate{vcpuFree: 1000}, made: map[string]int{}, says: at(40)}
	dest.Register("still-at-it-test", func(map[string]string) (dest.Driver, error) { return d, nil })
	m, _ := collectorManager(t, t.TempDir())
	j := func() *Job {
		m.mu.Lock()
		m.Dests["h"] = &Destination{Name: "h", Driver: "still-at-it-test"}
		m.mu.Unlock()
		j := savedJob(t, m, "h")
		m.mu.Lock()
		defer m.mu.Unlock()
		d.made[j.Spec.Name] = 1
		then := time.Now().Add(-3 * time.Hour) // what counts is when it last got further
		j.Creating = &then
		j.AskedVM = &AskedVM{VM: dest.VM{Name: j.Spec.Name, ID: "id-" + j.Spec.Name}, At: then, Destination: "h", Spec: specCopy(j.Spec), Made: *m.madeWith(j)}
		return j
	}()
	set := func(says error, may time.Duration) {
		m.mu.Lock()
		askedMade = may
		m.mu.Unlock()
		d.lock.Lock()
		d.says = says
		d.lock.Unlock()
	}
	comes := func(what, detail, state string) {
		t.Helper()
		waitUntil(t, m, what, func() bool {
			if strings.Contains(j.Detail, detail) && j.State == state && !j.autoRunning {
				return true
			}
			m.autoStartTick()
			return false
		})
	}
	comes("the first look", "waits until the platform has finished the new VM it was asked for at ", "new")
	comes("how far it is", "its task is at 40 %", "new")
	others := autoJobs(t, m, "h", 3)
	set(at(55), time.Hour)
	comes("further", "its task is at 55 %", "new")
	waitUntil(t, m, "the others have their VMs", func() bool {
		m.autoStartTick()
		for _, o := range others {
			if o.State != "provisioned" {
				return false
			}
		}
		return true
	})
	m.mu.Lock()
	if n := strings.Count(strings.Join(j.Log, "\n"), "the manager was restarted while the new VM was being created, which goes on"); n != 1 {
		t.Errorf("said %d times:\n%s", n, strings.Join(j.Log, "\n"))
	}
	m.mu.Unlock()

	set(at(55), 0)
	comes("no further for too long", "has not finished the new VM: its task is at 55 %, and no further for 0 minutes", "failed")
	if j.AskedVM == nil || j.HalfMadeVM != "" || j.Creating != nil {
		t.Errorf("asked for %+v, half-made %q, ordered %v", j.AskedVM, j.HalfMadeVM, j.Creating)
	}
	set(at(55), time.Hour)
	if err := m.Action(j.ID, "provision", ""); err != nil {
		t.Errorf("ordered again: %v", err)
	}
	comes("waited for again", "its task is at 55 %", "new")

	for _, kept := range []bool{true, false} {
		if !kept {
			m.mu.Lock()
			j.State, j.HalfMadeVM, j.Creating = "new", "", &j.Created
			j.AskedVM = &AskedVM{VM: dest.VM{Name: j.Spec.Name, ID: "id-" + j.Spec.Name}, At: time.Now(), Destination: "h", Spec: specCopy(j.Spec), Made: *m.madeWith(j)}
			m.mu.Unlock()
			d.lock.Lock()
			d.made[j.Spec.Name] = 0
			d.lock.Unlock()
		}
		set(fmt.Errorf("the datastore is full%w", failed{}), time.Hour)
		comes("the platform's no", "the new VM could not be created: the datastore is full", "failed")
		if (j.HalfMadeVM != "") != kept || strings.Contains(j.Detail, halfMark) != kept || j.AskedVM != nil || j.Creating != nil {
			t.Errorf("a part of it kept: %v; half-made %q, asked for %+v: %s", kept, j.HalfMadeVM, j.AskedVM, j.Detail)
		}
	}
	d.lock.Lock()
	defer d.lock.Unlock()
	if d.made[j.Spec.Name] != 0 {
		t.Errorf("a second VM was made: %v", d.made)
	}
}

// still, failed: the words of dest.ErrStillMaking and dest.ErrNotMade left out, as
// the drivers do.
type still struct{}

func (still) Error() string        { return "" }
func (still) Is(target error) bool { return target == dest.ErrStillMaking }

type failed struct{}

func (failed) Error() string        { return "" }
func (failed) Is(target error) bool { return target == dest.ErrNotMade }

// The new VM was made and never started, and somebody deleted it on the platform:
// ordered again, a new one is made. One that has reported in stays the only one.
func TestCreateAgainAfterTheNewVMWasDeleted(t *testing.T) {
	d := &silentDest{slowCreate: slowCreate{vcpuFree: 1000}, whole: 1, made: map[string]int{}}
	dest.Register("deleted-test", func(map[string]string) (dest.Driver, error) { return d, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "deleted-test"}
	m.mu.Unlock()
	j := savedJob(t, m, "h")
	m.mu.Lock()
	j.State, j.FailedStep, j.VM = "failed", "provision.power-on", &dest.VM{ID: "id-gone", Name: "gone"}
	m.mu.Unlock()
	if err := m.Action(j.ID, "provision", ""); err != nil {
		t.Fatal(err)
	}
	if j.State != "provisioned" || j.VM == nil || j.VM.ID != "id-"+j.Spec.Name || d.made[j.Spec.Name] != 1 {
		t.Fatalf("%s %+v, VMs made: %v", j.State, j.VM, d.made)
	}
	m.mu.Lock()
	j.State, j.Receiver = "failed", "r1"
	m.mu.Unlock()
	if err := m.Action(j.ID, "provision", ""); err == nil || !strings.Contains(err.Error(), "has its new VM already") || d.made[j.Spec.Name] != 1 {
		t.Errorf("beside a VM that has reported in: %v, VMs made: %v", err, d.made)
	}
}
