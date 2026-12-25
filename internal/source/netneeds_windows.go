package source

import (
	"encoding/binary"
	"net"

	"hcimig/internal/inventory"
)

// NeedsNet looks at this Windows. Nothing is connected to and nothing is
// changed.
func NeedsNet() NetNeeds {
	start, ok := regDword(`SYSTEM\CurrentControlSet\Services\ClusSvc`, "Start")
	disks, err := localDisks(&Options{})
	if err != nil {
		return NetNeeds{Not: "its disks could not be listed (" + err.Error() + "), and one of them may be reached over the network"}
	}
	conns, known := tcpConnections()
	return netNeeds(disks, inventory.ServiceCounts(start, ok), conns, known)
}

// tcpConnections: the other ends of this machine's established connections.
func tcpConnections() (out []tcpConn, known bool) {
	const established = 5 // MIB_TCP_STATE_ESTAB
	add := func(state, port []byte, addr net.IP) {
		if binary.LittleEndian.Uint32(state) == established {
			// The port stands in network byte order in the first two bytes.
			out = append(out, tcpConn{addr: append(net.IP(nil), addr...), port: int(port[0])<<8 | int(port[1])})
		}
	}
	v4 := tcpRows(inet, ownerPIDConnections, 24) // state, address, port, remote address, remote port, pid
	for _, r := range v4 {
		add(r, r[16:], net.IP(r[12:16]))
	}
	v6 := tcpRows(inet6, ownerPIDConnections, 56) // address (16), scope, port, remote address (16), scope, port, state, pid
	for _, r := range v6 {
		add(r[48:], r[44:], net.IP(r[24:40]))
	}
	// hcimig itself is connected to its new VM now: an empty answer is none.
	return out, len(v4)+len(v6) > 0
}
