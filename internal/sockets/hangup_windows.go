package sockets

import (
	"net/netip"
	"os"
	"strings"
	"unsafe"
)

var procSetTCPEntry = iphlpapi.NewProc("SetTcpEntry")

// HangUp has this Windows close the connections that its programs opened to other
// machines, and says how many it closed. hcimig's own stay. (For IPv6 Windows has no such
// call.) again: nothing here.
func HangUp() (closed int, again func()) {
	again = func() {}
	if procSetTCPEntry.Find() != nil {
		return 0, again
	}
	open, own := openTCP(), ownAddrs()
	table := func() [][]byte { return winRows(winTable(procTCPTable, inet, tcpConnections), 4, tcp4Row) }
	var rows [][]byte
	owners := map[uint64]bool{}
	for _, r := range table() {
		if _, c := winTCP(r); called(c, open, own) && c.Owner != uint64(os.Getpid()) {
			rows, owners[c.Owner] = append(rows, r), true
		}
	}
	names := programs(owners)
	asked := map[[2]netip.AddrPort]bool{}
	for _, r := range rows {
		if _, c := winTCP(r); !strings.HasPrefix(strings.ToLower(names[c.Owner]), "hcimig") && closeRow(r) {
			asked[[2]netip.AddrPort{c.Own, c.Far}] = true
		}
	}
	for _, r := range table() { // whatever Windows said of it: only what is gone counts
		if _, c := winTCP(r); c.State == Up {
			delete(asked, [2]netip.AddrPort{c.Own, c.Far})
		}
	}
	return len(asked), again
}

// HangUpLines is for a Linux.
func HangUpLines() (before, after string) { return "", "" }

// closeRow closes the connection of this row (tcp4Row): Windows wants its first five
// numbers back, with the state in which it is to be.
func closeRow(r []byte) bool {
	const deleteTCB = 12 // MIB_TCP_STATE_DELETE_TCB
	var row [5]uint32
	copy((*[20]byte)(unsafe.Pointer(&row[0]))[:], r[:20])
	row[0] = deleteTCB
	e, _, _ := procSetTCPEntry.Call(uintptr(unsafe.Pointer(&row[0])))
	return uint32(e) == 0
}
