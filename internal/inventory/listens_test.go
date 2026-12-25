package inventory

import (
	"reflect"
	"strings"
	"testing"
)

// What a Linux says of its listeners: loopback ones are no other machine's
// business, half-open connections of an old kernel stand between them, and
// nothing is read past the first connection.
func TestProcListens(t *testing.T) {
	const tcp = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:1538 00000000:0000 0A 00000000:00000000 00:00000000 00000000    26        0 21001 1 0 100 0 0 10 0
   1: 0100007F:0019 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 21002 1 0 100 0 0 10 0
   2: 0A0200C0:01BB 4D0200C0:C001 03 00000000:00000000 01:00000064 00000000     0        0 0 1 0 100 0 0 10 0
   3: 0A0200C0:01BB 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 21003 1 0 100 0 0 10 0
   4: 7F0200C0:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 21006 1 0 100 0 0 10 0
   5: 0A0200C0:1538 4D0200C0:C002 01 00000000:00000000 00:00000000 00000000    26        0 21004 1 0 100 0 0 10 0
   6: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 21005 1 0 100 0 0 10 0
`
	const tcp6 = `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:0016 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 31001 1 0 100 0 0 10 0
   1: 00000000000000000000000001000000:0277 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 31002 1 0 100 0 0 10 0
   2: 0000000000000000FFFF00000100007F:1F90 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 31003 1 0 100 0 0 10 0
`
	got := map[string]int{}
	ProcListens(strings.NewReader(tcp), got)
	ProcListens(strings.NewReader(tcp6), got)
	if want := (map[string]int{"21001": 5432, "21003": 443, "21006": 8080, "31001": 22}); !reflect.DeepEqual(got, want) {
		t.Fatalf("listeners: %v, want %v", got, want)
	}
}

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

// One program is told once, with all its ports, and by its unit where it has
// one: two services that both run java are two.
func TestProgramsAndTheirPorts(t *testing.T) {
	got := ""
	for _, p := range Programs([]Listen{{Port: 443, By: "nginx"}, {Port: 2049}, {Port: 8080, By: "java", Unit: "shop.service"}, {Port: 8081, By: "java", Unit: "crm.service"}, {Port: 8443, By: "java", Unit: "shop.service"}, {Port: 80, By: "nginx"}, {Port: 9000, By: "node", Unit: "shop.service"}}) {
		got += p.Unit + "(" + p.Named() + ") "
	}
	if want := "(nginx, port 443, 80) shop.service(java, port 8080, 8443) crm.service(java, port 8081) shop.service(node, port 9000) "; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	for n, want := range map[string]bool{"sshd": true, "sshd-session": true, "System": true, "svchost": true, "systemd-resolve": true, "sqlservr": true, "postgres": true, "lmgrd": true, "nginx": false, "java": false, "service": false} {
		if OwnProgram(n) != want {
			t.Errorf("%s: %v", n, !want)
		}
	}
}
