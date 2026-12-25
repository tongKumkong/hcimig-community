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
	"strconv"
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
	// RoleRedis: Redis or Valkey. It confirms changes from memory and
	// writes them to disk later, so only a clean stop brings them all over.
	RoleRedis = "redis"
	// RoleSAP: an SAP system. Its licence belongs to the machine's hardware
	// key, which the new VM does not have.
	RoleSAP = "sap"
	// RoleISCSI: it signs in to iSCSI storage by itself, whose disks are not
	// part of the copy.
	RoleISCSI = "iscsi"
	RoleDFSR  = "dfs-replication"
	RoleEtcd  = "etcd"
	// What these give out, or number for others, after the final copy, the new
	// VM does not know.
	RoleDHCP = "dhcp-server"
	RoleCA   = "certificate-authority"
	RoleWINS = "wins-server"
	RoleLDS  = "ad-lds"
	// RoleFiles: a Windows that shares folders. What its users save there is
	// its work.
	RoleFiles = "file-server"
)

// DirectoryService is the service of a domain controller's directory.
const DirectoryService = "NTDS"

// RoleLicence: a service that keeps or hands out licences. They are mostly
// bound to the hardware the service runs on, and the new VM has other
// hardware: its owner has to act while the old machine still runs.
const RoleLicence = "licence-service"

// licencePrograms: the common licence services, by the names they run
// under. (A FlexNet service on Windows has the name its owner gave it: there
// the agent goes by the program, LicenceProc.)
var licencePrograms = []struct {
	name     string
	services []string // Windows, upper case
	units    []string // Linux, as in linuxDB
	procs    []string
}{
	{"Sentinel", []string{"HASPLMS"}, []string{"hasplmd", "hasplm"}, []string{"hasplmd*", "hasplms"}},
	{"FlexNet", []string{"LMADMIN"}, []string{"lmadmin", "lmgrd", "flexlm*", "flexnet*"}, []string{"lmadmin", "lmgrd"}},
	{"CodeMeter", []string{"CODEMETER.EXE"}, []string{"codemeter"}, []string{"CodeMeter", "CodeMeterLin"}},
}

func matchAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if matchName(p, name) {
			return true
		}
	}
	return false
}

// LicenceProc: is name the program of a licence service?
func LicenceProc(name string) bool {
	for _, p := range licencePrograms {
		if matchAny(p.procs, name) {
			return true
		}
	}
	return false
}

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
	// stopping is not the advice, or not known to be possible (a domain
	// controller read off its disks).
	Stop []string `json:"stop,omitempty"`
	// Partners: what shows that it replicates with other machines, in words
	// ("" = nothing does). Such a service numbers its changes and its
	// partners remember the numbers: a copy that is older than what they
	// have seen gives the same numbers out again.
	Partners string `json:"partners,omitempty"`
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
	// TakesStop (the same): which of Services say that they can be stopped
	// now.
	TakesStop []string `json:"takes_stop,omitempty"`
	// Shares (Windows, an agent in the running system): how many folders
	// somebody shared there.
	Shares int `json:"shares,omitempty"`
	// Units (Linux): units and init scripts set to start with the system,
	// only those InterestingUnit names.
	Units []string `json:"units,omitempty"`
	// Procs (a running Linux only): names of running processes.
	Procs []string `json:"procs,omitempty"`
	// Oratab (Linux): /etc/oratab names a database.
	Oratab bool `json:"oratab,omitempty"`
	// SAP (Linux): the ids of the SAP systems set up here ("C11"): their
	// folder /usr/sap/<id>/SYS, or on copied disks the user <id>adm.
	SAP []string `json:"sap,omitempty"`
	// ISCSI (Linux, read off disks): the iSCSI targets it signs in to by
	// itself at every start. (A running one says more: Machine.ISCSI.)
	ISCSI []string `json:"iscsi,omitempty"`
	// Partners (Linux): per kind of database what shows that it replicates
	// with other machines (PartnerProc, a MongoDB's replica set).
	Partners map[string]string `json:"partners,omitempty"`

	// The rest is read on disks only (probe-guest), for Notes.
	//
	// DeadFilters (Windows): "disks: xyzflt", a name in the filter lists of
	// the classes a disk and a volume are started through whose driver is
	// gone or disabled.
	DeadFilters []string `json:"dead_filters,omitempty"`
	// FreeMB (Windows): the free room of the system volume; nil: 4 GB or
	// more, or not read.
	FreeMB *int64 `json:"free_mb,omitempty"`
	// Hibernated (Windows): its state is kept in hiberfil.sys.
	Hibernated bool `json:"hibernated,omitempty"`
	// WriteFilter (Windows): the write filter that is on, "uwf" or "ewf";
	// "fbwf": it is there, and does not say whether it is on.
	WriteFilter string `json:"write_filter,omitempty"`
	// VBSMust (Windows): it is told not to start when its own hypervisor
	// cannot (the value Mandatory of Control\DeviceGuard).
	VBSMust bool `json:"vbs_must,omitempty"`
	// LastDisk (Windows): the kind of disk it last ran on, "virtio" or
	// "ide", as far as its registry shows that (Machine.LastDisk).
	LastDisk string `json:"last_disk,omitempty"`
	// SoldAs (Windows before Vista): the second group of its product id,
	// "OEM" for a copy that came with a machine, "335" for a boxed one. Any
	// other number: a volume licence, or not known.
	SoldAs string `json:"sold_as,omitempty"`
	// CPUShort (Linux, on the new VM only): what its own programs say there
	// when they are made for a newer CPU than the VM's model.
	CPUShort string `json:"cpu_short,omitempty"`
}

