package vmware

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/spaceguard"
)

// Every VM that waits has a reader that looks at it again and again. Each look read
// the host, the networks, the datastores and the start list anew: ten questions for
// a VM in which nothing had changed.
func TestALookIsOneQuestion(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	c.SetSpace(&spaceguard.Config{})
	asked := func(look bool) (n int) {
		t.Helper()
		f.mu.Lock()
		f.calls = map[string]int{}
		f.mu.Unlock()
		do := c.Inventory
		if look {
			do = c.LookAgain
		}
		m, err := do("vm-1")
		if err != nil || m.Hostname != "web01" || len(m.Disks) != 3 || m.Disks[0].Encrypted != "" {
			t.Fatalf("%+v, %v", m, err)
		}
		m.Disks[0].Encrypted = "bitlocker" // whoever got it writes to it
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, k := range f.calls {
			n += k
		}
		return n
	}
	whole := asked(true)
	if one := asked(true); whole < 5 || one != 1 || asked(true) != 1 {
		t.Fatalf("the first look asked %d questions, the next one %d", whole, one)
	}
	f.mu.Lock()
	vm.mem = 16384
	f.mu.Unlock()
	if n := asked(true); n != whole+1 || asked(true) != 1 {
		t.Fatalf("%d questions after the VM was changed", n)
	}
	if n := asked(false); n != whole {
		t.Fatalf("a look that somebody asked for: %d questions", n)
	}
	l := *c.looked.Load()
	l.at = l.at.Add(-lookRest)
	c.looked.Store(&l)
	if n := asked(true); n != whole {
		t.Fatalf("%d questions a week later", n)
	}
	// Its session has ended meanwhile: it signs in first, and is not refused before.
	f.mu.Lock()
	f.sessions = map[string]bool{}
	f.mu.Unlock()
	c.asked.Store(time.Now().Add(-SessionIdle).Unix())
	if n := asked(true); n != 2 || f.count("Login") != 1 {
		t.Fatalf("%d questions, %d sign-ins after half an hour without one", n, f.count("Login"))
	}
	f.mu.Lock()
	delete(f.vms, "vm-1")
	f.mu.Unlock()
	if _, err := c.LookAgain("vm-1"); err == nil || !strings.Contains(err.Error(), "vm-1") {
		t.Fatalf("a VM that is gone: %v", err)
	}
}
