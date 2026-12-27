package nutanix

import (
	"context"
	"testing"
	"time"
)

// Everybody waits from the moment the guest is off, so that is seen soon.
func TestThatAGuestIsOffIsSeenSoon(t *testing.T) {
	old := powerPoll
	powerPoll = 1500 * time.Millisecond // usually 5 s
	defer func() { powerPoll = old }()
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	const takes = 1950 * time.Millisecond
	f.mu.Lock()
	f.ignoreACPI = true
	f.mu.Unlock()
	began := time.Now()
	time.AfterFunc(takes, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.vms[legacyUUID].power = "off"
	})
	if _, err := c.Shutdown(context.Background(), legacyUUID, time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	if late := time.Since(began) - takes; late > 800*time.Millisecond {
		t.Errorf("seen %v after the guest was off", late.Round(10*time.Millisecond))
	}
}
