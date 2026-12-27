package source

import (
	"net"
	"strconv"

	"hcimig/internal/inventory"
)

// NetNeeds is what a running Windows needs its network for besides serving
// others: what must not be cut while it is shut for a final copy
// (internal/netshut).
type NetNeeds struct {
	// Not: why its network must stay as it is ("": it can be shut).
	Not string
	// Servers: the file servers it is connected to now ("192.0.2.5:445").
	Servers []string
}

// tcpConn is the other end of a connection this machine has.
type tcpConn struct {
	addr net.IP
	port int
}

// netNeeds judges it. cluster: it is a node of a Windows failover cluster.
// known: its connections could be listed.
func netNeeds(disks []inventory.Disk, cluster bool, conns []tcpConn, known bool) NetNeeds {
	if cluster {
		return NetNeeds{Not: "it is a node of a failover cluster, whose other nodes would think that it has failed"}
	}
	file := ""
	for _, d := range disks {
		switch d.Bus {
		case "iscsi":
			return NetNeeds{Not: "its disk " + d.Name + " is reached over the network (iSCSI)"}
		case "vhd":
			file = d.Name
		}
	}
	if !known {
		return NetNeeds{Not: "Windows did not say what it is connected to, so its storage could be cut off"}
	}
	var n NetNeeds
	seen := map[string]bool{}
	for _, c := range conns {
		if c.addr == nil || c.addr.IsLoopback() || c.addr.IsUnspecified() {
			continue
		}
		at := net.JoinHostPort(c.addr.String(), strconv.Itoa(c.port))
		switch c.port {
		case 3260:
			return NetNeeds{Not: "it is connected to iSCSI storage at " + c.addr.String()}
		case 4420: // NVMe over TCP: Windows shows its disks like those inside
			return NetNeeds{Not: "it is connected to NVMe storage at " + c.addr.String()}
		case 139, 445, 2049: // SMB, NFS
			if file != "" {
				return NetNeeds{Not: "its disk " + file + " is a file, which can lie on the file server " + c.addr.String()}
			}
			if !seen[at] {
				seen[at] = true
				n.Servers = append(n.Servers, at)
			}
		}
	}
	return n
}
