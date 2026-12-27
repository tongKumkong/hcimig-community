package manager

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
)

// place is somewhere with machines that are connected to each other.
type place struct{ web }

func (s place) calls(from string, port int, to ...string) {
	for _, a := range to {
		s.join(from, a, way{port, false})
	}
}

// named says who is named for a group, unasked and then only in the list:
// "app1 > db:3306 | backup > db:10006 (1/7)".
func (s place) named(group ...string) string {
	in, free := map[string]string{}, map[string]string{}
	for _, g := range group {
		in[g] = g
	}
	for id := range s.web {
		if in[id] == "" {
			free[id] = id
		}
	}
	lists := [2][]string{}
	for _, b := range s.around(in, free) {
		text, i := fmt.Sprintf("%s > %s:%d", b.Name, b.Peer, b.Port), 0
		if b.Called {
			text = fmt.Sprintf("%s < %s:%d", b.Name, b.Peer, b.Port)
		}
		if b.With > 1 || b.Others > 0 {
			text += fmt.Sprintf(" (%d/%d)", b.With, b.Others)
		}
		if !b.Suggested {
			i = 1
		} else if len(lists[1]) > 0 {
			text += " after those"
		}
		lists[i] = append(lists[i], text)
	}
	return strings.Join(lists[0], ", ") + " | " + strings.Join(lists[1], ", ")
}

func isNamed(t *testing.T, s place, want string, group ...string) {
	t.Helper()
	if got := s.named(group...); got != want {
		t.Fatalf("for %v\n got %s\nwant %s", group, got, want)
	}
}

// A hospital's system is one night's work. The server that hands messages to the laboratory
// is called srv-17. The monitoring, the backup and the domain are connected to everybody.
func TestMachinesOfOneService(t *testing.T) {
	s := place{web{}}
	for _, a := range []string{"his-app1", "his-app2", "srv-17"} {
		s.calls(a, 3306, "his-db")
	}
	s.calls("his-app1", 6379, "his-redis")
	s.calls("his-app2", 6379, "his-redis")
	s.calls("srv-17", 2575, "lab")
	everybody := []string{"his-db", "his-app1", "his-app2", "his-redis", "srv-17", "lab", "mail", "web", "hr"}
	s.calls("monitor", 10050, everybody...)
	s.calls("backup", 10006, everybody...)
	for _, a := range everybody {
		s.calls(a, 389, "dc1")
	}
	s.calls("mail", 88, "dc1")
	const hubs = " | backup > his-db:10006 (1/8), monitor > his-db:10050 (1/8)"
	isNamed(t, s, "his-app1 > his-db:3306, his-app2 > his-db:3306, srv-17 > his-db:3306"+hubs, "his-db")
	isNamed(t, s, "his-redis < his-app1:6379 (2/0), lab < srv-17:2575 | backup > his-app1:10006 (4/5), monitor > his-app1:10050 (4/5)", "his-db", "his-app1", "his-app2", "srv-17")
	// The domain controller in the group says nothing of the others.
	isNamed(t, s, " | ", "dc1")
	// Nobody is connected to anybody.
	isNamed(t, place{web{}}, " | ", "his-db")
}

// A database that ten applications share belongs to none of them. With one more it does.
func TestADatabaseThatManyShare(t *testing.T) {
	s := place{web{}}
	for i := 0; i < 10; i++ {
		s.calls(fmt.Sprintf("app%d", i), 1433, "db")
		s.calls(fmt.Sprintf("web%d", i), 8080, fmt.Sprintf("app%d", i))
	}
	isNamed(t, s, "web3 > app3:8080 | db < app3:1433 (1/9)", "app3")
	two := place{web{}}
	two.calls("app1", 1433, "db")
	two.calls("app2", 1433, "db")
	two.calls("app1", 22, "files")
	isNamed(t, two, "files < app1:22, db < app1:1433 (1/1) | ", "app1")
	// Who is suggested stands first, also where a jump host is connected to more of them.
	three := place{web{}}
	three.calls("jump", 22, "a", "b", "c", "x1", "x2", "x3", "x4", "x5", "x6")
	three.calls("relay", 8443, "a", "x1", "x2", "x3")
	isNamed(t, three, "relay > a:8443 (1/3) | jump > a:22 (3/6)", "a", "b", "c")
	// Whoever starts with the database is asked nothing where it serves half the company.
	for i := 10; i < 21; i++ {
		s.calls(fmt.Sprintf("app%d", i), 1433, "db")
	}
	if got := s.named("db"); !strings.HasPrefix(got, " | app0 > db:1433, app1 > db:1433, app10 > db:1433") || strings.Count(got, ">") != togetherMost {
		t.Fatal(got)
	}
}

