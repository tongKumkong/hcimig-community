package hci

import (
	"testing"
	"time"
)

// Drivers for the same HCI and account share one session; one that HCI
// ended is signed in again once and the call repeated; an idle one is
// dropped.
func TestOneSessionPerHCI(t *testing.T) {
	f, u := newProbeFake(t)
	params := map[string]string{"url": u, "_user": "admin", "_pass": probePass, "storage": "DS1"}
	for i := 0; i < 5; i++ {
		d, err := New(params)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := d.(*driver).FreeSpace(); err != nil {
			t.Fatal(err)
		}
	}
	if f.tickets != 1 {
		t.Fatalf("5 drivers signed in %d times", f.tickets)
	}
	// HCI ends the session: the next call signs in again and goes through.
	f.expire = true
	d, _ := New(params)
	c, _ := d.(*driver).client()
	c.oldLists("", time.Now()) // what creations share is not asked for (shared.go)
	if _, free, err := d.(*driver).FreeSpace(); err != nil || free == 0 {
		t.Fatalf("after the session ended: %v", err)
	}
	if f.tickets != 2 {
		t.Fatalf("signed in %d times", f.tickets)
	}
	// Another account: a session of its own (refused here: wrong password).
	other := map[string]string{"url": u, "_user": "admin", "_pass": "wrong", "storage": "DS1"}
	d2, _ := New(other)
	if _, _, err := d2.(*driver).FreeSpace(); err == nil {
		t.Fatal("a wrong password must not use the other session")
	}
	// Idle: dropped, and the next driver signs in anew.
	dropIdle(time.Now().Add(time.Minute))
	d3, _ := New(params)
	if _, _, err := d3.(*driver).FreeSpace(); err != nil || f.tickets != 3 {
		t.Fatalf("after idle: %v, %d sign-ins", err, f.tickets)
	}
}

// One HCI that does not answer its sign-in, two minutes for each who asks it, does not hold up
// the others and their cutovers when the idle sessions are dropped, which is every minute.
func TestASignInThatHangsHoldsUpNoOtherHCI(t *testing.T) {
	dead := sessionOf("https://192.0.2.1", "admin", "x", "")
	dead.mu.Lock() // as shared does while it signs in
	done := make(chan bool)
	go func() {
		dropIdle(time.Now().Add(-sessionIdle))
		sessionOf("https://192.0.2.2", "admin", "x", "")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Error("another HCI waits for the one that does not answer")
	}
	dead.mu.Unlock()
	<-done
	dropIdle(time.Now().Add(time.Minute))
	sessMu.Lock()
	defer sessMu.Unlock()
	if len(sessions) != 0 {
		t.Errorf("%d sessions are kept", len(sessions))
	}
}
