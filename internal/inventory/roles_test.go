package inventory

import (
	"reflect"
	"strings"
	"testing"
)

func kinds(rs []Role) []string {
	var k []string
	for _, r := range rs {
		k = append(k, RoleKey(r))
	}
	return k
}

// Every role from the facts a reader hands in: a domain controller by what
// Windows calls itself or by its directory service, one SQL Server role
// per instance with the services to stop in order, Exchange, a failover
// cluster node, and the Linux databases from units, processes or oratab.
func TestRolesFromFacts(t *testing.T) {
	// A plain member server: nothing.
	if r := (GuestFacts{ProductType: "ServerNT"}).Roles(); len(r) != 0 {
		t.Fatalf("a member server has no role: %+v", r)
	}
	if r := (GuestFacts{}).Roles(); len(r) != 0 {
		t.Fatalf("no facts, no role: %+v", r)
	}

	// A domain controller that also runs SQL Server (default and a named
	// instance), as readers list services: in any case and order.
	f := GuestFacts{ProductType: "LanmanNT", Services: []string{"SQLAgent$ERP", "MSSQL$ERP", "ntds", "MSSQLSERVER", "SQLSERVERAGENT"}}
	rs := f.Roles()
	if got, want := kinds(rs), []string{"domain-controller", "sql-server/MSSQL$ERP", "sql-server/MSSQLSERVER"}; !reflect.DeepEqual(got, []string{want[0], "sql-server/ERP", want[2]}) {
		t.Fatalf("roles %v", got)
	}
	if !strings.Contains(rs[0].Evidence, "LanmanNT") || !strings.Contains(rs[0].Evidence, "NTDS") || len(rs[0].Stop) != 0 {
		t.Fatalf("domain controller: %+v", rs[0])
	}
	if rs[1].Name != "ERP" || !reflect.DeepEqual(rs[1].Stop, []string{"SQLAgent$ERP", "MSSQL$ERP"}) || RoleLabel(rs[1]) != "SQL Server (instance ERP)" {
		t.Fatalf("named instance: %+v", rs[1])
	}
	if rs[2].Name != "MSSQLSERVER" || !reflect.DeepEqual(rs[2].Stop, []string{"SQLSERVERAGENT", "MSSQLSERVER"}) || RoleLabel(rs[2]) != "SQL Server (default instance)" {
		t.Fatalf("default instance: %+v", rs[2])
	}
	// The agent service first (it depends on the engine), each name once.
	if got := StopSuggestions(rs); !reflect.DeepEqual(got, []string{"SQLAgent$ERP", "MSSQL$ERP", "SQLSERVERAGENT", "MSSQLSERVER"}) {
		t.Fatalf("stop suggestions %v", got)
	}

	// The directory service alone (ProductType not read) is enough.
	if rs := (GuestFacts{Services: []string{"NTDS"}}).Roles(); len(rs) != 1 || rs[0].Kind != RoleDC {
		t.Fatalf("NTDS alone: %+v", rs)
	}
	// An engine without its agent service: only the engine is named.
	if rs := (GuestFacts{Services: []string{"MSSQL$SQLEXPRESS"}}).Roles(); len(rs) != 1 || !reflect.DeepEqual(rs[0].Stop, []string{"MSSQL$SQLEXPRESS"}) {
		t.Fatalf("express: %+v", rs)
	}
	// Windows Internal Database is a SQL Server engine and is called what it is.
	if rs := (GuestFacts{Services: []string{"MSSQL$MICROSOFT##WID"}}).Roles(); len(rs) != 1 || RoleLabel(rs[0]) != "Windows Internal Database" || rs[0].Evidence != "service MSSQL$MICROSOFT##WID" {
		t.Fatalf("WID: %+v", rs)
	}

	// Exchange with a mailbox store, and a failover cluster node.
	rs = GuestFacts{ProductType: "ServerNT", Services: []string{"MSExchangeTransport", "MSExchangeIS", "MSExchangeFrontEndTransport", "ClusSvc"}}.Roles()
	if got := kinds(rs); !reflect.DeepEqual(got, []string{"exchange", "failover-cluster"}) {
		t.Fatalf("roles %v", got)
	}
	if !reflect.DeepEqual(rs[0].Stop, []string{"MSExchangeFrontEndTransport", "MSExchangeTransport", "MSExchangeIS"}) {
		t.Fatalf("exchange stop order: %v", rs[0].Stop)
	}
	if len(rs[1].Stop) != 0 {
		t.Fatalf("a cluster node is not stopped this way: %+v", rs[1])
	}
	// A domain controller's directory is offered to be stopped only where
	// Windows says that it can be, or is.
	for _, c := range []struct {
		f    GuestFacts
		want []string
	}{
		{GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS"}, Running: []string{"NTDS"}, TakesStop: []string{"NTDS"}}, []string{"NTDS"}},
		{GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS"}, Stopped: []string{"NTDS"}}, []string{"NTDS"}},
		{GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS"}, Running: []string{"NTDS"}}, nil},
		{GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS"}}, nil},
	} {
		if rs := c.f.Roles(); len(rs) != 1 || rs[0].Kind != RoleDC || !reflect.DeepEqual(rs[0].Stop, c.want) {
			t.Errorf("%+v: %+v", c.f, rs)
		}
	}
	// A file server is one that has shared folders: not every Windows, no
	// domain controller, and not a cluster node, whose shares would move.
	rs = GuestFacts{ProductType: "ServerNT", Services: []string{"LanmanServer"}, Running: []string{"LanmanServer"}, Shares: 3}.Roles()
	if len(rs) != 1 || rs[0].Kind != RoleFiles || rs[0].Evidence != "3 shared folders, service LanmanServer" || !reflect.DeepEqual(rs[0].Stop, []string{"LanmanServer"}) || rs[0].State != RoleRunning || RoleLabel(rs[0]) != "file server" {
		t.Fatalf("file server: %+v", rs)
	}
	for _, f := range []GuestFacts{
		{ProductType: "ServerNT", Services: []string{"LanmanServer"}},
		{ProductType: "ServerNT", Shares: 3},
		{ProductType: "LanmanNT", Services: []string{"NTDS", "LanmanServer"}, Shares: 2},
		{ProductType: "ServerNT", Services: []string{"ClusSvc", "LanmanServer"}, Shares: 2},
	} {
		if HasRole(f.Roles(), RoleFiles) {
			t.Errorf("taken for a file server: %+v", f)
		}
	}
	// A transport-only Exchange (an Edge server).
	if rs := (GuestFacts{Services: []string{"MSExchangeTransport"}}).Roles(); len(rs) != 1 || rs[0].Kind != RoleExchange || !strings.Contains(rs[0].Evidence, "no mailbox store") {
		t.Fatalf("edge: %+v", rs)
	}

	// Linux: units set to start (as found on disks), running processes
	// (a live system), and /etc/oratab.
	rs = GuestFacts{Units: []string{"postgresql-15.service", "mariadb.service", "sshd.service"}, Procs: []string{"mongod", "ora_pmon_ORCL", "nginx"}, Oratab: true}.Roles()
	if got := kinds(rs); !reflect.DeepEqual(got, []string{"postgresql", "mysql", "mongodb", "oracle"}) {
		t.Fatalf("roles %v", got)
	}
	if !reflect.DeepEqual(rs[0].Stop, []string{"postgresql-15.service"}) || !strings.Contains(rs[0].Evidence, "starts with the system") {
		t.Fatalf("postgres: %+v", rs[0])
	}
	if len(rs[2].Stop) != 0 || !strings.Contains(rs[2].Evidence, "running: mongod") {
		t.Fatalf("a running database without a unit has no unit to name: %+v", rs[2])
	}
	if !strings.Contains(rs[3].Evidence, "ora_pmon_ORCL") || !strings.Contains(rs[3].Evidence, "/etc/oratab") {
		t.Fatalf("oracle: %+v", rs[3])
	}
	if got := StopSuggestions(rs); !reflect.DeepEqual(got, []string{"postgresql-15.service", "mariadb.service"}) {
		t.Fatalf("stop suggestions %v", got)
	}
	// SysV names (no .service), and a template instance.
	rs = GuestFacts{Units: []string{"mysqld", "postgresql@14-main.service"}}.Roles()
	if got := kinds(rs); !reflect.DeepEqual(got, []string{"postgresql", "mysql"}) {
		t.Fatalf("roles %v", got)
	}
	// oratab alone.
	if rs := (GuestFacts{Oratab: true}).Roles(); len(rs) != 1 || rs[0].Kind != RoleOracle {
		t.Fatalf("oratab alone: %+v", rs)
	}
}

// W7 of the lab (2026-12-11): a plain Windows Server 2022 has a key
// Services\NTDS with no values (one subkey "RID Values"); the look at its
// copied disks listed NTDS, and it was taken for a domain controller. What
// Windows calls itself decides where it is known; a key without its own
// Start value is no service.
func TestNotADomainControllerByAKeyAlone(t *testing.T) {
	for _, pt := range []string{"ServerNT", "WinNT", " servernt "} {
		if rs := (GuestFacts{ProductType: pt, Services: []string{"NTDS"}}).Roles(); len(rs) != 0 {
			t.Fatalf("ProductType %q with NTDS listed: %+v", pt, rs)
		}
	}
	// The other roles of such a machine are still found.
	if rs := (GuestFacts{ProductType: "ServerNT", Services: []string{"NTDS", "MSSQL$SQLEXPRESS"}}).Roles(); len(rs) != 1 || rs[0].Kind != RoleSQL {
		t.Fatalf("%+v", rs)
	}
	// What Windows calls itself is a domain controller: one, with or without NTDS.
	if rs := (GuestFacts{ProductType: "lanmannt"}).Roles(); len(rs) != 1 || rs[0].Kind != RoleDC {
		t.Fatalf("%+v", rs)
	}
	// A service key counts only with a Start value of its own, not disabled.
	if ServiceCounts(0, false) || ServiceCounts(4, true) || !ServiceCounts(2, true) || !ServiceCounts(3, true) || !ServiceCounts(0, true) {
		t.Fatal("which service keys count")
	}
}

// Oracle on Windows: no role (nothing holds its cutover), a note with the
// way out. Its other services do not count.
func TestOracleOnWindowsIsNamedWithTheWayOut(t *testing.T) {
	f := GuestFacts{ProductType: "ServerNT", Services: []string{"OracleVssWriterERP", "MSSQLSERVER"}}
	n := f.Notes()
	if len(n) != 1 || n[0].Key != "oracle ERP" || !strings.Contains(n[0].Text, "OracleServiceERP") || !strings.Contains(n[0].Text, "END BACKUP") {
		t.Fatalf("notes: %+v", n)
	}
	if r := f.Roles(); len(r) != 1 || r[0].Kind != RoleSQL {
		t.Fatalf("roles: %+v", r)
	}
	for name, want := range map[string]bool{"OracleVssWriterERP": true, "ORACLEVSSWRITERXE": true, "OracleVssWriter": false, "OracleServiceERP": false} {
		if InterestingService(name) != want {
			t.Errorf("%s: read %v", name, !want)
		}
	}
	if len((GuestFacts{ProductType: "ServerNT"}).Notes()) != 0 {
		t.Error("a plain server has nothing to say")
	}
}

// An XP or Server 2003 that is bound to its old machine says so before the
// cutover, with what to arrange. A volume licence does not ask.
func TestAnOldWindowsBoundToItsMachineIsNamed(t *testing.T) {
	for sold, want := range map[string]string{"OEM": "came with the machine", "335": "boxed copy", "270": "", "640": "", "": ""} {
		n := (GuestFacts{ProductType: "WinNT", SoldAs: sold}).Notes()
		if want == "" {
			if len(n) != 0 {
				t.Errorf("%q: %+v", sold, n)
			}
		} else if len(n) != 1 || n[0].Key != "activation" || n[0].Running || !strings.Contains(n[0].Text, want) || !strings.Contains(n[0].Text, "before the cutover") {
			t.Errorf("%q: %+v", sold, n)
		}
	}
}

// A later Windows that a maker sold with a machine runs on: its licence stays with that
// machine, which is said quietly, and of a server what may cover it.
func TestAMakersWindowsIsNamed(t *testing.T) {
	for pt, hosts := range map[string]bool{"WinNT": false, "": false, "ServerNT": true, "LanmanNT": true} {
		n := (GuestFacts{ProductType: pt, OEM: true}).Notes()
		if len(n) != 1 || n[0].Key != NoteOEM || !n[0].Quiet || !strings.Contains(n[0].Text, "stays with that machine") || strings.Contains(n[0].Text, "licences for the hosts") != hosts {
			t.Errorf("%q: %+v", pt, n)
		}
	}
}

// A Linux that is used with keys only: a quiet note, with what to do while it still runs.
func TestALinuxWithoutAPasswordIsNamed(t *testing.T) {
	n := GuestFacts{NoPassword: true}.Notes()
	if len(n) != 1 || !n[0].Quiet || !strings.Contains(n[0].Text, "on the source before the cutover") {
		t.Errorf("%+v", n)
	}
}

// A Linux made for a newer CPU than its new VM has: a note with the way out,
// and which models have what its programs ask for.
func TestCPUModelTooOldIsNamedWithTheWayOut(t *testing.T) {
	for said, want := range map[string]string{
		"Fatal glibc error: CPU does not support x86-64-v2": "a newer CPU model (HCI: vCPU type; x86-64-v2 needs Nehalem or newer)",
		"Fatal glibc error: CPU does not support x86-64-v3": "a newer CPU model (HCI: vCPU type; x86-64-v3 needs Haswell or newer)",
		"Illegal instruction":                               "a newer CPU model (HCI: vCPU type)",
	} {
		n := GuestFacts{CPUShort: said}.Notes()
		if len(n) != 1 || n[0].Key != NoteCPU || n[0].Running || !strings.Contains(n[0].Text, said) || !strings.Contains(n[0].Text, want) {
			t.Errorf("%s: %+v", said, n)
		}
	}
}

// Of a Windows that must not start without its own hypervisor it is said before the
// cutover what it does without on the new VM, and how to keep that.
func TestAWindowsThatMustHaveItsHypervisor(t *testing.T) {
	if n := (GuestFacts{VBSMust: true}).Notes(); len(n) != 1 || n[0].Running || !strings.Contains(n[0].Text, "Mandatory") || !strings.Contains(n[0].Text, "to 0 on the new VM") {
		t.Errorf("%+v", n)
	}
}

// A write filter that is on is named before the cutover, with the command that
// switches it off.
func TestAWriteFilterIsNamed(t *testing.T) {
	for wf, want := range map[string]string{"uwf": "uwfmgr filter disable", "ewf": "ewfmgr c: -commitanddisable", "fbwf": "may be on (fbwfmgr shows it)", "x": "", "": ""} {
		n := (GuestFacts{WriteFilter: wf}).Notes()
		if want == "" {
			if len(n) != 0 {
				t.Errorf("%q: %+v", wf, n)
			}
		} else if len(n) != 1 || n[0].Running || !strings.Contains(n[0].Text, want) || !strings.Contains(n[0].Text, "switch it on again on the new VM") {
			t.Errorf("%q: %+v", wf, n)
		}
	}
}

// The names the readers filter by are the names Roles reads: a reader
// that lists only "interesting" names loses nothing.
func TestInterestingNames(t *testing.T) {
	for _, n := range []string{"NTDS", "ntds", "MSSQLSERVER", "MSSQL$ERP", "mssql$erp", "SQLSERVERAGENT", "SQLAgent$ERP", "ClusSvc", "MSExchangeIS", "MSExchangeTransport", "MSExchangeFrontEndTransport"} {
		if !InterestingService(n) {
			t.Errorf("service %q must be read", n)
		}
	}
	for _, n := range []string{"", "MSSQLFDLauncher", "Netlogon", "W3SVC", "SQLBrowser", "MSExchangeADTopology"} {
		if InterestingService(n) {
			t.Errorf("service %q is not one that decides anything", n)
		}
	}
	for _, n := range []string{"postgresql.service", "postgresql-15.service", "postgresql@14-main.service", "mysqld", "mysql.service", "mariadb.service", "mongod.service", "oracle-xe-21c", "dbora"} {
		if !InterestingUnit(n) {
			t.Errorf("unit %q must be read", n)
		}
	}
	for _, n := range []string{"sshd.service", "mysqlrouter.service", "nginx", "postfix.service"} {
		if InterestingUnit(n) {
			t.Errorf("unit %q is not a database", n)
		}
	}
	for _, n := range []string{"postgres", "postmaster", "mysqld", "mariadbd", "mongod", "ora_pmon_ORCL"} {
		if !InterestingProc(n) {
			t.Errorf("process %q must be read", n)
		}
	}
	if InterestingProc("mysqld_safe") || InterestingProc("nginx") {
		t.Error("not database processes")
	}
}

// A licence service is one role, whatever its programs are called: its owner
// has to act before the old machine is switched off.
func TestLicenceServices(t *testing.T) {
	for _, c := range []struct {
		f              GuestFacts
		name, evidence string
	}{
		{GuestFacts{ProductType: "ServerNT", Services: []string{"hasplms", "CodeMeter.exe"}, Running: []string{"hasplms"}}, "Sentinel, CodeMeter", "service hasplms, service CodeMeter.exe"},
		// Stopped on the running Windows: nobody is served by it.
		{GuestFacts{ProductType: "ServerNT", Services: []string{"hasplms"}, Stopped: []string{"hasplms"}}, "", ""},
		// lmgrd as a Windows service has the name its owner gave it.
		{GuestFacts{ProductType: "ServerNT", Procs: []string{"lmgrd"}}, "FlexNet", "program lmgrd"},
		{GuestFacts{Units: []string{"hasplmd.service", "hasplmd.service", "flexlm-cad.service"}, Procs: []string{"hasplmd_x86_64"}}, "Sentinel, FlexNet", "service hasplmd, program hasplmd_x86_64, service flexlm-cad"},
		{GuestFacts{Units: []string{"postgresql.service"}}, "", ""},
		// By what they are called (LicenceService, LicenceUnit): the name that a person
		// knows, and the service's own beside it.
		{GuestFacts{ProductType: "WinNT", Licences: map[string]string{"SWLic (2024)": "SolidWorks Licensing Service", "AcmeFlex": "FlexNet"}}, "FlexNet, SolidWorks Licensing Service", "service AcmeFlex, service SWLic 2024"},
		// One that starts when somebody needs it is stopped most of the time; the
		// program of a known product that is stopped hands out nothing.
		{GuestFacts{ProductType: "WinNT", Licences: map[string]string{"SWLic": "SolidWorks Licensing Service", "AcmeFlex": "FlexNet"}, Stopped: []string{"SWLic", "AcmeFlex"}}, "SolidWorks Licensing Service", "service SWLic"},
		{GuestFacts{Units: []string{"acme-license-server.service", "lmgrd.service", "sshd.service"}}, "FlexNet, acme-license-server", "service lmgrd, service acme-license-server"},
	} {
		var got Role
		n := 0
		for _, r := range c.f.Roles() {
			if r.Kind == RoleLicence {
				got = r
				n++
			}
		}
		if got.Name != c.name || got.Evidence != c.evidence || n > 1 || len(got.Stop) != 0 {
			t.Errorf("%+v: %+v (%d roles)", c.f, got, n)
		}
	}
	for _, n := range []string{"hasplms", "HASPLMS", "lmadmin", "CodeMeter.exe"} {
		if !InterestingService(n) {
			t.Errorf("service %q must be read", n)
		}
	}
	hosts := []LicenceHost{{Kind: LicenceMAC, Value: "00:11:22:aa:bb:cc"}}
	if r := (GuestFacts{Units: []string{"lmgrd"}, LicenceHosts: hosts}).Roles(); len(r) != 1 || !reflect.DeepEqual(r[0].Hosts, hosts) {
		t.Errorf("what the licence is bound to: %+v", r)
	}
	// What the file says is FlexNet's: another service beside it stays a line of its own.
	if r := (GuestFacts{Units: []string{"lmgrd", "hasplmd"}, LicenceHosts: hosts}).Roles(); len(r) != 2 || r[0].Name != "FlexNet" || r[0].Evidence != "service lmgrd" || r[1].Name != "Sentinel" || r[1].Hosts != nil || r[1].Evidence != "service hasplmd" {
		t.Errorf("FlexNet beside another: %+v", r)
	}
	if r := (GuestFacts{Units: []string{"mariadb"}, LicenceHosts: hosts}).Roles(); len(r) != 1 || r[0].Kind != RoleMySQL {
		t.Errorf("a licence file without a service that reads it: %+v", r)
	}
	for names, want := range map[string]bool{"Sentinel": true, "Sentinel, CodeMeter": true, "Acme Dongle Server": true, "FlexNet": false, "Sentinel, SolidWorks Licensing Service": false, "": false} {
		if KeyLicence(names) != want {
			t.Errorf("KeyLicence(%q) is %v", names, !want)
		}
	}
	for _, n := range []string{"hasplmd.service", "lmgrd", "flexnet-siemens.service", "codemeter.service", "acme-license-server.service"} {
		if !InterestingUnit(n) {
			t.Errorf("unit %q must be read", n)
		}
	}
	if !LicenceProc("CodeMeterLin") || LicenceProc("sqlservr") || LicenceProc("") {
		t.Error("the programs of licence services")
	}
}

// Services that replicate with other machines: DFS Replication on a file
// server (not on a domain controller, which has it for SYSVOL), etcd, and a
// PostgreSQL or MongoDB with partners.
func TestRolesThatHavePartners(t *testing.T) {
	r := GuestFacts{ProductType: "ServerNT", Services: []string{"DFSR"}, Running: []string{"DFSR"}}.Roles()
	if len(r) != 1 || r[0].Kind != RoleDFSR || r[0].Partners == "" || r[0].State != RoleRunning || len(r[0].Stop) != 1 || r[0].Stop[0] != "DFSR" {
		t.Errorf("a file server: %+v", r)
	}
	if s := StopSuggestions(r); len(s) != 1 || s[0] != "DFSR" {
		t.Errorf("offered to be stopped: %v", s)
	}
	if r := (GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS", "DFSR"}}).Roles(); len(r) != 1 || r[0].Kind != RoleDC {
		t.Errorf("a domain controller: %+v", r)
	}
	if r := (GuestFacts{Procs: []string{"etcd"}}).Roles(); len(r) != 1 || r[0].Kind != RoleEtcd || r[0].Partners == "" {
		t.Errorf("etcd: %+v", r)
	}
	for line, want := range map[string]string{
		"postgres: walsender repl 192.0.2.9(40044) streaming 0/3000148":           "sends",
		"postgres: wal sender process repl 192.0.2.9(40044) streaming 0/3000148":  "sends",
		"postgres: 15/main: walreceiver streaming 0/3000148":                      LinkFollows,
		"postgres: logical replication worker for subscription 16394":             LinkSubscribes,
		"postgres: 16/main: logical replication apply worker for subscription 16": LinkSubscribes,
		"postgres: logical replication launcher":                                  "",
		"postgres: checkpointer ":                                                 "",
		"postgres: app shop 192.0.2.7(50122) idle":                                "",
		"/usr/lib/postgresql/15/bin/postgres -D /var/lib/pgsql":                   "",
	} {
		link, why := PartnerProc(line)
		if link == "" && why != "" {
			link = "sends"
		}
		if link != want || (why == "") != (want == "") {
			t.Errorf("%q: %q, %q", line, link, why)
		}
	}
	r = GuestFacts{Units: []string{"postgresql.service", "mongod.service"}, Partners: map[string]string{RolePostgres: "it sends its changes to another server"}}.Roles()
	if len(r) != 2 || r[0].Partners == "" || r[1].Partners != "" {
		t.Errorf("one of two databases has partners: %+v", r)
	}
}

// Windows' own services that hand something out, or number their changes for
// others: what one does after the final copy, the new VM does not know.
func TestWindowsServicesThatOthersDependOn(t *testing.T) {
	f := GuestFacts{ProductType: "ServerNT", Services: []string{"ADAM_shop", "CertSvc", "DHCPServer", "WINS"}, Running: []string{"DHCPServer", "ADAM_shop", "CertSvc"}, Stopped: []string{"WINS"}}
	var got []string
	for _, r := range f.Roles() {
		if r.Partners == "" || len(r.Stop) != 1 || r.State != RoleRunning {
			t.Errorf("%+v", r)
		}
		got = append(got, r.Kind+" "+RoleLabel(r)+" "+strings.Join(r.Stop, ","))
	}
	if want := "dhcp-server DHCP server DHCPServer|certificate-authority certificate authority CertSvc|ad-lds AD LDS (shop) ADAM_shop"; strings.Join(got, "|") != want {
		t.Errorf("got %q, want %q", got, want)
	}
	for n, want := range map[string]bool{"DHCPServer": true, "CertSvc": true, "WINS": true, "ADAM_shop": true, "Dhcp": false, "CertPropSvc": false, "ADAM": false} {
		if InterestingService(n) != want {
			t.Errorf("%s: %v", n, !want)
		}
	}
}

// A machine that runs virtual machines of its own: with what, and how many. What
// only sounds like one is none.
func TestAMachineThatRunsVirtualMachines(t *testing.T) {
	for _, c := range []struct {
		os    string
		procs string
		want  string
	}{
		{"windows", "System vmms vmwp vmwp vmcompute svchost", "Hyper-V host: 2 virtual machines run on it now"},
		{"windows", "vmware-vmx vmware", "VMware host: 1 virtual machine runs on it now"},
		{"windows", "VirtualBox VBoxSVC VirtualBoxVM", "VirtualBox host: 1 virtual machine runs on it now"},
		{"windows", "qemu-system-x86_64 vmms vmcompute", ""},
		{"linux", "kvm kvm kvm pvedaemon", "KVM host: 3 virtual machines run on it now"},
		{"linux", "qemu-system-x86 libvirtd kvm-nx-lpage-re", "KVM host: 1 virtual machine runs on it now"},
		{"linux", "qemu-kvm VBoxHeadless VBoxHeadless", "VirtualBox host: 2 virtual machines run on it now"},
		{"linux", "qemu-ga vmtoolsd kvm-pit/812 vmwp", ""},
	} {
		var f GuestFacts
		f.VMHost, f.VMs = VMHostOf(c.os, strings.Fields(c.procs))
		got := ""
		for _, r := range f.Roles() {
			if r.Kind != RoleVMHost || len(r.Stop) > 0 {
				t.Errorf("%s: %+v", c.procs, r)
			}
			got += RoleLabel(r) + ": " + r.Evidence
		}
		if got != c.want {
			t.Errorf("%s, %s: %q, want %q", c.os, c.procs, got, c.want)
		}
	}
}

// A database server on Windows is known by the program its service starts, whatever
// the service is called; each kind is one role with all its services.
func TestDatabaseServersOnWindows(t *testing.T) {
	for image, want := range map[string]string{
		`"C:\Program Files\MySQL\MySQL Server 5.6\bin\mysqld.exe" --defaults-file="C:\ProgramData\MySQL\my.ini" MySQL56_JHCIS`: RoleMySQL,
		`C:\Program Files\MySQL\bin\mysqld-nt MySQL`:                                                          "", // no .exe: Windows starts it, nobody writes it so
		`C:/xampp/mysql/bin/mysqld.exe --defaults-file=c:/xampp/mysql/bin/my.ini mysql`:                       RoleMySQL,
		`C:\AppServ\MySQL\bin\mysqld-nt.exe`:                                                                  RoleMySQL,
		`C:\Tools\mysqldump.exe --all-databases`:                                                              "",
		`"C:/Program Files/PostgreSQL/9.2/bin/pg_ctl.exe" runservice -N "postgresql-x64-9.2" -D "C:/data" -w`: RolePostgres,
		`c:\oracle\product\11.2.0\dbhome_1\bin\ORACLE.EXE ORCL`:                                               RoleOracle,
		`C:\Program Files\Firebird\Firebird_3_0\fbguard.exe -s`:                                               RoleDatabase + "/FIREBIRD",
		`"C:\Program Files\SQL Anywhere 12\bin64\dbsrv12.exe" -hvSQLANYs_pos`:                                 RoleDatabase + "/SQL ANYWHERE",
		`"C:\Program Files\Microsoft SQL Server\MSSQL15.MSSQLSERVER\MSSQL\Binn\sqlservr.exe" -sMSSQLSERVER`:   "", // known by its service
		`%SystemRoot%\system32\svchost.exe -k netsvcs`:                                                        "",
		`\SystemRoot\System32\drivers\afd.sys`:                                                                "",
		"":                                                                                                    "",
	} {
		if got := EngineOf(ImageProgram(image)); got != want {
			t.Errorf("%s: %q", image, got)
		}
	}
	f := GuestFacts{ProductType: "WinNT", Procs: []string{"hasplms"}, Engines: []Engine{{Program: "mysqld", Service: "MySQL56_JHCIS"}, {Program: "mysqld", Service: "MySQL old", Stopped: true},
		{Program: "pg_ctl", Service: "postgresql-x64-9.2", Stopped: true}, {Program: "fbguard", Service: "FirebirdGuardian"}, {Program: "fbserver", Service: "FirebirdServer"}, {Program: "dbeng9"}, {Program: "mongod"}}, OldTables: 3, OldTablesSize: 5 << 20}
	var got []string
	for _, r := range f.Roles() {
		if r.Kind == RoleLicence {
			continue
		}
		got = append(got, RoleLabel(r)+" | "+r.State+" | "+strings.Join(r.Stop, ", ")+" | "+r.Evidence)
		if (r.OldTables == 3) != (r.Kind == RoleMySQL) {
			t.Errorf("tables that do not recover: %+v", r)
		}
	}
	want := []string{
		"PostgreSQL | stopped | postgresql-x64-9.2 | service postgresql-x64-9.2, program pg_ctl",
		"MySQL / MariaDB | running | MySQL56_JHCIS, MySQL old | service MySQL56_JHCIS, program mysqld; service MySQL old, program mysqld",
		"MongoDB | running |  | program mongod, in no service",
		"Firebird | running | FirebirdGuardian, FirebirdServer | service FirebirdGuardian, program fbguard; service FirebirdServer, program fbserver",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("roles:\n%s", strings.Join(got, "\n"))
	}
	// Linux: a unit whose name is its owner's.
	f = GuestFacts{Units: []string{"mariadb"}, Procs: []string{"mariadbd", "postgres"}, Engines: []Engine{{Program: "mariadbd", Service: "mariadb.service"}, {Program: "postgres", Service: "his-db.service"}}}
	if r := f.Roles(); len(r) != 2 || strings.Join(r[0].Stop, ",") != "his-db.service" || strings.Join(r[1].Stop, ",") != "mariadb" || r[0].State != "" {
		t.Errorf("Linux units: %+v", r)
	}
}
