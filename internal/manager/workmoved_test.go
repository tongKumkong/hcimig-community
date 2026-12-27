package manager

import (
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
	"hcimig/internal/transfer"
)

// standCluster: what a node of a cluster says of the other one.
var standCluster = inventory.StandIn{Kind: inventory.StandCluster, Name: "erpcl", With: []string{"db2"}}

// While the one is off for its cutover the other server does its work, and goes on with it.
// The Cut over dialog says that this is normal: nobody is called for the service that is not
// on the new VM then, and no group of machines waits for it.
func TestAServiceThatRunsOnTheOtherServerNow(t *testing.T) {
	const one, two, other = "192.0.2.11", "192.0.2.12", "192.0.2.77"
	table := func(addr, open string) map[string]string {
		tab := map[string]string{one + ":22": "accepted", "192.0.2.13:22": "accepted", "192.0.2.13:5432": "accepted"}
		for _, p := range []string{"22", "5432"} {
			if tab[addr+":"+p] = "refused"; strings.Contains(open, p) {
				tab[addr+":"+p] = "accepted"
			} else if open == "" {
				delete(tab, addr+":"+p) // it does not answer
			}
		}
		return tab
	}
	const there, missing = "The server that stands in for this one (db2) has port 5432 (postgres) open now", "does not accept connections on port 5432 (postgres)"
	cluster := []inventory.StandIn{standCluster}
	for _, c := range []struct {
		what          string
		stands        []inventory.StandIn
		before, after string // what db2 has open
		how           string // agent: an agent in both; vm: both are read through their platform; mixed: only db2 is; done: db2 is on its new VM, with another address
		state, says   string
	}{
		{"it runs there now", cluster, "22", "22 5432", "agent", checkOK, there},
		{"it runs on the new VM of the other one", cluster, "22", "22 5432", "done", checkOK, there},
		{"two VMs without an agent", cluster, "22", "22 5432", "vm", checkOK, "The server that stands in for this one (db2) has port 5432 (PostgreSQL) open now"},
		{"only one with an agent", cluster, "22", "22 5432", "mixed", checkOK, there},
		{"an address that moves between them", []inventory.StandIn{{Kind: inventory.StandAddress, Name: "51", With: []string{"db2"}, Addrs: []string{"192.0.2.50"}}}, "22", "22 5432", "agent", checkOK, there},
		{"each has its own", cluster, "22 5432", "22 5432", "agent", checkLook, missing},
		{"each has its own, one on its new VM", cluster, "22 5432", "22 5432", "done", checkLook, missing},
		{"each has its own, without an agent", cluster, "22 5432", "22 5432", "vm", checkLook, "does not accept connections on port 5432 (PostgreSQL)"},
		{"it runs nowhere", cluster, "22", "22", "agent", checkLook, missing},
		{"nothing is known of the other one", cluster, "", "22 5432", "agent", checkLook, missing},
		{"the other one did not answer before", cluster, "", "22 5432", "vm", checkLook, "does not accept connections on port 5432 (PostgreSQL)"},
		{"nobody stands in for it", nil, "22", "22 5432", "agent", checkLook, missing},
	} {
		t.Run(c.what, func(t *testing.T) {
			r := newCheckRig(t)
			m := r.m
			at := map[bool]string{true: other, false: two}[c.how == "done"]
			tab := table(at, c.before)
			tab[one+":5432"] = "accepted"
			setDial(t, tab)
			src, second := r.source("src-1", one, c.how == "vm", "Debian GNU/Linux 12"), r.source("src-2", two, c.how == "vm" || c.how == "mixed", "Debian GNU/Linux 12")
			src.Name, second.Name, src.Machine.StandIns = "db1", "db2", c.stands
			// A third server follows the database, for a disaster.
			far := r.source("src-3", "192.0.2.13", false, "Debian GNU/Linux 12")
			far.Name, far.Machine.Roles = "db-dr", []inventory.Role{{Kind: inventory.RolePostgres, Partners: "it follows db1", Link: inventory.LinkFollows, With: []string{"db1"}}}
			j := &Job{ID: "one", Name: "db1", Destination: "d", State: "synced", StartDest: true, SourceNode: src.ID, SourceAfter: "shutdown", StandIns: c.stands,
				VM: &dest.VM{ID: "1", Name: "db1"}, Spec: &dest.VMSpec{Name: "db1", DiskMB: []int64{1000}}, Passes: []Pass{{Final: true}}}
			var has []inventory.Listen
			for _, p := range strings.Fields(c.before) {
				n, _ := strconv.Atoi(p)
				has = append(has, inventory.Listen{Port: n})
			}
			m.mu.Lock()
			m.Jobs[j.ID], src.JobID = j, j.ID
			switch c.how {
			case "vm", "mixed":
				j.GuestRoles = &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RolePostgres}}}
			case "done":
				second.JobID = "two"
				b := &AnswerLook{Addr: two, How: "accepted"}
				for _, l := range has {
					b.Open = append(b.Open, AnswerPort{Port: l.Port})
				}
				m.Jobs["two"] = &Job{ID: "two", Name: "db2", SourceNode: second.ID, State: "done", AnswerBefore: b, SrcAddrsCut: [][]string{{two + "/24"}}, VMAddrs: []VMAddr{{Addrs: []string{other + "/24"}, From: "guest"}}}
			default:
				second.Machine.Listens = has
			}
			if c.how != "vm" {
				src.Machine.Listens = []inventory.Listen{{Port: 22, By: "sshd"}, {Port: 5432, By: "postgres"}}
			}
			m.answerBeforeStart(j)
			m.mu.Unlock()
			tickUntil(t, m, "the look before the cutover", func() bool { return j.AnswerBefore != nil })
			dialMu.Lock()
			asked := dialPorts[5432]
			dialMu.Unlock()
			if want := map[bool]int{true: 2, false: 1}[c.how == "vm" || c.how == "mixed"]; asked != want {
				t.Fatalf("%d machines were asked for the database before the cutover, want %d", asked, want)
			}
			tab = table(at, c.after)
			tab[one+":5432"] = "refused"
			setDial(t, tab)
			m.mu.Lock()
			j.State = "cutover"
			m.passDone(j, &transfer.SendResult{FinalizeOK: true}, "")
			if j.State != "done" || j.Check == nil {
				t.Fatalf("cutover: %s %+v", j.State, j.Check)
			}
			m.mu.Unlock()
			m.offWG.Wait()
			for n := 1; n <= len(answerAt); n++ {
				m.mu.Lock()
				if j.Check.State == checkOK {
					if m.mu.Unlock(); n != 2 {
						t.Fatalf("checked after %d looks", n-1)
					}
					break
				}
				j.Check.Since = time.Now().Add(-answerAt[n-1] - time.Second)
				j.checkNext = j.Check.Since.Add(answerAt[n-1])
				m.checkTick()
				m.mu.Unlock()
				tickUntil(t, m, "a look after the start", func() bool { return !j.checkLooking && j.Check.Looks >= n })
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			rowIs(t, j, rowAnswers, map[string]string{checkOK: rowChecked, checkLook: rowLook}[c.state], c.says)
			if j.Check.State != c.state {
				t.Fatalf("%+v", j.Check)
			}
		})
	}
}

