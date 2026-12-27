package manager

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

const sharedIP = "192.0.2.50"

var (
	ownCluster  = inventory.StandIn{Kind: inventory.StandCluster, Name: "SQLCL", With: []string{"db2"}, Addrs: []string{sharedIP}}
	vrrpAddress = inventory.StandIn{Kind: inventory.StandAddress, Name: "51", Addrs: []string{sharedIP}}
	mainDB      = inventory.Role{Kind: inventory.RolePostgres, Evidence: "running: postgres", Stop: []string{"postgresql.service"}, Partners: "it sends its changes to another server", With: []string{"192.0.2.12"}}
)

// standRig: db1 with a migration, and db2, which this manager knows as well.
func standRig(t *testing.T, addrs ...string) (*Manager, *Job, *Node, *Node) {
	t.Helper()
	m, _ := testManager(t)
	a, b := agentOf(t, m, "db1", "00:11:22:33:44:01", "linux", false), agentOf(t, m, "db2", "00:11:22:33:44:02", "linux", false)
	m.mu.Lock()
	defer m.mu.Unlock()
	a.Machine.NICs[0].Addrs, b.Machine.NICs[0].Addrs = append([]string{"192.0.2.11/24"}, addrs...), []string{"192.0.2.12/24"}
	j := &Job{ID: "j1", Name: "db1", SourceNode: a.ID, State: "synced"}
	m.Jobs[j.ID] = j
	return m, j, a, b
}

// Who takes over is one line of the Cut over dialog: that this is normal, and what to do
// before where there is something to do. Of an ordinary machine nothing is said.
func TestWhoTakesOverIsOneLineOfTheDialog(t *testing.T) {
	shared, unknown := ownCluster, vrrpAddress
	shared.Disks, unknown.Name = true, "77"
	balance := inventory.StandIn{Kind: inventory.StandBalance, Name: "web", Addrs: []string{sharedIP}}
	cluster := inventory.GuestFacts{Services: []string{"ClusSvc"}}.Roles()
	follower := mainDB
	follower.Link, follower.Partners = inventory.LinkFollows, "it receives the changes of another server"
	for what, c := range map[string]struct {
		here   bool // the source has the shared address now
		stands []inventory.StandIn
		roles  []inventory.Role
		other  func(b *Node)
		want   string // the notes of all rows
		not    string
	}{
		"an ordinary machine":             {here: true, want: ""},
		"in charge of a cluster":          {here: true, stands: []inventory.StandIn{ownCluster}, roles: cluster, want: "while the source is off, its work moves to db2 (cluster SQLCL). That is normal: the new VM catches up by itself. The source is in charge now (" + sharedIP + "): move its roles to another node before the cutover"},
		"in a cluster, not in charge":     {stands: []inventory.StandIn{ownCluster}, roles: cluster, want: "while the source is off, its work moves to db2 (cluster SQLCL). That is normal: the new VM catches up by itself"},
		"a cluster that shares disks":     {here: true, stands: []inventory.StandIn{shared}, roles: cluster, want: "a node of the cluster SQLCL, like db2: disks that they share are not copied"},
		"a cluster of an older agent":     {roles: cluster, want: "a failover cluster node: while the source is off, the other nodes do its work. Disks that the nodes share are not copied"},
		"it has the address":              {here: true, stands: []inventory.StandIn{vrrpAddress}, want: "while the source is off, its shared address (" + sharedIP + ") moves to another server. That is normal: nothing to do"},
		"the other one is known by it":    {here: true, stands: []inventory.StandIn{vrrpAddress}, other: func(b *Node) { b.Machine.StandIns = []inventory.StandIn{vrrpAddress} }, want: "while the source is off, its shared address (" + sharedIP + ") moves to db2. That is normal: nothing to do"},
		"another pair with that address":  {here: true, stands: []inventory.StandIn{vrrpAddress}, other: func(b *Node) { b.Machine.StandIns = []inventory.StandIn{unknown} }, want: "while the source is off, its shared address (" + sharedIP + ") moves to another server. That is normal: nothing to do"},
		"the other one has the address":   {stands: []inventory.StandIn{vrrpAddress}, want: ""},
		"load balancing of Windows":       {here: true, stands: []inventory.StandIn{balance}, want: "while the source is off, all users of " + sharedIP + " go to another server. That is normal: nothing to do now"},
		"a database with a standby":       {here: true, stands: []inventory.StandIn{vrrpAddress}, roles: []inventory.Role{mainDB}, want: ". If db2 can take over by itself, switch that off before the cutover. Otherwise both take in data once the new VM runs, and what one of them took in is lost", not: "That is normal"},
		"the same under cluster software": {here: true, stands: []inventory.StandIn{ownCluster}, roles: []inventory.Role{mainDB}, want: "while the source is off, its work moves to db2", not: "switch that off"},
		"a standby":                       {roles: []inventory.Role{follower}, want: "catches up by itself after the cutover", not: "switch that off"},
		"a database that only the other one": {roles: []inventory.Role{{Kind: inventory.RoleMySQL, Evidence: "service MySQL80"}}, other: func(b *Node) {
			b.Machine.Roles = []inventory.Role{{Kind: inventory.RoleMySQL, Link: inventory.LinkFollows, With: []string{"192.0.2.11"}}}
		}, want: "If db2 can take over by itself"},
		"a mirrored disk":          {here: true, stands: []inventory.StandIn{vrrpAddress}, roles: inventory.GuestFacts{Mirrored: []string{"db2"}, MirrorStop: "pacemaker"}.Roles(), want: "DRBD: what the source writes after the final copy is on the other machine and not on the new VM, and DRBD does not notice the difference. To avoid that, name its services (pacemaker) under \"Services to stop for the final copy\" when you cut over: hcimig stops them when all else is done, and starts them again if the cutover does not happen. If db2 can take over by itself", not: "That is normal"},
		"a database that is alone": {roles: []inventory.Role{{Kind: inventory.RoleMySQL, Evidence: "service MySQL80"}}, want: "MySQL", not: "take over by itself"},
	} {
		addrs := []string{}
		if c.here {
			addrs = append(addrs, sharedIP+"/32")
		}
		m, j, a, b := standRig(t, addrs...)
		m.mu.Lock()
		a.Machine.StandIns, a.Machine.Roles = c.stands, c.roles
		if c.other != nil {
			c.other(b)
		}
		m.takeStandIns(j, a)
		m.rolesFromSource(j, a, true)
		rows, hold := m.cutoverRoles(j)
		var notes []string
		for _, r := range rows {
			notes = append(notes, r.Note)
		}
		got := strings.Join(notes, " | ")
		if whole := !strings.HasPrefix(c.want, ". ") && c.not == "" && len(c.roles) < 2 && (len(c.stands) > 0 || c.want == ""); whole && got != c.want || !strings.Contains(got, c.want) || c.not != "" && strings.Contains(got, c.not) || hold != nil {
			t.Errorf("%s: %q\nwants %q, not %q", what, got, c.want, c.not)
		}
		m.mu.Unlock()
	}
}

