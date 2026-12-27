package inventory

import (
	"reflect"
	"strings"
	"testing"
)

// A server that follows another one opened the connection to it; the clients that
// came to it, a connection with itself and the sockets of other programs are none of
// its partners.
func TestProcConns(t *testing.T) {
	const tcp = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:0CEA 00000000:0000 0A 00000000:00000000 00:00000000 00000000    27        0 1001 1 0 100 0 0 10 0
   1: 0B0200C0:B3A4 0C0200C0:0CEA 01 00000000:00000000 00:00000000 00000000    27        0 1002 1 0 20 4 30 10 -1
   2: 0B0200C0:0CEA 630200C0:D431 01 00000000:00000000 00:00000000 00000000    27        0 1003 1 0 20 4 30 10 -1
   3: 0B0200C0:0016 630200C0:D432 01 00000000:00000000 00:00000000 00000000     0        0 2001 1 0 20 4 30 10 -1
   4: 0100007F:B3A6 0100007F:0CEA 01 00000000:00000000 00:00000000 00000000    27        0 1004 1 0 20 4 30 10 -1
   5: 0B0200C0:B3A8 0D0200C0:0CEA 06 00000000:00000000 00:00000000 00000000    27        0 1005 1 0 20 4 30 10 -1
`
	const tcp6 = `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0000000000000000FFFF00000B0200C0:B3AA 0000000000000000FFFF00000E0200C0:0CEA 01 00000000:00000000 00:00000000 00000000    27        0 1006 1 0 20 4 30 10 -1
   1: B80D0120000000000000000005000000:B3AC B80D0120000000000000000006000000:0CEA 01 00000000:00000000 00:00000000 00000000    27        0 1007 1 0 20 4 30 10 -1
`
	for what, mine := range map[string]func(uid, inode string) bool{
		"by inode":   func(_, inode string) bool { return strings.HasPrefix(inode, "100") },
		"by account": func(uid, _ string) bool { return uid == "27" },
	} {
		listens := map[int]bool{}
		conns := append(ProcConns(strings.NewReader(tcp), mine, listens), ProcConns(strings.NewReader(tcp6), mine, listens)...)
		if want := []string{"192.0.2.12", "192.0.2.14", "2001:db8::6"}; !reflect.DeepEqual(DialledTo(conns, listens, nil), want) || !listens[3306] {
			t.Errorf("%s: opened connections to %v (listens on %v), want %v", what, DialledTo(conns, listens, nil), listens, want)
		}
		if to := DialledTo(conns, listens, map[int]bool{OraclePort: true}); to != nil {
			t.Errorf("%s: at the port of another program: %v", what, to)
		}
	}
}

// Two SQL Servers that ask each other for data are no partners; those connected at
// the port for mirroring are, whoever opened the connection.
func TestPartnerPort(t *testing.T) {
	listens, clients := map[int]bool{1433: true, 5022: true}, map[int]bool{1433: true}
	linked := []Conn{{Own: 50001, Far: "192.0.2.30", Port: 1433}, {Own: 1433, Far: "192.0.2.99", Port: 50444}}
	if with, _ := PartnerPort(linked, listens, clients); with != nil {
		t.Errorf("a server that is asked for data: %v", with)
	}
	for _, c := range []Conn{{Own: 5022, Far: "192.0.2.12", Port: 50100}, {Own: 50101, Far: "192.0.2.12", Port: 5022}} {
		if with, port := PartnerPort(append(linked, c), listens, clients); !reflect.DeepEqual(with, []string{"192.0.2.12"}) || port != 5022 {
			t.Errorf("%+v: %v at %d", c, with, port)
		}
	}
}
