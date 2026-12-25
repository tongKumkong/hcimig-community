package manager

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// lookDriver: a destination that says whether its VM runs.
type lookDriver struct {
	*groupDriver
	onStart func()
	power   func() (string, error)
}

func (d *lookDriver) Start(vm *dest.VM) error {
	if d.onStart != nil {
		d.onStart()
	}
	return d.groupDriver.Start(vm)
}
func (d *lookDriver) Power(*dest.VM) (string, error) { return d.power() }

// The manager stops between the order to start the new VM and the note that
// it runs. The order is on disk before it is given; when the manager comes
// back it asks the platform before it does anything to a source that was
// shut down for this cutover: never both machines on the network.
func TestManagerStopsWhileTheNewVMStarts(t *testing.T) {
	old, takes := startLookEvery, startTakes
	startLookEvery = time.Millisecond
	defer func() { startLookEvery, startTakes = old, takes }()
	for _, c := range []struct {
		name  string
		takes time.Duration // how long a start may take
		power func() (string, error)
		state string
		asked int // orders to start the source again
		say   string
	}{
		{"it runs", time.Hour, func() (string, error) { return "running", nil }, "done", 0, "The cutover is complete"},
		{"it is off", 0, func() (string, error) { return "stopped", nil }, "failed", 1, "it was not started"},
		{"it is off so far", time.Hour, func() (string, error) { return "stopped", nil }, "failed", 0, "may still be starting it"},
		{"the platform does not answer", 0, func() (string, error) { return "", errors.New("no route to host") }, "failed", 0, "no route to host"},
		{"in between", 0, func() (string, error) { return "starting", nil }, "failed", 0, `"starting"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			startTakes = c.takes
			f := newGroupFix(t)
			drv := &lookDriver{groupDriver: f.drv, power: c.power}
			dest.Register("group-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
			j := f.add("db", "", 0, "shutdown", "vmware", "esx-1")
			data := filepath.Join(f.dir, "data")
			onDisk := ""
			drv.onStart = func() {
				b, _ := os.ReadFile(filepath.Join(data, "state", "jobs", "db.json"))
				onDisk = string(b)
			}
			f.with(func(m *Manager) {
				j.State, j.SrcOffFirst = "cutover", true
				j.Passes = append(j.Passes, Pass{OK: true, Final: true, Finalized: true})
				st := m.starterFor(j)
				if err := m.startDestination(j, st, false); err != nil {
					t.Fatal(err)
				}
				if j.StartOrdered != nil {
					t.Fatal("the platform answered and the order still counts as open")
				}
			})
			if !strings.Contains(onDisk, `"start_ordered"`) {
				t.Fatalf("the order to start was not on disk when it was given:\n%s", onDisk)
			}
			// What a stop at that moment leaves.
			f.with(func(m *Manager) {
				now := time.Now().UTC()
				j.State, j.StartOrdered, j.SrcOffFirst, j.Check = "cutover", &now, true, nil
				m.save()
			})
			f.m.Flush()
			f.m.Close()
			liveManagers.Delete(data)
			m, err := New(Config{DataDir: data, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: filepath.Join(f.dir, "dist"), LogOut: io.Discard})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			count := func() (n int) {
				for _, q := range m.Nodes["s-db"].queue {
					if q.Cmd == "start-source" {
						n++
					}
				}
				return n
			}
			// under runs fn with the lock, and lets it go also when fn fails.
			under := func(fn func()) { m.mu.Lock(); defer m.mu.Unlock(); fn() }
			under(func() {
				j = m.Jobs["db"]
				m.Nodes["s-db"].LastSeen = time.Now()
				if !startUnknown(j) || !strings.Contains(j.Detail, "the platform is asked whether it runs") {
					t.Fatalf("after the restart: %s %q", j.State, j.Detail)
				}
				// Before any answer: the source is left alone, and nothing else is started.
				m.srcBackOnTick()
				if count() != 0 || !j.SrcOffFirst {
					t.Fatal("the source was started before anybody knew whether the new VM runs")
				}
			})
			for _, a := range []string{"boot", "cutover", "sync", "delete"} {
				if err := m.Action("db", a, ""); err == nil || !strings.Contains(err.Error(), "the platform is asked") {
					t.Fatalf("%s before the answer: %v", a, err)
				}
			}
			ok := false
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && !ok; time.Sleep(2 * time.Millisecond) {
				under(func() {
					m.startLookTick()
					m.srcBackOnTick()
					ok = j.State == c.state && count() == c.asked && strings.Contains(strings.Join(j.Log, "\n"), c.say)
				})
			}
			under(func() {
				if !ok {
					t.Fatalf("state %s, source asked to start %d times, %q\n%s", j.State, count(), j.Detail, strings.Join(j.Log, "\n"))
				}
			})
			// The last look may not be over: it reads startTakes, which the next case sets.
			for asking := true; asking; time.Sleep(time.Millisecond) {
				under(func() { asking = j.startAsking })
			}
		})
	}
}

// The manager stops while the new VM starts, and the platform says later that
// it is off. Where hcimig cannot put the source back (an agent shut its own
// machine down), or an application group starts its new VMs in order, nothing
// is given up by itself: the new VM is started with one click, and the group
// goes on after it.
func TestAStartThatWasLostWaitsForAPerson(t *testing.T) {
	every, takes := startLookEvery, startTakes
	startLookEvery, startTakes = time.Millisecond, 0
	defer func() { startLookEvery, startTakes = every, takes }()
	for _, c := range []struct{ name, group, platform, after string }{
		{"an agent shut its machine down", "", "linux", "shutdown"},
		{"an agent took its machine off the network", "", "linux", "disconnect"},
		{"the source is left alone", "", "vmware", "keep"},
		{"an application group", "shop", "vmware", "shutdown"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newGroupFix(t)
			stopped, off := filepath.Join(t.TempDir(), "data"), true
			drv := &lookDriver{groupDriver: f.drv, power: func() (string, error) { return map[bool]string{true: "stopped", false: "running"}[off], nil }}
			drv.onStart = func() {
				if _, err := os.Stat(stopped); err != nil {
					copyTree(t, filepath.Join(f.dir, "data"), stopped)
				}
			}
			dest.Register("group-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
			j := f.add("db", c.group, 1, c.after, c.platform, "esx-1")
			looks := func(m *Manager) { // its platform says that it is off
				src := m.Nodes["s-db"]
				t.Cleanup(fakeLookReader(m, src, func() *SourceLook { return &SourceLook{State: "poweredOff"} }))
			}
			if c.platform == "vmware" {
				f.with(func(m *Manager) {
					src := m.Nodes["s-db"]
					src.VMRef, src.Knows = "vm-7", []string{KnowsSourceLook}
				})
				looks(f.m)
			}
			if c.group == "" {
				if err := f.m.Action("db", "cutover", ""); err != nil {
					t.Fatal(err)
				}
			} else {
				f.add("web", c.group, 2, "keep", "vmware", "esx-1")
				if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
					t.Fatalf("%d %v", code, out)
				}
				f.until("the final copy of db runs", func(*Manager) bool { return j.State == "cutover" })
			}
			f.with(func(m *Manager) {
				// Its source goes off as it was told.
				if c.platform == "vmware" && c.after == "shutdown" {
					j.SrcOffFirst, j.SrcOffFinal, j.SrcOffOrder = true, "off", nil
				}
			})
			go func() {
				for end := time.Now().Add(5 * time.Second); c.platform == "linux" && time.Now().Before(end); time.Sleep(time.Millisecond) {
					told := false
					f.with(func(m *Manager) {
						if told = j.srcOffWaiting; told {
							m.sourceSaid(j, true, 0)
						}
					})
					if told {
						return
					}
				}
			}()
			f.finish("db", "")
			if c.group != "" {
				f.until("the final copy of web runs", func(m *Manager) bool { return m.Jobs["web"].State == "cutover" })
				f.finish("web", "")
			}
			for end := time.Now().Add(5 * time.Second); len(f.drv.did("start")) == 0 && time.Now().Before(end); time.Sleep(time.Millisecond) {
				f.tick()
			}
			if len(f.drv.did("start")) == 0 {
				t.Fatalf("the new VM never started: %s %q", j.State, j.Detail)
			}
			f.m.Close()
			m, err := New(Config{DataDir: stopped, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: filepath.Join(f.dir, "dist"), LogOut: io.Discard})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(m.Close)
			f.m = m
			n := len(f.drv.did("start"))
			f.with(func(*Manager) {
				if j = m.Jobs["db"]; !startUnknown(j) {
					t.Fatalf("after the restart: %s %q", j.State, j.Detail)
				}
				m.upSince, m.Nodes["s-db"].LastSeen = time.Now().Add(-time.Hour), time.Now()
			})
			if c.platform == "vmware" {
				looks(m)
			}
			f.until("the platform has said that the new VM is off", func(*Manager) bool {
				m.Nodes["s-db"].LastSeen = time.Now()
				m.startLookTick()
				m.srcBackOnTick()
				return j.StartOrdered == nil && j.busy == ""
			})
			if c.group != "" {
				f.until("the group asks", func(*Manager) bool { h := m.AppGroups["shop"].Cut.Hold; return h != nil && h.Job == "db" })
			}
			f.with(func(*Manager) {
				if !cutoverHeld(j) || len(f.cmds("db", "start-source")) != 0 || len(f.drv.did("reimage")) != 0 {
					t.Errorf("nobody can start the new VM any more: %s %q; the source is told to start %d times, the new VM went back to the image %d times", j.State, j.Detail, len(f.cmds("db", "start-source")), len(f.drv.did("reimage")))
				}
			})
			if c.group == "" {
				err = m.Action("db", "boot", "")
			} else {
				m.mu.Lock()
				err = m.groupRetry(m.AppGroups["shop"], "a person")
				m.mu.Unlock()
			}
			off = false
			if err != nil || len(f.drv.did("start")) != n+1 {
				t.Fatalf("one click does not start it: %v", err)
			}
			if c.group != "" {
				f.until("the group goes on", func(*Manager) bool { return m.AppGroups["shop"].Cut.Phase == "done" })
			}
		})
	}
}