// A cluster whose nodes share no disks asks for nothing before the cutover: it was told
// that it needs a new cluster (an availability group). One with shared disks does.
func TestOnlySharedDisksAskForAPlanOfTheirOwn(t *testing.T) {
	for disks, want := range map[bool]int{false: 0, true: 1} {
		c := ownCluster
		c.Disks = disks
		r := inventory.GuestFacts{Services: []string{"ClusSvc"}, StandIns: []inventory.StandIn{c}}.Roles()
		if l := roleLines(r, nil); len(l) != want {
			t.Errorf("shared disks %v: %q", disks, l)
		}
	}
}

// The machine that has the shared address while the source is off is no conflict, and the
// new VM is started. It waits only where that machine took over a database that has a
// second copy there: both would take in data.
func TestTheOtherServerAtTheSharedAddress(t *testing.T) {
	oldWait, oldPoll := SourceOffWait, sourceOffPoll
	SourceOffWait, sourceOffPoll = 60*time.Millisecond, 2*time.Millisecond
	defer func() { SourceOffWait, sourceOffPoll = oldWait, oldPoll }()
	other := "answered 192.0.2.10#0=- " + sharedIP + "#0=" + otherMAC + "@eth0"
	for what, c := range map[string]struct {
		had    bool // the source had the address when its cutover began
		stands []inventory.StandIn
		roles  []inventory.Role
		starts bool
		says   string
	}{
		"a pair of load balancers":        {true, []inventory.StandIn{vrrpAddress}, nil, true, addrNoConflict + ": this address goes from one server to the other"},
		"a database under cluster rule":   {true, []inventory.StandIn{ownCluster}, []inventory.Role{mainDB}, true, addrNoConflict},
		"a standby":                       {false, []inventory.StandIn{vrrpAddress}, []inventory.Role{mainDB}, true, addrNoConflict},
		"a database whose standby is up":  {true, []inventory.StandIn{vrrpAddress}, []inventory.Role{mainDB}, false, "The other one has taken over, and what it took in since then is not on the new VM"},
		"nobody knows that it is shared":  {true, nil, nil, false, "Take that machine off the network, then choose Look again and start"},
		"another machine, on another one": {true, []inventory.StandIn{{Kind: inventory.StandAddress, Addrs: []string{"192.0.2.77"}}}, nil, false, "Take that machine off the network"},
	} {
		a := newAddrCase(t)
		j, _, _ := a.job("db1", "vmware", other, func(j *Job, src *Node) {
			if c.had {
				src.Machine.NICs[0].Addrs = append(src.Machine.NICs[0].Addrs, sharedIP+"/32")
			}
			j.StandIns, j.GuestRoles, j.ShutdownSrc = c.stands, &GuestRoles{Roles: c.roles}, true
			a.m.cutoverBegins(j)
			j.SrcOffFirst = true
			src.Machine.NICs[0].Addrs = nil // it is off
		})
		if l := a.log(j); (j.State == "done") != c.starts || (j.SourceHold == nil) != c.starts || !strings.Contains(l, c.says) {
			t.Errorf("%s: %q, hold %+v\n%s", what, j.State, j.SourceHold, l)
			continue
		}
		a.m.mu.Lock()
		if h := j.SourceHold; h != nil && h.Addrs[0].Taken != (c.stands != nil && c.roles != nil) {
			t.Errorf("%s: %+v", what, h.Addrs)
		} else if h != nil && h.Addrs[0].Taken && (!strings.Contains(j.Detail, "make that server the standby again and choose Look again and start") || a.m.reportFacts(j).holdNeed() != "p.need.hold.taken" || reportWords["th"]["p.need.hold.taken"] == "") {
			t.Errorf("%s: %s", what, j.Detail)
		}
		a.m.mu.Unlock()
	}
}

