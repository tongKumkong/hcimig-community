package inventory

// What a machine is used for, where that decides how it may be migrated: a
// domain controller, a database server, a mail server, a member of a
// failover cluster. A copy of such a machine is a copy like any other; what
// differs is what happens when the copy starts beside the original, or
// holds a database that was being written while it was read.
//
// The facts come from three places and are read the same way (Roles):
//   - an agent in the running system: the services Windows starts, the
//     units and processes of a Linux (internal/source);
//   - the boot image on a powered-off source: the same from the disks
//     (probe-guest);
//   - the boot image in the new VM, after a copy of a source that is read
//     through its platform: the same from the copied disks (probe-guest,
//     asked for by the manager).
//
// Nothing here is changed on any machine: service keys, unit links and
// process names are read.

import (
	"sort"
	"strings"
)

// The kinds of role.
const (
	RoleDC       = "domain-controller"
	RoleSQL      = "sql-server"
	RoleExchange = "exchange"
	RoleCluster  = "failover-cluster"
	RolePostgres = "postgresql"
	RoleMySQL    = "mysql"
	RoleOracle   = "oracle"
	RoleMongo    = "mongodb"
)

// Role is one thing a machine was found to be.
type Role struct {
	Kind string `json:"kind"`
	// Name: the instance, where a machine can hold several (a SQL Server
	// instance: "MSSQLSERVER" for the default one).
	Name string `json:"name,omitempty"`
	// Evidence: what was found, in words ("service MSSQL$ERP").
	Evidence string `json:"evidence"`
	// Stop: the services (Windows) or units (Linux) that hold this role's
	// data open, in the order to stop them for a final copy. Empty where
	// stopping is not the advice (a domain controller).
	Stop []string `json:"stop,omitempty"`
	// State: whether the role's own service runs, where the reader could
	// ask (an agent in the running Windows): "running" or "stopped"; ""
	// where it is not known (read off disks, an older agent).
	State string `json:"state,omitempty"`
}

// Role states (Role.State).
const (
	RoleRunning = "running"
	RoleStopped = "stopped"
)

// GuestFacts is what was read on a system, before it is judged.
type GuestFacts struct {
	// ProductType (Windows): "WinNT" a workstation, "ServerNT" a server,
	// "LanmanNT" a domain controller.
	ProductType string `json:"product_type,omitempty"`
	// Services (Windows): the names of services that are set up (their key
	// has a Start value of its own) and not disabled, only those
	// InterestingService names (ServiceCounts).
	Services []string `json:"services,omitempty"`
	// Running, Stopped (Windows, an agent in the running system): which of
	// Services Windows says run now and which are stopped. A name in
	// neither: not known.
	Running []string `json:"running,omitempty"`
	Stopped []string `json:"stopped,omitempty"`
	// Units (Linux): units and init scripts set to start with the system,
	// only those InterestingUnit names.
	Units []string `json:"units,omitempty"`
	// Procs (a running Linux only): names of running processes.
	Procs []string `json:"procs,omitempty"`
	// Oratab (Linux): /etc/oratab names a database.
	Oratab bool `json:"oratab,omitempty"`
}

// GuestLook is what the boot image found on a set of disks (probe-guest).
type GuestLook struct {
	Hostname string      `json:"hostname,omitempty"`
	OS       string      `json:"os,omitempty"`
	Platform string      `json:"platform,omitempty"`
	Facts    *GuestFacts `json:"look,omitempty"`
	// Encrypted: no system was recognised and the copied disks hold
	// encrypted volumes ("/dev/sdb: BitLocker, partition 3"; ProbeEncrypted):
	// the system could not be read, so nothing is known of its roles.
	Encrypted string `json:"encrypted,omitempty"`
}

// InterestingService: is a Windows service name one Roles reads? The
// readers list only these (a Windows has several hundred services).
func InterestingService(name string) bool {
	u := strings.ToUpper(name)
	switch u {
	case "NTDS", "MSSQLSERVER", "SQLSERVERAGENT", "CLUSSVC", "MSEXCHANGEIS", "MSEXCHANGETRANSPORT", "MSEXCHANGEFRONTENDTRANSPORT":
		return true
	}
	return strings.HasPrefix(u, "MSSQL$") || strings.HasPrefix(u, "SQLAGENT$")
}

