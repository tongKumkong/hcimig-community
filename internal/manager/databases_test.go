package manager

import (
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// What a person is told of a database server before the first copy (line), at the
// cutover (note) and afterwards (todo): what is true for this way of reading it, with
// an instruction that can be followed there, and nothing else.
func TestWhatIsSaidOfADatabaseServer(t *testing.T) {
	m, j, src, _ := retryRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Knows = []string{KnowsServices}
	f := func(e inventory.Engine) inventory.GuestFacts {
		return inventory.GuestFacts{ProductType: "ServerNT", Engines: []inventory.Engine{e}}
	}
	partner := func(kind, link, why string) inventory.GuestFacts {
		g := inventory.GuestFacts{Units: []string{"mysqld.service"}, Partners: map[string]string{kind: why}, Links: map[string]string{kind: link}}
		if kind != inventory.RoleMySQL {
			g.Units = []string{kind + ".service"}
		}
		return g
	}
	myisam := f(inventory.Engine{Program: "mysqld", Service: "MySQL56_HIS"})
	myisam.OldTables, myisam.OldTablesSize = 212, 3<<30
	const moment, paused = "The final copy reads its disks as they were at one moment, and the database recovers from that", "When writes are paused for the final copy"
	const none, name, off = "hcimig finds no service of it that it could stop", "name its services (", "have the source shut down before the final copy"
	const repair, start = "myisam-recover-options=BACKUP,FORCE", "Do not start the source again once the new VM runs"
	for _, c := range []struct {
		what, platform      string
		facts               inventory.GuestFacts
		after, stop         string
		stopped             []string // what the source said it stopped
		line, note, todo    []string
		noLine, noNote, not []string
	}{
		{what: "a service on Windows", platform: "windows", facts: f(inventory.Engine{Program: "pg_ctl", Service: "postgresql-x64-15"}),
			line: []string{"this machine runs PostgreSQL (service postgresql-x64-15, program pg_ctl)", moment, name + "postgresql-x64-15)"}, noLine: []string{paused, none, "replicates", off},
			note: []string{name + "postgresql-x64-15)"}, noNote: []string{none, "replicates"}, not: []string{"replicates", "MyISAM"}},
		{what: "one that somebody starts by hand", platform: "windows", facts: f(inventory.Engine{Program: "firebird"}),
			line: []string{"this machine runs Firebird (program firebird, in no service)", moment, none, "stop it or its container yourself"}, noLine: []string{"name its services", off},
			note: []string{none}, noNote: []string{"name its services", off}},
		{what: "a service with blanks in its name", platform: "windows", facts: f(inventory.Engine{Program: "ntdbsmgr", Service: "Pervasive.SQL (relational)"}),
			line: []string{"service Pervasive.SQL (relational)", name + "Pervasive.SQL (relational))"}, noLine: []string{none}, note: []string{name + "Pervasive.SQL (relational))"}},
		{what: "one that does not run", platform: "windows", facts: f(inventory.Engine{Program: "mongod", Service: "MongoDB", Stopped: true}),
			line: []string{"this machine has MongoDB set up, not running now", "nothing writes to its databases"}, noLine: []string{"this machine runs"},
			note: []string{"not running when the source last reported, so its databases are closed"}, noNote: []string{"written", "name its services"}},
		{what: "Windows read through its platform, shut down first", platform: "vmware", after: "shutdown", facts: f(inventory.Engine{Program: "mysqld", Service: "MySQL80"}),
			line: []string{moment, off, "To stop its services yourself (MySQL80)"}, noLine: []string{paused, none, "name its services"},
			note: []string{"the source is shut down before the final copy, so the database is closed"}, noNote: []string{"written"}},
		{what: "Linux, alone", platform: "linux", facts: inventory.GuestFacts{Units: []string{"mysqld.service"}},
			line: []string{paused, name + "mysqld.service)"}, noLine: []string{moment, none, "replicates", "standby"}, not: []string{"SHOW REPLICA", "MyISAM"}},
		{what: "Linux, in a container that no service stops", platform: "linux", facts: inventory.GuestFacts{Procs: []string{"mysqld"}},
			line: []string{paused, none}, noLine: []string{"name its services"}, note: []string{none}, noNote: []string{"name its services"}},
		{what: "a main server", platform: "linux", facts: partner("mysql", "", "it sends its changes to another server"),
			line: []string{"It replicates with other servers (it sends its changes to another server)", "remember the numbers"}, noLine: []string{"standby"},
			note: []string{"what they get from the source after the final copy, the new VM does not have"}, todo: []string{"SHOW REPLICA STATUS on the standby"}, not: []string{"wsrep", "pg_stat"}},
		{what: "a standby", platform: "linux", facts: partner("mysql", inventory.LinkFollows, "it takes the changes of another server"),
			line: []string{"It is a standby (it takes the changes of another server) and catches up by itself", start}, noLine: []string{"remember the numbers", "is needed here"},
			note: []string{"It is a standby", start}, noNote: []string{"the new VM does not have"}, todo: []string{"SHOW REPLICA STATUS"}},
		{what: "a node of a cluster", platform: "linux", facts: partner("mysql", inventory.LinkNode, "it is a node of a Galera cluster"),
			line: []string{"It is a node of a Galera cluster, and takes what it lacks from the other nodes", "Cut over one node at a time", start}, noLine: []string{"remember the numbers", "is needed here"},
			note: []string{"It is a node of a Galera cluster"}, todo: []string{"wsrep_local_state_comment", "Cut over the next node only then"}, not: []string{"SHOW REPLICA"}},
		{what: "a subscription", platform: "linux", facts: partner("postgresql", inventory.LinkSubscribes, "it has a subscription to another server"),
			line: []string{"It has a subscription to another server, which does not send the same changes twice", "is needed here"}, noLine: []string{"remember the numbers"},
			note: []string{"what the source takes from it after the final copy, the new VM never gets"}, todo: []string{"pg_stat_subscription on the new VM"}, not: []string{"pg_stat_replication"}},
		{what: "a PostgreSQL main server", platform: "linux", facts: partner("postgresql", "", "it sends its changes to another server"), todo: []string{"pg_stat_replication on the main server"}, not: []string{"SHOW REPLICA"}},
		{what: "a replica set", platform: "linux", facts: inventory.GuestFacts{Units: []string{"mongod.service"}, Partners: map[string]string{"mongodb": "/etc/mongod.conf names a replica set"}}, todo: []string{"rs.status()"}, not: []string{"SHOW REPLICA"}},
		{what: "MyISAM", platform: "windows", facts: myisam,
			line: []string{"212 of its tables were written within the last day and are MyISAM (3.0 GiB in all), which does not recover by itself", repair}, note: []string{"212 of its tables", repair}, todo: []string{"Have the MyISAM tables repaired: 212 of them", repair}},
		{what: "MyISAM, its service stopped for the final copy", platform: "windows", facts: myisam, stop: "mysql56_his", stopped: []string{"MySQL56_HIS"},
			line: []string{repair}, noNote: []string{"MyISAM"}, not: []string{"MyISAM"}},
		{what: "MyISAM, its source shut down first", platform: "vmware", facts: myisam, after: "shutdown", noNote: []string{"MyISAM"}, not: []string{"MyISAM"}},
		{what: "MyISAM, its source only taken off the network", platform: "vmware", facts: myisam, after: "disconnect", note: []string{repair}, todo: []string{repair}},
	} {
		if c.after == "" {
			c.after = "keep"
		}
		roles := c.facts.Roles()
		if len(roles) != 1 {
			t.Fatalf("%s: %+v", c.what, roles)
		}
		src.Machine.Platform, src.Machine.Roles = c.platform, roles
		j.GuestRoles, j.Params, j.SourceAfter = &GuestRoles{Roles: roles, From: "source"}, map[string]string{}, c.after
		if c.stop != "" {
			j.Params["stop_services"] = c.stop
		}
		line := roleLineOf(j, roles[0], src.Machine)
		rs, _ := m.cutoverRoles(j)
		if len(rs) != 1 {
			t.Fatalf("%s: %+v", c.what, rs)
		}
		j.State, j.SrcSvcHeard, j.SrcSvcStopped = "done", true, c.stopped
		todo := strings.Join(m.reportOf(j).todo(reportWords["en"]), "\n")
		thai := strings.Join(m.reportOf(j).todo(reportWords["th"]), "\n")
		j.State, j.SrcSvcHeard, j.SrcSvcStopped = "ready", false, nil
		if strings.Contains(thai, "%!") || len(c.todo) > 0 && strings.Count(thai, "\n") != strings.Count(todo, "\n") {
			t.Errorf("%s: left to do, in Thai:\n%s", c.what, thai)
		}
		for _, x := range []struct {
			where, text string
			has, hasNot []string
		}{{"line", line, c.line, append(c.noLine, "..", "%!")}, {"note", rs[0].Note, c.note, append(c.noNote, "..", "%!")}, {"left to do", todo, c.todo, append(c.not, "%!")}} {
			for _, w := range x.has {
				if !strings.Contains(x.text, w) {
					t.Errorf("%s: its %s lacks %q:\n%s", c.what, x.where, w, x.text)
				}
			}
			for _, w := range x.hasNot {
				if strings.Contains(x.text, w) {
					t.Errorf("%s: its %s says %q:\n%s", c.what, x.where, w, x.text)
				}
			}
		}
	}
}
