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
	"time"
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
	// RoleDatabase: any other database server that recovers by itself after a
	// power cut; Name says which ("Firebird").
	RoleDatabase = "database"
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
	// RoleMirror: DRBD mirrors disks of it to another machine, block by block.
	RoleMirror = "drbd"
	// What these give out, or number for others, after the final copy, the new
	// VM does not know.
	RoleDHCP = "dhcp-server"
	RoleCA   = "certificate-authority"
	RoleWINS = "wins-server"
	RoleLDS  = "ad-lds"
	// RoleFiles: a Windows that shares folders. What its users save there is
	// its work.
	RoleFiles = "file-server"
	// RoleVMHost: it runs virtual machines of its own. Nothing that is done to
	// it for a final copy (services stopped, network shut) holds them.
	RoleVMHost = "vm-host"
)

// DirectoryService is the service of a domain controller's directory.
const DirectoryService = "NTDS"

// RoleLicence: a service that keeps or hands out licences. They are mostly
// bound to the hardware the service runs on, and the new VM has other
// hardware: its owner has to act while the old machine still runs.
const RoleLicence = "licence-service"

// flexNet is the licence manager whose licence file can be read (licence.go).
const flexNet = "FlexNet"

// licencePrograms: the common licence services, by the names they run
// under. The others are known by what they are called (licence.go), and a
// service of FlexNet, which has the name that its owner gave it on Windows, by
// its program.
var licencePrograms = []struct {
	name     string
	services []string // Windows, upper case
	units    []string // Linux, as in databases
	procs    []string
}{
	{"Sentinel", []string{"HASPLMS"}, []string{"hasplmd", "hasplm"}, []string{"hasplmd*", "hasplms"}},
	{flexNet, []string{"LMADMIN"}, []string{"lmadmin", "lmgrd", "flexlm*", "flexnet*"}, []string{"lmadmin", "lmgrd"}},
	{"CodeMeter", []string{"CODEMETER.EXE"}, []string{"codemeter"}, []string{"CodeMeter", "CodeMeterLin"}},
}

// vmPrograms: programs of which each one is a virtual machine that runs. On a
// Windows QEMU is left out: there it is mostly the emulator of a phone.
var vmPrograms = []struct {
	host  string
	os    string // only there ("": anywhere)
	procs []string
}{
	{"Hyper-V", "windows", []string{"vmwp"}},
	{"KVM", "linux", []string{"kvm", "qemu-kvm", "qemu-system-*"}},
	{"VMware", "", []string{"vmware-vmx*"}},
	{"VirtualBox", "", []string{"VBoxHeadless", "VirtualBoxVM"}},
}

// VMHostOf: with what a machine runs virtual machines of its own and how many,
// by the names of all its running programs (without ".exe"), one name for each.
// "", 0: it runs none.
func VMHostOf(os string, procs []string) (host string, n int) {
	for _, v := range vmPrograms {
		c := 0
		for _, p := range procs {
			if (v.os == "" || v.os == os) && matchAny(v.procs, p) {
				c++
			}
		}
		if c > n {
			host, n = v.host, c
		}
	}
	return host, n
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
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
	// Link: what it is to them (LinkFollows and the others), where that asks for
	// another way than such numbers do.
	Link string `json:"link,omitempty"`
	// With: which machines these are, by name or address, as far as it is known. Of
	// an Oracle also without Partners: it asks another one for something, and only
	// its owner knows whether that is a standby.
	With []string `json:"with,omitempty"`
	// OldTables: how many tables of a MySQL or MariaDB in use are MyISAM, which has
	// no log to recover from, and how large they are together.
	OldTables     int   `json:"old_tables,omitempty"`
	OldTablesSize int64 `json:"old_tables_size,omitempty"` // bytes
	// Hosts: what the licence of a FlexNet server is bound to, where its licence
	// file could be read.
	Hosts []LicenceHost `json:"hosts,omitempty"`
	// State: whether the role's own service runs, where the reader could
	// ask (an agent in the running Windows): "running" or "stopped"; ""
	// where it is not known (read off disks, an older agent).
	State string `json:"state,omitempty"`
}

