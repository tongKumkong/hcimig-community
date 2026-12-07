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
