package source

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"hcimig/internal/inventory"
)

// What a Linux agent reads of its own system: the database units set to
// start (systemd links and SysV runlevel links), the database processes
// that run, and whether /etc/oratab names a database. Other units and
// processes are not carried along.
func TestLinuxFactsReadsDatabaseUnitsAndProcesses(t *testing.T) {
	root := t.TempDir()
	mk := func(p, content string) {
		t.Helper()
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(p, target string) {
		t.Helper()
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		// As on a real system: the target is elsewhere (and absent here).
		if err := os.Symlink(target, full); err != nil {
			t.Fatal(err)
		}
	}
	link("etc/systemd/system/multi-user.target.wants/postgresql-15.service", "/usr/lib/systemd/system/postgresql-15.service")
	link("etc/systemd/system/multi-user.target.wants/sshd.service", "/usr/lib/systemd/system/sshd.service")
	link("etc/systemd/system/multi-user.target.wants/mariadb.service", "/usr/lib/systemd/system/mariadb.service")
	link("etc/rc3.d/S64mysqld", "../init.d/mysqld")
	link("etc/rc3.d/S55sshd", "../init.d/sshd")
	link("etc/rc3.d/K36mongod", "../init.d/mongod") // K: not started in this runlevel
	mk("proc/101/comm", "mongod\n")
	mk("proc/102/comm", "nginx\n")
	mk("proc/103/comm", "ora_pmon_ORCL\n")
	mk("proc/self/comm", "hcimig\n")
	mk("etc/oratab", "# comment\n\nORCL:/u01/app/oracle/product/19c/dbhome_1:Y\n")

	f := linuxFacts(root)
	sort.Strings(f.Units)
	sort.Strings(f.Procs)
	if want := []string{"mariadb.service", "mysqld", "postgresql-15.service"}; !reflect.DeepEqual(f.Units, want) {
		t.Fatalf("units %v, want %v", f.Units, want)
	}
	if want := []string{"mongod", "ora_pmon_ORCL"}; !reflect.DeepEqual(f.Procs, want) {
		t.Fatalf("processes %v, want %v", f.Procs, want)
	}
	if !f.Oratab {
		t.Fatal("/etc/oratab names a database")
	}
	var got []string
	for _, r := range f.Roles() {
		got = append(got, r.Kind)
	}
	if want := []string{inventory.RolePostgres, inventory.RoleMySQL, inventory.RoleMongo, inventory.RoleOracle}; !reflect.DeepEqual(got, want) {
		t.Fatalf("roles %v, want %v", got, want)
	}

	// SAP: the folder of a system, not the host agent's or the diagnostics
	// agent's.
	sap := t.TempDir()
	for _, d := range []string{"C11/SYS", "C11/D00", "H01/SYS", "H01/HDB00", "hostctrl/exe", "DAA/SYS", "SAP/SYS", "trans"} {
		if err := os.MkdirAll(filepath.Join(sap, "usr/sap", d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if r := linuxFacts(sap).Roles(); len(r) != 1 || r[0].Kind != "sap" || r[0].Name != "C11, H01" || len(r[0].Stop) != 0 {
		t.Fatalf("%+v", r)
	}

	// A system with none of it, and an oratab of comments only.
	empty := t.TempDir()
	if err := os.MkdirAll(filepath.Join(empty, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(empty, "etc/oratab"), []byte("# nothing here\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if f := linuxFacts(empty); len(f.Units)+len(f.Procs) != 0 || f.Oratab || len(f.Roles()) != 0 {
		t.Fatalf("nothing to find: %+v", f)
	}
}

// A PostgreSQL that sends its changes to another server and a MongoDB of a
// replica set say so.
func TestLinuxFactsSeeReplication(t *testing.T) {
	root := t.TempDir()
	mk := func(p, content string) {
		t.Helper()
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("proc/11/comm", "postgres\n")
	mk("proc/11/cmdline", "/usr/bin/postgres\x00-D\x00/var/lib/pgsql\x00")
	mk("proc/12/comm", "postgres\n")
	mk("proc/12/cmdline", "postgres: checkpointer \x00")
	mk("proc/20/comm", "etcd\n")
	mk("etc/mongod.conf", "storage:\n  dbPath: /var/lib/mongo\n#replication:\n#  replSetName: rs0\n")
	if f := linuxFacts(root); len(f.Partners) != 0 || !reflect.DeepEqual(f.Procs, []string{"postgres", "etcd"}) {
		t.Fatalf("alone: %+v", f)
	}
	mk("proc/13/comm", "postgres\n")
	mk("proc/13/cmdline", "postgres: walsender repl 192.0.2.9(40044) streaming 0/3000148\x00")
	mk("etc/mongod.conf", "replication:\n  replSetName: rs0\n")
	f := linuxFacts(root)
	if len(f.Partners) != 2 || f.Partners[inventory.RolePostgres] == "" || f.Partners[inventory.RoleMongo] == "" {
		t.Errorf("with partners: %+v", f.Partners)
	}
}