// Role.Link.
const (
	// LinkFollows: it only takes the changes of another server, and asks it for
	// all since its last one.
	LinkFollows = "follows"
	// LinkSubscribes: it takes changes from another server, which does not send
	// again what it once confirmed (PostgreSQL's logical replication).
	LinkSubscribes = "subscribes"
	// LinkNode: one of the equal nodes of a cluster (Galera, a PostgreSQL under
	// Patroni). It takes what it lacks from the others.
	LinkNode = "node"
	// LinkBoth: it sends its changes to another server and takes that one's.
	LinkBoth = "both"
	// LinkOwnDisks: a node of a failover cluster whose nodes share no disks (an
	// availability group): each has its own copy of the data.
	LinkOwnDisks = "own-disks"
)

// deciders: programs that settle between the servers of a PostgreSQL which of them
// is in charge, also when one comes back. No trace of that is in the database itself.
var deciders = []string{"patroni", "pg_autoctl", "stolon-keeper"}

// DeciderOf: the one among the programs that run, "" for none.
func DeciderOf(procs []string) string {
	for _, p := range procs {
		if contains(deciders, p) {
			return p
		}
	}
	return ""
}

// SecondCopy: does another server hold the data of r as well, with nothing that is
// seen here to settle which of the two is in charge? When that one takes over, both
// are written to as soon as this one is back.
func SecondCopy(r Role) bool {
	switch r.Kind {
	case RolePostgres, RoleMySQL, RoleSQL, RoleOracle, RoleMirror:
		return (r.Partners != "" || len(r.With) > 0) && r.Link == "" && r.State != RoleStopped
	}
	return false
}

// Engine is a database program that was found, and the service it belongs to.
type Engine struct {
	Program string `json:"program"`           // "mysqld", on Windows without ".exe"
	Service string `json:"service,omitempty"` // "": none, somebody started it
	Stopped bool   `json:"stopped,omitempty"` // the service is set up and does not run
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
	// USBShares (from the boot image): the shared folders on disks on USB, by the
	// names of these disks there.
	USBShares map[string][]string `json:"usb_shares,omitempty"`
	// Licences (Windows): the services that keep licences, by the service's name
	// (LicenceService). LicenceHosts: Role.Hosts.
	Licences     map[string]string `json:"licences,omitempty"`
	LicenceHosts []LicenceHost     `json:"licence_hosts,omitempty"`
	// NamedMACs: of a system that was not recognised (GuestLook.Platform is empty):
	// the addresses of cards that its settings name.
	NamedMACs []NamedMAC `json:"named_macs,omitempty"`
	// Units (Linux): units and init scripts set to start with the system,
	// only those InterestingUnit names.
	Units []string `json:"units,omitempty"`
	// Procs (a running Linux only): names of running processes.
	Procs []string `json:"procs,omitempty"`
	// VMHost, VMs (a running system only): with what it runs virtual machines of
	// its own, and how many run now (VMHostOf).
	VMHost string `json:"vm_host,omitempty"`
	VMs    int    `json:"vms,omitempty"`
	// Engines: the database programs that run and the services they belong to; on
	// a Windows also the services that would start one.
	Engines []Engine `json:"engines,omitempty"`
	// OldTables, OldTablesSize: as in Role.
	OldTables     int   `json:"old_tables,omitempty"`
	OldTablesSize int64 `json:"old_tables_size,omitempty"` // bytes
	// Oratab (Linux): /etc/oratab names a database.
	Oratab bool `json:"oratab,omitempty"`
	// SAP (Linux): the ids of the SAP systems set up here ("C11"): their
	// folder /usr/sap/<id>/SYS, or on copied disks the user <id>adm.
	SAP []string `json:"sap,omitempty"`
	// ISCSI (read off disks): the iSCSI targets it signs in to by itself at
	// every start. (A running one says more: Machine.ISCSI.)
	ISCSI []string `json:"iscsi,omitempty"`
	// Partners: per kind of database (of a SQL Server: per instance, RoleKey) what
	// shows that it replicates with other machines (PartnerProc, a MongoDB's
	// replica set). Links: the Role.Link that goes with it. With: Role.With.
	Partners map[string]string   `json:"partners,omitempty"`
	Links    map[string]string   `json:"links,omitempty"`
	With     map[string][]string `json:"with,omitempty"`
	// Mirrored (Linux): the machines that DRBD mirrors disks of this one to.
	// MirrorStop: what holds these still (Role.Stop).
	Mirrored   []string `json:"mirrored,omitempty"`
	MirrorStop string   `json:"mirror_stop,omitempty"`
	// StandIns: Machine.StandIns. Scheduled: Machine.Scheduled.
	StandIns  []StandIn  `json:"stand_ins,omitempty"`
	Scheduled *Scheduled `json:"scheduled,omitempty"`
	// Needs: what the system needs of its disks but the one with the system
	// (GuestLook.Needs).
	Needs []Need `json:"needs,omitempty"`
	// Within (Linux, read off disks): what its settings have on its cards; on which one
	// they do not say in a way that tells the VM's cards apart. nil: not known.
	Within *Within `json:"within,omitempty"`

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
	// cannot (the value Mandatory of Control\DeviceGuard; finalize.sh sets it to 0).
	VBSMust bool `json:"vbs_must,omitempty"`
	// LastDisk (Windows): the kind of disk it last ran on, "virtio" or
	// "ide", as far as its registry shows that (Machine.LastDisk).
	LastDisk string `json:"last_disk,omitempty"`
	// SoldAs (Windows before Vista): the second group of its product id,
	// "OEM" for a copy that came with a machine, "335" for a boxed one. Any
	// other number: a volume licence, or not known.
	SoldAs string `json:"sold_as,omitempty"`
	// OEM (Windows since Vista): its product id is that of a copy that a maker sold with
	// a machine.
	OEM bool `json:"oem,omitempty"`
	// KeyKind (Windows since Vista): the kind of its product key (activation.go).
	KeyKind string `json:"key_kind,omitempty"`
	// NoPassword (a Linux): none of its accounts has a password.
	NoPassword bool `json:"no_password,omitempty"`
	// Attached: what hung on it when it last ran (attached.go). Desktop (Windows):
	// Machine.Desktop.
	Attached []Attached `json:"attached,omitempty"`
	Desktop  string     `json:"desktop,omitempty"`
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

// NoteAVMA is the Key of the note about KeyFromHost.
const NoteAVMA = "avma"

// NoPasswordSaid is what is said of a Linux none of whose accounts has a password
// (GuestFacts.NoPassword).
const NoPasswordSaid = "no account of this Linux has a password. If the network of the new VM does not come up, you need one to sign in at its console. Set it on the source before the cutover (passwd root); the final copy brings it along"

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
	Quiet     bool // good to know: nothing goes wrong without it
}

