package source

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// linuxTree makes a system below a folder: a name ending in "@" is a link to what it
// holds.
func linuxTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, content := range files {
		link := strings.HasSuffix(p, "@")
		full := filepath.Join(root, strings.TrimSuffix(p, "@"))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		err := error(nil)
		if link {
			err = os.Symlink(content, full)
		} else {
			err = os.WriteFile(full, []byte(content), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const (
	vrrpConf = "global_defs { router_id a }\ninclude conf.d/*.conf\n"
	vrrpWeb  = "vrrp_instance web {\n  virtual_router_id 51\n  unicast_peer {\n    192.0.2.12\n  }\n  virtual_ipaddress {\n    192.0.2.50/24 dev eth0\n  }\n}\n"
	corosync = "totem {\n  cluster_name: his\n}\nnodelist {\n  node {\n    ring0_addr: db1\n  }\n  node {\n    ring0_addr: db2\n  }\n}\n"
	drbdConf = "include \"drbd.d/global_common.conf\";\ninclude \"drbd.d/*.res\";\n"
	drbdRes  = "resource r0 {\n  on db1 { address 192.0.2.11:7789; }\n  on db2 { address 192.0.2.12:7789; }\n}\n"
)

// Who takes over from a Linux is read from what runs, and on disks from what starts
// with the system: settings alone are left over from something that was tried once.
func TestLinuxStandIns(t *testing.T) {
	files := map[string]string{
		"etc/keepalived/keepalived.conf": vrrpConf, "etc/keepalived/conf.d/web.conf": vrrpWeb, "etc/corosync/corosync.conf": corosync,
		"proc/70/cmdline": "/usr/sbin/keepalived\x00--dont-fork\x00-f\x00/opt/ha/vip.conf\x00", "proc/70/root/opt/ha/vip.conf": strings.Replace(vrrpWeb, "51", "77", 1),
	}
	address := inventory.StandIn{Kind: inventory.StandAddress, Name: "51", With: []string{"192.0.2.12"}, Addrs: []string{"192.0.2.50"}}
	other := address
	other.Name = "77"
	cluster := inventory.StandIn{Kind: inventory.StandCluster, Name: "his", With: []string{"db2"}, Stop: "pacemaker"}
	root := linuxTree(t, files)
	for what, c := range map[string]struct {
		progs map[string]string
		want  []inventory.StandIn
	}{
		"nothing of it runs":    {map[string]string{"sshd": root + "/proc/1"}, nil},
		"both run":              {map[string]string{"corosync": root + "/proc/8", "keepalived": root + "/proc/9"}, []inventory.StandIn{cluster, address}},
		"nothing starts itself": {nil, nil},
	} {
		if got := linuxStandIns(root, c.progs, "db1.example.org"); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", what, got, c.want)
		}
	}
	if got := linuxStandIns("/", map[string]string{"keepalived": root + "/proc/70"}, "db1"); !reflect.DeepEqual(got, []inventory.StandIn{other}) {
		t.Errorf("settings elsewhere, in a container: %+v", got)
	}
	files["etc/systemd/system/multi-user.target.wants/keepalived.service@"] = "/usr/lib/systemd/system/keepalived.service"
	files["etc/rc.d/rc3.d/S20corosync@"] = "../init.d/corosync"
	if got := linuxStandIns(linuxTree(t, files), nil, "db1"); !reflect.DeepEqual(got, []inventory.StandIn{cluster, address}) {
		t.Errorf("both start with the system: %+v", got)
	}
}

// Disks that DRBD mirrors: to whom, and what stops for a final copy so that the two
// stay the same.
func TestLinuxMirroredDisks(t *testing.T) {
	for what, c := range map[string]struct {
		more map[string]string
		live bool
		with []string
		stop string
	}{
		"off":                     {nil, false, []string{"db2"}, ""},
		"no such disk now":        {nil, true, nil, ""},
		"in use":                  {map[string]string{"sys/block/drbd0/size": "1", "proc/self/mounts": "/dev/drbd0 /data xfs rw 0 0\n"}, true, []string{"db2"}, ""},
		"its service":             {map[string]string{"sys/block/drbd0/size": "1", "proc/self/mounts": "", "etc/systemd/system/multi-user.target.wants/drbd.service@": "x"}, true, []string{"db2"}, "drbd"},
		"cluster software has it": {map[string]string{"sys/block/drbd0/size": "1", "proc/self/mounts": "/dev/drbd0 /data xfs rw 0 0\n", "etc/corosync/corosync.conf": corosync}, true, []string{"db2"}, "pacemaker"},
	} {
		files := map[string]string{"etc/drbd.conf": drbdConf, "etc/drbd.d/global_common.conf": "common { net { protocol C; } }\n", "etc/drbd.d/r0.res": drbdRes}
		for k, v := range c.more {
			files[k] = v
		}
		if with, stop := mirroredTo(linuxTree(t, files), "db1", c.live); !reflect.DeepEqual(with, c.with) || stop != c.stop {
			t.Errorf("%s: %v, stop %q, want %v, %q", what, with, stop, c.with, c.stop)
		}
	}
}

// Which servers a database works with, by address: from the titles of a PostgreSQL's
// processes, and from the connections that a database opened itself.
func TestLinuxFactsNameThePartners(t *testing.T) {
	const head = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	conn := func(own, far, state, uid, inode string) string {
		return "   1: " + own + " " + far + " " + state + " 00000000:00000000 00:00000000 00000000 " + uid + " 0 " + inode + " 1 0 20 4 30 10 -1\n"
	}
	sends, takes := "postgres: walsender repl 192.0.2.9(40044) streaming 0/3000148\x00", "postgres: walreceiver streaming 0/3000148\x00"
	receiver := map[string]string{"proc/14/comm": "postgres\n", "proc/14/cmdline": takes, "proc/14/fd/5@": "socket:[9001]", "proc/14/net/tcp": head + conn("0B0200C0:B3A4", "080200C0:1538", "01", "26", "9001")}
	sender := map[string]string{"proc/13/comm": "postgres\n", "proc/13/cmdline": sends}
	oracle := map[string]string{"proc/20/comm": "ora_pmon_ERP\n", "proc/20/status": "Name:\tora_pmon_ERP\nUid:\t54321\t54321\t54321\t54321\n", "proc/20/net/tcp": head +
		conn("0B0200C0:C001", "070200C0:05F1", "01", "54321", "1") + conn("0B0200C0:C002", "060200C0:0019", "01", "54321", "2") + conn("0B0200C0:C003", "050200C0:05F1", "01", "0", "3") + conn("0B0200C0:05F1", "630200C0:C004", "01", "54321", "4")}
	join := func(ms ...map[string]string) map[string]string {
		out := map[string]string{}
		for _, m := range ms {
			for k, v := range m {
				out[k] = v
			}
		}
		return out
	}
	for what, c := range map[string]struct {
		files map[string]string
		kind  string
		link  string
		with  []string
		two   bool // it has a second copy that can take over with nobody to settle it
	}{
		"a main server":                      {sender, inventory.RolePostgres, "", []string{"192.0.2.9"}, true},
		"a standby":                          {receiver, inventory.RolePostgres, inventory.LinkFollows, []string{"192.0.2.8"}, false},
		"a standby that sends on":            {join(sender, receiver), inventory.RolePostgres, inventory.LinkBoth, []string{"192.0.2.9", "192.0.2.8"}, false},
		"a main server whose order is kept":  {join(sender, map[string]string{"proc/15/comm": "patroni\n"}), inventory.RolePostgres, inventory.LinkNode, []string{"192.0.2.9"}, false},
		"an Oracle that asks another one":    {oracle, inventory.RoleOracle, "", []string{"192.0.2.7"}, true},
		"an Oracle's standby":                {join(oracle, map[string]string{"proc/21/comm": "ora_mrp0_ERP\n"}), inventory.RoleOracle, inventory.LinkFollows, []string{"192.0.2.7"}, false},
		"an Oracle of a cluster (RAC)":       {join(oracle, map[string]string{"proc/21/comm": "ora_lms0_ERP\n"}), inventory.RoleOracle, "", nil, false},
		"a PostgreSQL that is alone, in one": {map[string]string{"proc/13/comm": "postgres\n", "proc/15/comm": "patroni\n"}, inventory.RolePostgres, "", nil, false},
	} {
		roles := linuxFacts(linuxTree(t, c.files)).Roles()
		if len(roles) != 1 || roles[0].Kind != c.kind {
			t.Errorf("%s: %+v", what, roles)
			continue
		}
		if r := roles[0]; r.Link != c.link || !reflect.DeepEqual(r.With, c.with) || inventory.SecondCopy(r) != c.two {
			t.Errorf("%s: link %q, with %v, second copy %v; want %q, %v, %v", what, r.Link, r.With, inventory.SecondCopy(r), c.link, c.with, c.two)
		}
	}
}