// SAPID: is name the id of an SAP system: three characters, a capital first?
// (DAA is the diagnostics agent's, which has no licence of its own, and SAP
// is no id: sapadm is the host agent's user.)
func SAPID(name string) bool {
	if len(name) != 3 || name == "DAA" || name == "SAP" || name[0] < 'A' || name[0] > 'Z' {
		return false
	}
	for _, c := range name[1:] {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// NoteCPU is the Key of the note about CPUShort. It is about the new VM, not
// about the disks: it can be cured between two copies.
const NoteCPU = "cpu"

// cpuWanted: which CPU models have the level such a message names, as the
// platforms call them; "" when it names none.
func cpuWanted(said string) string {
	for _, l := range []struct{ level, model string }{{"x86-64-v2", "Nehalem"}, {"x86-64-v3", "Haswell"}, {"x86-64-v4", "Skylake-Server"}} {
		if strings.Contains(said, l.level) {
			return "; " + l.level + " needs " + l.model + " or newer"
		}
	}
	return ""
}

// Note is something a person should know of a system before its cutover.
// Key says what it is about, so that it is said once. Running: it concerns
// only a system that runs while it is copied.
type Note struct {
	Key, Text string
	Running   bool
}

// roomWanted: the free room, in MB, below which a Windows system volume is
// named before the cutover: the platform's tools (some hundred MB), drivers
// and a second copy of the registry go there. A first value.
const roomWanted = 1024

// Notes: what was read about the next start of this system.
func (f GuestFacts) Notes() []Note {
	var out []Note
	if f.CPUShort != "" {
		out = append(out, Note{Key: NoteCPU, Text: "this Linux will not start on its new VM: the VM's CPU model is too old for its programs, which say there \"" + f.CPUShort + "\". Before the cutover shut the new VM down on the platform, give it a newer CPU model (HCI: vCPU type" + cpuWanted(f.CPUShort) + ") and press \"Start it from the boot image again\". hcimig looks again after the next copy"})
	}
	for _, d := range f.DeadFilters {
		class, name, ok := strings.Cut(d, ": ")
		if !ok {
			continue
		}
		out = append(out, Note{Key: "filter " + d, Text: "this Windows will probably stop at its next start, here and on its old platform (stop code 0x7B): it is told to start its " + class + " through the driver \"" + name + "\", which is gone or disabled, often left by a backup or security program that was removed. Do not restart the source. Before the cutover repair the source (install that program again and uninstall it properly, or take the name out of UpperFilters and LowerFilters of that device class), copy once more, and try the copy with a test start"})
	}
	if f.FreeMB != nil && *f.FreeMB < roomWanted {
		out = append(out, Note{Key: "room", Text: "the system volume of this Windows has " + strconv.FormatInt(*f.FreeMB, 10) + " MB free. At the cutover drivers and the platform's tools need up to 1 GB there; what does not fit is left out and named. Make room on the source before the cutover"})
	}
	for _, s := range f.Services {
		// Oracle's writer puts the data files into backup mode for a shadow
		// copy, and expects to be called at a restore, which ends it.
		if sid := oracleSID(s); sid != "" {
			out = append(out, Note{Key: "oracle " + sid, Running: true, Text: "this Windows runs the Oracle database " + sid + " with Oracle's own shadow copy writer. A copy made while it runs can arrive with the data files in backup mode: Oracle then mounts the database on the new VM and does not open it (ORA-01113, ORA-10873). For a clean copy stop the service OracleService" + sid + " for the final copy, or shut the source down before it. Otherwise run on the new VM, as SYSDBA: ALTER DATABASE END BACKUP; then ALTER DATABASE OPEN;"})
		}
	}
	if f.VBSMust {
		out = append(out, Note{Key: "vbs", Text: "this Windows will probably stop at the first start of its new VM: it is told not to start without its own hypervisor (Credential Guard and memory integrity use it; the value Mandatory under HKLM\\SYSTEM\\CurrentControlSet\\Control\\DeviceGuard is 1), and that needs nested virtualization, which hcimig does not switch on for the new VM. Before the cutover set that value to 0 on the source, which only lets Windows start without the hypervisor, and copy once more; or switch nested virtualization on for the new VM where the platform offers it, and prove it with a test start"})
	}
	if f.Hibernated {
		out = append(out, Note{Key: "hibernated", Text: "this Windows was hibernated, or shut down with Fast Startup, when its disks were read. The new VM starts it afresh: what was open and not saved is not there. To keep it, start the source, shut it down with \"shutdown /s /t 0\" and copy once more"})
	}
	// Behind a write filter nothing that is written outlasts a restart.
	wf := map[string][2]string{
		"uwf":  {"has the Unified Write Filter on", "uwfmgr filter disable"},
		"ewf":  {"has the Enhanced Write Filter on", "ewfmgr c: -commitanddisable"},
		"fbwf": {"has the File-Based Write Filter, which may be on (fbwfmgr shows it)", "fbwfmgr /disable"},
	}[f.WriteFilter]
	if wf[0] != "" {
		out = append(out, Note{Key: "write filter", Text: "this Windows " + wf[0] + ": at every restart it throws away what was written since the one before. The new VM would set its address and install the platform's tools again at every start, and an agent installed on the source is gone after a restart. Switch the filter off on the source for the move (" + wf[1] + ", then a restart) and copy once more; switch it on again on the new VM when its tools are installed"})
	}
	// Such a Windows compares the machine with the one it was activated on: a
	// maker's copy its maker's BIOS, a boxed copy its hardware. After a while
	// without activation it lets nobody sign in. A volume licence does not ask.
	sold := map[string]string{"OEM": "came with the machine it was bought on (an OEM licence)", "335": "is a boxed copy (a retail licence)"}[f.SoldAs]
	if sold != "" {
		out = append(out, Note{Key: "activation", Text: "this Windows " + sold + " and will probably ask for activation on the new VM, which is other hardware. Where nobody activates it, it lets nobody sign in after some days (3 to 30 have been reported), at the console or by remote desktop. Arrange its licence for the new VM before the cutover: a volume licence does not ask"})
	}
	return out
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
	case "NTDS", "DFSR", "DHCPSERVER", "CERTSVC", "WINS", "MSSQLSERVER", "SQLSERVERAGENT", "CLUSSVC", "MSEXCHANGEIS", "MSEXCHANGETRANSPORT", "MSEXCHANGEFRONTENDTRANSPORT":
		return true
	}
	for _, p := range licencePrograms {
		if matchAny(p.services, u) {
			return true
		}
	}
	return strings.HasPrefix(u, "MSSQL$") || strings.HasPrefix(u, "SQLAGENT$") || strings.HasPrefix(u, "ADAM_") || oracleSID(name) != ""
}

// oracleSID: the database a service "OracleVssWriter<SID>" belongs to, ""
// for any other service.
func oracleSID(service string) string {
	const p = "OracleVssWriter"
	if len(service) > len(p) && strings.EqualFold(service[:len(p)], p) {
		return service[len(p):]
	}
	return ""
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
	{RoleRedis, []string{"redis", "redis-server", "redis@*", "redis-server@*", "redis_*", "valkey", "valkey-server", "valkey@*", "valkey-server@*"}, []string{"redis-server", "valkey-server"}},
	{RoleEtcd, []string{"etcd", "etcd@*"}, []string{"etcd"}},
}

// MatchUnit: is name the pattern, or does it begin with it where the
// pattern ends in *?
func MatchUnit(pattern, name string) bool { return matchName(pattern, name) }

// UnitOfRole: does a unit or init script belong to a role of that kind?
func UnitOfRole(kind, unit string) bool {
	for _, d := range linuxDB {
		for _, p := range d.units {
			if d.kind == kind && matchName(p, unitBase(unit)) {
				return true
			}
		}
	}
	return false
}

// PartnerProc: does the command line of a running process show that a
// database replicates with another machine? PostgreSQL names the process that
// sends its changes to a standby, and the one that receives them, that way
// (with a blank and "process" up to version 10).
func PartnerProc(cmdline string) (kind, why string) {
	switch {
	case strings.HasPrefix(cmdline, "postgres: walsender"), strings.HasPrefix(cmdline, "postgres: wal sender process"), strings.Contains(cmdline, ": walsender "):
		return RolePostgres, "it sends its changes to another server"
	case strings.HasPrefix(cmdline, "postgres: walreceiver"), strings.HasPrefix(cmdline, "postgres: wal receiver process"), strings.Contains(cmdline, ": walreceiver "):
		return RolePostgres, "it receives the changes of another server"
	}
	return "", ""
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
	for _, p := range licencePrograms {
		if matchAny(p.units, b) {
			return true
		}
	}
	return false
}

// InterestingProc: is a Linux process name one Roles reads?
func InterestingProc(name string) bool {
	if LicenceProc(name) {
		return true
	}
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
// Server instances by name, Exchange, DFS Replication, failover cluster or a
// file server, a licence service (one role, whatever the number of programs), then the Linux
// databases, SAP and iSCSI storage.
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
		dc := Role{Kind: RoleDC, Evidence: strings.Join(ev, "; "), State: state[DirectoryService]}
		// Where the directory is a service that can be stopped (or is), its
		// database is closed then, and nothing goes to the other domain
		// controllers. Older ones have it in a program that cannot.
		takes := dc.State == RoleStopped
		for _, s := range f.TakesStop {
			takes = takes || strings.EqualFold(strings.TrimSpace(s), DirectoryService)
		}
		if takes {
			dc.Stop = []string{DirectoryService}
		}
		out = append(out, dc)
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

	// DFS Replication: a file server's. A domain controller has it for its
	// own folder SYSVOL, and is dealt with as what it is.
	if d, ok := has("DFSR"); ok && !HasRole(out, RoleDC) {
		out = append(out, Role{Kind: RoleDFSR, Evidence: "service " + d, Partners: "the members of its replicated folders", Stop: []string{d}, State: state["DFSR"]})
	}

	// Services that hand something out, or number their changes for others.
	for _, g := range []Role{{Kind: RoleDHCP, Name: "DHCPSERVER", Partners: "the machines it gives addresses to"}, {Kind: RoleCA, Name: "CERTSVC", Partners: "those it issues certificates to"}, {Kind: RoleWINS, Name: "WINS", Partners: "its replication partners"}} {
		if v, ok := has(g.Name); ok && state[g.Name] != RoleStopped {
			out = append(out, Role{Kind: g.Kind, Evidence: "service " + v, Partners: g.Partners, Stop: []string{v}, State: state[g.Name]})
		}
	}
	var lds []string
	for u := range svc {
		if strings.HasPrefix(u, "ADAM_") && state[u] != RoleStopped {
			lds = append(lds, u)
		}
	}
	sort.Strings(lds)
	for _, u := range lds {
		out = append(out, Role{Kind: RoleLDS, Name: svc[u][5:], Evidence: "service " + svc[u], Partners: "the other servers of its configuration set", Stop: []string{svc[u]}, State: state[u]})
	}

	if c, ok := has("CLUSSVC"); ok {
		out = append(out, Role{Kind: RoleCluster, Evidence: "service " + c})
	} else if s, ok := has("LANMANSERVER"); ok && f.Shares > 0 && !HasRole(out, RoleDC) {
		// Not on a cluster node: its shares move to another node when their
		// service is stopped. Nor on a domain controller, whose shares serve
		// the directory.
		what := "1 shared folder"
		if f.Shares > 1 {
			what = strconv.Itoa(f.Shares) + " shared folders"
		}
		out = append(out, Role{Kind: RoleFiles, Evidence: what + ", service " + s, Stop: []string{s}, State: state["LANMANSERVER"]})
	}

	var licNames, licFound []string
	for _, p := range licencePrograms {
		n := len(licFound)
		add := func(what string) {
			for _, l := range licFound {
				if l == what {
					return
				}
			}
			licFound = append(licFound, what)
		}
		for _, s := range p.services {
			if v, ok := has(s); ok && state[s] != RoleStopped {
				add("service " + v)
			}
		}
		for _, u := range f.Units {
			if matchAny(p.units, unitBase(u)) {
				add("service " + unitBase(u))
			}
		}
		for _, pr := range f.Procs {
			if matchAny(p.procs, strings.TrimSpace(pr)) {
				add("program " + strings.TrimSpace(pr))
			}
		}
		if len(licFound) > n {
			licNames = append(licNames, p.name)
		}
	}
	if len(licNames) > 0 {
		out = append(out, Role{Kind: RoleLicence, Name: strings.Join(licNames, ", "), Evidence: strings.Join(licFound, ", ")})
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
		partners := f.Partners[d.kind]
		if d.kind == RoleEtcd {
			partners = "the other members of its cluster"
		}
		out = append(out, Role{Kind: d.kind, Evidence: strings.Join(ev, "; "), Stop: units, Partners: partners})
	}

	var sap []string
	for _, id := range f.SAP {
		if SAPID(id) {
			sap = append(sap, id)
		}
	}
	if len(sap) > 0 {
		sort.Strings(sap)
		out = append(out, Role{Kind: RoleSAP, Name: strings.Join(sap, ", "), Evidence: "system id " + strings.Join(sap, ", ")})
	}
	if len(f.ISCSI) > 0 {
		out = append(out, Role{Kind: RoleISCSI, Name: strings.Join(f.ISCSI, ", "), Evidence: "its list of targets to sign in to at every start"})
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
// "stop for the final copy", for a machine with these roles: in the
// order to stop them, each once. Empty when no role has data that a
// stopped service makes safe. (The agent stops a domain controller's directory
// last, wherever it stands here.)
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
// (instance ERP)"). The evidence stands next to it in every such line: it
// names what was found (the service) and does not say the label again.
func RoleLabel(r Role) string {
	switch r.Kind {
	case RoleDC:
		return "domain controller"
	case RoleSQL:
		switch {
		case r.Name == "" || strings.EqualFold(r.Name, "MSSQLSERVER"):
			return "SQL Server (default instance)"
		case strings.HasPrefix(strings.ToUpper(r.Name), "MICROSOFT##"):
			return "Windows Internal Database"
		}
		return "SQL Server (instance " + r.Name + ")"
	case RoleExchange:
		return "Exchange server"
	case RoleCluster:
		return "Windows failover cluster node"
	case RoleLicence:
		return "licence service (" + r.Name + ")"
	case RolePostgres:
		return "PostgreSQL"
	case RoleMySQL:
		return "MySQL / MariaDB"
	case RoleOracle:
		return "Oracle Database"
	case RoleMongo:
		return "MongoDB"
	case RoleRedis:
		return "Redis / Valkey"
	case RoleSAP:
		return "SAP (" + r.Name + ")"
	case RoleISCSI:
		return "iSCSI client (" + r.Name + ")"
	case RoleDFSR:
		return "DFS Replication"
	case RoleDHCP:
		return "DHCP server"
	case RoleCA:
		return "certificate authority"
	case RoleWINS:
		return "WINS server"
	case RoleLDS:
		return "AD LDS (" + r.Name + ")"
	case RoleEtcd:
		return "etcd"
	case RoleFiles:
		return "file server"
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
