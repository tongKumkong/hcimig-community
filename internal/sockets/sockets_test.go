package sockets

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const procTCP = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:1538 00000000:0000 0A 00000000:00000000 00:00000000 00000000    26        0 21001 1 0 100 0 0 10 0
   1: 0100007F:0019 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 21002 1 0 100 0 0 10 0
   2: 0A0200C0:01BB 4D0200C0:C001 03 00000000:00000000 01:00000064 00000000     0        0 0 1 0 100 0 0 10 0
   3: 0A0200C0:01BB 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 21003 1 0 100 0 0 10 0
   4: 7F0200C0:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 21006 1 0 100 0 0 10 0
   5: 0A0200C0:1538 4D0200C0:C002 01 00000000:00000000 00:00000000 00000000    26        0 21004 1 0 100 0 0 10 0
   6: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 21005 1 0 100 0 0 10 0
   7: 0A0200C0:C00A 630200C0:0CEA 02 00000001:00000000 01:00000064 00000001    26        0 21007 1 0 100 0 0 10 0
   8: 0A0200C0:1538 4E0200C0:C003 06 00000000:00000000 03:00000D2C 00000000     0        0 0 3 0
   9: 0A0200C0:1538 0A0200C0:C004 01 00000000:00000000 00:00000000 00000000     0        0 21008 1 0 100 0 0 10 0
  10: 0100007F:1538 0100007F:C005 01 00000000:00000000 00:00000000 00000000     0        0 21009 1 0 100 0 0 10 0
`

const procTCP6 = `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:0016 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 31001 1 0 100 0 0 10 0
   1: 00000000000000000000000001000000:0277 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 31002 1 0 100 0 0 10 0
   2: 0000000000000000FFFF00000100007F:1F90 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 31003 1 0 100 0 0 10 0
   3: 0000000000000000FFFF00000A0200C0:0016 0000000000000000FFFF00004F0200C0:D001 01 00000000:00000000 02:00000D2C 00000000     0        0 31004 1 0 100 0 0 10 0
   4: B80D0120000000000000000001000000:0016 B80D0120000000000000000002000000:D002 01 00000000:00000000 02:00000D2C 00000000     0        0 31005 1 0 100 0 0 10 0
`

const procUDP = `   sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops
  271: 00000000:0202 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 41001 2 0000000000000000 0
  280: 3500007F:0035 00000000:0000 07 00000000:00000000 00:00000000 00000000   101        0 41002 2 0000000000000000 0
  300: 0A0200C0:C350 350200C0:0035 01 00000000:00000000 00:00000000 00000000   101        0 41003 2 0000000000000000 0
