package manager

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
)

// callsRig: a server with an agent that calls all kinds of others.
type callsRig struct {
	*checkRig
	src  *Node
	j    *Job
	now  time.Time
	poll func(body string) (asked bool)
}

func newCallsRig(t *testing.T) *callsRig {
	quickPolls(t)
	r := &callsRig{checkRig: newCheckRig(t), now: time.Date(2026, 12, 8, 10, 4, 0, 0, time.UTC)}
	m := r.m
	m.mu.Lock()
	m.now = func() time.Time { return r.now }
	r.src = r.source("src-a", "10.30.2.10", false, "Debian GNU/Linux 12")
	r.src.Secret = "s3"
	r.source("src-db", "10.30.2.21", false, "Debian GNU/Linux 12").Name = "shop-db"
	r.j = &Job{ID: "a", Name: "a", Destination: "d", State: "synced", SourceNode: "src-a", Target: &Target{}}
	m.Jobs["a"], r.src.JobID = r.j, "a"
	m.mu.Unlock()
	h := m.Handler()
	r.poll = func(body string) bool {
		t.Helper()
		q := httptest.NewRequest("POST", "https://192.0.2.1/api/node/poll", strings.NewReader(`{"order":"","talks":`+body+`}`))
		q.Header.Set("X-Hcimig-Node", "src-a:s3")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, q)
		var out struct{ Talks bool }
		if json.Unmarshal(w.Body.Bytes(), &out); w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		return out.Talks
	}
	return r
}

// hours lets so many hours pass in which it calls these: "program address:port", and with
// " (no answer)" behind it in vain.
func (r *callsRig) hours(n int, calls ...string) (asked bool) {
	for i := 0; i < n; i++ {
		in := sockets.Talks{AgoS: 3700}
		for _, c := range calls {
			by, to, _ := strings.Cut(c, " ")
			to, silent := strings.CutSuffix(to, " (no answer)")
			in.Calls = append(in.Calls, sockets.Called{To: netip.MustParseAddrPort(to), By: by, Silent: silent})
		}
		b, _ := json.Marshal(in)
		r.now = r.now.Add(time.Hour)
		asked = r.poll(string(b))
	}
	return asked
}

func (r *callsRig) roles(t *testing.T) map[string]cutoverRole {
	t.Helper()
	w := httptest.NewRecorder()
	r.m.hCutoverCheck(w, httptest.NewRequest("GET", "/", nil), "a")
	var c cutoverCheck
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil || w.Code != 200 {
		t.Fatalf("%d %v", w.Code, err)
	}
	out := map[string]cutoverRole{}
	for _, l := range c.Roles {
		out[l.Kind] = l
	}
	return out
}

