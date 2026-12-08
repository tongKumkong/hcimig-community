package manager

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// toolsBackDriver: the tools image is missing until back is set (a person
// put it into the VM by hand).
type toolsBackDriver struct {
	cloneDriver
	mu   sync.Mutex
	back bool
	asks int
}

func (d *toolsBackDriver) LoadTools(vm *dest.VM) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asks++
	if !d.back {
		return errors.New("HCI's tools ISO is not in the VM's CD drives")
	}
	return nil
}

// A new VM without the tools image says so until the image is back: the
// manager asks the platform again by itself, and the note goes when a
// person put it back by hand (a site, 2026-12-08).
func TestToolsImagePutBackByHandIsSeen(t *testing.T) {
	drv := &toolsBackDriver{cloneDriver: cloneDriver{boot: map[string]dest.BootOptions{}}}
	dest.Register("tools-back-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["tb"] = &Destination{Name: "tb", Driver: "tools-back-test"}
	j := &Job{ID: "nt", Destination: "tb", State: "provisioned", VM: &dest.VM{ID: "5", Name: "mig_ad", NoTools: true}}
	m.Jobs[j.ID] = j
	wait := func() {
		m.mu.Unlock()
		for i := 0; i < 300; i++ {
			m.mu.Lock()
			busy := j.noToolsAsking
			m.mu.Unlock()
			if !busy {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		m.mu.Lock()
	}
	m.noToolsTick()
	wait()
	if !j.VM.NoTools || drv.asks != 1 {
		t.Fatalf("still missing: NoTools %v, asks %d", j.VM.NoTools, drv.asks)
	}
	// Not asked again before noToolsEvery.
	m.noToolsTick()
	wait()
	if drv.asks != 1 {
		t.Fatalf("asked again at once: %d", drv.asks)
	}
	drv.mu.Lock()
	drv.back = true
	drv.mu.Unlock()
	j.noToolsAsked = time.Time{}
	m.noToolsTick()
	wait()
	if j.VM.NoTools || !strings.Contains(strings.Join(j.Log, "\n"), "tools image is in the new VM") {
		t.Fatalf("not seen: NoTools %v, log %v", j.VM.NoTools, j.Log)
	}
	// Nothing more is asked once it is there, nor after the cutover.
	j.noToolsAsked = time.Time{}
	n := drv.asks
	m.noToolsTick()
	wait()
	j.VM.NoTools, j.State = true, "done"
	m.noToolsTick()
	wait()
	if drv.asks != n {
		t.Fatalf("asked %d more times", drv.asks-n)
	}
}