// The same for what is served by UDP, where nobody can be asked whether the other server
// has it now: that is said, and nobody is called.
func TestAUDPServiceThatTheOtherServerMayHave(t *testing.T) {
	for _, c := range []struct {
		what   string
		stands []inventory.StandIn
		other  []inventory.Listen
		state  string
		row    string
		says   string
	}{
		{"it alone had it", []inventory.StandIn{standCluster}, []inventory.Listen{{Port: 5405, UDP: true, By: "corosync"}}, checkOK, rowUnknown, "the new VM does not have port 514/udp (syslog-ng) open. The server that stands in for this one may do that work now: look on db2"},
		{"the other one has none", []inventory.StandIn{standCluster}, []inventory.Listen{}, checkOK, rowUnknown, "may do that work now: look on db2"},
		{"each has its own", []inventory.StandIn{standCluster}, []inventory.Listen{{Port: 5405, UDP: true, By: "corosync"}, {Port: 514, UDP: true, By: "syslog-ng"}}, checkLook, rowLook, "the new VM does not have port 514/udp (syslog-ng) open, as the source did before the cutover"},
		{"nothing is known of the other one", []inventory.StandIn{standCluster}, nil, checkLook, rowLook, "as the source did before the cutover"},
		{"nobody stands in for it", nil, []inventory.Listen{{Port: 5405, UDP: true}}, checkLook, rowLook, "as the source did before the cutover"},
	} {
		t.Run(c.what, func(t *testing.T) {
			r := newCheckRig(t)
			m := r.m
			start := time.Now()
			m.mu.Lock()
			src, second := r.source("src-1", "192.0.2.11", false, "Debian GNU/Linux 12"), r.source("src-2", "192.0.2.12", false, "Debian GNU/Linux 12")
			src.Name, second.Name, second.Machine.ListensUDP = "db1", "db2", c.other
			src.Machine.ListensUDP, src.Machine.StandIns = []inventory.Listen{{Port: 5405, UDP: true, By: "corosync"}, {Port: 514, UDP: true, By: "syslog-ng"}}, c.stands
			j := r.cut(t, "one", lookPlaced, func(j *Job) {
				j.SourceNode, j.SourceAfter, j.StandIns, src.JobID = src.ID, "shutdown", c.stands, j.ID
				j.Tools, j.ToolsKey = "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
				r.m.Jobs[j.ID] = j
				m.lookBefore(j)
			})
			m.mu.Unlock()
			say := func(after time.Duration) time.Duration {
				again, _ := m.lookSaid("one", &toolsReportIn{Open: &inventory.OpenPorts{UDP: []inventory.Listen{{Port: 5405, UDP: true, By: "corosync"}}}}, start.Add(after))
				return again
			}
			if again := say(time.Minute); again != openAgain || (j.Check.WaitsUDP == "") != (c.row == rowUnknown) {
				t.Fatalf("again after %s, %+v", again, j.Check)
			}
			say(26 * time.Minute)
			m.mu.Lock()
			defer m.mu.Unlock()
			rowIs(t, j, rowServes, c.row, c.says)
			if j.Check.State != c.state {
				t.Fatalf("%+v", j.Check)
			}
		})
	}
}

