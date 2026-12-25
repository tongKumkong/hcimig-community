package source

import (
	"net"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

func TestWhatAWindowsNeedsItsNetworkFor(t *testing.T) {
	conn := func(addr string, port int) tcpConn { return tcpConn{addr: net.ParseIP(addr), port: port} }
	local := inventory.Disk{Name: "PhysicalDrive0", Bus: "sata"}
	for _, c := range []struct {
		what    string
		disks   []inventory.Disk
		cluster bool
		conns   []tcpConn
		unknown bool
		not     string
		servers []string
	}{
		{what: "a plain server", disks: []inventory.Disk{local}, conns: []tcpConn{conn("192.0.2.9", 50123), conn("192.0.2.8", 1433)}},
		{what: "mapped drives", disks: []inventory.Disk{local}, conns: []tcpConn{conn("192.0.2.5", 445), conn("192.0.2.5", 445), conn("2001:db8::5", 445), conn("127.0.0.1", 445), conn("192.0.2.6", 2049)},
			servers: []string{"192.0.2.5:445", "[2001:db8::5]:445", "192.0.2.6:2049"}},
		{what: "an iSCSI disk", disks: []inventory.Disk{local, {Name: "PhysicalDrive1", Bus: "iscsi"}}, not: "PhysicalDrive1 is reached over the network"},
		{what: "an iSCSI session without a disk", disks: []inventory.Disk{local}, conns: []tcpConn{conn("192.0.2.20", 3260)}, not: "iSCSI storage at 192.0.2.20"},
		{what: "NVMe storage", disks: []inventory.Disk{local, {Name: "PhysicalDrive1", Bus: "nvme"}}, conns: []tcpConn{conn("192.0.2.21", 4420)}, not: "NVMe storage at 192.0.2.21"},
		{what: "a cluster", disks: []inventory.Disk{local}, cluster: true, not: "failover cluster"},
		{what: "a disk that is a file, and a file server", disks: []inventory.Disk{local, {Name: "PhysicalDrive2", Bus: "vhd"}}, conns: []tcpConn{conn("192.0.2.5", 445)}, not: "can lie on the file server 192.0.2.5"},
		{what: "a disk that is a file, and none", disks: []inventory.Disk{local, {Name: "PhysicalDrive2", Bus: "vhd"}}, conns: []tcpConn{conn("192.0.2.9", 80)}},
		{what: "connections that could not be listed", disks: []inventory.Disk{local}, unknown: true, not: "did not say what it is connected to"},
	} {
		got := netNeeds(c.disks, c.cluster, c.conns, !c.unknown)
		if (c.not == "") != (got.Not == "") || !strings.Contains(got.Not, c.not) || !reflect.DeepEqual(got.Servers, c.servers) {
			t.Errorf("%s: %+v", c.what, got)
		}
	}
}