// The addresses that hcimig looks at for this machine are its own: at the shared one the
// other server answers, and it is not missing on a new VM that is not in charge.
func TestASharedAddressIsNotTheMachinesOwn(t *testing.T) {
	c := newAddrCase(t)
	j, _, _ := c.job("db1", "linux", "clear 192.0.2.10#0=-", func(j *Job, src *Node) {
		src.Machine.NICs[0].Addrs = []string{sharedIP + "/24", "192.0.2.10/24"}
		j.StandIns = []inventory.StandIn{vrrpAddress}
		c.m.cutoverBegins(j)
	})
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	if got := c.m.cutIPs(j); !reflect.DeepEqual(got, []string{"192.0.2.10"}) {
		t.Errorf("its own addresses: %v", got)
	}
	if got := c.m.goneAddrs(j, []string{"192.0.2.10"}); got != nil {
		t.Errorf("missing on the new VM: %v", got)
	}
	if got := len(j.SrcAddrsCut[0]); got != 2 {
		t.Errorf("the record of the cutover names %d of its addresses", got)
	}
}

// What a machine says of who takes over stands from the start of its cutover on: the
// service that does it is stopped for the final copy. The copied disks of a machine that
// is read through its platform say it too.
func TestWhoTakesOverStandsDuringTheCutover(t *testing.T) {
	m, j, a, _ := standRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	a.Machine.StandIns = []inventory.StandIn{vrrpAddress}
	if !m.takeStandIns(j, a) || m.takeStandIns(j, a) || len(j.StandIns) != 1 {
		t.Fatalf("taken once: %+v", j.StandIns)
	}
	a.Machine.StandIns, j.State = nil, "cutover"
	if m.takeStandIns(j, a); len(j.StandIns) != 1 {
		t.Error("forgotten during the cutover")
	}
	j.State = "synced"
	if m.takeStandIns(j, a); len(j.StandIns) != 0 {
		t.Errorf("still there after it was taken off the machine: %+v", j.StandIns)
	}

	a.Machine.Platform = "vmware"
	rcv := &Node{ID: "r1", Kind: "receiver", JobID: j.ID}
	j.Receiver, m.Nodes[rcv.ID] = rcv.ID, rcv
	look := func(at time.Time, f *inventory.GuestFacts) {
		rcv.Status, _ = json.Marshal(&transfer.Status{Phase: "idle", Guest: &inventory.GuestLook{Platform: "windows", Facts: f}, GuestAt: &at})
		m.lookStatus(rcv)
	}
	look(time.Now(), &inventory.GuestFacts{Services: []string{"ClusSvc"}, StandIns: []inventory.StandIn{ownCluster}})
	if c := clusterOf(j.StandIns); c == nil || c.Name != "SQLCL" || preflightLines(j, "cluster") != 0 {
		t.Errorf("from the copied disks: %+v\n%s", j.StandIns, strings.Join(j.Log, "\n"))
	}
}

