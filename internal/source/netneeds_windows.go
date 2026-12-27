package source

import (
	"net"

	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
)

// NeedsNet looks at this Windows. Nothing is connected to and nothing is
// changed.
func NeedsNet() NetNeeds {
	disks, err := localDisks(&Options{})
	if err != nil {
		return NetNeeds{Not: "its disks could not be listed (" + err.Error() + "), and one of them may be reached over the network"}
	}
	return needsNet(disks)
}

func needsNet(disks []inventory.Disk) NetNeeds {
	conns, known := tcpConnections()
	return netNeeds(disks, clusterNode(), conns, known)
}

// localNetStays: why the network of this Windows, with these disks, would stay open at
// a final copy now ("": it can be shut). The Cut over dialog promises by it.
func localNetStays(disks []inventory.Disk) string { return needsNet(disks).Not }

// tcpConnections: the other ends of this machine's connections that stand.
func tcpConnections() (out []tcpConn, known bool) {
	sockets.Conns(func(c sockets.Conn) {
		known = true
		if c.State == sockets.Up {
			out = append(out, tcpConn{addr: net.IP(c.Far.Addr().AsSlice()), port: int(c.Far.Port())})
		}
	})
	// hcimig itself is connected to its new VM now: an empty answer is none.
	return out, known
}
