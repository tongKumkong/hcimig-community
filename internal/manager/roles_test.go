package manager

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

func dcRoles() []inventory.Role {
	return inventory.GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS", "MSSQLSERVER", "SQLSERVERAGENT"}}.Roles()
}

func preflightLines(j *Job, has string) int {
	n := 0
	for _, l := range j.Log {
		if strings.Contains(l, "preflight: ") && strings.Contains(l, has) {
			n++
		}
	}
	return n
}

// A source hcimig runs in says what it is with its inventory: the machine's
// check before starting has one line per role, the job keeps the roles, and
// later reports of the same roles add no line.
func TestRolesOfAnAgentSourceAreSaidOnce(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "dc-01", &Origin{Site: "local"})
	n.Conn, n.VMRef = "", ""
	n.Machine.Platform, n.Machine.OS = "windows", "Windows Server 2019 Standard"
	n.AgentFiles = &inventory.AgentFiles{}
	n.Machine.Roles = dcRoles()
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.GuestRoles == nil || j.GuestRoles.From != "source" || len(j.GuestRoles.Roles) != 2 {
		t.Fatalf("roles on the job: %+v", j.GuestRoles)
	}
	if preflightLines(j, "is a domain controller") != 1 || preflightLines(j, "has SQL Server (default instance)") != 1 {
		t.Fatalf("one line per role expected:\n%s", strings.Join(j.Log, "\n"))
	}
	if preflightLines(j, "SQLSERVERAGENT, MSSQLSERVER") != 1 {
		t.Fatalf("the services to stop, in order, are named:\n%s", strings.Join(j.Log, "\n"))
	}
	// The same roles again (every copy asks): no new line.
	m.rolesFromSource(j, n, false)
	m.rolesFromSource(j, n, false)
	if preflightLines(j, "is a domain controller") != 1 {
		t.Fatal("a role was said twice")
	}
	// A role that appears later (Exchange was installed) is said then.
	n.Machine.Roles = append(n.Machine.Roles, inventory.GuestFacts{Services: []string{"MSExchangeIS"}}.Roles()...)
	m.rolesFromSource(j, n, false)
	if preflightLines(j, "has Exchange server") != 1 || len(j.GuestRoles.Roles) != 3 {
		t.Fatalf("a new role is said when it is found:\n%s", strings.Join(j.Log, "\n"))
	}
	// A cluster node whose source already notes it gets no second line.
	if l := roleLine(inventory.Role{Kind: inventory.RoleCluster, Evidence: "service ClusSvc"}, &inventory.Machine{Notes: []string{"this machine is a failover cluster node: shared disks are not copied"}}); l != "" {
		t.Fatalf("the source's own note says it: %q", l)
	}
	if l := roleLine(inventory.Role{Kind: inventory.RoleCluster, Evidence: "service ClusSvc"}, nil); !strings.Contains(l, "shared between the nodes are not copied") {
		t.Fatalf("cluster line: %q", l)
	}
	// A Linux database: what the pause gives, and the unit to stop.
	if l := roleLine(inventory.GuestFacts{Units: []string{"postgresql-15.service"}}.Roles()[0], nil); !strings.Contains(l, "(postgresql-15.service)") || !strings.Contains(l, "Keep writes paused") {
		t.Fatalf("database line: %q", l)
	}
}

// Nobody is told to stop a database and then to confirm a cutover that begins
// with an ordinary copy: all of that copy was outage (32 minutes instead of 2
// for 169 GB). Where hcimig stops it at the right moment, that is the advice.
func TestNobodyIsToldToStopADatabaseTooEarly(t *testing.T) {
	db := inventory.GuestFacts{Units: []string{"postgresql.service"}}.Roles()
	note := func(platform string, params map[string]string, knows ...string) string {
		m, _ := testManager(t)
		n := agentOf(t, m, "db01", "00:11:22:33:44:09", platform, false)
		m.mu.Lock()
		defer m.mu.Unlock()
		n.Knows, n.Machine.Roles = knows, db
		j := &Job{ID: "j1", SourceNode: n.ID, Params: params, GuestRoles: &GuestRoles{Roles: db}}
		r, _ := m.cutoverRoles(j)
		return r[0].Note
	}
	for _, c := range []struct{ got, want string }{
		{note("linux", nil, KnowsServices), "name its services (postgresql.service) under \"Services to stop for the final copy\", and do not stop them yourself"},
		{note("linux", map[string]string{"stop_services": "postgresql"}, KnowsServices), "These services are stopped right before it, as chosen: postgresql"},
		{note("linux", nil), "a cutover whose last copy is over 10 minutes old brings over the rest first"},
		{note("vmware", nil), "a cutover whose last copy is over 10 minutes old brings over the rest first"},
		{roleLine(db[0], &inventory.Machine{Platform: "linux"}), "name its services (postgresql.service) under \"Services to stop for the final copy\""},
		{roleLine(db[0], &inventory.Machine{Platform: "vmware"}), "copy once more first"},
	} {
		if !strings.Contains(c.got, c.want) || strings.Contains(c.got, "before you confirm") {
			t.Errorf("%q\nwants %q", c.got, c.want)
		}
	}
}

// A domain controller read by its agent is cut over without a word when its
// directory service is stopped for the final copy and it goes off after it.
// Neither half is enough, nor is an agent that does not look after what it
// stopped.
func TestDomainControllerWithItsDirectoryStopped(t *testing.T) {
	dc := inventory.GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS"}, Running: []string{"NTDS"}, TakesStop: []string{"NTDS"}}.Roles()
	old := inventory.GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS"}, Running: []string{"NTDS"}}.Roles()
	for _, c := range []struct {
		name, platform, after, stop string
		knows                       []string
		roles                       []inventory.Role
		holds, offered              bool
	}{
		{"stopped, then shut down", "windows", "shutdown", "DNS,ntds", []string{KnowsServices}, dc, false, true},
		{"stopped, then off the network", "windows", "disconnect", "NTDS", []string{KnowsServices}, dc, false, true},
		{"stopped, and it stays on", "windows", "keep", "NTDS", []string{KnowsServices}, dc, true, true},
		{"not stopped", "windows", "shutdown", "", []string{KnowsServices}, dc, true, true},
		{"another service is stopped", "windows", "shutdown", "DNS", []string{KnowsServices}, dc, true, true},
		{"an older agent", "windows", "shutdown", "NTDS", nil, dc, true, false},
		{"a directory that cannot be stopped", "windows", "shutdown", "NTDS", []string{KnowsServices}, old, true, false},
	} {
		m, _ := testManager(t)
		n := agentOf(t, m, "dc01", "00:11:22:33:44:29", c.platform, false)
		m.mu.Lock()
		n.Knows, n.Machine.Roles = c.knows, c.roles
		j := &Job{ID: "j1", SourceNode: n.ID, SourceAfter: c.after, Params: map[string]string{"stop_services": c.stop}, GuestRoles: &GuestRoles{Roles: c.roles}}
		why := m.dcHold(j)
		r, hold := m.cutoverRoles(j)
		m.mu.Unlock()
		if (why != "") != c.holds || hold == nil || hold.Holds != c.holds || (len(hold.SafeStop) > 0) != c.offered {
			t.Errorf("%s: refused %q, hold %+v", c.name, why, hold)
			continue
		}
		if c.holds && strings.Contains(why, "NTDS under") != c.offered {
			t.Errorf("%s: the way out: %q", c.name, why)
		}
		if !c.holds && !strings.Contains(r[0].Note, "is stopped right before the final copy") {
			t.Errorf("%s: %q", c.name, r[0].Note)
		}
	}
}