// ServiceCounts: is a service key a service of this Windows? Only when the
// key has its own Start value (hasStart) and that is not 4 (disabled). A
// key without one is a place where settings are kept, not a service: on a
// plain Windows Server the key NTDS exists with no values and only the
// subkey "RID Values" (the lab, 2026-12-11).
func ServiceCounts(start uint32, hasStart bool) bool {
	return hasStart && start != 4
}

// linuxDB: how a Linux database shows itself.
var linuxDB = []struct {
	kind  string
	units []string // unit names (without .service) or their prefix when ending in *
	procs []string
}{
	{RolePostgres, []string{"postgresql", "postgresql-*", "postgresql@*", "postgres"}, []string{"postgres", "postmaster"}},
	{RoleMySQL, []string{"mysql", "mysqld", "mariadb", "mysql@*", "mariadb@*"}, []string{"mysqld", "mariadbd"}},
	{RoleMongo, []string{"mongod", "mongodb"}, []string{"mongod"}},
	{RoleOracle, []string{"oracle*", "dbora"}, []string{"ora_pmon_*"}},
}

func matchName(pattern, name string) bool {
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(name, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == name
}

func unitBase(u string) string {
	u = strings.TrimSpace(u)
	u = strings.TrimSuffix(u, ".service")
	return u
}

// InterestingUnit: is a Linux unit or init script name one Roles reads?
func InterestingUnit(name string) bool {
	b := unitBase(name)
	for _, d := range linuxDB {
		for _, p := range d.units {
			if matchName(p, b) {
				return true
			}
		}
	}
	return false
}

// InterestingProc: is a Linux process name one Roles reads?
func InterestingProc(name string) bool {
	for _, d := range linuxDB {
		for _, p := range d.procs {
			if matchName(p, name) {
				return true
			}
		}
	}
	return false
}

// Roles judges the facts. The order is fixed: domain controller, SQL
// Server instances by name, Exchange, failover cluster, then the Linux
// databases.
func (f GuestFacts) Roles() []Role {
	var out []Role
	svc := map[string]string{} // upper-case name → name as found
	for _, s := range f.Services {
		if s = strings.TrimSpace(s); s != "" {
			svc[strings.ToUpper(s)] = s
		}
	}
	has := func(n string) (string, bool) { v, ok := svc[n]; return v, ok }
	state := map[string]string{}
	for _, s := range f.Running {
		state[strings.ToUpper(strings.TrimSpace(s))] = RoleRunning
	}
	for _, s := range f.Stopped {
		state[strings.ToUpper(strings.TrimSpace(s))] = RoleStopped
	}

	// A domain controller: Windows says so itself (ProductType LanmanNT).
	// Where what Windows calls itself is known and is something else, the
	// machine is not one, whatever services are listed: a plain Windows
	// Server has a key Services\NTDS too (no values, one subkey "RID
	// Values"), and a look at copied disks took every such server for a
	// domain controller (the lab, 2026-12-11). The directory service alone
	// decides only where ProductType could not be read.
	_, ntds := has("NTDS")
	pt := strings.TrimSpace(f.ProductType)
	lanman := strings.EqualFold(pt, "LanmanNT")
	if pt != "" && !lanman {
		ntds = false
	}
	if lanman || ntds {
		var ev []string
		if lanman {
			ev = append(ev, "Windows calls itself a domain controller (ProductType LanmanNT)")
		}
		if ntds {
			ev = append(ev, "service NTDS (Active Directory Domain Services)")
		}
		out = append(out, Role{Kind: RoleDC, Evidence: strings.Join(ev, "; ")})
	}

	// SQL Server: one role per instance.
	var inst []string
	for u := range svc {
		if u == "MSSQLSERVER" || strings.HasPrefix(u, "MSSQL$") {
			inst = append(inst, u)
		}
	}
	sort.Strings(inst)
	for _, u := range inst {
		r := Role{Kind: RoleSQL, Name: "MSSQLSERVER", Evidence: "service " + svc[u], State: state[u]}
		agent := "SQLSERVERAGENT"
		if u != "MSSQLSERVER" {
			r.Name = svc[u][6:] // after "MSSQL$", as found
			agent = "SQLAGENT$" + strings.ToUpper(r.Name)
			if strings.HasPrefix(strings.ToUpper(r.Name), "MICROSOFT##") {
				r.Evidence += " (Windows Internal Database)"
			}
		} else {
			r.Evidence += " (the default instance)"
		}
		// The agent service depends on the engine: it is stopped first.
		if a, ok := has(agent); ok {
			r.Stop = append(r.Stop, a)
		}
		r.Stop = append(r.Stop, svc[u])
		out = append(out, r)
	}

	// Exchange: the store holds the mailbox databases, the transport
	// services their queues.
	if is, ok := has("MSEXCHANGEIS"); ok {
		r := Role{Kind: RoleExchange, Evidence: "service " + is + " (Exchange Information Store)", State: state["MSEXCHANGEIS"]}
		for _, n := range []string{"MSEXCHANGEFRONTENDTRANSPORT", "MSEXCHANGETRANSPORT"} {
			if v, ok := has(n); ok {
				r.Stop = append(r.Stop, v)
			}
		}
		r.Stop = append(r.Stop, is)
		out = append(out, r)
	} else if tr, ok := has("MSEXCHANGETRANSPORT"); ok {
		out = append(out, Role{Kind: RoleExchange, Evidence: "service " + tr + " (Exchange Transport, no mailbox store)", Stop: []string{tr}, State: state["MSEXCHANGETRANSPORT"]})
	}

	if c, ok := has("CLUSSVC"); ok {
		out = append(out, Role{Kind: RoleCluster, Evidence: "service " + c + " (Windows failover cluster)"})
	}

	// Linux databases: a unit that starts with the system, or (a running
	// system) the process itself.
	for _, d := range linuxDB {
		var units, procs []string
		seenU, seenP := map[string]bool{}, map[string]bool{}
		for _, u := range f.Units {
			b := unitBase(u)
			for _, p := range d.units {
				if matchName(p, b) && !seenU[b] {
					seenU[b] = true
					units = append(units, strings.TrimSpace(u))
				}
			}
		}
		for _, pr := range f.Procs {
			pr = strings.TrimSpace(pr)
			for _, p := range d.procs {
				if matchName(p, pr) && !seenP[pr] {
					seenP[pr] = true
					procs = append(procs, pr)
				}
			}
		}
		oratab := d.kind == RoleOracle && f.Oratab
		if len(units) == 0 && len(procs) == 0 && !oratab {
			continue
		}
		sort.Strings(units)
		sort.Strings(procs)
		var ev []string
		if len(units) > 0 {
			ev = append(ev, "starts with the system: "+strings.Join(units, ", "))
		}
		if len(procs) > 0 {
			ev = append(ev, "running: "+strings.Join(procs, ", "))
		}
		if oratab {
			ev = append(ev, "/etc/oratab names a database")
		}
		out = append(out, Role{Kind: d.kind, Evidence: strings.Join(ev, "; "), Stop: units})
	}
	return out
}

// HasRole: is one of the roles of that kind?
func HasRole(roles []Role, kind string) bool {
	for _, r := range roles {
		if r.Kind == kind {
			return true
		}
	}
	return false
}

// StopSuggestions: the services (Windows) or units (Linux) to suggest for
// "stop before the final copy", for a machine with these roles: in the
// order to stop them, each once. Empty when no role has data that a
// stopped service makes safe (a domain controller is not stopped this way).
func StopSuggestions(roles []Role) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range roles {
		for _, s := range r.Stop {
			if k := strings.ToUpper(s); !seen[k] {
				seen[k] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// RoleLabel: a role in words, for a line a person reads ("SQL Server
// (instance ERP)").
func RoleLabel(r Role) string {
	switch r.Kind {
	case RoleDC:
		return "domain controller"
	case RoleSQL:
		switch {
		case r.Name == "" || strings.EqualFold(r.Name, "MSSQLSERVER"):
			return "SQL Server (default instance)"
		case strings.HasPrefix(strings.ToUpper(r.Name), "MICROSOFT##"):
			return "Windows Internal Database (" + r.Name + ")"
		}
		return "SQL Server (instance " + r.Name + ")"
	case RoleExchange:
		return "Exchange server"
	case RoleCluster:
		return "Windows failover cluster node"
	case RolePostgres:
		return "PostgreSQL"
	case RoleMySQL:
		return "MySQL / MariaDB"
	case RoleOracle:
		return "Oracle Database"
	case RoleMongo:
		return "MongoDB"
	}
	return r.Kind
}

// RoleKey names one role for comparing two lists ("sql-server/ERP").
func RoleKey(r Role) string {
	if r.Name == "" {
		return r.Kind
	}
	return r.Kind + "/" + strings.ToUpper(r.Name)
}
