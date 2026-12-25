package manager

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// The page with an install command says what the manager has seen of it: an
// address that fetched the program and has not signed in yet. An agent that
// updates itself and a file fetched by hand are not waited for.
func TestFetchedProgramIsWaitedForUntilItSignsIn(t *testing.T) {
	w := newWANRig(t)
	base := "https://" + w.pub
	seen := func() []programFetch {
		t.Helper()
		code, _, b := w.do(t, w.admin, "GET", "/api/nodes?free=1&kind=agent", map[string]string{"Authorization": "Bearer " + w.m.Admin}, nil)
		var a struct{ Fetched []programFetch }
		if err := json.Unmarshal([]byte(b), &a); err != nil || code != 200 || a.Fetched == nil {
			t.Fatalf("%d %v %s", code, err, b)
		}
		return a.Fetched
	}
	fetch := func(agent string) {
		t.Helper()
		if code, _, _ := w.do(t, base, "GET", "/dl/auto?os=linux&arch=x86_64&kernel=5.4", map[string]string{"User-Agent": agent}, nil); code != 200 {
			t.Fatalf("fetch: %d", code)
		}
	}
	if l := seen(); len(l) != 0 {
		t.Fatalf("before: %+v", l)
	}
	fetch("Go-http-client/2.0")
	if l := seen(); len(l) != 0 {
		t.Fatalf("an agent that updates itself: %+v", l)
	}
	fetch("curl/7.81.0")
	if l := seen(); len(l) != 1 || l[0].IP != "127.0.0.1" || !l[0].Waits {
		t.Fatalf("fetched with the command: %+v", l)
	}
	code, _, err := w.m.NewJoinCode("linux", "", 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if st, _, _ := w.enrolPublic(t, code, "web01", "00:11:22:33:44:55"); st != 200 {
		t.Fatalf("enrol: %d", st)
	}
	if l := seen(); len(l) != 1 || l[0].Waits {
		t.Fatalf("signed in: %+v", l)
	}
	w.clock.add(fetchKept + time.Minute)
	if l := seen(); len(l) != 0 {
		t.Fatalf("long ago: %+v", l)
	}
}

// Nobody signs in for a download: the list does not grow with strangers.
func TestFetchedListIsBounded(t *testing.T) {
	var l fetchLog
	now := time.Now()
	for i := 0; i < 3*fetchMost; i++ {
		l.asked(fmt.Sprintf("192.0.2.%d-%d", i%250, i), true, now.Add(time.Duration(i)*time.Millisecond))
	}
	got := l.list(now.Add(time.Second))
	if len(got) != fetchMost || got[0].At.Before(got[len(got)-1].At) {
		t.Fatalf("%d kept", len(got))
	}
}
