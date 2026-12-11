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
	if rs := (GuestFacts{Services: []string{"MSSQL$MICROSOFT##WID"}}).Roles(); len(rs) != 1 || RoleLabel(rs[0]) != "Windows Internal Database (MICROSOFT##WID)" {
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