`

func portList(ports []Port) string {
	var l []string
	for _, p := range ports {
		n := fmt.Sprint(p.Port)
		if p.UDP {
			n += "/udp"
		}
		l = append(l, fmt.Sprintf("%s=%d", n, p.Owner))
	}
	return strings.Join(l, " ")
}

func connList(read func(each func(Conn))) string {
	var l []string
	read(func(c Conn) { l = append(l, fmt.Sprintf("%d<%s %d", c.Own.Port(), c.Far, c.State)) })
	return strings.Join(l, ", ")
}

// What a Linux says of its sockets: loopback ones are no other machine's business,
// half-open connections of an old kernel stand between the listeners, a UDP socket with
// a partner is a client's, and for the ports nothing is read past the first connection.
func TestProc(t *testing.T) {
	proc := t.TempDir()
	os.MkdirAll(filepath.Join(proc, "net"), 0o755)
	for n, s := range map[string]string{"tcp": procTCP, "tcp6": procTCP6, "udp": procUDP} { // no udp6: IPv6 is off
		if err := os.WriteFile(filepath.Join(proc, "net", n), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := portList(PortsProc(proc)), "5432=21001 443=21003 8080=21006 22=31001 514/udp=41001"; got != want {
		t.Errorf("ports: %s, want %s", got, want)
	}
	if got, want := connList(func(each func(Conn)) { ConnsProc(proc, each) }),
		"5432<192.0.2.77:49154 1, 49162<192.0.2.99:3306 2, 5432<192.0.2.78:49155 0, 22<192.0.2.79:53249 1, 22<[2001:db8::2]:53250 1"; got != want {
		t.Errorf("connections: %s, want %s", got, want)
	}
}

// A file that ends in the middle, or holds something else, is read as far as it goes.
func TestReadProcTorn(t *testing.T) {
	for _, s := range []string{"", "sl\n", "   0: 00000000:1538 00000000:0000 0A 0", "   0: 0000:1538 00000000:0000 0A 0 0 0 0 0 1 \n", "   0: 0000000G:1538 00000000:0000 0A 0 0 0 0 0 1 \n"} {
		procLines(strings.NewReader(s), func(l procSocket) bool {
			t.Errorf("%q: %+v", s, l)
			return true
		})
	}
}

// Windows' rows, as its header files lay them out.
func TestWindowsRows(t *testing.T) {
	le := func(b []byte, v uint32) { binary.LittleEndian.PutUint32(b, v) }
	be := func(b []byte, v uint16) { binary.BigEndian.PutUint16(b, v) }
	a4 := func(b []byte, s string) { x := netip.MustParseAddr(s).As4(); copy(b, x[:]) }
	a6 := func(b []byte, s string) { x := netip.MustParseAddr(s).As16(); copy(b, x[:]) }
	tcp4 := func(state uint32, own string, port uint16, far string, fport uint16) []byte {
		r := make([]byte, tcp4Row)
		le(r, state)
		a4(r[4:], own)
		be(r[8:], port)
		a4(r[12:], far)
		be(r[16:], fport)
		le(r[20:], 900)
		return r
	}
	tcp6 := make([]byte, tcp6Row)
	a6(tcp6, "2001:db8::1")
	be(tcp6[20:], 445)
	a6(tcp6[24:], "2001:db8::2")
	be(tcp6[44:], 50001)
	le(tcp6[48:], 11) // TIME_WAIT
	le(tcp6[52:], 4)
	table := func(first int, rows ...[]byte) []byte {
		b := make([]byte, first)
		le(b, uint32(len(rows)))
		for _, r := range rows {
			b = append(b, r...)
		}
		return append(b, make([]byte, 40)...) // the buffer is larger than the table
	}
	v4 := winRows(table(4, tcp4(2, "0.0.0.0", 1433, "0.0.0.0", 0), tcp4(2, "127.0.0.1", 1434, "0.0.0.0", 0),
		tcp4(5, "192.0.2.10", 1433, "192.0.2.77", 50002), tcp4(4, "192.0.2.10", 1433, "192.0.2.78", 50003), tcp4(3, "192.0.2.10", 50004, "192.0.2.99", 25),
		tcp4(5, "127.0.0.1", 50005, "127.0.0.1", 1434)), 4, tcp4Row)
	v6 := winRows(table(4, tcp6), 4, tcp6Row)
	udp4, udp6, lo := make([]byte, udp4Row), make([]byte, udp6Row), make([]byte, udp4Row)
	be(udp4[4:], 1812)
	le(udp4[8:], 1200)
	be(udp6[20:], 67)
	le(udp6[24:], 1300)
	a4(lo, "127.0.0.1")
	be(lo[4:], 53)
	ports := winPorts(winPorts(nil, v4, false), v6, false)
	ports = winPorts(winPorts(ports, winRows(table(8, udp4, lo), 8, udp4Row), true), winRows(table(8, udp6), 8, udp6Row), true)
	if got, want := portList(ports), "1433=900 1812/udp=1200 67/udp=1300"; got != want {
		t.Errorf("ports: %s, want %s", got, want)
	}
	if got, want := connList(func(each func(Conn)) { winConns(v4, each); winConns(v6, each) }), "1433<192.0.2.77:50002 1, 50004<192.0.2.99:25 2, 445<[2001:db8::2]:50001 0"; got != want {
		t.Errorf("connections: %s, want %s", got, want)
	}
	if rows := winRows(nil, 4, tcp4Row); rows != nil {
		t.Errorf("no table: %v", rows)
	}
	if rows := winRows(table(4, tcp4(2, "0.0.0.0", 1, "0.0.0.0", 0))[:20], 4, tcp4Row); rows != nil {
		t.Errorf("a torn table: %v", rows)
	}
}
