package manager

import (
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
)

// ruleLines: each as "< 10.30.2.21 1433 (shop-app; sqlservr)", ">" when the machine calls.
func ruleLines(l []*reportRule) (out []string) {
	for _, r := range l {
		s, ports := "< ", []string{}
		if r.Calls {
			s = "> "
		}
		if s += r.Peer.String(); r.Peer.IsSingleIP() {
			s = s[:2] + r.Peer.Addr().String()
		}
		for _, p := range r.Ports {
			ports = append(ports, sayPort(p))
		}
		what := r.Name
		if r.Many > 0 {
			what = fmt.Sprint(r.Many)
		}
		out = append(out, s+" "+strings.Join(ports, ",")+" ("+what+"; "+strings.Join(r.By, ", ")+")")
	}
	return out
}

// Who a rule names: a server by its address, PCs and tills by their network, the services
// on the internet that have another address every day as the internet, and banks alone.
func TestWhatAFirewallLetsThrough(t *testing.T) {
	k := &talks{}
	addr := func(i int, net string) netip.Addr { return netip.MustParseAddr(fmt.Sprintf("%s.%d", net, i)) }
	know := map[netip.Addr]partner{addr(21, "10.30.2"): {name: "shop-app"}, addr(22, "10.30.2"): {name: "admin-host"}, addr(5, "10.30.2"): {name: "dc1"},
		addr(40, "10.30.7"): {name: "pc-40", pc: true}}
	for i := 1; i <= hostsMost+1; i++ {
		know[addr(i, "10.30.6")] = partner{name: fmt.Sprint("node", i)}
	}
	know[addr(23, "10.30.2")], know[addr(24, "10.30.2")] = partner{name: "scan1"}, partner{name: "scan2"}
	for h := 0; h < 48; h++ {
		in := &sockets.Talks{Users: []sockets.PortUsers{{Port: 1433, From: []netip.Addr{addr(21, "10.30.2")}}, {Port: 445}, {Port: 443}}}
		call := func(by string, to ...string) {
			for _, a := range to {
				in.Calls = append(in.Calls, sockets.Called{To: netip.MustParseAddrPort(a), By: by})
			}
		}
		if h == 3 { // once
			in.Users = append(in.Users, sockets.PortUsers{Port: 22, From: []netip.Addr{addr(22, "10.30.2"), addr(23, "10.30.2"), addr(24, "10.30.2"), addr(77, "10.30.3")}})
			call("curl", "10.30.2.22:80", "10.30.3.9:80")
		}
		// Of the PCs and tills others come every hour; two of another network do by habit.
		for i := 40; i < 43; i++ {
			in.Users[0].From = append(in.Users[0].From, addr(i, "10.30.7"))
			in.Users[1].From = append(in.Users[1].From, addr(i+h%8*10, "10.30.7"))
		}
		in.Users[1].From = append(in.Users[1].From, addr(1, "10.30.8"), addr(2, "10.30.8"))
		in.Users[2].From = append(in.Users[2].From, addr(h, "198.51.100"))
		for i := 1; i <= hostsMost+1; i++ {
			in.Users[2].From = append(in.Users[2].From, addr(i, "10.30.6"))
		}
		call("lsass", "10.30.2.5:88", "10.30.2.5:389", "10.30.2.5:49670")
		call("winscp", "203.0.113.9:22", "203.0.113.17:22", "203.0.113.33:22")
		call("svchost", fmt.Sprintf("198.51.100.%d:443", 100+h), "198.51.100.99:443")
		call("scada", "10.30.9.1:502", "10.30.9.2:502", "10.30.9.3:502")
		k.add(int64(h), in, nil)
	}
	serves := map[int]string{1433: "sqlservr", 443: "nginx"}
	if got, want := ruleLines(k.rules(false, know, serves)), []string{
		"< 10.30.2.21 1433 (shop-app; sqlservr)",
		"< 10.30.6.0/24 443 (11; nginx)",
		"< 10.30.7.0/24 445,1433 (24; sqlservr)",
		"< 10.30.8.1 445 (; )",
		"< 10.30.8.2 445 (; )",
		"< 0.0.0.0/0 443 (48; nginx)",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("who connects to it:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got, want := ruleLines(k.rules(true, know, serves)), []string{
		"> 10.30.2.5 88,389,32768+ (dc1; lsass)",
		"> 10.30.9.0/24 502 (3; scada)",
		"> 203.0.113.9 22 (; winscp)",
		"> 203.0.113.17 22 (; winscp)",
		"> 203.0.113.33 22 (; winscp)",
		"> 0.0.0.0/0 443 (49; svchost)",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("whom it calls:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The Excel file has them for the machines whose new VM gets another address, before the
// cutover and after it, with the other end's new address too.
func TestTheSheetForTheFirewall(t *testing.T) {
	r := newCallsRig(t)
	m := r.m
	const sheet = "For the firewall"
	r.hours(30, "php-fpm 10.30.2.21:3306", "winscp 203.0.113.9:22", "app 10.40.1.7:9100")
	m.mu.Lock()
	r.j.Wave = "w1"
	r.src.Machine.NICs = []inventory.NIC{{MAC: "00:50:56:00:00:01", Addrs: []string{"10.30.2.10/24"}}, {MAC: "00:50:56:00:00:02", Addrs: []string{"10.40.1.10/24"}}}
	r.src.Machine.Listens = []inventory.Listen{{Port: 443, By: "nginx"}}
	db := &Job{ID: "db", Name: "shop-db", State: "synced", SourceNode: "src-db", Target: &Target{}}
	m.Jobs["db"], m.Nodes["src-db"].JobID = db, "db"
	m.mu.Unlock()
	m.talkMu.Lock()
	k := m.readTalks("src-a")
	k.Users = map[sockets.User]week{{Port: 443, Addr: netip.MustParseAddr("10.30.5.9")}: k.Watched}
	m.writeTalks("src-a", k)
	m.talkMu.Unlock()
	is := func(why string, want ...string) {
		t.Helper()
		names, b := bookOf(t, m, "lang=en&wave=w1")
		var got []string
		for i, l := range b[sheet] {
			if i > 0 {
				got = append(got, strings.ReplaceAll(fmt.Sprintf("%s > %s %s (%s; %s) for %s", l["From"], l["To"], l["Ports"], l["The other machine"], l["Program"], l["Old IP address"]), "\n", "+"))
			}
		}
		if !reflect.DeepEqual(got, want) || contains(names, sheet) != (len(want) > 0) || strings.Contains(fmt.Sprint(b["About this file"]), "does not see who sends there") != (len(want) > 0) {
			t.Fatalf("%s: %v\n%s\nwant\n%s", why, names, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	is("it keeps its address")
	choose := func(j *Job, ip ...string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		j.Target.Cards = nil
		for _, a := range ip {
			j.Target.Cards = append(j.Target.Cards, CardTarget{IP: a})
		}
	}
	choose(r.j, "10.30.2.10", "")
	is("its own address was chosen")
	// The second card keeps its address: who is there is reached by it.
	choose(r.j, "10.50.2.10", "")
	bank, clerk := "10.50.2.10 > 203.0.113.9 TCP 22 (; winscp) for 10.30.2.10", "10.30.5.9 > 10.50.2.10 TCP 443 (; nginx) for 10.30.2.10"
	is("another one was chosen", "10.50.2.10 > 10.30.2.21 TCP 3306 (shop-db; php-fpm) for 10.30.2.10", bank, clerk)
	choose(r.j, "10.50.2.10", "10.51.1.10")
	is("both cards", "10.50.2.10 > 10.30.2.21 TCP 3306 (shop-db; php-fpm) for 10.30.2.10", "10.51.1.10 > 10.40.1.7 TCP 9100 (; app) for 10.40.1.10",
		"10.50.2.10+10.51.1.10 > 203.0.113.9 TCP 22 (; winscp) for 10.30.2.10+10.40.1.10", "10.30.5.9 > 10.50.2.10+10.51.1.10 TCP 443 (; nginx) for 10.30.2.10+10.40.1.10")
	// One that was chosen for a machine that does not go to an SCP tenant.
	choose(r.j)
	m.mu.Lock()
	r.j.NewAddrs = []CardAddress{{Address: "10.50.2.10/24"}, {}}
	m.mu.Unlock()
	is("without a tenant", "10.50.2.10 > 10.30.2.21 TCP 3306 (shop-db; php-fpm) for 10.30.2.10", bank, clerk)
	m.mu.Lock()
	r.j.NewAddrs = nil
	m.mu.Unlock()
	// By UDP nobody is connected: the open ports stand there without a sender.
	m.mu.Lock()
	r.src.Machine.ListensUDP = []inventory.Listen{{Port: 514, By: "syslog-ng"}, {Port: 6514, By: "syslog-ng"}}
	m.mu.Unlock()
	choose(r.j, "10.50.2.10")
	is("a log server", "10.50.2.10 > 10.30.2.21 TCP 3306 (shop-db; php-fpm) for 10.30.2.10", bank, clerk, "not known > 10.50.2.10 UDP 514, 6514 (; syslog-ng) for 10.30.2.10")
	m.mu.Lock()
	r.src.Machine.ListensUDP = nil
	m.mu.Unlock()
	// Another customer has a machine with the database's address, and moves it.
	m.mu.Lock()
	r.source("src-far", "10.30.2.21", false, "Debian GNU/Linux 12")
	m.Jobs["far"], m.Nodes["src-far"].JobID = &Job{ID: "far", Name: "far", Account: "another", State: "synced", SourceNode: "src-far", Target: &Target{Cards: []CardTarget{{IP: "10.99.9.9"}}}}, "far"
	m.mu.Unlock()
	// The database gets another one as well: until it is cut over it has the old one.
	choose(r.j, "10.50.2.10")
	choose(db, "10.50.2.21")
	is("both machines", "10.50.2.10 > 10.30.2.21+10.50.2.21 TCP 3306 (shop-db; php-fpm) for 10.30.2.10", bank, clerk)
	m.mu.Lock()
	db.State, db.SrcAddrsCut = "done", [][]string{{"10.30.2.21/24"}}
	// After its own cutover it is what the new system reported.
	m.mu.Unlock()
	is("the database is cut over", "10.50.2.10 > 10.50.2.21 TCP 3306 (shop-db; php-fpm) for 10.30.2.10", bank, clerk)
	m.talkMu.Lock()
	m.writeTalks("a", m.readTalks("src-a"))
	m.talkMu.Unlock()
	m.mu.Lock()
	at := r.now.UTC()
	r.j.State, r.j.SrcAddrsCut, r.j.VM = "done", [][]string{{"10.30.2.10/24"}, {"10.40.1.10/24"}}, &dest.VM{ID: "v1", Name: "a", MACs: []string{"fe:fc:fe:00:00:01", "fe:fc:fe:00:00:02"}}
	r.j.VMAddrs = []VMAddr{{MAC: "fe:fc:fe:00:00:01", Addrs: []string{"10.60.2.10/24"}, From: "guest"}, {MAC: "fe:fc:fe:00:00:02", Addrs: []string{"10.40.1.10/24"}, From: "guest"}}
	r.j.Check = &AfterCheck{Since: at.Add(-time.Hour), At: at}
	m.mu.Unlock()
	over := []string{"10.60.2.10 > 10.50.2.21 TCP 3306 (shop-db; php-fpm) for 10.30.2.10", strings.Replace(bank, "10.50.2.10", "10.60.2.10", 1), strings.Replace(clerk, "10.50.2.10", "10.60.2.10", 1)}
	is("it is cut over", over...)
	// A second address of that card came along. The database is not in that network any more.
	m.mu.Lock()
	r.j.SrcAddrsCut[0], r.j.VMAddrs[0].Addrs = append(r.j.SrcAddrsCut[0], "10.30.2.61/24"), append(r.j.VMAddrs[0].Addrs, "10.30.2.61/24")
	m.mu.Unlock()
	is("a second address", over...)
}
