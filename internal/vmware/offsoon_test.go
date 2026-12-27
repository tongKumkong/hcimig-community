package vmware

import (
	"testing"
	"time"
)

// Everybody waits from the moment the guest is off, so that is seen soon.
func TestThatAGuestIsOffIsSeenSoon(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	c.pollMin, c.pollMax = 120*time.Millisecond, 1200*time.Millisecond // the usual ones are 200 ms and 2 s
	const takes = 1950 * time.Millisecond
	f.mu.Lock()
	f.downAfter = takes
	f.mu.Unlock()
	began := time.Now()
	if err := c.ShutdownGuest("vm-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if late := time.Since(began) - takes; late > 800*time.Millisecond {
		t.Errorf("seen %v after the guest was off", late.Round(10*time.Millisecond))
	}
}