// With the directory stopped Windows makes no shadow copy set. That is said
// before the cutover: how the volumes are read, and which other database of the
// controller has to be named too. (It promised one set with all writers.)
func TestAStoppedDirectoryMeansNoShadowCopySet(t *testing.T) {
	roles := inventory.GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS", "MSSQLSERVER", "DHCPServer"},
		Running: []string{"NTDS", "MSSQLSERVER", "DHCPServer"}, TakesStop: []string{"NTDS", "MSSQLSERVER", "DHCPServer"}}.Roles()
	set, noShadows, all := "on", false, roles
	said := func(stop string, knows ...string) (dc, sql, line, instead string) {
		roles := append([]inventory.Role(nil), all...) // a manager of an earlier call may still save its own
		m, _ := testManager(t)
		n := agentOf(t, m, "dc01", "00:11:22:33:44:29", "windows", false)
		m.mu.Lock()
		defer m.mu.Unlock()
		n.Knows, n.Machine.Roles, n.Machine.NoShadows = append(knows, KnowsServices), roles, noShadows
		j := &Job{ID: "j1", SourceNode: n.ID, SourceAfter: "shutdown", Params: map[string]string{"stop_services": stop, "shadow_set": set}, GuestRoles: &GuestRoles{Roles: roles},
			Shadow: &ShadowNote{Mode: "writers", Volumes: []string{`\\?\Volume{1}\`, "C:", "L:"}, Writers: []string{"NTDS", "SqlServerWriter"}}}
		out, _ := m.cutoverRoles(j)
		for _, r := range out {
			switch r.Kind {
			case inventory.RoleDC:
				dc = r.Note
			case inventory.RoleSQL:
				sql = r.Note
			}
		}
		for _, r := range roles {
			if r.Kind == inventory.RoleSQL {
				line = roleLineFor(j, n, r, n.Machine)
			}
		}
		return dc, sql, line, freezeInstead(j, n)
	}
	dc, sql, line, instead := said("NTDS")
	for name, got := range map[string]string{"the controller": dc, "SQL Server": sql, "its line": line, "what stands for the pause": instead} {
		if !strings.Contains(got, "Windows makes no shadow copy set") || !strings.Contains(got, "the 3 volumes (C:, L: and 1 without a letter)") || strings.Contains(got, "of one point in time") {
			t.Errorf("%s: %q", name, got)
		}
	}
	for name, got := range map[string]string{"the controller": dc, "what stands for the pause": instead} {
		if !strings.Contains(got, "Not named yet: ") || !strings.Contains(got, "(MSSQLSERVER)") || !strings.Contains(got, "(DHCPServer)") {
			t.Errorf("%s does not name what else has to be stopped: %q", name, got)
		}
	}
	dc, sql, line, instead = said("NTDS, MSSQLSERVER, DHCPServer", KnowsNetShut)
	if strings.Contains(dc, "Not named yet") || !strings.Contains(dc, "Every other program here that keeps a database") || !strings.Contains(instead, "network is shut") {
		t.Errorf("all are named: %q, %q", dc, instead)
	}
	for name, got := range map[string]string{"SQL Server": sql, "its line": line} {
		if !strings.Contains(got, "its databases are closed when they are read") || strings.Contains(got, "not among") {
			t.Errorf("%s, stopped as well: %q", name, got)
		}
	}
	// Its agent has the directory run on behind the shut network: one set with
	// the writers. What happens when the network cannot be shut is said too.
	dc, sql, line, instead = said("NTDS", KnowsNetShut, KnowsDirectoryLast)
	for name, got := range map[string]string{"the controller": dc, "what stands for the pause": instead} {
		if !strings.Contains(got, "one shadow copy set") || !strings.Contains(got, "stopped when") || !strings.Contains(got, "If the network cannot be shut, or Windows makes no such set, the directory service is stopped before the copy") || !strings.Contains(got, "(MSSQLSERVER)") {
			t.Errorf("%s, behind the shut network: %q", name, got)
		}
	}
	// Nothing promises a set where none is made: it is switched off, the agent
	// makes no shadow copies, or a person has stopped the directory before.
	promised := func(name string, not ...string) string {
		dc, _, _, instead := said("NTDS", KnowsNetShut, KnowsDirectoryLast)
		for _, w := range append(not, "are read from one shadow copy set", "until the copy has ended") {
			if strings.Contains(dc+instead, w) {
				t.Errorf("%s, and it says %q: %q, %q", name, w, dc, instead)
			}
		}
		return dc
	}
	set = "off"
	promised("the set is switched off", "net start NTDS")
	set, noShadows = "on", true
	promised("no shadow copies", "net start NTDS")
	noShadows = false
	for i := range all {
		if all[i].Kind == inventory.RoleDC {
			all[i].State = inventory.RoleStopped
			if got := promised("stopped by hand"); !strings.Contains(got, "start it again before the cutover (net start NTDS)") {
				t.Errorf("stopped by hand: %q", got)
			}
			all[i].State = inventory.RoleRunning
		}
	}
	for name, got := range map[string]string{"SQL Server": sql, "its line": line} {
		if strings.Contains(got, "makes no shadow copy set") || !strings.Contains(got, "took part and closed the databases it has open") {
			t.Errorf("%s, behind the shut network: %q", name, got)
		}
	}
	if !strings.Contains(sql, "name its services (MSSQLSERVER) under") {
		t.Errorf("SQL Server, not named: %q", sql)
	}
	if _, sql, _, _ = said("NTDS, MSSQLSERVER", KnowsNetShut, KnowsDirectoryLast); !strings.HasSuffix(sql, "stopped right before it, as chosen: MSSQLSERVER") {
		t.Errorf("only SQL Server is stopped before the copy: %q", sql)
	}
	// With the directory running nothing changes: one set, with the writers.
	if dc, sql, _, instead = said("MSSQLSERVER"); strings.Contains(dc+sql, "makes no shadow copy set") || !strings.Contains(instead, "one shadow copy set") {
		t.Errorf("the directory runs: %q, %q, %q", dc, sql, instead)
	}
}

// Its agent says twice what it has stopped: the directory follows when the copy
// has ended. Until then nobody reads that all are stopped, and while it is being
// stopped the copy is not taken for dead.
func TestDirectoryThatIsStoppedLater(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	j := &Job{ID: "j1", State: "cutover", PassNo: 3, final: true, Params: map[string]string{"stop_services": "NTDS, MSSQLSERVER"},
		GuestRoles: &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RoleDC}}}}
	stops := func() bool {
		m.sourceMoment(j, &trace.Event{Role: "source", Pass: 3, Step: "source.services", Ph: trace.PhStart, F: trace.F{"stop": []string{"NTDS"}}})
		return j.srcShutUntil.After(time.Now())
	}
	for _, c := range []struct {
		stopped []string
		says    string
		more    bool
	}{
		{nil, "stopped on the source so far: none)", true},
		{[]string{"DFSR", "IsmServ"}, "stopped on the source so far: DFSR, IsmServ)", true},
		{[]string{"DFSR", "IsmServ", "ntds"}, "the chosen services are stopped", false},
	} {
		if m.servicesSaid(j, &ServicesReport{Stopped: c.stopped}); !strings.Contains(j.Detail, c.says) || stops() != c.more {
			t.Errorf("%v: %q, given time until %v", c.stopped, j.Detail, j.srcShutUntil)
		}
	}
	// A copy that is weaker than it could be: what was closed for it is said.
	for mode, closed := range map[string]string{"writers": "(MSSQLSERVER)", "volumes": "(NTDS, MSSQLSERVER)"} {
		j.Log = nil
		if m.shadowSaid(j, &Report{Shadow: &ShadowNote{Mode: mode, Volumes: []string{"C:"}, Failed: []string{"one writer"}}}); !loggedIn(j, "The services chosen for this machine "+closed+" were stopped before it") {
			t.Errorf("%s: %q", mode, j.Log)
		}
	}
}

// What users save on a file server after its final copy is lost: the dialog
// says which ways there are, and nothing of it once one is chosen.
func TestFileServerBeforeACutover(t *testing.T) {
	files := func(state ...string) []inventory.Role {
		return inventory.GuestFacts{Services: []string{"LanmanServer"}, Stopped: state, Shares: 2}.Roles()
	}
	note := func(after string, params map[string]string, roles []inventory.Role) string {
		m, _ := testManager(t)
		n := agentOf(t, m, "files01", "00:11:22:33:44:19", "windows", false)
		m.mu.Lock()
		defer m.mu.Unlock()
		n.Knows = []string{KnowsNetShut}
		r, hold := m.cutoverRoles(&Job{ID: "j1", SourceNode: n.ID, SourceAfter: after, Params: params, GuestRoles: &GuestRoles{Roles: roles}})
		if len(r) != 1 || hold != nil || len(r[0].Stop) != 1 {
			t.Fatalf("roles %+v, held %+v", r, hold)
		}
		return r[0].Note
	}
	const lost = "is not on the new VM. To lose nothing"
	for _, c := range []struct {
		name, got, want string
		lost            bool
	}{
		{"it stays on", note("keep", nil, files()), "name LanmanServer under \"Services to stop for the final copy\"", true},
		{"its service is stopped for the copy", note("keep", map[string]string{"stop_services": "MSSQLSERVER, lanmanserver"}, files()), "stopped right before the final copy, as chosen. Nobody can open the shared folders", false},
		{"it goes off", note("shutdown", map[string]string{"net_shut": "on"}, files()), "network is shut right before the final copy", false},
		{"it stays on, and could go off", note("keep", map[string]string{"net_shut": "on"}, files()), "To lose nothing, have the source shut down or taken off the network, or name LanmanServer", true},
		{"it goes off with its network open", note("shutdown", map[string]string{"net_shut": "off"}, files()), "To lose nothing, name LanmanServer under", true},
		{"it goes off after the cutover", note("shutdown", map[string]string{"shutdown_order": "after"}, files()), "To lose nothing, name LanmanServer under", true},
		{"nobody uses it", note("keep", nil, files("LanmanServer")), "its service is stopped", false},
	} {
		if !strings.Contains(c.got, c.want) || strings.Contains(c.got, lost) != c.lost {
			t.Errorf("%s: %q", c.name, c.got)
		}
	}
	if l := roleLine(files()[0], &inventory.Machine{Platform: "windows"}); !strings.Contains(l, "is a file server (2 shared folders, service LanmanServer)") || !strings.Contains(l, "name its services (LanmanServer)") || strings.Contains(l, "shut") && !strings.Contains(l, "whatever is done to the source") {
		t.Errorf("the check before starting: %q", l)
	}
	j := &Job{GuestRoles: &GuestRoles{Roles: files()}}
	if got := ranOnRoles(j, nil); got != "file server" {
		t.Errorf("work that went on after the final copy: %q", got)
	}
	if j.SrcSvcStopped = []string{"LanmanServer"}; ranOnRoles(j, nil) != "" {
		t.Error("its service was stopped: no work was lost")
	}
	mirror := &Job{GuestRoles: &GuestRoles{Roles: inventory.GuestFacts{Mirrored: []string{"store2"}, MirrorStop: "pacemaker"}.Roles()}}
	if got := ranOnRoles(mirror, nil); got != "DRBD" {
		t.Errorf("a mirrored disk was written to after the final copy: %q", got)
	}
	if mirror.SrcSvcStopped = []string{"pacemaker"}; ranOnRoles(mirror, nil) != "" {
		t.Error("what writes to the mirrored disk was stopped: no work was lost")
	}
}

// The virtual machines that a source runs itself are not held by anything that is
// done to it for a final copy: said when it is set up and before the cutover.
func TestAHostOfVirtualMachinesBeforeACutover(t *testing.T) {
	host := func(kind string) []inventory.Role { return inventory.GuestFacts{VMHost: kind, VMs: 2}.Roles() }
	m, _ := testManager(t)
	n := agentOf(t, m, "hv01", "00:11:22:33:44:29", "windows", false)
	m.mu.Lock()
	defer m.mu.Unlock()
	n.Knows = []string{KnowsNetShut}
	for _, after := range []string{"keep", "shutdown", "disconnect"} {
		r, hold := m.cutoverRoles(&Job{ID: "j1", SourceNode: n.ID, SourceAfter: after, GuestRoles: &GuestRoles{Roles: host("Hyper-V")}})
		if len(r) != 1 || hold != nil || r[0].Note != "Hyper-V host (2 virtual machines run on it now): "+vmsRunOn {
			t.Errorf("%s: %+v, held %+v", after, r, hold)
		}
	}
	for kind, way := range map[string]string{"Hyper-V": "add this machine under \"Hyper-V VM\"", "KVM": "install the agent in each of them"} {
		if l := roleLine(host(kind)[0], nil); !strings.Contains(l, "is a "+kind+" host (2 virtual machines run on it now)") || !strings.Contains(l, way) || !strings.Contains(l, "shut them down before the cutover") {
			t.Errorf("%s: the check before starting: %q", kind, l)
		}
	}
	if got := ranOnRoles(&Job{GuestRoles: &GuestRoles{Roles: host("KVM")}}, nil); got != "KVM host" {
		t.Errorf("work that went on after the final copy: %q", got)
	}
}

// SAP's licence is tied to the machine: said before the cutover, with what
// to do and by when.
func TestSAPLicenceIsSaidBeforeTheCutover(t *testing.T) {
	r := inventory.GuestFacts{SAP: []string{"H01", "C11", "hostctrl"}}.Roles()
	l := roleLine(r[0], &inventory.Machine{Platform: "linux"})
	for _, want := range []string{"SAP (C11, H01)", "saplikey -get", "30 minutes", "28 days", "with SAP's own tools"} {
		if !strings.Contains(l, want) {
			t.Errorf("%q wants %q", l, want)
		}
	}
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, _ := m.cutoverRoles(&Job{GuestRoles: &GuestRoles{Roles: r}}); len(c) != 1 || !strings.Contains(c[0].Note, "right after the cutover") {
		t.Errorf("%+v", c)
	}
}

// Redis confirms from memory: only a clean stop brings everything over, and
// a pause of the writes is not offered as if it did.
func TestRedisIsStoppedNotPaused(t *testing.T) {
	r := inventory.GuestFacts{Units: []string{"redis.service"}}.Roles()
	for platform, want := range map[string]string{"linux": "name its services (redis.service)", "vmware": "have the source shut down before the final copy"} {
		l := roleLine(r[0], &inventory.Machine{Platform: platform})
		if !strings.Contains(l, "on no copy, also when writes are paused") || !strings.Contains(l, want) {
			t.Errorf("%s: %q", platform, l)
		}
	}
	if db := dbRoleOf(&Job{GuestRoles: &GuestRoles{Roles: r}}, nil); db != "" {
		t.Errorf("the kept pause is preselected for %s", db)
	}
}

// The line of a role names the role and its service once each. On the lab
// (2026-12-25) it read "Windows Internal Database (MICROSOFT##WID) (service
// MSSQL$MICROSOFT##WID (Windows Internal Database))".
func TestRoleLineNamesARoleOnce(t *testing.T) {
	f := inventory.GuestFacts{ProductType: "ServerNT", Services: []string{"MSSQL$MICROSOFT##WID", "MSSQLSERVER", "ClusSvc"}, Running: []string{"MSSQL$MICROSOFT##WID", "MSSQLSERVER"}}
	var got []string
	for _, r := range f.Roles() {
		got = append(got, strings.SplitN(strings.Replace(roleLineOf(nil, r, nil), "): ", "). ", 1), "). ", 2)[0]+")")
	}
	if want := []string{
		"this machine runs Windows Internal Database (service MSSQL$MICROSOFT##WID)",
		"this machine runs SQL Server (default instance) (service MSSQLSERVER)",
		"this machine is a Windows failover cluster node (service ClusSvc)",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// W6 of the lab (2026-12-10): the role line of a database on a Windows
// machine read by its own agent said "written while a copy reads them … as
// after a power cut" although the agent's shadow copy set with the
// applications' writers closed them, and "runs" of a service that was
// stopped. The line now says what is true, and promises no more than the
// databases the server has open (SQL Server Express closes idle ones).
func TestRoleLineFollowsTheWriterSetAndTheServiceState(t *testing.T) {
	win := &inventory.Machine{Platform: "windows", OS: "Windows Server 2022 Standard"}
	f := inventory.GuestFacts{ProductType: "ServerNT", Services: []string{"MSSQL$SQLEXPRESS", "MSSQL$MICROSOFT##WID"}, Running: []string{"MSSQL$SQLEXPRESS"}, Stopped: []string{"MSSQL$MICROSOFT##WID"}}
	rs := f.Roles()
	if len(rs) != 2 {
		t.Fatalf("%+v", rs)
	}
	var express, wid inventory.Role
	for _, r := range rs {
		if r.Name == "SQLEXPRESS" {
			express = r
		} else {
			wid = r
		}
	}
	if express.State != inventory.RoleRunning || wid.State != inventory.RoleStopped {
		t.Fatalf("states: %+v %+v", express, wid)
	}
	// No copy yet: the writer set will close what is open.
	l := roleLineOf(&Job{Params: map[string]string{}}, express, win)
	if !strings.Contains(l, "this machine runs SQL Server (instance SQLEXPRESS)") || !strings.Contains(l, "SqlServerWriter") || !strings.Contains(l, "the databases it has open") || strings.Contains(l, "power cut") {
		t.Fatalf("no copy yet: %q", l)
	}
	// The last copy's writer took part.
	j := &Job{Params: map[string]string{}, Shadow: &ShadowNote{Mode: "writers", Writers: []string{"NTDS", "SqlServerWriter"}}}
	if l := roleLineOf(j, express, win); !strings.Contains(l, "took part") || strings.Contains(l, "power cut") || strings.Contains(l, "written while a copy reads") {
		t.Fatalf("took part: %q", l)
	}
	// It failed: as after a power cut, and said why.
	j.Shadow = &ShadowNote{Mode: "writers", Writers: []string{"NTDS"}, Failed: []string{"SqlServerWriter (no longer answered after the snapshot: its program may have ended)"}}
	if l := roleLineOf(j, express, win); !strings.Contains(l, "did not do its part") || !strings.Contains(l, "as after a power cut") {
		t.Fatalf("failed: %q", l)
	}
	// A set without writers, and the set switched off.
	j.Shadow = &ShadowNote{Mode: "set"}
	if l := roleLineOf(j, express, win); !strings.Contains(l, "without the applications' writers") || !strings.Contains(l, "as after a power cut") {
		t.Fatalf("no writers: %q", l)
	}
	if l := roleLineOf(j, express, win); !strings.Contains(l, "last copy was read without the applications' writers") {
		t.Fatalf("which copy: %q", l)
	}
	// The last copy was read while Windows ran: what is known of the writers is
	// of one before it.
	j.Passes = []Pass{{OK: true, Shadow: "set"}, {OK: true, Shadow: passLive}}
	if l := roleLineOf(j, express, win); !strings.Contains(l, "last copy from shadow copies was made without the applications' writers") {
		t.Fatalf("which copy, after one read while Windows ran: %q", l)
	}
	j.Passes = nil
	j.Shadow, j.Params["shadow_set"] = nil, "off"
	if l := roleLineOf(j, express, win); !strings.Contains(l, "shadow_set=off") || !strings.Contains(l, "as after a power cut") {
		t.Fatalf("off: %q", l)
	}
	// A stopped service is not said to run.
	if l := roleLineOf(nil, wid, win); strings.Contains(l, "runs") || !strings.Contains(l, "not running now") {
		t.Fatalf("stopped: %q", l)
	}
	// Windows Internal Database has its own writer (release 141 named the
	// SQL Server writer in its line).
	if l := roleLineOf(nil, wid, win); !strings.Contains(l, "its writer (WIDWriter)") || strings.Contains(l, "SqlServerWriter") {
		t.Fatalf("WID's writer: %q", l)
	}
	j.Params["shadow_set"] = ""
	j.Shadow = &ShadowNote{Mode: "writers", Writers: []string{"NTDS", "WIDWriter"}}
	if l := roleLineOf(j, wid, win); !strings.Contains(l, "took part") {
		t.Fatalf("WID took part: %q", l)
	}
	// A source read through its platform: the old words.
	if l := roleLineOf(nil, express, &inventory.Machine{Platform: "vmware"}); !strings.Contains(l, "written while a copy reads them") || !strings.Contains(l, "as after a power cut") {
		t.Fatalf("platform source: %q", l)
	}
}

// A domain controller whose source would keep running on the network past
// the final copy is not cut over (now, or planned, or by a final copy asked
// some other way) until a person says so; the word is recorded, shown by
// cutover-check and in the report, and can be taken back.
func TestDomainControllerCutoverNeedsTheSourceOffOrAWord(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "dc-01", &Origin{Site: "local"})
	n.Conn, n.VMRef = "", ""
	n.Machine.Platform = "windows"
	n.AgentFiles = &inventory.AgentFiles{}
	n.Machine.Roles = dcRoles()
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d", ShutdownSrc: true})
	if err != nil {
		t.Fatal(err)
	}
	// An agent cannot be shut down before the final copy it sends: even
	// "shut the source down" leaves it running until after it.
	var why string
	var c *cutoverCheck
	var cutErr error
	withLock(m, func() {
		why = m.dcHold(j)
		cutErr = m.startCutover(j)
		c = m.cutoverCheckOf(j)
	})
	if !strings.Contains(why, "domain controller") || !strings.Contains(why, "accept-role") || !strings.Contains(why, "build a new domain controller") {
		t.Fatalf("hold: %q", why)
	}
	if cutErr == nil || cutErr.Error() != why {
		t.Fatalf("the cutover must be refused: %v", cutErr)
	}
	if c.RoleHold == nil || !c.RoleHold.Holds || c.RoleHold.Accepted || len(c.RoleHold.SafeAfter) != 0 || c.RoleHold.Why != why {
		t.Fatalf("cutover-check hold: %+v", c.RoleHold)
	}
	if len(c.Roles) != 2 || c.Roles[0].Kind != inventory.RoleDC || !strings.Contains(c.Roles[0].Note, "refused") ||
		!strings.Contains(c.Roles[1].Note, "SQLSERVERAGENT, MSSQLSERVER") {
		t.Fatalf("cutover-check roles: %+v", c.Roles)
	}
	if err := m.Action(j.ID, "cutover-at", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); err == nil || !strings.Contains(err.Error(), "domain controller") {
		t.Fatalf("a planned cutover must be refused while a person is there: %v", err)
	}
	if err := m.Action(j.ID, "accept-role", "sql-server"); err == nil {
		t.Fatal("only a domain controller has a word to give")
	}

	// The person's word.
	if err := m.Action(j.ID, "accept-role", inventory.RoleDC); err != nil {
		t.Fatal(err)
	}
	var rm *reportMachine
	said, acked := false, false
	withLock(m, func() {
		acked, why = j.RoleAck != nil, m.dcHold(j)
		c = m.cutoverCheckOf(j)
		rm = m.reportOf(j)
		for _, e := range m.fullLog(j) {
			said = said || strings.Contains(e, "a person chose to cut over this domain controller")
		}
	})
	if !acked || why != "" {
		t.Fatalf("after the word: recorded %v, hold %q", acked, why)
	}
	if c.RoleHold == nil || c.RoleHold.Holds || !c.RoleHold.Accepted || c.RoleHold.At == nil {
		t.Fatalf("cutover-check after the word: %+v", c.RoleHold)
	}
	if !said {
		t.Fatal("the word is not in the machine's record")
	}
	out, _ := renderReportCSV([]*reportMachine{rm})
	if !strings.Contains(string(out), "domain controller; SQL Server (default instance),true") || !strings.Contains(string(out), ",roles,role_accepted") {
		t.Fatalf("report CSV: %s", out)
	}
	if len(rm.Roles) != 2 || !strings.Contains(strings.Join(rm.Warnings, "\n"), "a person chose to cut over that way") {
		t.Fatalf("report: roles %v, warnings %v", rm.Roles, rm.Warnings)
	}
	for lang, word := range map[string]string{"en": "Found to be", "th": "พบว่าเป็น"} {
		html, err := renderReport([]*reportMachine{rm}, lang, "v", time.Now(), reportOptions{})
		if err != nil || !strings.Contains(string(html), word) || !strings.Contains(string(html), "domain controller: ") {
			t.Fatalf("report page (%s): %v", lang, err)
		}
	}
	if err := m.Action(j.ID, "cutover-at", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); err != nil && strings.Contains(err.Error(), "domain controller") {
		t.Fatalf("with the word a cutover can be planned: %v", err)
	}

	// Taken back: refused again.
	if err := m.Action(j.ID, "accept-role", "off"); err != nil {
		t.Fatal(err)
	}
	withLock(m, func() {
		if j.RoleAck != nil || m.dcHold(j) == "" {
			t.Fatal("the word was not taken back")
		}
		// The word falls with the role: no longer a domain controller.
		j.RoleAck = &RoleAck{Kind: inventory.RoleDC, At: time.Now()}
		n.Machine.Roles = nil
		m.rolesFromSource(j, n, false)
		if j.RoleAck != nil || m.dcHold(j) != "" {
			t.Fatalf("no role, no word, no hold: %+v %q", j.RoleAck, m.dcHold(j))
		}
	})
}

// withLock runs f with the manager's lock held, and gives it back when f
// ends a test early.
func withLock(m *Manager, f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f()
}

// A source read through its platform: the new VM's look at the copied
// disks says what the machine is. hcimig can take such a source off before
// the final copy, so the choice for the source decides: shut down or
// disconnected first, no word is needed.
func TestRolesFromTheCopiedDisksAndTheSafeChoices(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "dc-02", &Origin{Site: "local", Connection: "vc"})
	n.Machine.OS = "Windows Server 2022 Standard"
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.GuestRoles != nil || m.dcHold(j) != "" {
		t.Fatalf("nothing is known before the first copy: %+v", j.GuestRoles)
	}
	// The copy asks for the look: not on the way to a cutover, not final.
	if !m.lookWanted(j, n, false) || m.lookWanted(j, n, true) {
		t.Fatal("a copy of a platform-read source asks for the look; a final copy never does")
	}
	j.ThenCutover = true
	if m.lookWanted(j, n, false) {
		t.Fatal("a catch-up copy before the cutover must not be followed by a look")
	}
	j.ThenCutover = false

	// The new VM reports what it found, as the receiver marshals it.
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), JobID: j.ID}
	m.Nodes["r"] = rcv
	j.Receiver = "r"
	at := time.Now().UTC().Add(-time.Minute)
	status := func(at time.Time, f *inventory.GuestFacts) {
		raw, err := json.Marshal(&transfer.Status{Phase: "idle", Guest: &inventory.GuestLook{Platform: "windows", Facts: f}, GuestAt: &at})
		if err != nil {
			t.Fatal(err)
		}
		rcv.Status = raw
		m.lookStatus(rcv)
	}
	status(at, &inventory.GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS"}, Procs: []string{"postgres"}})
	if j.GuestRoles == nil || j.GuestRoles.From != "copied-disks" || len(j.GuestRoles.Roles) != 1 || !j.GuestRoles.At.Equal(at) {
		t.Fatalf("roles from the look: %+v", j.GuestRoles)
	}
	if preflightLines(j, "is a domain controller") != 1 {
		t.Fatalf("the line of the check before starting:\n%s", strings.Join(j.Log, "\n"))
	}
	// The same report again and again (every poll): nothing more.
	m.lookStatus(rcv)
	m.lookStatus(rcv)
	if preflightLines(j, "is a domain controller") != 1 {
		t.Fatal("said again on a later report")
	}
	if m.lookWanted(j, n, false) {
		t.Fatal("the look is recent: the next copy does not ask again")
	}
	old := lookEvery
	lookEvery = time.Second
	if !m.lookWanted(j, n, false) {
		t.Fatal("an old look is asked for again")
	}
	lookEvery = old

	// Source left running: refused. Shut down or disconnected first: taken.
	hold := func(after string) (string, *roleHold) {
		j.SourceAfter, j.ShutdownSrc = after, after == "shutdown"
		return m.dcHold(j), m.cutoverCheckOf(j).RoleHold
	}
	why, rh := hold("keep")
	if why == "" || rh == nil || !rh.Holds || strings.Join(rh.SafeAfter, ",") != "shutdown,disconnect" || !strings.Contains(why, "source-after shutdown or disconnect") {
		t.Fatalf("left running: %q %+v", why, rh)
	}
	for _, a := range []string{"shutdown", "disconnect"} {
		if why, rh := hold(a); why != "" || rh == nil || rh.Holds {
			t.Fatalf("%s first: %q %+v", a, why, rh)
		}
		if !offFirstWith(j, n, a) || offFirstWith(j, n, a) != (shutdownFirst(j, n) || disconnectFirst(j, n)) {
			t.Fatalf("offFirstWith(%s) must say what shutdownFirst/disconnectFirst say", a)
		}
	}
	if c := m.cutoverCheckOf(j); len(c.Roles) != 1 || !strings.Contains(c.Roles[0].Note, "taken off the network before the final copy") {
		t.Fatalf("the dialog line for a safe cutover: %+v", c.Roles)
	}
	// The old order asked for by a setting: the source runs on, refused.
	j.Params = map[string]string{"shutdown_order": "after"}
	if why, rh := hold("shutdown"); why == "" || len(rh.SafeAfter) != 0 || !strings.Contains(why, "shutdown_order=after") {
		t.Fatalf("shutdown_order=after: %q %+v", why, rh)
	}
	j.Params = nil

	// A later look that recognises no system at all says nothing: the
	// domain controller found before is not forgotten.
	at = at.Add(10 * time.Second)
	raw, _ := json.Marshal(&transfer.Status{Phase: "idle", Guest: &inventory.GuestLook{}, GuestAt: &at})
	rcv.Status = raw
	m.lookStatus(rcv)
	if len(j.GuestRoles.Roles) != 1 {
		t.Fatalf("a look that read nothing erased what was found: %+v", j.GuestRoles)
	}
	if why, _ := hold("keep"); why == "" {
		t.Fatal("the hold must stand after a look that read nothing")
	}

	// A later look that reads the system and finds no role (it was
	// demoted): the hold is gone.
	later := at.Add(30 * time.Second)
	at = later
	status(later, nil)
	if len(j.GuestRoles.Roles) != 0 || m.dcHold(j) != "" {
		t.Fatalf("after a look that found nothing: %+v", j.GuestRoles)
	}
	if why, _ := hold("keep"); why != "" {
		t.Fatalf("no role, no hold: %q", why)
	}

	// A source that is powered off (the boot image on it): nothing to choose.
	n.Machine.Platform, n.Machine.BootImage, n.Conn, n.VMRef = "linux", true, "", ""
	n.Machine.Roles = dcRoles()
	j.GuestRoles = nil
	m.rolesFromSource(j, n, false)
	if j.GuestRoles == nil || j.GuestRoles.From != "source-disks" || m.dcHold(j) != "" {
		t.Fatalf("a powered-off source: %+v, hold %q", j.GuestRoles, m.dcHold(j))
	}
	if c := m.cutoverCheckOf(j); c.RoleHold != nil || !strings.Contains(c.Roles[0].Note, "powered off") {
		t.Fatalf("a powered-off source has nothing to choose: %+v %+v", c.RoleHold, c.Roles)
	}
}

// A system on an encrypted volume cannot be looked at: the record said
// "nothing found" of a domain controller under BitLocker (the lab,
// 2026-12-11). It now says that nothing could be read and that no rule
// was applied, once, as a warning; the report puts it under what needs
// you only when the rule for a domain controller would have changed the
// cutover as it is set up.
func TestEncryptedSystemRolesAreNotKnownNotAbsent(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "dc-01", &Origin{Site: "local", Connection: "vc"})
	n.Machine.OS = "Windows Server 2022 Standard"
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), JobID: j.ID}
	m.Nodes["r"] = rcv
	j.Receiver = "r"
	at := time.Now().UTC().Add(-time.Minute)
	raw, _ := json.Marshal(&transfer.Status{Phase: "idle", Guest: &inventory.GuestLook{Encrypted: "/dev/sdb: BitLocker, partition 3"}, GuestAt: &at})
	rcv.Status = raw
	m.lookStatus(rcv)
	m.lookStatus(rcv)
	at2 := at.Add(time.Minute)
	raw, _ = json.Marshal(&transfer.Status{Phase: "idle", Guest: &inventory.GuestLook{Encrypted: "/dev/sdb: BitLocker, partition 3"}, GuestAt: &at2})
	rcv.Status = raw
	m.lookStatus(rcv)
	blind := j.RolesBlind
	m.mu.Unlock()
	if blind != "/dev/sdb: BitLocker, partition 3" {
		t.Fatalf("the job does not keep that the system could not be read: %q", blind)
	}
	var warns, nothing int
	for _, e := range readEvents(t, m.store.jobPath(j.ID)) {
		if e.Step != "guest.roles" {
			continue
		}
		if e.Level == "warn" && strings.Contains(e.Msg, "system volume is encrypted (/dev/sdb: BitLocker, partition 3)") && strings.Contains(e.Msg, "could not see what this machine runs") &&
			strings.Contains(e.Msg, "has no advice for it") && strings.Contains(e.Msg, "If it is a domain controller") {
			warns++
		}
		if strings.Contains(e.Msg, "no domain controller") || strings.Contains(e.Msg, "nothing can be said") {
			nothing++
		}
	}
	if warns != 1 || nothing != 0 {
		t.Fatalf("the record: %d warning(s), %d line(s) saying nothing was found", warns, nothing)
	}
	h := reportPageOf(t, m, "job="+j.ID)
	if !strings.Contains(h, "Decide how this machine may be cut over") || !strings.Contains(h, "not known: the system volume is encrypted") || strings.Contains(h, "an ordinary machine") {
		t.Fatal("the report does not say it under what needs you, as the source keeps running")
	}
	// Shut down before the final copy: no rule would change the cutover.
	m.mu.Lock()
	j.SourceAfter, j.ShutdownSrc = "shutdown", true
	m.mu.Unlock()
	h = reportPageOf(t, m, "job="+j.ID)
	if strings.Contains(h, "Decide how this machine may be cut over") || !strings.Contains(h, "not known: the system volume is encrypted") {
		t.Fatal("said under what needs you although the source is shut down before the final copy")
	}
}

// A test start of a domain controller's copy is refused unless the person
// says the test VM stays off every network production can reach.
func TestDomainControllerTestStartNeedsAnIsolatedNetwork(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "dc-03", &Origin{Site: "local", Connection: "vc"})
	_ = n
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	// Not a domain controller: the usual answer (here: no copy yet).
	if err := m.Action(j.ID, "test-start", ""); err == nil || strings.Contains(err.Error(), "domain controller") {
		t.Fatalf("a machine without the role: %v", err)
	}
	m.mu.Lock()
	m.setRoles(j, dcRoles(), "copied-disks", time.Now().UTC(), false, n.Machine)
	m.mu.Unlock()
	if err := m.Action(j.ID, "test-start", ""); err == nil || !strings.Contains(err.Error(), "domain controller") || !strings.Contains(err.Error(), "isolated") {
		t.Fatalf("a domain controller's test start must be refused: %v", err)
	}
	if err := m.Action(j.ID, "test-start", "yes"); err == nil || !strings.Contains(err.Error(), "isolated") {
		t.Fatalf("only the word asked for counts: %v", err)
	}
	// With the word, the test start goes on to its own checks.
	if err := m.Action(j.ID, "test-start", "isolated"); err == nil || strings.Contains(err.Error(), "domain controller") {
		t.Fatalf("with the word: %v", err)
	}
}

// The copy's command carries the wish for a look only where it is wanted.
func TestLookIsAskedWithTheCopy(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "image", Disks: []inventory.Disk{{Name: "d0", Size: 1 << 30}}}}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), IPs: []string{"192.0.2.9"}}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t"}
	m.Jobs["j1"] = j
	opts := func(final bool) map[string]string {
		t.Helper()
		src.queue = nil
		j.State = "ready"
		if err := m.startPass(j, final); err != nil {
			t.Fatal(err)
		}
		for _, c := range src.queue {
			if c.Cmd == "sync" {
				return c.Options
			}
		}
		t.Fatal("no sync command")
		return nil
	}
	if o := opts(false); o[transfer.LookOption] != "1" {
		t.Fatalf("a copy of a source nothing runs in asks for the look: %v", o)
	}
	if o := opts(true); o[transfer.LookOption] != "" {
		t.Fatalf("a final copy must not: %v", o)
	}
	// A source hcimig runs in says it itself; a Windows is looked at all
	// the same, for what will keep it from its next start (lookNotes).
	src.Machine.Platform = "linux"
	if o := opts(false); o[transfer.LookOption] != "" {
		t.Fatalf("a Linux agent's copy must not ask: %v", o)
	}
	rcv.Hardware = &inventory.Hardware{CPULevel: 2}
	if o := opts(false); o[transfer.LookOption] != "1" {
		t.Fatalf("it asks when the new VM has an old CPU: %v", o)
	}
	if o := opts(true); o[transfer.LookOption] != "" {
		t.Fatalf("its final copy must not: %v", o)
	}
	src.Machine.Platform = "windows"
	if o := opts(false); o[transfer.LookOption] != "1" {
		t.Fatalf("a Windows agent's copy asks: %v", o)
	}
	// It turns out to be a domain controller: a final copy asked for in
	// any way is refused before anything is touched, a copy is not.
	src.Machine.Roles = dcRoles()
	if o := opts(false); o == nil {
		t.Fatal("a copy of a domain controller is a copy like any other")
	}
	m.passDone(j, &transfer.SendResult{}, "")
	passes := len(j.Passes)
	src.queue = nil
	err := m.startPass(j, true)
	if err == nil || !strings.Contains(err.Error(), "domain controller") || len(src.queue) != 0 || len(j.Passes) != passes || j.State == "cutover" {
		t.Fatalf("a final copy of a domain controller whose source runs on: %v (state %s, %d passes, %d commands)", err, j.State, len(j.Passes), len(src.queue))
	}
	j.RoleAck = &RoleAck{Kind: inventory.RoleDC, At: time.Now()}
	if err := m.startPass(j, true); err != nil {
		t.Fatalf("with the person's word: %v", err)
	}
}

// Every backup knows a machine by an id that is new after the move: the
// report says once that the new VM is in none.
func TestReportSaysThatTheNewVMIsInNoBackup(t *testing.T) {
	for _, lang := range []string{"en", "th"} {
		w, n := reportWords[lang], 0
		for _, l := range (&reportMachine{Done: true}).todo(w) {
			if l != "" && l == w["do.backup"] {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s: said %d times", lang, n)
		}
	}
}

// What will keep a Windows from its next start is found on the copied disks
// of a source with an agent too: asked for once a day, said once each.
func TestWhatKeepsAWindowsFromItsNextStartIsSaidOnce(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "app-01", &Origin{Site: "local"})
	n.Conn, n.VMRef = "", ""
	n.Machine.Platform, n.Machine.OS = "windows", "Windows Server 2016 Standard"
	n.AgentFiles = &inventory.AgentFiles{}
	n.Machine.Roles = dcRoles()
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.lookWanted(j, n, false) || m.lookWanted(j, n, true) {
		t.Fatal("a Windows with an agent: its copied disks are looked at after a copy, never after the final one")
	}
	n.Machine.Platform = "linux"
	if m.lookWanted(j, n, false) {
		t.Fatal("a Linux with an agent says itself what is known")
	}
	n.Machine.Platform = "windows"
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), JobID: j.ID}
	m.Nodes["r"] = rcv
	j.Receiver = "r"
	report := func(at time.Time, g *inventory.GuestLook) {
		raw, err := json.Marshal(&transfer.Status{Phase: "idle", Guest: g, GuestAt: &at})
		if err != nil {
			t.Fatal(err)
		}
		rcv.Status = raw
		m.lookStatus(rcv)
	}
	free, at := int64(300), time.Now().UTC().Add(-time.Hour)
	bad := &inventory.GuestLook{Platform: "windows", Facts: &inventory.GuestFacts{ProductType: "ServerNT", DeadFilters: []string{"disks: xyzflt"}, FreeMB: &free}}
	report(at, bad)
	if preflightLines(j, `through the driver "xyzflt", which is gone`) != 1 || preflightLines(j, "has 300 MB free") != 1 {
		t.Fatalf("both are said before the cutover:\n%s", strings.Join(j.Log, "\n"))
	}
	if m.lookWanted(j, n, false) {
		t.Fatal("the look is recent: the next copy does not ask again")
	}
	if j.GuestRoles == nil || j.GuestRoles.From != "source" || len(j.GuestRoles.Roles) != 2 {
		t.Fatalf("the roles stay the agent's: %+v", j.GuestRoles)
	}
	// The next day, a little more room: nothing is said twice. A look that
	// recognised no system says nothing at all.
	free = 310
	report(at.Add(time.Minute), bad)
	report(at.Add(2*time.Minute), &inventory.GuestLook{})
	if preflightLines(j, "xyzflt") != 1 || preflightLines(j, "MB free") != 1 || len(j.LookSaid) != 2 {
		t.Fatalf("said twice or forgotten: %v\n%s", j.LookSaid, strings.Join(j.Log, "\n"))
	}
	// Oracle: named, unless the agent kept its writer out of the copy.
	ora := &inventory.GuestLook{Platform: "windows", Facts: &inventory.GuestFacts{ProductType: "ServerNT", Services: []string{"OracleVssWriterERP"}}}
	m.shadowSaid(j, &Report{Shadow: &ShadowNote{Mode: "writers", Volumes: []string{"C:"}, LeftOut: []string{"Oracle VSS Writer - ERP"}}})
	report(at.Add(150*time.Second), ora)
	if preflightLines(j, "Oracle database ERP") != 0 {
		t.Fatal("the agent keeps Oracle's writer out: nothing to do for a person")
	}
	m.shadowSaid(j, &Report{Shadow: &ShadowNote{Mode: "writers", Volumes: []string{"C:"}}})
	report(at.Add(160*time.Second), ora)
	if preflightLines(j, "Oracle database ERP") != 1 {
		t.Fatal("an older agent does not: the way out is named")
	}
	// Repaired, then broken again: said again.
	report(at.Add(3*time.Minute), &inventory.GuestLook{Platform: "windows", Facts: &inventory.GuestFacts{ProductType: "ServerNT"}})
	if len(j.LookSaid) != 0 {
		t.Fatalf("repaired: %v", j.LookSaid)
	}
	report(at.Add(4*time.Minute), bad)
	if preflightLines(j, "xyzflt") != 2 {
		t.Fatal("a fault that came back is said again")
	}
	// A Windows that a maker sold with a machine: once and quietly, then in the machine's
	// part of the report and in a column of its CSV.
	for i := time.Duration(5); i < 7; i++ {
		report(at.Add(i*time.Minute), &inventory.GuestLook{Platform: "windows", Facts: &inventory.GuestFacts{ProductType: "ServerNT", OEM: true}})
	}
	j.State = "done"
	r := m.reportOf(j)
	b, err := renderReportCSV([]*reportMachine{r})
	if err != nil {
		t.Fatal(err)
	}
	rows, licence := csvRows(t, b), ""
	for i, name := range rows[0] {
		if name == "windows_licence" {
			licence = rows[1][i]
		}
	}
	for lang, want := range map[string]string{"en": "Plan one for the new VM", "th": "ให้เตรียมไลเซนส์สำหรับ VM ใหม่"} {
		if got := strings.Join(reportCtx{w: reportWords[lang], z: time.UTC}.notes(r), "\n"); preflightLines(j, "sold with a machine") != 1 || !strings.Contains(got, want) || licence != "oem" {
			t.Fatalf("%v\n%s\n%q", j.Log, got, rows)
		}
	}
}

// Windows' partitions on a disk with 4096-byte sectors cannot be used on a
// new VM: said before the first copy. A Linux disk is cured at the cutover.
func TestPreflightNamesADiskWithOtherSectors(t *testing.T) {
	platform, system, kernel, image, line := "windows", "Windows Server 2022 Standard", "", false, ""
	lines := func(table string, sector int) int {
		n := 0
		for _, l := range Preflight(&inventory.Machine{Platform: platform, OS: system, Kernel: kernel, BootImage: image, Disks: []inventory.Disk{{Name: "PhysicalDrive1", Size: 1 << 40, Boot: true, Bootable: true, Table: table, SectorSize: sector}}}) {
			if strings.Contains(l, "PhysicalDrive1 has sectors of 4096 bytes") && strings.Contains(l, "n the source, move its files to a disk with 512-byte sectors") {
				n, line = n+1, l
			}
		}
		return n
	}
	if lines("gpt", 4096) != 1 || lines("mbr", 4096) != 1 {
		t.Fatal("a disk with a partition table and 4096-byte sectors must be named")
	}
	if lines("gpt", 512) != 0 || lines("none", 4096) != 0 || lines("gpt", 0) != 0 {
		t.Fatal("named without need")
	}
	platform = "hyperv"
	if lines("gpt", 4096) != 1 {
		t.Fatal("a Windows read through its platform must be named too")
	}
	if system = ""; lines("gpt", 4096) != 1 {
		t.Fatal("a system that is not known may be a Windows")
	}
	// Before the first copy nobody has looked at the table of a VM that is
	// read through its host, and its guest may not say which system it is.
	for _, system = range []string{"", inventory.UnnamedGuest(2), "Windows Server 2022 Standard"} {
		if lines("", 4096) != 1 || !strings.Contains(line, "the first copy is refused when the disk has any") || lines("", 512) != 0 || lines("none", 4096) != 0 {
			t.Fatalf("%q, the table not known yet: %s", system, line)
		}
	}
	if system = "Debian GNU/Linux 12"; lines("gpt", 4096) != 0 || lines("", 4096) != 0 {
		t.Fatal("the cutover makes a Linux disk usable: nothing to do for a person")
	}
	if platform, kernel, image = "linux", "6.1.0-18-amd64", true; lines("gpt", 4096) != 1 {
		t.Fatal("the boot image's own name is not the name of the system on the disks")
	}
	if kernel = ""; lines("gpt", 4096) != 0 {
		t.Fatal("the boot image named the system on the disks: a Linux")
	}
}

// A licence service is named while its owner can still act: before starting
// and in the Cut over dialog. It holds nothing up, and the report names it
// in the place of the general line on licences.
func TestALicenceServiceIsNamedBeforeTheCutover(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "cad-lic", &Origin{Site: "local"})
	n.Conn, n.VMRef = "", ""
	n.Machine.Platform, n.Machine.OS = "windows", "Windows Server 2019 Standard"
	n.AgentFiles = &inventory.AgentFiles{}
	n.Machine.Roles = inventory.GuestFacts{ProductType: "ServerNT", Services: []string{"hasplms"}}.Roles()
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if preflightLines(j, "licence service (Sentinel) (service hasplms)") != 1 || preflightLines(j, "this machine's setting \"Keep the same MAC addresses\"") != 1 {
		t.Fatalf("the check before starting:\n%s", strings.Join(j.Log, "\n"))
	}
	roles, hold := m.cutoverRoles(j)
	if len(roles) != 1 || hold != nil || !strings.Contains(roles[0].Note, "Ask their maker before the cutover how they move to the new VM") || strings.Contains(roles[0].Note, "database") {
		t.Fatalf("the dialog: %+v %+v", roles, hold)
	}
	j.State = "done"
	r := m.reportOf(j)
	for _, lang := range []string{"en", "th"} {
		w := reportWords[lang]
		todo := strings.Join(r.todo(w), "\n")
		if !strings.Contains(todo, "licence service (Sentinel)") || strings.Contains(todo, w["do.licence"]) || len(r.RoleAsk) != 0 {
			t.Errorf("%s: what is left to do:\n%s", lang, todo)
		}
	}
}

// A file server with DFS Replication and an etcd member are told what is at
// stake when their source goes on after the final copy, and the Cut over
// dialog says whether that is dealt with; the cutover itself is a person's.
func TestMachinesWithPartnersAreToldWhatIsAtStake(t *testing.T) {
	m, j, src, _ := retryRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	roles := inventory.GuestFacts{ProductType: "ServerNT", Services: []string{"DFSR"}}.Roles()
	src.Machine.Platform, src.Machine.Roles = "windows", roles
	j.GuestRoles, j.Params = &GuestRoles{Roles: roles, From: "source"}, map[string]string{}
	line := roleLineOf(j, roles[0], src.Machine)
	for _, want := range []string{"DFS Replication", "name its services (DFSR) under \"Services to stop for the final copy\"", "never reach the others"} {
		if !strings.Contains(line, want) {
			t.Errorf("the check before starting lacks %q: %s", want, line)
		}
	}
	if c := StopServiceCandidates(src); len(c) != 1 || c[0] != "DFSR" {
		t.Errorf("services offered to be stopped: %v", c)
	}
	note := func() string {
		r, hold := m.cutoverRoles(j)
		if len(r) != 1 || hold != nil {
			t.Fatalf("%+v, hold %+v", r, hold)
		}
		return r[0].Note
	}
	if n := note(); !strings.Contains(n, "the new VM does not have. Have it stopped for the final copy (\"Services to stop for the final copy\"): DFSR") {
		t.Errorf("not dealt with: %s", n)
	}
	j.Params["stop_services"] = "DFSR"
	if n := note(); !strings.Contains(n, "it is stopped on the source for the final copy, so the members of its replicated folders have seen nothing newer") {
		t.Errorf("stopped for it: %s", n)
	}
	etcd := inventory.GuestFacts{Units: []string{"etcd.service"}}.Roles()[0]
	if l := roleLineOf(j, etcd, nil); !strings.Contains(l, "stop its services yourself (etcd.service)") || !strings.Contains(l, "A cluster of one member needs none of this") {
		t.Errorf("etcd: %s", l)
	}
	boxed := etcd
	boxed.Stop = nil
	if l := roleLineOf(j, boxed, &inventory.Machine{Platform: "linux"}); !strings.Contains(l, "stop its container for the final copy") || strings.Contains(l, "name its services") {
		t.Errorf("etcd in a container: %s", l)
	}
	pg := inventory.GuestFacts{Units: []string{"postgresql.service"}, Partners: map[string]string{inventory.RolePostgres: "it sends its changes to another server"}}.Roles()[0]
	if l := roleLineOf(j, pg, nil); !strings.Contains(l, "It replicates with other servers (it sends its changes to another server)") {
		t.Errorf("PostgreSQL with a standby: %s", l)
	}
	// The pause that is kept until the source is off the network does it too:
	// preselected for a machine with a database, and for one with etcd.
	src.Machine.Platform = "linux"
	for _, r := range []inventory.Role{etcd, pg} {
		src.Machine.Roles, j.GuestRoles.Roles = nil, []inventory.Role{r}
		j.Freeze, j.Params, j.SourceAfter = true, map[string]string{}, "keep"
		if n := note(); !strings.Contains(n, "the new VM does not have") {
			t.Errorf("%s, its source goes on: %s", r.Kind, n)
		}
		j.SourceAfter = "shutdown"
		if n := note(); !holdPause(j, src) || strings.Contains(n, "the new VM does not have") {
			t.Errorf("%s, its writes stay paused: %s", r.Kind, n)
		}
	}
	pg.Partners = ""
	if l := roleLineOf(j, pg, nil); strings.Contains(l, "replicates") {
		t.Errorf("PostgreSQL alone: %s", l)
	}
}

// Whether the new VM's CPU is new enough for a Linux is known only there: when
// it is an old one, the copied disks are looked at also for a Linux with an
// agent or read from the boot image. The answer is about the VM, so a person
// can cure it between two copies: while the note stands, every copy asks again.
func TestLinuxLooksForTheCPUOfItsNewVM(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "app-01", &Origin{Site: "local"})
	n.Machine.Platform, n.Machine.OS = "linux", "Rocky Linux 10.0 (Red Quartz)"
	n.AgentFiles = &inventory.AgentFiles{}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), JobID: j.ID, Hardware: &inventory.Hardware{CPULevel: 2}}
	m.Nodes["r"] = rcv
	j.Receiver = "r"
	if !m.lookWanted(j, n, false) || m.lookWanted(j, n, true) {
		t.Fatal("a Linux with an agent, an old CPU: looked at after a copy, never after the final one")
	}
	n.Machine.BootImage = true
	if !m.lookWanted(j, n, false) {
		t.Fatal("a Linux read from the boot image: the same")
	}
	for _, level := range []int{0, 3, 4} {
		rcv.Hardware.CPULevel = level
		if m.lookWanted(j, n, false) {
			t.Fatalf("level %d: not known, or new enough for every Linux", level)
		}
	}
	rcv.Hardware.CPULevel = 2
	n.Machine.Platform = "windows"
	if m.lookWanted(j, n, false) {
		t.Fatal("a Windows read from the boot image was looked at there already")
	}
	n.Machine.Platform, n.Machine.BootImage = "linux", false
	report := func(at time.Time, said string) {
		raw, err := json.Marshal(&transfer.Status{Phase: "idle", GuestAt: &at, Guest: &inventory.GuestLook{Platform: "linux", Facts: &inventory.GuestFacts{CPUShort: said}}})
		if err != nil {
			t.Fatal(err)
		}
		rcv.Status = raw
		m.lookStatus(rcv)
	}
	at := time.Now().UTC().Add(-time.Hour)
	report(at, "Fatal glibc error: CPU does not support x86-64-v3")
	if preflightLines(j, "give it a newer CPU model (HCI: vCPU type; x86-64-v3 needs Haswell or newer)") != 1 {
		t.Fatalf("said before the cutover, with the way out:\n%s", strings.Join(j.Log, "\n"))
	}
	if !m.lookWanted(j, n, false) || m.lookWanted(j, n, true) {
		t.Fatal("while it stands every copy asks again, except the final one")
	}
	rcv.Hardware.CPULevel = 3
	if !m.lookWanted(j, n, false) {
		t.Fatal("a newer CPU model: the next copy asks whether that was enough")
	}
	report(at.Add(time.Minute), "")
	if len(j.LookSaid) != 0 || m.lookWanted(j, n, false) {
		t.Fatalf("cured: %v", j.LookSaid)
	}
	// Said when the new VM reported in (bind): not a second time.
	rcv.Hardware.CPULevel = 2
	j.addLog("preflight: " + cpuShort(j, rcv))
	report(at.Add(2*time.Minute), "Fatal glibc error: CPU does not support x86-64-v3")
	if preflightLines(j, "this system needs it and will not start") != 1 || preflightLines(j, "will not start on its new VM") != 1 || !m.lookWanted(j, n, false) {
		t.Fatalf("known already: said once, and looked at again: %v\n%s", j.LookSaid, strings.Join(j.Log, "\n"))
	}
}
