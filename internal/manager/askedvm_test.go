package manager

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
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
	hang   chan struct{}  // a creation waits here after the VM was made
	slow   bool           // the first creation takes longer than it is waited for
	// The look for the VM that shows it, and the one that shows it complete
	// (0: none does).
	shown, whole int
	looked       int
}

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
	d.made[s.Name]++
	vm.ID = "id-" + s.Name
	if d.slow {
		d.slow = false
		s.Asked(*vm)
		return vm, fmt.Errorf("the platform has not finished the new VM: %w", dest.ErrStillMaking)
	}
	if d.hang != nil {
		d.lock.Unlock()
		<-d.hang
		d.lock.Lock()
	}
	return vm, nil
}

func (d *silentDest) FindAsked(asked *dest.VM, disks int) (*dest.VM, bool, error) {
	d.lock.Lock()
	defer d.lock.Unlock()
	d.looked++
	if d.silent {
		return nil, false, fmt.Errorf("no answer to the question: %w", dest.ErrNoAnswer)
	}
	if d.made[asked.Name] == 0 || d.looked < d.shown {
		return nil, false, nil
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

// slowToShow is a platform that shows a VM long after it was asked for.
type slowToShow struct{ *silentDest }

func (slowToShow) ShowsWithin() time.Duration { return time.Hour }

// SCP answered an order for a new VM not at all, said for minutes that it has no
// such VM, and then had it (2026-12-25): no second one is asked for meanwhile, the
// other machines in the line get theirs, and the VM is used once it is there. A
// person who creates such a machine by hand has it looked for as long.
func TestAPlatformThatShowsAVMLate(t *testing.T) {
	show, look, away := askedShows, askedLook, createAway
	t.Cleanup(func() { askedShows, askedLook, createAway = show, look, away })
	askedShows, askedLook, createAway = 0, time.Millisecond, time.Millisecond
	d := &silentDest{slowCreate: slowCreate{vcpuFree: 1000}, silent: true, first: true, once: true, shown: 1 << 30, whole: 1, made: map[string]int{}}
	dest.Register("late-test", func(map[string]string) (dest.Driver, error) { return slowToShow{d}, nil })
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
		m2.autoStartTick()
		m2.mu.Unlock()
		waitUntil(t, m2, "taken up again", func() bool { return again.State != "new" })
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
}
