package inventory

import (
	"reflect"
	"testing"
)

// clusterReg: the part of a failover cluster's own hive that is read.
func clusterReg(witness string, resources ...[3]string) winReg {
	r := winReg{}
	r.set(winCluster, "ClusterName", sz("SQLCL1"))
	r.set(winCluster+`\Nodes\1`, "NodeName", sz("SRV-DB1"))
	r.set(winCluster+`\Nodes\2`, "NodeName", sz("SRV-DB2"))
	r.set(winCluster+`\Quorum`, "Resource", sz(witness))
	for i, l := range resources { // type, address, id
		k := winCluster + `\Resources\` + l[2]
		r.set(k, "Type", sz(l[0]))
		r.set(k, "Name", sz("resource "+string(rune('a'+i))))
		if l[1] != "" {
			r.set(k+`\Parameters`, "Address", sz(l[1]))
		}
	}
	return r
}

func TestWindowsCluster(t *testing.T) {
	group := [][3]string{{"IP Address", "192.0.2.60", "g1"}, {"Network Name", "", "g2"}, {"SQL Server Availability Group", "", "g3"},
		{"IP Address", "192.0.2.61", "g4"}, {"IPv6 Address", "2001:db8::61", "g5"}}
	want := StandIn{Kind: StandCluster, Name: "SQLCL1", With: []string{"SRV-DB2"}, Addrs: []string{"192.0.2.60", "192.0.2.61", "2001:db8::61"}}
	for _, c := range []struct {
		name    string
		witness string
		more    [][3]string
		disks   bool
	}{
		{"an availability group", "", nil, false},
		{"with a disk that only votes", "D1", [][3]string{{"Physical Disk", "", "d1"}}, false},
		{"a cluster with a shared disk", "d1", [][3]string{{"Physical Disk", "", "d1"}, {"Physical Disk", "", "d2"}}, true},
	} {
		w := want
		w.Disks = c.disks
		if got := WindowsStandIns(clusterReg(c.witness, append(append([][3]string{}, group...), c.more...)...), "srv-db1"); !reflect.DeepEqual(got, []StandIn{w}) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, w)
		}
	}
	if got := WindowsStandIns(winReg{}, "srv-db1"); got != nil {
		t.Errorf("a plain Windows: %+v", got)
	}
}

func TestWindowsBalance(t *testing.T) {
	r := winReg{}
	k := winBalance + `\{A1}`
	r.set(k, "ClusterName", sz("www.example.com"))
	r.set(k, "ClusterIPAddress", sz("192.0.2.80"))
	r.set(k, "DedicatedIPAddress", sz("192.0.2.11"))
	r.set(winSvc+`\Tcpip\Parameters\Interfaces\{A1}`, "IPAddress", sz("192.0.2.11", "192.0.2.80", "192.0.2.81"))
	r.set(winBalance+`\{B2}`, "ClusterIPAddress", sz("0.0.0.0"))
	want := []StandIn{{Kind: StandBalance, Name: "www.example.com", Addrs: []string{"192.0.2.80", "192.0.2.81"}}}
	if got := WindowsStandIns(r, "srv-web1"); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	// Without an address of its own only the cluster's is known to be shared.
	r.set(k, "DedicatedIPAddress", sz("0.0.0.0"))
	if got := WindowsStandIns(r, "srv-web1"); !reflect.DeepEqual(SharedAddrs(got), []string{"192.0.2.80"}) {
		t.Errorf("without an address of its own: %+v", got)
	}
	// As Windows Server 2025 has it: two that are shared, and two of its own.
	r = winReg{}
	r.set(k, "ClusterName", sz("nlb.example.com"))
	r.set(k, "ClusterIPAddress", sz("192.0.2.217"))
	r.set(k, "VirtualIPAddresses", sz("192.0.2.217", "192.0.2.218"))
	r.set(k, "DedicatedIPAddresses", sz("198.51.100.116", "192.0.2.116"))
	r.set(winSvc+`\Tcpip\Parameters\Interfaces\{A1}`, "IPAddress", sz("198.51.100.116", "192.0.2.116", "192.0.2.217", "192.0.2.218"))
	if got := WindowsStandIns(r, "srv-web1"); !reflect.DeepEqual(SharedAddrs(got), []string{"192.0.2.217", "192.0.2.218"}) {
		t.Errorf("Windows Server 2025: %+v", got)
	}
}

func TestWindowsDomainControllers(t *testing.T) {
	r := winReg{}
	r.set(winSvc+`\Tcpip\Parameters`, "NV Domain", sz("Corp.Example.com"))
	for typ, want := range map[string][]StandIn{"LanmanNT": {{Kind: StandDomain, Name: "corp.example.com"}}, "ServerNT": nil} { // a member of the domain has that name too
		r.set(winCtl+`\ProductOptions`, "ProductType", sz(typ))
		if got := WindowsStandIns(r, "srv-dc1"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v, want %+v", typ, got, want)
		}
	}
}

func TestAddedAddrs(t *testing.T) {
	r := winReg{}
	r.set(winCtl+`\Nsi\{eb004a00-9b1a-11d4-9123-0050047759bc}\10`, "0000000000000600c000023400000000", nil) // 192.0.2.52
	kept := KeptAddrs(r)
	for _, c := range []struct {
		name       string
		now, fixed []string
		lease      string
		want       []string
	}{
		{"fixed, and one that a program added", []string{"192.0.2.50/24", "192.0.2.11/24", "fe80::1/64"}, []string{"192.0.2.11"}, "", []string{"192.0.2.50"}},
		{"only fixed ones", []string{"192.0.2.11/24", "192.0.2.12/24"}, []string{"192.0.2.11", "192.0.2.12"}, "", nil},
		{"from DHCP, and one that a program added", []string{"192.0.2.99/24", "192.0.2.50/24"}, []string{"0.0.0.0"}, "192.0.2.99", []string{"192.0.2.50"}},
		{"set in PowerShell, kept in the other table", []string{"192.0.2.11/24", "192.0.2.52/24"}, append([]string{"192.0.2.11"}, kept...), "", nil},
		{"settings that are not understood", []string{"192.0.2.50/24"}, nil, "", nil},
		{"made by Windows itself", []string{"192.0.2.11/24", "169.254.3.4/16", "2001:db8::5/64"}, []string{"192.0.2.11"}, "", nil},
	} {
		if got := AddedAddrs(c.now, c.fixed, c.lease); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestKeepalived(t *testing.T) {
	const conf = `
! Configuration File for keepalived
global_defs { router_id web1 }
vrrp_script chk { script "/usr/bin/killall -0 haproxy" # not a peer: 192.0.2.99
}
vrrp_instance VI_1 {
    state MASTER
    interface eth0
    virtual_router_id 51
    priority 101
    unicast_src_ip 192.0.2.11
    unicast_peer {
        192.0.2.12
    }
    authentication { auth_type PASS
      auth_pass 1111 }
    virtual_ipaddress {
        192.0.2.50/24 brd 192.0.2.255 dev eth0 label eth0:1
        192.0.2.51
    }
}
vrrp_instance VI_2 {
    virtual_router_id 52
    virtual_ipaddress { 192.0.2.53/24 dev eth0 }
}
virtual_server 192.0.2.50 80 { real_server 192.0.2.21 80 { weight 1 } }
`
	want := []StandIn{
		{Kind: StandAddress, Name: "51", With: []string{"192.0.2.12"}, Addrs: []string{"192.0.2.50", "192.0.2.51"}},
		{Kind: StandAddress, Name: "52", Addrs: []string{"192.0.2.53"}},
	}
	if got := Keepalived(conf); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := Keepalived("virtual_server 192.0.2.50 80 { }\n}\n"); got != nil {
		t.Errorf("a balancer without a partner: %+v", got)
	}
}

func TestLinuxCluster(t *testing.T) {
	const names = `totem {
  version: 2
  cluster_name: erpcl
}
nodelist {
  node {
    ring0_addr: 192.0.2.11
    name: alpha
    nodeid: 1
  }
  node {
    ring0_addr: 192.0.2.12
    name: bravo
  }
}
`
	const links = `totem {
  cluster_name: erpcl
  interface {
    bindnetaddr: 192.0.2.0
  }
}
nodelist {
  node {
    ring0_addr: 192.0.2.11
  }
  node {
    ring0_addr: 192.0.2.12
  }
}
`
	const cib = `<?xml version="1.0"?><cib><configuration><nodes><node id="1" uname="alpha"/><node id="2" uname="bravo"/></nodes>
<resources><group id="g"><primitive class="ocf" provider="heartbeat" type="IPaddr2" id="vip"><instance_attributes><nvpair name="ip" value="192.0.2.50"/><nvpair name="cidr_netmask" value="24"/></instance_attributes></primitive>
<primitive class="ocf" type="Filesystem" id="fs"><instance_attributes><nvpair name="device" value="/dev/drbd0"/></instance_attributes></primitive></group></resources></configuration></cib>`
	for _, c := range []struct {
		name string
		f    ClusterFiles
		self []string
		want StandIn
	}{
		{"corosync with names, disks mirrored", ClusterFiles{Corosync: names, CIB: cib}, []string{"alpha.example.com"},
			StandIn{Kind: StandCluster, Name: "erpcl", With: []string{"bravo"}, Addrs: []string{"192.0.2.50"}, Stop: "pacemaker"}},
		{"corosync with addresses", ClusterFiles{Corosync: links}, []string{"alpha", "192.0.2.11"},
			StandIn{Kind: StandCluster, Name: "erpcl", With: []string{"192.0.2.12"}, Stop: "pacemaker"}},
		{"with addresses, and its own is not known", ClusterFiles{Corosync: links}, []string{"alpha"},
			StandIn{Kind: StandCluster, Name: "erpcl", Stop: "pacemaker"}},
		{"an older system with a shared disk", ClusterFiles{Cluster: `<cluster name="oldcl"><clusternodes><clusternode name="alpha"/><clusternode name="bravo"/></clusternodes>
<rm><resources><ip address="192.0.2.50/24"/><fs device="/dev/sdc1" mountpoint="/data"/></resources></rm></cluster>`}, []string{"bravo"},
			StandIn{Kind: StandCluster, Name: "oldcl", With: []string{"alpha"}, Addrs: []string{"192.0.2.50"}, Disks: true, Stop: "rgmanager"}},
	} {
		if got, ok := LinuxCluster(c.f, c.self...); !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v (%v), want %+v", c.name, got, ok, c.want)
		}
	}
	// As a distribution ships it: for one machine, on no network.
	if got, ok := LinuxCluster(ClusterFiles{Corosync: "totem {\n cluster_name: debian\n}\nnodelist {\n node {\n ring0_addr: 127.0.0.1\n }\n}\n"}, "alpha"); ok {
		t.Errorf("a file as shipped: %+v", got)
	}
}

func TestMirrored(t *testing.T) {
	const res = `global { usage-count no; }
common { disk { on-io-error detach; } }
resource r0 {
  device /dev/drbd0; disk /dev/sdb1; meta-disk internal;
  on alpha { address 192.0.2.11:7789; } # on charlie
  on "bravo" { address 192.0.2.12:7789; }
}
`
	if got := Mirrored(res, "alpha.example.com"); !reflect.DeepEqual(got, []string{"bravo"}) {
		t.Errorf("got %v", got)
	}
	if got := Mirrored("resource r1 { connection-mesh { hosts alpha bravo charlie; } }", "charlie"); !reflect.DeepEqual(got, []string{"alpha", "bravo"}) {
		t.Errorf("three machines: %v", got)
	}
	if got := Mirrored(res, "delta"); got != nil {
		t.Errorf("settings of other machines: %v", got)
	}
}

func TestCleanStandIns(t *testing.T) {
	got := CleanStandIns([]StandIn{{Kind: "other"}, {Kind: StandAddress, Name: "a\nb", With: []string{"", "x", "x"}, Addrs: []string{"192.0.2.50/32", "192.0.2.50", "127.0.0.1", "eth0", "0.0.0.0"}}})
	want := []StandIn{{Kind: StandAddress, Name: "a b", With: []string{"x"}, Addrs: []string{"192.0.2.50"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