// Who used a server stays with the other one that took over, and what a service calls it
// calls from there. What the new VM itself calls in vain is said all the same.
func TestWhoStaysWithTheOtherServerIsNotMissed(t *testing.T) {
	for _, c := range []struct {
		what         string
		of           inventory.Machine
		users, moves bool
	}{
		{"an ordinary server", inventory.Machine{}, true, false},
		{"a cluster", inventory.Machine{StandIns: []inventory.StandIn{standCluster}}, false, true},
		{"a cluster, by an older agent's word", inventory.Machine{Roles: []inventory.Role{{Kind: inventory.RoleCluster}}}, false, true},
		{"an address that moves", inventory.Machine{StandIns: []inventory.StandIn{{Kind: inventory.StandAddress, Name: "51"}}}, false, true},
		{"a balanced load", inventory.Machine{StandIns: []inventory.StandIn{{Kind: inventory.StandBalance, Addrs: []string{"192.0.2.50"}}}}, false, false},
		{"a domain controller", inventory.Machine{Roles: []inventory.Role{{Kind: inventory.RoleDC}}}, false, false},
		{"a database with a second copy", inventory.Machine{Roles: []inventory.Role{{Kind: inventory.RoleMySQL, Partners: "a replica"}}}, false, false},
		{"it gives out addresses", inventory.Machine{Roles: []inventory.Role{{Kind: inventory.RoleDHCP, Partners: "the machines it gives addresses to"}}}, true, false},
		{"it issues certificates", inventory.Machine{Roles: []inventory.Role{{Kind: inventory.RoleCA, Partners: "those it issues certificates to"}}}, true, false},
	} {
		r := newCheckRig(t)
		m := r.m
		m.mu.Lock()
		src := r.source("src-1", "192.0.2.11", false, "Debian GNU/Linux 12")
		src.UsedBy, src.CallsOut, src.Machine.StandIns, src.Machine.Roles = 3, 3, c.of.StandIns, c.of.Roles
		j := &Job{ID: "one", Name: "db1", SourceNode: src.ID, State: "synced", StandIns: c.of.StandIns}
		m.Jobs[j.ID], src.JobID = j, j.ID
		m.lookBefore(j)
		if (j.Users != nil) != c.users || j.Calls == nil || j.Calls.Moves != c.moves {
			t.Errorf("%s: users %+v, calls %+v", c.what, j.Users, j.Calls)
		}
		j.Check, j.AnswerBefore = &AfterCheck{}, &AnswerLook{Open: []AnswerPort{{Port: 5432, Alone: true, At: "db2"}}}
		if l := j.AnswerBefore.alone(); len(l) != 0 {
			t.Errorf("%s: asked for again, although it is known where it runs: %v", c.what, l)
		}
		m.lookBegin(j, time.Now()) // of a second try
		if j.Calls.Moves != c.moves || len(j.AnswerBefore.alone()) != 1 {
			t.Errorf("%s: %+v and %+v once the new VM was started", c.what, j.Calls, j.AnswerBefore)
		}
		m.mu.Unlock()
	}

	// Thirty machines of a plant and a database, connected day and night, and the new VM is
	// the one in waiting.
	now := time.Now()
	k := &talks{}
	plant, db := []sockets.Called{}, sockets.Called{To: netip.MustParseAddrPort("10.30.2.21:3306"), By: "scada"}
	for i := 1; i <= 30; i++ {
		plant = append(plant, sockets.Called{To: netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 40, 1, byte(i)}), 502), By: "scada"})
	}
	for h := hourOf(now) - 48; h < hourOf(now); h++ {
		k.add(h, &sockets.Talks{Calls: append([]sockets.Called{db}, plant...)}, nil)
	}
	k.New = &newTalks{From: now, AsOf: now.Add(26 * time.Minute)}
	know := map[netip.Addr]partner{db.To.Addr(): {name: "plant-db"}}
	if f := k.calls(know, nil, "", false); len(f.nets) != 1 || len(f.always) != 1 {
		t.Fatalf("a server that does its work alone: %+v", f)
	}
	if f := k.calls(know, nil, "", true); f.of+f.back+len(f.nets)+len(f.always)+len(f.rest) != 0 || f.settled {
		t.Fatalf("one in waiting: %+v", f)
	}
	k.New.Reached = map[sockets.User]heard{callTo(plant[0].To): {From: now.Unix(), Last: now.Unix()}}
	k.New.Silent = map[sockets.User]heard{callTo(db.To): {From: now.Unix(), Last: now.Add(20 * time.Minute).Unix()}}
	f := k.calls(know, nil, "", true)
	if state, text := f.words(know, "", false); f.of != 2 || f.back != 1 || state != rowLook || !strings.HasPrefix(text, "the new VM gets no answer from plant-db (10.30.2.21, port 3306, scada)") {
		t.Fatalf("%s %s %+v", state, text, f)
	}
	k.New.Reached[callTo(db.To)], k.New.Silent = heard{From: now.Unix(), Last: now.Unix()}, nil
	f = k.calls(know, nil, "", true)
	if state, text := f.words(know, "", true); state != rowChecked || text != "the new VM has reached 2 machines that the source connected to regularly" || f.settled {
		t.Fatalf("%s %s %+v", state, text, f)
	}
}

