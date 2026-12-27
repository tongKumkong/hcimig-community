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
	// While a copy is to begin by itself, too: the manager says so with every answer.
	a.toCome(true, nil)
	a.toCome(true, nil)
	if !stands || a.users != 1 {
		t.Fatalf("its copy waits in the line: stands %v, %d users", stands, a.users)
	}
	a.toCome(false, nil) // its turn has come, and the copy asks a moment later
	if !stands || waits != awakeAfterWait {
		t.Fatalf("its turn has come: stands %v, for %s", stands, waits)
	}
	runs := a.hold(nil, false)
	if due(); !stands {
		t.Fatal("the end of the wait took the request from the copy that runs")
	}
	if runs(); stands {
		t.Fatal("the request outlives the copy that waited")
	}
	a.toCome(true, nil)
	a.toCome(false, nil) // the manager is restarted
	a.toCome(true, nil)
	if due(); !stands {
		t.Fatal("a manager that is restarted lets the machine go to sleep")
	}
	a.toCome(false, nil) // and now it is gone for good
	if due(); stands || a.users != 0 {
		t.Fatalf("without a manager: stands %v, %d users", stands, a.users)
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