// Who lets the machine in by its address has to know the new one: said once a day was
// watched, and in the dialogs, only when another address was chosen.
func TestWhoMustKnowTheNewAddress(t *testing.T) {
	r := newCallsRig(t)
	calls := []string{"php-fpm 10.30.2.21:3306", "winscp 203.0.113.9:22", "app 10.30.9.5:9100", "lsass 10.30.2.5:88", "lsass 10.30.2.5:389", "svchost 203.0.113.80:443", "app 10.30.2.4:53", "app 10.30.2.30:50123"}
	r.hours(23, calls...)
	if k := r.roles(t); len(k) != 1 || k[aheadBoth].Kind == "" { // (it takes work, see below)
		t.Fatalf("%+v", k)
	}
	says := func(kind string) (n int) {
		for _, l := range r.j.Log {
			if strings.Contains(l, "preflight: "+kind) {
				n++
			}
		}
		return n
	}
	r.j.Target.Cards = []CardTarget{{IP: "10.30.2.10"}}
	if r.hours(3, calls...); len(r.roles(t)) != 1 || len(r.j.Log) != 0 {
		t.Fatalf("the same address: %+v %q", r.roles(t), r.j.Log)
	}
	r.j.Target.Cards[0].IP = "10.30.7.10"
	const who = "10.30.9.5 (port 9100, app), 203.0.113.9 (port 22, winscp), shop-db (10.30.2.21, port 3306, php-fpm), 10.30.2.30 (port 32768+, app)"
	const text = "the new VM gets another IP address: %s. The machines it connects to, or a firewall on the way, may have to allow it before the cutover: " + who
	if k := r.roles(t)[aheadAddr]; k.Name != "10.30.7.10" || k.Label != who || k.Note != fmt.Sprintf(text, "10.30.7.10") || k.All != nil {
		t.Fatalf("%+v", k)
	}
	if r.hours(3, calls...); says(fmt.Sprintf(text, "10.30.7.10")) != 1 || len(r.j.Log) != 1 {
		t.Fatalf("%q", r.j.Log)
	}
	r.j.Target.Cards[0].IP = "10.30.7.11"
	if r.hours(2, calls...); says(fmt.Sprintf(text, "10.30.7.11")) != 1 || len(r.j.Log) != 2 {
		t.Fatalf("%q", r.j.Log)
	}
	// Also one that is not a tenant's.
	r.j.Target.Cards, r.j.NewAddrs = nil, []CardAddress{{Address: "10.30.7.12/24"}}
	if k := r.roles(t)[aheadAddr]; k.Name != "10.30.7.12" || k.Label != who {
		t.Fatalf("%+v", k)
	}
	// A second card keeps its address: whom it reaches by that does not see the new one.
	m := r.m
	m.mu.Lock()
	r.src.Machine.NICs = append(r.src.Machine.NICs, inventory.NIC{MAC: "00:50:56:00:00:02", Addrs: []string{"10.30.9.10/24"}})
	m.mu.Unlock()
	if k := r.roles(t)[aheadAddr]; k.Label != strings.TrimPrefix(who, "10.30.9.5 (port 9100, app), ") {
		t.Fatalf("%+v", k)
	}
	m.mu.Lock()
	r.src.Machine.NICs = r.src.Machine.NICs[:1]
	m.mu.Unlock()
	// More than a sentence holds.
	for i := 0; i < 2; i++ {
		calls = append(calls, fmt.Sprintf("app 10.40.%d.5:1414", i))
	}
	r.hours(48, calls...)
	if k := r.roles(t)[aheadAddr]; !strings.HasSuffix(k.Label, " +1") || len(k.All) != 6 {
		t.Fatalf("%+v", k)
	}
	// Before a day was watched it is only in the dialogs.
	r = newCallsRig(t)
	r.j.Target.Cards = []CardTarget{{IP: "10.30.7.10"}}
	if r.hours(20, calls...); len(r.j.Log) != 0 || r.roles(t)[aheadAddr].Kind == "" {
		t.Fatalf("%q", r.j.Log)
	}
}

// At another site the new VM reaches the internet from another address; its own is the same.
func TestWhoMustKnowTheNewSite(t *testing.T) {
	r := newCallsRig(t)
	rcv := &Node{ID: "rcv", Kind: "receiver", WAN: true, Remote: "203.0.113.200:5000"}
	r.m.Nodes["rcv"], r.j.Receiver = rcv, "rcv"
	r.hours(26, "winscp 203.0.113.9:22", "app 10.30.9.5:9100", "svchost 203.0.113.80:443")
	const text = "the new VM is at another site and reaches the internet from another address. The machines it connects to there may have to allow it before the cutover: 203.0.113.9 (port 22, winscp)"
	if k := r.roles(t)[aheadSite]; k.Note != text || len(r.j.Log) != 1 || !strings.HasSuffix(r.j.Log[0], text) {
		t.Fatalf("%+v %q", k, r.j.Log)
	}
	r.src.WAN, r.src.Remote = true, "203.0.113.200:6000" // both are there
	if k := r.roles(t); k[aheadSite].Kind != "" {
		t.Fatalf("%+v", k)
	}
}

