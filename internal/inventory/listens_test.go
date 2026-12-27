package inventory

import (
	"encoding/json"
	"reflect"
	"testing"
)

// A port the system hands out by itself is another one after a restart, so
// it is not promised to the manager. The range is the machine's own.
func TestFixedListens(t *testing.T) {
	all := []Listen{{Port: 5432, By: "postgres"}, {Port: 22, By: ""}, {Port: 22, By: "sshd"}, {Port: 40123, By: "rpc.statd"}, {Port: 9100, By: "node_exporter"}, {Port: 5432, By: "other"}}
	if got, want := FixedListens(all, 32768, 60999), []Listen{{Port: 22, By: "sshd"}, {Port: 5432, By: "postgres"}, {Port: 9100, By: "node_exporter"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	if got, want := FixedListens(all, 9000, 65500), []Listen{{Port: 22, By: "sshd"}, {Port: 5432, By: "postgres"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("a range set by hand: %v, want %v", got, want)
	}
	if got := FixedListens(nil, 1, 2); got != nil {
		t.Fatalf("nothing listens: %v", got)
	}
}

// Of UDP only what other machines ask for counts: not where a system announces
// itself, not what a program opened for its own questions.
func TestFixedUDP(t *testing.T) {
	udp := func(port int, by string) Listen { return Listen{Port: port, UDP: true, By: by} }
	all := []Listen{udp(514, "syslog-ng"), udp(1812, "radiusd"), udp(1813, "radiusd"), udp(40000, "radiusd"),
		udp(68, "dhclient"), udp(26478, "dhclient"), udp(5353, "avahi-daemon"), udp(111, "rpcbind"), udp(733, "rpcbind"), udp(892, "rpc.mountd"), udp(2049, ""),
		udp(137, "System"), udp(443, "System"), udp(9000, "hcimig"), udp(53, "dns"), udp(53, "dns")}
	for p := 2000; p < 2100; p++ {
		all = append(all, udp(p, "dns"))
	}
	want := []Listen{udp(53, "dns"), udp(443, "System"), udp(514, "syslog-ng"), udp(1812, "radiusd"), udp(1813, "radiusd"), udp(2049, "")}
	if got := FixedUDP(all, 32768, 60999); !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	// The manager can tell a machine that has none from one whose agent does not say.
	for _, c := range []struct {
		m    Machine
		want bool
	}{{Machine{ListensUDP: FixedUDP([]Listen{udp(68, "dhclient")}, 32768, 60999)}, true}, {Machine{}, false}} {
		var got Machine
		if b, err := json.Marshal(c.m); err != nil || json.Unmarshal(b, &got) != nil || (got.ListensUDP != nil) != c.want || len(got.ListensUDP) != 0 {
			t.Errorf("%+v arrives as %#v", c.m.ListensUDP, got.ListensUDP)
		}
	}
}

// One program is told once, with all its ports, and by its unit where it has
// one: two services that both run java are two.
func TestProgramsAndTheirPorts(t *testing.T) {
	got := ""
	for _, p := range Programs([]Listen{{Port: 443, By: "nginx"}, {Port: 2049}, {Port: 8080, By: "java", Unit: "shop.service"}, {Port: 8081, By: "java", Unit: "crm.service"}, {Port: 8443, By: "java", Unit: "shop.service"}, {Port: 80, By: "nginx"}, {Port: 9000, By: "node", Unit: "shop.service"}, {Port: 443, UDP: true, By: "nginx"}}) {
		got += p.Unit + "(" + p.Named() + ") "
	}
	if want := "(nginx, port 443, 80, 443/udp) shop.service(java, port 8080, 8443) crm.service(java, port 8081) shop.service(node, port 9000) "; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	// A database counts as told only where the machine has that role: an older agent
	// finds none for a MySQL on Windows.
	roles := []Role{{Kind: RolePostgres}, {Kind: RoleDatabase, Name: "Firebird"}, {Kind: RoleLicence, Name: "FlexNet"}}
	if OwnProgram("lmgrd", roles[:1]) {
		t.Error("lmgrd without its role")
	}
	for n, want := range map[string]bool{"sshd": true, "sshd-session": true, "System": true, "svchost": true, "systemd-resolve": true, "sqlservr": true, "postgres": true, "lmgrd": true, "firebird": true, "mysqld": false, "dbsrv17": false, "nginx": false, "java": false, "service": false} {
		if OwnProgram(n, roles) != want {
			t.Errorf("%s: %v", n, !want)
		}
	}
}

// Programs elsewhere work with a database that takes them, and with shared folders. What
// only the machine itself uses is none of theirs.
func TestWhatOthersWorkWith(t *testing.T) {
	web := []Listen{{Port: 22, By: "sshd"}, {Port: 443, By: "nginx"}}
	with := func(port int, by string) []Listen { return append([]Listen{{Port: port, By: by}}, web...) }
	for _, c := range []struct {
		r    Role
		l    []Listen
		want bool
	}{
		{Role{Kind: RoleSQL, Name: "MSSQLSERVER", State: RoleRunning}, web, true}, // its port may be one of those that are left out
		{Role{Kind: RoleSQL, Name: "POS", State: RoleStopped}, nil, false},
		{Role{Kind: RoleSQL, Name: "MICROSOFT##WID"}, nil, false},
		{Role{Kind: RoleFiles, State: RoleRunning}, web, true},
		{Role{Kind: RoleFiles, State: RoleStopped}, nil, false},
		{Role{Kind: RolePostgres}, web, false},
		{Role{Kind: RolePostgres}, with(5432, "postgres"), true},
		{Role{Kind: RolePostgres}, nil, true}, // not known
		{Role{Kind: RoleMySQL}, with(3306, "mysqld"), true},
		{Role{Kind: RoleMySQL}, with(5432, "postgres"), false},
		{Role{Kind: RoleOracle}, with(1521, "tnslsnr"), true},
		{Role{Kind: RoleDatabase, Name: "Firebird"}, with(3050, "Firebird"), true},
		{Role{Kind: RoleDatabase, Name: "Informix"}, with(3050, "firebird"), false},
		{Role{Kind: RoleRedis}, web, false},
		{Role{Kind: RoleEtcd}, with(2379, "etcd"), false}, // its cluster moves as one
		{Role{Kind: RoleDC}, web, false},
		{Role{Kind: RoleLicence, Name: "FlexNet"}, nil, false},
	} {
		if got := ServesOthers(c.r, c.l); got != c.want {
			t.Errorf("%+v, %v: %v", c.r, c.l, got)
		}
	}
}
