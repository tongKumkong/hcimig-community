package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// slowDriver stands for a platform whose calls take a while: each one waits
// until the test lets it go.
type slowDriver struct {
	entered chan string
	release chan struct{}
}

func (d slowDriver) wait(what string) { d.entered <- what; <-d.release }

func (d slowDriver) Check(*dest.VMSpec) error { return nil }
func (d slowDriver) Create(*dest.VMSpec) (*dest.VM, error) {
	d.wait("create")
	return &dest.VM{ID: "7", Name: "vm"}, nil
}
func (d slowDriver) BootImage(*dest.VM, *dest.VMSpec) error { return nil }
func (d slowDriver) Manual() bool                           { return false }
func (d slowDriver) BootDisk(*dest.VM, dest.BootOptions) error {
	d.wait("boot-disk")
	return nil
}

// Creating a VM or switching it to its own disk takes 10 to 20 seconds on a
// real platform. The manager used to hold its lock for that time: no console
// request, no report of a running copy and no node's poll was answered, and
// a handful of jobs handled together froze it for minutes. The platform is
// now called without the lock; the job is busy meanwhile: other actions on
// it are refused, and an end-of-pass report that arrives twice does not
// finish it twice.
func TestManagerAnswersWhileThePlatformIsSlow(t *testing.T) {
	d := slowDriver{entered: make(chan string, 4), release: make(chan struct{})}
	dest.Register("slow-test", func(map[string]string) (dest.Driver, error) { return d, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["slow"] = &Destination{Name: "slow", Driver: "slow-test"}
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "node-secret"}
	m.Nodes["s"] = src
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", State: "new", Destination: "slow", Path: "auto", Token: "t", Spec: &dest.VMSpec{Name: "j1"}}
	other := &Job{ID: "j2", Name: "j2", SourceNode: "s", State: "new", Destination: "manual", Path: "auto", Token: "u", Spec: &dest.VMSpec{Name: "j2"}}
	m.Jobs["j1"], m.Jobs["j2"] = j, other
	m.mu.Unlock()

	answers := func(what string) {
		t.Helper()
		done := make(chan struct{})
		go func() { m.View(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("the manager does not answer while the platform is %s", what)
		}
	}

	// 1. Creating the VM.
	prov := make(chan error, 1)
	go func() { prov <- m.Action("j1", "provision", "") }()
	if got := <-d.entered; got != "create" {
		t.Fatalf("platform call: %q", got)
	}
	answers("creating a VM")
	if err := m.Action("j1", "delete", ""); err == nil || !strings.Contains(err.Error(), "at work on this machine (creating the VM)") {
		t.Fatalf("an action on the busy job: %v, want it refused as busy", err)
	}
	if err := m.Action("j2", "interval", "30"); err != nil {
		t.Fatalf("an action on another job was held up: %v", err)
	}
	d.release <- struct{}{}
	if err := <-prov; err != nil {
		t.Fatalf("provision: %v", err)
	}
	m.mu.Lock()
	if j.State != "provisioned" || j.VM == nil || j.VM.ID != "7" || j.busy != "" {
		t.Fatalf("after provision: state %q, vm %+v, busy %q", j.State, j.VM, j.busy)
	}
	// 2. The end of the final pass: the VM is switched to its own disk.
	j.State, j.PassNo = "cutover", 3
	j.Passes = []Pass{{Start: time.Now(), Final: true}}
	m.mu.Unlock()
	res := &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}
	rep := make(chan error, 1)
	go func() { rep <- m.report("s", "node-secret", &Report{Job: "j1", Pass: 3, Done: true, Result: res}) }()
	if got := <-d.entered; got != "boot-disk" {
		t.Fatalf("platform call: %q", got)
	}
	answers("switching a VM to its disk")
	// The same report again (its answer was lost on the way): ignored.
	if err := m.report("s", "node-secret", &Report{Job: "j1", Pass: 3, Done: true, Result: res}); err != nil {
		t.Fatalf("repeated report: %v", err)
	}
	select {
	case got := <-d.entered:
		t.Fatalf("the repeated report made a second platform call: %q", got)
	case <-time.After(200 * time.Millisecond):
	}
	d.release <- struct{}{}
	if err := <-rep; err != nil {
		t.Fatalf("report: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "done" || j.busy != "" || len(j.Passes) != 1 {
		t.Fatalf("after the cutover: state %q (%s), busy %q, %d passes", j.State, j.Detail, j.busy, len(j.Passes))
	}
}