// After the cutover somebody looks whether the servers are in step again, and switches
// on again what had to be off for it. Of a database without a second copy: nothing.
func TestTheReportAsksWhetherTheServersAreInStep(t *testing.T) {
	standby := mainDB
	standby.Link = inventory.LinkFollows
	oracle := inventory.Role{Kind: inventory.RoleOracle, Evidence: "running: ora_pmon", With: []string{"192.0.2.12"}}
	sql := inventory.Role{Kind: inventory.RoleSQL, Name: "MSSQLSERVER", Evidence: "service MSSQLSERVER"}
	alone := inventory.Role{Kind: inventory.RoleMySQL, Evidence: "service MySQL80"}
	shared := ownCluster
	shared.Disks = true
	for what, c := range map[string]struct {
		role   inventory.Role
		stands []inventory.StandIn
		want   string // the point, "" for none
	}{
		"a main server":                   {role: mainDB, want: "do.db.postgresql do.db.again"},
		"the same under cluster software": {role: mainDB, stands: []inventory.StandIn{ownCluster}, want: "do.db.postgresql"},
		"a standby":                       {role: standby, want: "do.db.postgresql"},
		"an availability group":           {role: sql, stands: []inventory.StandIn{ownCluster}, want: "do.db.sql-server"},
		"SQL Server on shared disks":      {role: sql, stands: []inventory.StandIn{shared}},
		"an Oracle that asks another one": {role: oracle},
		"a database that is alone":        {role: alone},
		"load balancing of Windows":       {role: alone, stands: []inventory.StandIn{{Kind: inventory.StandBalance, Name: "web", Addrs: []string{sharedIP}}}, want: "do.nlb"},
	} {
		m, j, _, _ := standRig(t)
		m.mu.Lock()
		j.StandIns, j.GuestRoles, j.State = c.stands, &GuestRoles{Roles: []inventory.Role{c.role}}, "done"
		m.cutoverBegins(j)
		for _, lang := range []string{"en", "th"} {
			w, want := reportWords[lang], ""
			for _, k := range strings.Fields(c.want) {
				want += w[k]
			}
			if c.want == "do.nlb" {
				want = strings.Replace(want, "%s", sharedIP, 1)
			}
			if want = strings.ReplaceAll(want, "%s", inventory.RoleLabel(c.role)); strings.Contains(want, "%") {
				t.Fatal(want)
			}
			got := ""
			for _, p := range m.reportFacts(j).follow(w) {
				if strings.HasPrefix(p.Key, "db.") || p.Key == "role.nlb" {
					got += p.T
				}
			}
			if got != want {
				t.Errorf("%s (%s): %q\nwants %q", what, lang, got, want)
			}
		}
		m.mu.Unlock()
	}
}

// A source can be removed while its machine is still in the list, or its report is still
// read: what was known of it is said without it.
func TestTheDialogOfAMachineWhoseSourceIsGone(t *testing.T) {
	m, j, a, _ := standRig(t, sharedIP+"/32")
	m.mu.Lock()
	defer m.mu.Unlock()
	j.StandIns = []inventory.StandIn{ownCluster, vrrpAddress}
	delete(m.Nodes, a.ID)
	for _, kind := range []string{inventory.RoleDC, inventory.RoleSQL, inventory.RoleExchange, inventory.RoleCluster, inventory.RoleMirror, inventory.RoleDFSR, inventory.RoleEtcd, inventory.RoleLicence,
		inventory.RoleSAP, inventory.RoleISCSI, inventory.RoleVMHost, inventory.RoleFiles, inventory.RoleRedis, inventory.RolePostgres, inventory.RoleOracle} {
		j.GuestRoles = &GuestRoles{Roles: []inventory.Role{{Kind: kind, With: []string{"192.0.2.12"}}}}
		m.cutoverRoles(j)
		m.otherTookOver(j, sharedIP)
	}
}
