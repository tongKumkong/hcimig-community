package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// The order "boot" (switch the new VM to its own disk and start it) is taken
// only where a cutover stopped at that step. The API took it in any state:
// a machine that had only its first copy, or a final copy that failed half
// way, was switched, started and called done.
func TestBootOrderOnlyWhereTheCutoverStopped(t *testing.T) {
	var calls []string
	var drv orderDriver
	dest.Register("bootguard-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.Dests["g"] = &Destination{Name: "g", Driver: "bootguard-test"}
	mk := func(id, state string, vm bool, passes ...Pass) *Job {
		m.mu.Lock()
		defer m.mu.Unlock()
		src := &Node{ID: "src-" + id, Name: id, Kind: "agent", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "linux"}, wake: make(chan struct{}, 1)}
		m.Nodes[src.ID] = src
		drv = orderDriver{calls: &calls, src: src}
		j := &Job{ID: id, Name: id, Destination: "g", State: state, StartDest: true, KeepAgent: true, SourceNode: src.ID, PassNo: len(passes),
			Spec: &dest.VMSpec{Name: id}, Passes: passes}
		if vm {
			j.VM = &dest.VM{ID: "1", Name: id}
		}
		m.Jobs[id] = j
		return j
	}
	refused := func(id, want string) {
		t.Helper()
		calls = nil
		m.mu.Lock()
		before := m.Jobs[id].State
		m.mu.Unlock()
		err := m.Action(id, "boot", "")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: want a refusal with %q, got %v", id, want, err)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if len(calls) != 0 || m.Jobs[id].State != before {
			t.Fatalf("%s: refused, but the destination was called (%v) or the job is %q", id, calls, m.Jobs[id].State)
		}
	}
	good := Pass{Final: true, OK: true, Finalized: true, Start: time.Now()}

	// Copied, never cut over.
	mk("synced", "synced", true, Pass{OK: true, Start: time.Now()})
	refused("synced", "Cut over instead")
	// A final copy that stopped half way.
	mk("half", "failed", true, Pass{Final: true, Start: time.Now()})
	refused("half", "not a finished final copy")
	// A later plain copy after a final one: the disks moved on.
	mk("later", "failed", true, good, Pass{OK: true, Start: time.Now()})
	refused("later", "not a finished final copy")
	// Nothing copied at all.
	mk("empty", "failed", true)
	refused("empty", "nothing was copied")
	// No new VM (never made, or removed): a refusal, not a crash.
	mk("novm", "failed", false, good)
	refused("novm", "no new VM")
	// Already over.
	mk("over", "done", true, good)
	refused("over", "is over")

	// Where the switch itself failed after a good final copy, the order works.
	j := mk("stopped", "failed", true, good)
	calls = nil
	if err := m.Action("stopped", "boot", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "done" || len(calls) == 0 {
		t.Fatalf("after a good final copy the new VM is switched and started: %q %v", j.State, calls)
	}
	m.mu.Unlock()
	// The documented override: everything was copied, the adaptation failed.
	// The API still starts such a VM, and the record says on whose word.
	raw := mk("raw", "failed", true, Pass{Final: true, OK: true, Start: time.Now()})
	calls = nil
	err := m.Action("raw", "boot", "")
	m.mu.Lock()
	if err != nil || raw.State != "done" || !strings.Contains(strings.Join(raw.Log, "\n"), "although the copied system could not be prepared") {
		t.Fatalf("a complete copy whose adaptation failed can be started through the API, on record: %v %q\n%s", err, raw.State, strings.Join(raw.Log, "\n"))
	}
}