// The same over the new system's own words, one after the other.
func TestTheOneInWaitingCallsNobody(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	start := time.Now()
	m.mu.Lock()
	src := r.source("src-1", "10.30.2.11", false, "Debian GNU/Linux 12")
	src.CallsOut, src.Machine.StandIns = 1, []inventory.StandIn{standCluster}
	k := &talks{Site: m.siteOf(src)}
	for h := hourOf(start) - 48; h < hourOf(start); h++ {
		k.add(h, &sockets.Talks{Calls: []sockets.Called{{To: netip.MustParseAddrPort("10.30.2.21:3306"), By: "scada"}}}, nil)
	}
	m.mu.Unlock()
	if err := m.writeTalks("src-1", k); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j := r.cut(t, "one", lookPlaced, func(j *Job) {
		j.SourceNode, j.SourceAfter, j.StandIns, src.JobID = src.ID, "shutdown", src.Machine.StandIns, j.ID
		j.Tools, j.ToolsKey = "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
		m.Jobs[j.ID] = j
		m.lookBefore(j)
	})
	m.mu.Unlock()
	for i := 0; i < 200 && len(m.readTalks("one").Calls) == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	for _, after := range []time.Duration{time.Second, 26 * time.Minute, 40 * time.Minute} {
		if again, _ := m.lookSaid("one", &toolsReportIn{Open: &inventory.OpenPorts{}, Talks: &sockets.Talks{}}, start.Add(after)); again == 0 {
			t.Fatalf("after %s nothing more is wanted from it", after)
		}
		if r := j.Check.row(rowCalls); r != nil || !j.Calls.Moves {
			t.Fatalf("after %s: %+v %+v", after, r, j.Calls)
		}
	}
}