// NoteOEM is the key of the note about a maker's copy of Windows.
const NoteOEM = "oem"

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
		out = append(out, Note{Key: "vbs", Text: "this Windows is told not to start without its own hypervisor, which Credential Guard and memory integrity use. That needs nested virtualization, which hcimig does not switch on for the new VM. So that it starts there, the cutover sets Mandatory under HKLM\\SYSTEM\\CurrentControlSet\\Control\\DeviceGuard to 0 on the new VM: these functions do not run then. Where your rules ask for them, switch nested virtualization on for the new VM before the cutover, if its platform offers it"})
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
	// Later ones run on without it. By Microsoft's terms the licence stays with the machine.
	if f.OEM {
		t := "this Windows was sold with a machine (an OEM licence), and by Microsoft's terms such a licence stays with that machine. It starts on the new VM, and may say that it is not activated. Plan a licence for the new VM"
		if f.ProductType != "" && f.ProductType != "WinNT" {
			t += "; Windows Server licences for the hosts of the destination cover it, too"
		}
		out = append(out, Note{Key: NoteOEM, Quiet: true, Text: t})
	}
	if f.KeyKind == KeyFromHost {
		out = append(out, Note{Key: NoteAVMA, Text: "this Windows is activated by the Hyper-V host that it runs on (AVMA), and the new platform cannot do that. Have a product key of its own at hand, and put it in on the new VM after the cutover (slmgr /ipk)"})
	}
	if f.NoPassword {
		out = append(out, Note{Key: "no password", Quiet: true, Text: NoPasswordSaid})
	}
	return out
}

