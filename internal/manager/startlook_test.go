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
	old := startLookEvery
	startLookEvery = time.Millisecond
	defer func() { startLookEvery = old }()
	for _, c := range []struct {
		name  string
		power func() (string, error)
		state string
		asked int // orders to start the source again
		say   string
	}{
		{"it runs", func() (string, error) { return "running", nil }, "done", 0, "The cutover is complete"},
		{"it is off", func() (string, error) { return "stopped", nil }, "failed", 1, "it was not started"},
		{"the platform does not answer", func() (string, error) { return "", errors.New("no route to host") }, "failed", 0, "no route to host"},
		{"in between", func() (string, error) { return "starting", nil }, "failed", 0, `"starting"`},
	} {
		t.Run(c.name, func(t *testing.T) {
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
		})
	}
}
