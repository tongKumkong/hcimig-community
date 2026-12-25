package main

import (
	"errors"
	"testing"
	"time"
)

// A PC is kept awake while it is copied, with one request for all copies that
// run, and it may sleep again when the last of them is over. After a final
// copy it still waits for the order to go off.
func TestMachineStaysAwakeWhileItIsCopied(t *testing.T) {
	asked, stands, fail := 0, false, false
	var waits time.Duration
	var due func()
	a := &awake{
		ask: func() (func(), error) {
			asked++
			if fail {
				return nil, errors.New("not allowed")
			}
			stands = true
			return func() { stands = false }, nil
		},
		battery: func() bool { return false },
		later:   func(d time.Duration, f func()) { waits, due = d, f },
	}
	first, second := a.hold(nil, false), a.hold(nil, false)
	if !stands || asked != 1 {
		t.Fatalf("two copies: asked %d times, stands %v", asked, stands)
	}
	if first(); !stands {
		t.Fatal("the machine may sleep although a copy still runs")
	}
	if second(); stands {
		t.Fatal("the request outlives the last copy")
	}
	a.hold(nil, true)()
	if !stands || waits != awakeAfterFinal {
		t.Fatalf("after a final copy: stands %v, for %s", stands, waits)
	}
	if due(); stands {
		t.Fatal("the request stands for good after a final copy")
	}
	fail = true
	if a.hold(nil, false)(); stands || a.users != 0 {
		t.Fatalf("a refused request: stands %v, %d users", stands, a.users)
	}
	fail = false
	if a.hold(nil, false); !stands {
		t.Fatal("not asked again after a refusal")
	}
}