// Of two connections the one is named that says most: not the one of an administrator, who
// is connected to all in that way.
func TestThePortThatSaysMost(t *testing.T) {
	s := place{web{}}
	s.calls("jump", 22, "app", "db", "x1", "x2", "x3", "x4", "x5", "x6")
	s.calls("jump", 5432, "db")
	s.calls("app", 0, "db")
	s.calls("app", 5432, "db")
	isNamed(t, s, "app > db:5432 | jump > db:5432 (1/7)", "db")
}

// A place of a large company: its monitoring sees 150 of 3,000 machines. That is far from
// half of them, and no service.
func TestTheMonitoringOfOneOfManySites(t *testing.T) {
	s := place{web{}}
	for i := 0; i < 3000; i++ {
		s.calls(fmt.Sprintf("monitor%d", i/150), 10050, fmt.Sprintf("m%d", i))
	}
	s.calls("m1", 3306, "m2")
	start := time.Now()
	isNamed(t, s, "m1 > m2:3306 | monitor0 > m2:10050 (1/149)", "m2")
	if took := time.Since(start); took > time.Second {
		t.Fatal(took)
	}
}

// What is there by habit is kept, of a server with many users the machines that are there
// longest. A domain controller is known by one sign-in in a week.
func TestLinksAreHabits(t *testing.T) {
	at := func(l ...string) (out []netip.Addr) {
		for _, a := range l {
			out = append(out, netip.MustParseAddr(a))
		}
		return out
	}
	var office []netip.Addr
	for i := 0; i < 200; i++ {
		office = append(office, netip.AddrFrom4([4]byte{10, 30, 9, byte(i)}))
	}
	want := []string{"10.30.2.11 445 true", "10.30.2.13 0 true", "10.30.2.21 3306 false", "10.30.2.5 88 false"}
	for _, busy := range []bool{false, true} {
		k := &talks{}
		for h := int64(0); h < 72; h++ {
			in := &sockets.Talks{Users: []sockets.PortUsers{{Port: 445, From: at("10.30.2.11")}, {Port: 53, From: at("10.30.2.12")}, {Port: 49670, From: at("10.30.2.13")}},
				Calls: []sockets.Called{{To: netip.MustParseAddrPort("10.30.2.21:3306")}, {To: netip.MustParseAddrPort("10.30.2.4:53")}}}
			if busy && h%24 > 7 && h%24 < 18 {
				in.Users[0].From = append(in.Users[0].From, office...)
			}
			if h == 5 {
				in.Users = append(in.Users, sockets.PortUsers{Port: 22, From: at("10.30.2.14")})
				in.Calls = append(in.Calls, sockets.Called{To: netip.MustParseAddrPort("10.30.2.5:88")}, sockets.Called{To: netip.MustParseAddrPort("10.30.2.6:80")})
			}
			k.add(h, in, nil)
		}
		is, users := map[string]bool{}, 0
		for _, l := range k.links() {
			if is[fmt.Sprint(l.peer, l.port, l.called)] = true; netOf(l.peer) == netOf(office[0]) {
				users++
			}
		}
		for _, l := range want {
			if !is[l] {
				t.Fatalf("not %s in %v", l, is)
			}
		}
		if !busy && len(is) != len(want) { // who came once, and name servers, are no habit
			t.Fatalf("%v", is)
		}
		if busy && (len(is) != linksMost+1 || users != linksMost-3) {
			t.Fatalf("%d links, %d of the office", len(is), users)
		}
	}
}