// Two machines that do the same work are in each other's way.
func TestBothWouldDoTheSameWork(t *testing.T) {
	r := newCallsRig(t)
	r.hours(5, "fetchmail 203.0.113.9:993", "app 10.30.2.21:3306", "agent 10.30.2.40:10051", "System 10.30.2.5:445", "lsass 10.30.2.5:88", "java 10.30.2.50:61616")
	const who = "shop-db (10.30.2.21, port 3306, app), 10.30.2.50 (port 61616, java), 203.0.113.9 (port 993, fetchmail)"
	if k := r.roles(t)[aheadBoth]; k.Label != who || k.Note != "left running, the source works on with "+who+" beside the new VM: what one fetches, the other never gets, and scheduled jobs run twice. Shut it down, disconnect it, or stop those programs on it" {
		t.Fatalf("%+v", k)
	}
}

// An old machine that is left on and still fetches is said, once an hour of that is over,
// and until it stops.
func TestTheOldMachineGoesOnFetching(t *testing.T) {
	r := newCallsRig(t)
	m := r.m
	work := []string{"winscp 203.0.113.9:22", "app 10.30.2.21:3306"}
	r.hours(30, work...)
	cut := func(after string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		j := r.cut(t, "a", lookPlaced, func(j *Job) { j.SourceNode, j.SourceAfter = "src-a", after; m.lookBefore(j) })
		r.j, r.src.JobID, j.Check.Since = j, "a", r.now.UTC()
	}
	fetches := func() bool { m.mu.Lock(); defer m.mu.Unlock(); return r.j.OldFetches }
	wait := func() {
		for i := 0; i < 200 && !fetches(); i++ {
			time.Sleep(5 * time.Millisecond)
		}
	}
	row := func() *CheckRow { m.mu.Lock(); defer m.mu.Unlock(); return r.j.Check.row(rowOldWorks) }
	cut("keep")
	if wait(); !fetches() {
		t.Fatal("not known to fetch")
	}
	week := func() string { b, _ := os.ReadFile(m.talksPath("src-a")); return string(b) }
	before := week()
	if !r.hours(1, work...) || row() != nil {
		t.Fatalf("said of the hour of the cutover: %+v", row())
	}
	if !r.hours(1, work[1]) || row() != nil {
		t.Fatalf("a database that is open says nothing: %+v", row())
	}
	if !r.hours(1, work[0]+" (no answer)") || row() != nil {
		t.Fatalf("it is off the network, and tries: %+v", row())
	}
	r.hours(1, work...)
	m.mu.Lock()
	rowIs(t, r.j, rowOldWorks, rowLook, "the old machine still runs and works on with 203.0.113.9 (port 22, winscp). What it takes there is missing on the new VM")
	if r.j.Check.State != checkLook || !r.j.Check.wayOnly() {
		t.Fatalf("%+v", r.j.Check)
	}
	m.mu.Unlock()
	if r.hours(1, work[1]); row() != nil {
		t.Fatalf("it has stopped: %+v", row())
	}
	r.hours(1, work...)
	m.mu.Lock()
	r.src.LastSeen = time.Now().Add(-time.Hour)
	m.oldAt = time.Time{}
	m.oldTick()
	if r.j.Check.row(rowOldWorks) != nil {
		t.Fatal("it is off")
	}
	r.src.LastSeen = time.Now()
	m.mu.Unlock()
	r.now = r.now.Add(usersFor)
	if r.hours(1, work...) || row() != nil {
		t.Fatal("asked for ever")
	}
	if before == "" || week() != before {
		t.Fatal("what was noted before the cutover is changed by what the old machine does after it")
	}
	// One that was shut down, or taken off the network, is not asked.
	cut("shutdown")
	wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	r.j.CutSrc, r.j.OldFetches = "off", true
	if m.talksWanted(r.src) {
		t.Fatal("asked although it is off")
	}
}
