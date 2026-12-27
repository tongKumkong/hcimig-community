package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/manager"
)

func TestDecideRoleWaitsUntilTheManagerSays(t *testing.T) {
	answers := []func() (*manager.RoleAnswer, error){
		func() (*manager.RoleAnswer, error) { return nil, errors.New("connection refused") },
		func() (*manager.RoleAnswer, error) { return nil, errRoleStatus{404, "not found"} },
		func() (*manager.RoleAnswer, error) { return nil, errRoleStatus{401, "wrong enrollment secret"} },
		func() (*manager.RoleAnswer, error) { return &manager.RoleAnswer{Role: "copy-everything"}, nil },
		func() (*manager.RoleAnswer, error) {
			return &manager.RoleAnswer{Role: "hold", Reason: "the manager is still preparing this VM"}, nil
		},
		func() (*manager.RoleAnswer, error) { return &manager.RoleAnswer{Role: "source", Name: "web01"}, nil },
	}
	i, slept := 0, 0
	var said []string
	var silent []int // the waits after a question that nobody answered: another way to the manager is looked for only then
	got := decideRole(func(macs []string) (*manager.RoleAnswer, error) {
		if len(macs) != 1 || macs[0] != "fe:fc:fe:00:00:01" {
			t.Fatalf("%v", macs)
		}
		a, err := answers[i]()
		i++
		return a, err
	}, func() []string {
		// The card's driver is loaded a moment after this program started.
		if slept < 2 {
			return nil
		}
		return []string{"fe:fc:fe:00:00:01"}
	}, func(s string) { said = append(said, s) }, func(_ time.Duration, answered bool) {
		if slept++; !answered {
			silent = append(silent, slept)
		}
	})
	if got != "source" || slept != 7 || len(silent) != 1 || silent[0] != 3 {
		t.Fatalf("%s after %d waits, without an answer: %v", got, slept, silent)
	}
	all := strings.Join(said, "\n")
	for _, want := range []string{"Nothing is written", "no network card", "cannot be reached", "older than this image", "refused the question", "\"copy-everything\"", "still preparing", "SOURCE VM web01"} {
		if !strings.Contains(all, want) {
			t.Errorf("not said: %s\n%s", want, all)
		}
	}
	// Every line the menu reads starts with "role:".
	for _, s := range said {
		if !strings.HasPrefix(s, "role: ") {
			t.Errorf("%q", s)
		}
	}
}

// An image of a manager with a public address names both. The machine uses
// the manager's own address when that answers, and says so when it had to
// take the public one.
func TestPickManagerTakesTheFirstAddressThatAnswers(t *testing.T) {
	own, public := "https://192.0.2.10:8443#sha256=aa", "https://mgr.example.com:443#sha256=aa"
	if got := managerURLs(bootConfig{Manager: own}); len(got) != 1 {
		t.Fatalf("one address: %v", got)
	}
	if got := managerURLs(bootConfig{Manager: own, ManagerPublic: own}); len(got) != 1 {
		t.Fatalf("the same address twice: %v", got)
	}
	// After the public one was chosen and written as the manager, the
	// manager's own address is still asked first the next time.
	urls := managerURLs(bootConfig{Manager: public, ManagerPublic: public, ManagerLocal: own})
	if len(urls) != 2 || urls[0] != own || urls[1] != public {
		t.Fatalf("%v", urls)
	}
	// A manager with a name: its IP comes right after it, for a network without DNS.
	name, ip := "https://hcimig.example.com:8443#sha256=aa", own
	if got := managerURLs(bootConfig{Manager: name, ManagerIP: ip, ManagerPublic: public}); len(got) != 3 || got[0] != name || got[1] != ip || got[2] != public {
		t.Fatalf("a manager with a name: %v", got)
	}
	if got := managerURLs(bootConfig{Manager: ip, ManagerIP: ip, ManagerLocal: name}); len(got) != 2 || got[0] != name || got[1] != ip {
		t.Fatalf("after its IP was taken: %v", got)
	}
	var said []string
	say := func(s string) { said = append(said, s) }
	slept := 0
	sleep := func(time.Duration) { slept++ }
	if got := pickManager(urls, func(string) error { return nil }, say, sleep); got != own || len(said) != 0 || slept != 0 {
		t.Fatalf("both answer: %s, said %v, %d waits", got, said, slept)
	}
	got := pickManager(urls, func(u string) error {
		if u == own {
			return errors.New("i/o timeout")
		}
		return nil
	}, say, sleep)
	if got != public || slept != 0 || len(said) != 1 || !strings.Contains(said[0], "using its address https://mgr.example.com:443") || strings.Contains(said[0], "sha256") {
		t.Fatalf("only the public one answers: %s, said %v, %d waits", got, said, slept)
	}
	said, tries := nil, 0
	got = pickManager(urls, func(u string) error {
		tries++
		if tries <= 4 {
			return errors.New("connection refused")
		}
		return nil
	}, say, sleep)
	if got != own || slept != 2 || len(said) != 1 || !strings.Contains(said[0], "none of its addresses") {
		t.Fatalf("neither answers at first: %s, said %v, %d waits", got, said, slept)
	}
}
