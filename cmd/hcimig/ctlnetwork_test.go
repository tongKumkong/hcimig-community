package main

import (
	"errors"
	"testing"
	"time"
)

// Behind a NAT the new inside address never answers: the change is confirmed
// through the address in use, at once.
func TestConfirmNetworkBehindNAT(t *testing.T) {
	stop := make(chan struct{})
	defer close(stop)
	t0 := time.Now()
	b, err := confirmNetwork([]string{"inside", "outside"}, 5*time.Second, time.Millisecond, func(base string, limit time.Duration) error {
		if limit <= 0 || limit > 15*time.Second {
			t.Errorf("one try may take %s: the manager waits a minute in all", limit)
		}
		if base == "inside" {
			<-stop // no answer, no refusal
			return errors.New("timeout")
		}
		return nil
	})
	if err != nil || b != "outside" || time.Since(t0) > 2*time.Second {
		t.Fatalf("%q %v after %s", b, err, time.Since(t0))
	}
}

// Not reachable in the first moment (the card is being set): asked again;
// never reachable: ends with the last reason within the window.
func TestConfirmNetworkRetriesAndEnds(t *testing.T) {
	n := 0
	b, err := confirmNetwork([]string{"one"}, 5*time.Second, time.Millisecond, func(string, time.Duration) error {
		if n++; n < 3 {
			return errors.New("not yet")
		}
		return nil
	})
	if err != nil || b != "one" || n != 3 {
		t.Fatalf("%q %v tries %d", b, err, n)
	}
	if _, err = confirmNetwork([]string{"one"}, 20*time.Millisecond, time.Millisecond, func(string, time.Duration) error { return errors.New("refused") }); err == nil || err.Error() != "refused" {
		t.Fatalf("%v", err)
	}
}
