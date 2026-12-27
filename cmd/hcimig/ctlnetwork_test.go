package main

import (
	"errors"
	"strings"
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

// Who knows the manager only at an address of before is named, with what brings it back.
func TestCtlNamesWhoLostTheManager(t *testing.T) {
	out := stdoutOf(t, func() {
		printMoved(map[string]interface{}{})
		printMoved(map[string]interface{}{"moved": map[string]interface{}{"was": "192.0.2.9", "not": []interface{}{
			map[string]interface{}{"name": "app01", "kind": "agent", "do": "install", "last_seen": "2026-12-26T01:00:00Z"},
			map[string]interface{}{"name": "db-iso", "kind": "agent", "do": "screen"}, map[string]interface{}{"name": "new-web", "kind": "receiver", "do": "itself"}}}})
	})
	for _, want := range []string{"(before: 192.0.2.9), and 3 machine(s)", "app01", "run the install command there once more", "press 3 on its screen", "hcimig restarts this new VM"} {
		if !strings.Contains(out, want) {
			t.Errorf("not said: %s\n%s", want, out)
		}
	}
}