// Who is asked for the services of a server, where, and by what name it is called then.
func TestWhoTakesOverIsAsked(t *testing.T) {
	f, one, two := pairRig(t, "")
	third := f.add("historian", "", 1, "shutdown", "linux", "")
	f.with(func(m *Manager) {
		src, other := m.Nodes[one.SourceNode], m.Nodes[two.SourceNode]
		other.Machine.Listens, other.Machine.ListensUDP = []inventory.Listen{{Port: 443}}, []inventory.Listen{{Port: 123, UDP: true}}
		is := func(what, name, addr string, udp int) {
			t.Helper()
			m.pairsOld = nil // (made anew after some minutes)
			l := m.takers(src)
			if name == "" {
				if len(l) != 0 {
					t.Errorf("%s: %+v", what, l)
				}
				return
			}
			if len(l) != 1 || l[0].name != name || l[0].addr != addr || udp == 0 && len(l[0].udp) != 0 || udp != 0 && (len(l[0].udp) != 1 || l[0].udp[0].Port != udp) {
				t.Errorf("%s: %+v", what, l)
			}
		}
		is("the other source", "srv2", "192.0.2.12", 123)
		if l := m.takers(src); len(l) != 1 || len(l[0].tcp) != 1 || l[0].tcp[0].Port != 443 {
			t.Errorf("its ports: %+v", l)
		}
		src.WAN, src.Remote, other.WAN, other.Remote = true, "203.0.113.9:4000", true, "203.0.113.9:4001"
		is("both at another site", "srv2", "", 123)
		src.WAN, other.WAN = false, false
		other.LastSeen = time.Now().Add(-time.Hour)
		is("it is off", "srv2", "", 0)
		over(two, checkOK)
		two.SrcAddrsCut, two.VMAddrs = [][]string{{"192.0.2.12/24"}}, []VMAddr{{Addrs: []string{"192.0.2.77/24"}, From: "guest"}}
		is("its new VM, of which only the source's ports are known", "srv2", "192.0.2.77", 123)
		for _, c := range []struct {
			before AnswerLook
			want   []int // nil: not known
		}{
			{AnswerLook{How: "accepted", Open: []AnswerPort{{Port: 443}, {Port: 5432, Alone: true, At: "srv1"}}}, []int{443}},
			{AnswerLook{How: "accepted", Open: []AnswerPort{{Port: 5432, Alone: true, At: "srv1"}}}, []int{}},
			{AnswerLook{How: "refused", Port: 22}, []int{}},
			{AnswerLook{How: "none"}, nil},
		} {
			two.AnswerBefore = &c.before
			l := m.takers(src)
			if len(l) != 1 || (l[0].tcp == nil) != (c.want == nil) || len(l[0].tcp) != len(c.want) || len(c.want) > 0 && l[0].tcp[0].Port != c.want[0] {
				t.Errorf("the ports of its new VM, %+v before: %+v, want %v", c.before, l, c.want)
			}
		}
		two.ServesUDP = &ServesUDP{Before: []AnswerPort{{Port: 514, UDP: true}}}
		is("its new VM, which has not spoken", "srv2", "192.0.2.77", 514)
		at := time.Now()
		two.NewLook, two.ServesUDP.Back = &NewLook{SaidAt: &at}, []AnswerPort{{Port: 5405, UDP: true}}
		is("its new VM, by its own word", "srv2", "192.0.2.77", 5405)

		see := func(name string, waves ...string) *Account {
			return &Account{Name: name, Role: RoleOperator, Scope: Scope{Connections: []string{"vc"}, Destinations: []string{"g"}, Waves: waves}}
		}
		m.Accounts = map[string]*Account{"a": see("a", "wa")}
		one.Wave, two.Wave, one.Origin, two.Origin = "wa", "wb", &Origin{Connection: "vc"}, &Origin{Connection: "vc"}
		is("an account sees only the one", "another server", "192.0.2.77", 5405)
		if w := movedWords([]AnswerPort{{Port: 22}, {Port: 443, At: "another server"}, {Port: 5432, By: "postgres", At: "srv2"}, {Port: 80, At: "another server"}}); w != "A server that stands in for this one has ports 443 and 80 open now. The server that stands in for this one (srv2) has port 5432 (postgres) open now" {
			t.Error(w)
		}
		m.Accounts = map[string]*Account{"a": see("a"), "b": see("b")}
		one.Account, two.Account, one.Origin, two.Origin = "a", "b", nil, nil
		is("another customer's", "", "", 0)
		m.Accounts, one.Account, two.Account = nil, "", ""
		other.WAN, other.Remote = true, "203.0.113.9:4000"
		is("at another site", "", "", 0)
		other.WAN = false
		for _, kind := range []string{inventory.StandBalance, inventory.StandDomain} {
			src.Machine.StandIns = []inventory.StandIn{{Kind: kind, Name: "example.com", Addrs: []string{"192.0.2.50"}, With: []string{"srv2"}}}
			one.StandIns = src.Machine.StandIns
			is("they do the work at the same time: "+kind, "", "", 0)
		}
		src.Machine.StandIns, one.StandIns, other.Machine.StandIns, two.StandIns = nil, nil, nil, nil
		is("nothing says that one stands in for the other", "", "", 0)
		for n, addrs := range map[*Node][]string{src: {"192.0.2.11/24", "10.9.9.1/24"}, other: {"192.0.2.12/24", "10.9.9.2/24"}, m.Nodes[third.SourceNode]: {"192.0.2.13/24"}} {
			n.Machine.NICs = nil
			for _, a := range addrs {
				n.Machine.NICs = append(n.Machine.NICs, inventory.NIC{Addrs: []string{a}})
			}
		}
		is("they have a network of their own", "srv2", "192.0.2.77", 5405)
		src.Machine = nil
		is("nothing is known of the source", "", "", 0)
		src = nil
		is("the source was removed", "", "", 0)
	})
}