// GuestLook is what the boot image found on a set of disks (probe-guest).
type GuestLook struct {
	Hostname string      `json:"hostname,omitempty"`
	OS       string      `json:"os,omitempty"`
	Platform string      `json:"platform,omitempty"`
	Facts    *GuestFacts `json:"look,omitempty"`
	// RestartWaitSince: as in Machine, from what is on the disks. Windows
	// Update's own mark is not among it (a running Windows keeps that one in
	// memory only); those of Windows' component store are.
	RestartWaitSince *time.Time `json:"restart_wait_since,omitempty"`
	// Encrypted: no system was recognised and the copied disks hold
	// encrypted volumes ("/dev/sdb: BitLocker, partition 3"; ProbeEncrypted):
	// the system could not be read, so nothing is known of its roles.
	Encrypted string `json:"encrypted,omitempty"`
	// Needs: what the system needs of its other disks (newdisk.go), for the side that
	// looked. Needed: what of it is on disks that the new VM was to get new and empty.
	Needs  []Need     `json:"-"`
	Needed []DiskNeed `json:"needed,omitempty"`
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

// databases: how a database server shows itself.
var databases = []struct {
	kind  string
	name  string   // of a RoleDatabase
	units []string // Linux: unit names (without .service) or their prefix when ending in *
	procs []string // Linux: names of its processes
	win   []string // Windows: its programs, in lower case and without ".exe"
}{
	{RolePostgres, "", []string{"postgresql", "postgresql-*", "postgresql@*", "postgres"}, []string{"postgres", "postmaster"}, []string{"postgres", "pg_ctl"}},
	{RoleMySQL, "", []string{"mysql", "mysqld", "mariadb", "mysql@*", "mariadb@*"}, []string{"mysqld", "mariadbd"}, []string{"mysqld", "mysqld-*", "mariadbd"}},
	{RoleMongo, "", []string{"mongod", "mongodb"}, []string{"mongod"}, []string{"mongod"}},
	{RoleOracle, "", []string{"oracle*", "dbora"}, []string{"ora_pmon_*"}, []string{"oracle"}},
	{RoleRedis, "", []string{"redis", "redis-server", "redis@*", "redis-server@*", "redis_*", "valkey", "valkey-server", "valkey@*", "valkey-server@*"}, []string{"redis-server", "valkey-server"}, []string{"redis-server", "memurai"}},
	{RoleEtcd, "", []string{"etcd", "etcd@*"}, []string{"etcd"}, nil},
	{RoleDatabase, "Firebird", []string{"firebird*"}, []string{"firebird", "fbserver", "fb_smp_server", "fbguard"}, []string{"fbguard", "firebird", "fbserver", "fb_inet_server"}},
	{RoleDatabase, "SQL Anywhere", nil, []string{"dbsrv*"}, []string{"dbsrv*"}},
	{RoleDatabase, "Db2", nil, []string{"db2sysc"}, []string{"db2syscs"}},
	{RoleDatabase, "Actian Zen (Pervasive PSQL)", nil, nil, []string{"ntdbsmgr*", "w3dbsmgr", "zenengnsvc"}},
	{RoleDatabase, "Informix", nil, []string{"oninit"}, []string{"oninit"}},
}

// EngineOf: the database server that a program of Windows belongs to, as RoleKey
// names its role; "" for any other program.
func EngineOf(program string) string {
	for _, d := range databases {
		if matchAny(d.win, strings.ToLower(program)) {
			return RoleKey(Role{Kind: d.kind, Name: d.name})
		}
	}
	return ""
}

// DatabaseProc: a process of Linux with this name belongs to a database server.
func DatabaseProc(name string) bool {
	for _, d := range databases {
		if matchAny(d.procs, name) {
			return true
		}
	}
	return false
}

// ImageProgram: the program that a Windows service starts, without its folder and
// ".exe", from its ImagePath: with or without quotes, with blanks in the folders,
// with arguments behind it.
func ImageProgram(image string) string {
	low := strings.ToLower(image)
	i := strings.Index(low, ".exe")
	if i < 0 {
		return ""
	}
	p := image[:i]
	return p[strings.LastIndexAny(p, `\/"`)+1:]
}

// MatchUnit: is name the pattern, or does it begin with it where the
// pattern ends in *?
func MatchUnit(pattern, name string) bool { return matchName(pattern, name) }

// UnitOfRole: does a unit or init script belong to a role of that kind?
func UnitOfRole(kind, unit string) bool {
	for _, d := range databases {
		for _, p := range d.units {
			if d.kind == kind && matchName(p, unitBase(unit)) {
				return true
			}
		}
	}
	return false
}

// SenderTo: the machine that a PostgreSQL process sends changes to, from its command
// line ("postgres: walsender repl 192.0.2.12(51234) streaming 0/3000060"); "" for one
// on this machine.
func SenderTo(cmdline string) string {
	for _, w := range strings.Fields(cmdline) {
		if i := strings.IndexByte(w, '('); i > 0 && strings.HasSuffix(w, ")") {
			if a := PlainAddr(w[:i]); a != "" {
				return a
			}
		}
	}
	return ""
}

// OraclePartner: the same for the name of an Oracle's process. "ora_mrp0_<SID>" brings
// the changes of another server into a standby; those named "ora_nsa1_<SID>",
// "ora_nss2_<SID>" and, before version 12, "ora_lns1_<SID>" send them there.
func OraclePartner(proc string) (link, why string) {
	for _, p := range []string{"ora_nsa", "ora_nss", "ora_lns"} {
		if strings.HasPrefix(proc, p) {
			return "", "it sends its changes to another server"
		}
	}
	if strings.HasPrefix(proc, "ora_mrp") {
		return LinkFollows, "it receives the changes of another server"
	}
	return "", ""
}

// PartnerProc: does the command line of a running PostgreSQL process show that it
// replicates with another machine ("": no)? It names the process that sends its
// changes to a standby, the one that receives them, and the one that works for a
// subscription, that way (with a blank and "process" up to version 10).
func PartnerProc(cmdline string) (link, why string) {
	switch {
	case strings.HasPrefix(cmdline, "postgres: walsender"), strings.HasPrefix(cmdline, "postgres: wal sender process"), strings.Contains(cmdline, ": walsender "):
		return "", "it sends its changes to another server"
	case strings.HasPrefix(cmdline, "postgres: walreceiver"), strings.HasPrefix(cmdline, "postgres: wal receiver process"), strings.Contains(cmdline, ": walreceiver "):
		return LinkFollows, "it receives the changes of another server"
	case strings.HasPrefix(cmdline, "postgres: ") && strings.Contains(cmdline, "logical replication") && strings.Contains(cmdline, "worker for subscription"):
		return LinkSubscribes, "it has a subscription to another server"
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

// hasUnit: is it among them, with or without ".service"?
func hasUnit(units []string, u string) bool {
	for _, x := range units {
		if unitBase(x) == unitBase(u) {
			return true
		}
	}
	return false
}

// InterestingUnit: is a Linux unit or init script name one Roles reads?
func InterestingUnit(name string) bool {
	b := unitBase(name)
	for _, d := range databases {
		for _, p := range d.units {
			if matchName(p, b) {
				return true
			}
		}
	}
	return LicenceUnit(b) != ""
}

// InterestingProc: is a Linux process name one Roles reads?
func InterestingProc(name string) bool {
	if LicenceProc(name) {
		return true
	}
	for _, d := range databases {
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
// databases, mirrored disks, SAP and iSCSI storage.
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
		r.Partners, r.With = f.Partners[RoleKey(r)], f.With[RoleKey(r)]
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
		r := Role{Kind: RoleCluster, Evidence: "service " + c}
		for _, s := range f.StandIns {
			if s.Kind == StandCluster && !s.Disks {
				r.Link = LinkOwnDisks
			}
		}
		out = append(out, r)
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

	// Licence services: one role, whatever the number of programs, and one more for
	// each of which it is known what its licence is bound to: FlexNet by its licence file,
	// and a Windows that activates others.
	var licNames []string
	found := map[string][]string{}
	add := func(name, what string) {
		if name == "" {
			return
		}
		if !contains(licNames, name) {
			licNames = append(licNames, name)
		}
		if !contains(found[name], what) {
			found[name] = append(found[name], what)
		}
	}
	for _, p := range licencePrograms {
		for _, s := range p.services {
			if v, ok := has(s); ok && state[s] != RoleStopped {
				add(p.name, "service "+v)
			}
		}
		for _, s := range sortedKeys(f.Licences) {
			// The program of a product that is stopped hands out nothing. Others start
			// when somebody needs them, and are stopped most of the time.
			if f.Licences[s] == p.name && state[strings.ToUpper(s)] != RoleStopped {
				add(p.name, "service "+cleanName(s))
			}
		}
		for _, u := range f.Units {
			if LicenceUnit(u) == p.name {
				add(p.name, "service "+unitBase(u))
			}
		}
		for _, pr := range f.Procs {
			if matchAny(p.procs, strings.TrimSpace(pr)) {
				add(p.name, "program "+strings.TrimSpace(pr))
			}
		}
	}
	for _, s := range sortedKeys(f.Licences) {
		if n := f.Licences[s]; !licenceProduct(n) {
			add(n, "service "+cleanName(s))
		}
	}
	for _, u := range f.Units {
		if n := LicenceUnit(u); !licenceProduct(n) {
			add(n, "service "+n)
		}
	}
	var rest, restFound []string
	for _, n := range licNames {
		if n == flexNet && len(f.LicenceHosts) > 0 {
			out = append(out, Role{Kind: RoleLicence, Name: n, Evidence: strings.Join(found[n], ", "), Hosts: f.LicenceHosts})
			continue
		}
		if n == LicenceKMS {
			out = append(out, Role{Kind: RoleLicence, Name: n, Evidence: strings.Join(found[n], ", "), Hosts: []LicenceHost{{Kind: LicenceActivation}}})
			continue
		}
		rest, restFound = append(rest, n), append(restFound, found[n]...)
	}
	if len(rest) > 0 {
		out = append(out, Role{Kind: RoleLicence, Name: strings.Join(rest, ", "), Evidence: strings.Join(restFound, ", ")})
	}

	// Databases: a unit that starts with the system, or (a running system) the
	// program itself, with the service it belongs to.
	for _, d := range databases {
		var units, procs, ev []string
		once := func(l *[]string, s string) {
			if !contains(*l, s) {
				*l = append(*l, s)
			}
		}
		for _, u := range f.Units {
			if matchAny(d.units, unitBase(u)) {
				once(&units, strings.TrimSpace(u))
			}
		}
		for _, pr := range f.Procs {
			if pr = strings.TrimSpace(pr); matchAny(d.procs, pr) {
				once(&procs, pr)
			}
		}
		sort.Strings(units)
		sort.Strings(procs)
		if len(units) > 0 {
			ev = append(ev, "starts with the system: "+strings.Join(units, ", "))
		}
		if len(procs) > 0 {
			ev = append(ev, "running: "+strings.Join(procs, ", "))
		}
		if d.kind == RoleOracle && f.Oratab {
			ev = append(ev, "/etc/oratab names a database")
		}
		stop, state := units, ""
		for _, e := range f.Engines {
			if contains(procs, e.Program) { // a Linux; the unit may have a name of its owner's
				if e.Service != "" && !hasUnit(stop, e.Service) {
					stop = append(stop, e.Service)
					if unitBase(e.Service) == "docker" {
						once(&ev, "in a container of docker.service")
					}
				}
				continue
			}
			if !matchAny(d.win, strings.ToLower(e.Program)) {
				continue
			}
			if !e.Stopped {
				state = RoleRunning
			} else if state == "" {
				state = RoleStopped
			}
			if e.Service == "" {
				once(&ev, "program "+e.Program+", in no service")
				continue
			}
			once(&ev, "service "+e.Service+", program "+e.Program)
			if !strings.ContainsAny(e.Service, ",;") { // such a name cannot be given to be stopped
				once(&stop, e.Service)
			}
		}
		if len(ev) == 0 {
			continue
		}
		r := Role{Kind: d.kind, Name: d.name, Evidence: strings.Join(ev, "; "), Stop: stop, Partners: f.Partners[d.kind], Link: f.Links[d.kind], With: f.With[d.kind], State: state}
		switch d.kind {
		case RoleEtcd:
			r.Partners = "the other members of its cluster"
		case RoleMySQL:
			r.OldTables, r.OldTablesSize = f.OldTables, f.OldTablesSize
		}
		out = append(out, r)
	}

	if len(f.Mirrored) > 0 {
		r := Role{Kind: RoleMirror, Evidence: "/etc/drbd.d", Partners: strings.Join(f.Mirrored, ", "), With: f.Mirrored}
		if f.MirrorStop != "" {
			r.Stop = []string{f.MirrorStop}
		}
		out = append(out, r)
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
	if f.VMs > 0 {
		run := "1 virtual machine runs on it now"
		if f.VMs > 1 {
			run = strconv.Itoa(f.VMs) + " virtual machines run on it now"
		}
		out = append(out, Role{Kind: RoleVMHost, Name: f.VMHost, Evidence: run})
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
	case RoleDatabase:
		return r.Name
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
	case RoleMirror:
		return "DRBD"
	case RoleFiles:
		return "file server"
	case RoleVMHost:
		return r.Name + " host"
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