// From what the agents say to the answer for a group and a wave.
func TestWhoIsNamedForAGroup(t *testing.T) {
	r := newCallsRig(t)
	m := r.m
	m.mu.Lock()
	add := func(id string, j Job) *Job {
		m.Nodes["src-"+id].JobID, j.ID, j.Name, j.SourceNode = id, id, m.Nodes["src-"+id].Name, "src-"+id
		if j.State == "" {
			j.State = "synced"
		}
		m.Jobs[id] = &j
		return &j
	}
	db := add("db", Job{})
	for id, addr := range map[string]string{"pc": "10.30.2.31", "done": "10.30.2.32", "taken": "10.30.2.33", "far": "10.30.2.34", "new": "10.30.2.35"} {
		r.source("src-"+id, addr, false, "Debian GNU/Linux 12").Name = id
	}
	m.Nodes["src-pc"].Machine.Platform, m.Nodes["src-pc"].Machine.OS = "windows", "Windows 11 Pro"
	add("pc", Job{})
	add("done", Job{State: "done"})
	taken := add("taken", Job{AppGroup: "erp", Wave: "w9"})
	add("far", Job{Account: "another"})
	m.AppGroups = map[string]*AppGroup{"shop": {Name: "shop"}, "erp": {Name: "erp"}}
	m.Waves = map[string]*Wave{"w1": {Name: "w1"}}
	r.j.AppGroup, r.j.Wave = "shop", "w1"
	m.mu.Unlock()
	ask := func(path string) string {
		t.Helper()
		w, q := httptest.NewRecorder(), httptest.NewRequest("GET", path, nil)
		if strings.HasPrefix(path, "/api/waves") {
			m.hWaves(w, q)
		} else {
			m.hAppGroups(w, q)
		}
		var out struct{ Machines []belongs }
		if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != 200 || err != nil || out.Machines == nil {
			t.Fatalf("%d %v %s", w.Code, err, w.Body)
		}
		var l []string
		for _, b := range out.Machines {
			l = append(l, fmt.Sprintf("%s %s %s:%d %v %v", b.ID, b.Name, b.Peer, b.Port, b.Called, b.Suggested))
		}
		return strings.Join(l, ", ")
	}
	is := func(path, want string) {
		t.Helper()
		if got := ask(path); got != want {
			t.Fatalf("%s\n got %s\nwant %s", path, got, want)
		}
	}
	const group, wave = "/api/app-groups/shop/together", "/api/waves/w1/together"
	is(group, "")
	// What the agent says from now on is there without a start of the manager.
	all := []string{"php-fpm 10.30.2.21:3306", "x 10.30.2.31:445", "x 10.30.2.32:80", "x 10.30.2.33:80", "x 10.30.2.34:80", "x 203.0.113.5:443"}
	r.hours(3, all...)
	is(group, "db shop-db a:3306 true true")
	is(wave, "db shop-db a:3306 true true")
	// It is read from the files after one.
	m.linksOnce, m.links = sync.Once{}, nil
	is(group, "db shop-db a:3306 true true")
	m.mu.Lock()
	taken.AppGroup, db.State = "", "cutover"
	m.mu.Unlock()
	is(group, "taken taken a:80 true true")
	is(wave, "")
	m.mu.Lock()
	db.State, db.AppGroup = "synced", "shop"
	delete(m.Nodes, "src-a") // the files are read by node
	delete(m.Jobs, "a")
	m.mu.Unlock()
	is(group, "")
	if len(m.links) != 0 && m.links["src-a"] != nil {
		t.Fatalf("%v", m.links)
	}
	for _, path := range []string{"/api/app-groups/none/together", "/api/waves/none/together"} {
		w, h := httptest.NewRecorder(), m.hAppGroups
		if strings.HasPrefix(path, "/api/waves") {
			h = m.hWaves
		}
		if h(w, httptest.NewRequest("GET", path, nil)); w.Code != 404 {
			t.Fatal(path, w.Code, w.Body)
		}
	}
}

// An account is told of the machines in its scope alone.
func TestTogetherKeepsToTheScope(t *testing.T) {
	w := newAuditWorld(t)
	m := w.m
	m.linksOnce.Do(func() {})
	m.mu.Lock()
	for id, addr := range map[string]string{"nA": "10.30.2.10/24", "nB": "10.30.2.21/24"} {
		m.Nodes[id].Machine.NICs = []inventory.NIC{{Addrs: []string{addr}}}
	}
	m.Jobs[w.jB].Wave = ""
	m.mu.Unlock()
	m.talkMu.Lock()
	m.links = map[string][]link{"nA": {{netip.MustParseAddr("10.30.2.21"), way{3306, false}}}}
	m.talkMu.Unlock()
	for tok, want := range map[string]bool{w.opA: false, w.ro: false} {
		if code, body := w.call("GET", "/api/waves/wave-alpha/together", tok, ""); code != 200 || strings.Contains(body, "app-bravo") != want {
			t.Fatal(code, body)
		}
	}
	rec, q := httptest.NewRecorder(), httptest.NewRequest("GET", "/api/waves/wave-alpha/together", nil)
	if m.hWaves(rec, q); rec.Code != 200 || !strings.Contains(rec.Body.String(), "app-bravo") {
		t.Fatal(rec.Code, rec.Body)
	}
}