// The other server is in service: what its agent or its own check says is not asked for, and
// one of which nothing is known is asked for the usual ports only.
func TestTheOtherServerIsAskedForLittle(t *testing.T) {
	setDial(t, map[string]string{"192.0.2.12:22": "accepted", "192.0.2.12:5432": "refused", "192.0.2.12:2404": "accepted", "192.0.2.13:22": "accepted", "192.0.2.13:5432": "accepted"})
	ports := []AnswerPort{{Port: 22}, {Port: 5432}, {Port: 2404, By: "gateway"}}
	for _, c := range []struct {
		what   string
		others []taker
		want   string // the ports that only the source had
		asked  int
	}{
		{"it does not say", []taker{{addr: "192.0.2.12"}}, "5432", 1},
		{"its agent says it", []taker{{addr: "192.0.2.12", tcp: []AnswerPort{{Port: 22}}}}, "5432 2404 (gateway)", 0},
		{"nothing is open there", []taker{{addr: "192.0.2.12", tcp: []AnswerPort{}}}, "22 5432 2404 (gateway)", 0},
		{"it does not answer", []taker{{addr: "192.0.2.99"}}, "", 1},
		{"nobody knows where it is", []taker{{}}, "", 0},
		{"one of two has it", []taker{{addr: "192.0.2.12", tcp: []AnswerPort{{Port: 22}}}, {addr: "192.0.2.13"}}, "", 1},
		{"there is none", nil, "", 0},
	} {
		dialMu.Lock()
		dialPorts[22], dialPorts[2404] = 0, 0
		dialMu.Unlock()
		l := append([]AnswerPort(nil), ports...)
		alone(l, openBefore(c.others, l, 2))
		if got := portList((&AnswerLook{Open: l}).alone()); got != c.want {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
		dialMu.Lock()
		if dialPorts[22] != c.asked || dialPorts[2404] != 0 {
			t.Errorf("%s: asked %d times for the usual ports, %d times for the gateway's", c.what, dialPorts[22], dialPorts[2404])
		}
		dialMu.Unlock()
	}
}

// All that the source served runs on the other server: the new VM is there and refuses.
func TestNothingButWhatMovedAway(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	r.source("src-one", "192.0.2.11", false, "Debian GNU/Linux 12")
	before := &AnswerLook{Addr: "192.0.2.11", Port: 443, How: "accepted", At: time.Now().UTC(), Open: []AnswerPort{{Port: 443, By: "nginx", Alone: true}}}
	j := r.cut(t, "one", "", func(j *Job) { j.SourceAfter, j.AnswerBefore = "shutdown", before })
	refused := AnswerLook{Addr: "192.0.2.11", Port: 22, How: "refused", At: time.Now().UTC()}
	m.answerSaid(j, refused, len(answerAt))
	rowIs(t, j, rowAnswers, rowLook, "does not accept connections on port 443, as the source did before the cutover")
	before.runsAt(map[int]string{443: "db2"})
	m.answerSaid(j, refused, len(answerAt))
	rowIs(t, j, rowAnswers, rowChecked, "The server that stands in for this one (db2) has port 443 (nginx) open now")
	// It has come back meanwhile.
	m.answerSaid(j, AnswerLook{Addr: "192.0.2.11", Port: 443, How: "accepted", At: time.Now().UTC(), Open: []AnswerPort{{Port: 443, By: "nginx"}}}, len(answerAt))
	if w := j.Check.row(rowAnswers).Text; strings.Contains(w, "stands in") {
		t.Errorf("said to run in both places: %s", w)
	}
}
