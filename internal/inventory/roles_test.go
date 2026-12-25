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

// A Windows that must not start without its own hypervisor is named before the
// cutover: on the new VM it cannot have it.
func TestAWindowsThatMustHaveItsHypervisor(t *testing.T) {
	if n := (GuestFacts{VBSMust: true}).Notes(); len(n) != 1 || n[0].Running || !strings.Contains(n[0].Text, "Mandatory") || !strings.Contains(n[0].Text, "set that value to 0 on the source") {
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
	for _, n := range []string{"hasplmd.service", "lmgrd", "flexnet-siemens.service", "codemeter.service"} {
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
	for line, want := range map[string]bool{
		"postgres: walsender repl 192.0.2.9(40044) streaming 0/3000148":          true,
		"postgres: wal sender process repl 192.0.2.9(40044) streaming 0/3000148": true,
		"postgres: 15/main: walreceiver streaming 0/3000148":                     true,
		"postgres: checkpointer ":                                                false,
		"postgres: app shop 192.0.2.7(50122) idle":                               false,
		"/usr/lib/postgresql/15/bin/postgres -D /var/lib/pgsql":                  false,
	} {
		if kind, why := PartnerProc(line); (kind == RolePostgres && why != "") != want {
			t.Errorf("%q: %q, %q", line, kind, why)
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
