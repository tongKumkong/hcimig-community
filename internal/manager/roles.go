package manager

// What a machine is used for, where that decides how it may be migrated
// (inventory/roles.go): a domain controller, SQL Server, Exchange, a
// failover cluster node, the common Linux databases, SAP, a licence service,
// what gives out addresses or certificates. What is on no list is named
// without advice (programs.go).
//
// Where the manager learns it:
//   - from the source itself, when hcimig runs in it (an agent) or reads
//     its disks with the system off (the boot image on a powered-off
//     source): Machine.Roles, with every report of the source;
//   - from the copied disks, for a source that is read through its
//     platform (nothing runs in it): the boot image in the new VM looks at
//     them after a copy, read only, when the manager asks (lookWanted),
//     and says what it found in its status. Known after the first copy,
//     long before the cutover. The same look says of every Windows what may
//     keep it from its next start (lookNotes).
//
// What is done with it:
//   - a line per role in the machine's check before starting, and in the
//     Cut over dialog (cutover-check);
//   - a domain controller is cut over only when its source is shut down or
//     off the network before the final copy, or on a person's recorded
//     word (accept-role); a test start of one is refused unless the person
//     says the test network is isolated (dcHold, dcTestHold);
//   - SQL Server, Exchange, Linux databases: the advice to stop them for
//     the final copy, with the service names (inventory.StopSuggestions);
//   - the roles are in the migration report and its CSV.
//
// Nothing here changes a source: service keys, unit links and process
// names are read.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// GuestRoles is what a job knows of its machine's roles.
type GuestRoles struct {
	// At: when they were last read. From: "source" (hcimig in the running
	// system), "source-disks" (the boot image on the powered-off source),
	// "copied-disks" (the boot image in the new VM, after a copy).
	At    time.Time        `json:"at"`
	From  string           `json:"from"`
	Roles []inventory.Role `json:"roles"`
	// Rules: the version of the role rules that judged them (roleRules;
	// 0: a release before the version was kept).
	Rules int `json:"rules,omitempty"`
}

// roleRules is the version of the rules that say a machine's roles
// (inventory.GuestFacts.Roles and what the boot image's look collects).
// Raise it whenever those rules change: a look at the copied disks judged
// by an older version is taken again at the next copy, instead of standing
// for a day (the lab, 2026-12-11: a domain controller wrongly found by
// release 140 stayed on the job, its cutover refused, after the fix).
//
//	1  up to release 140 (recorded without a version)
//	2  release 141: a service key counts only with its own Start value; a
//	   known ProductType other than LanmanNT is never a domain controller
//	3  licence services, Redis and Valkey, SAP, iSCSI storage, DFS Replication,
//	   etcd, DHCP, certificate authority, WINS, AD LDS
const roleRules = 3

// RoleAck is a person's word to go on although a role asks for another way.
type RoleAck struct {
	Kind string    `json:"kind"`
	At   time.Time `json:"at"`
}

// lookEvery: how old the last look at the copied disks may be before a
// copy asks for another (a role can be added to a machine while its
// migration is being prepared). A first value.
var lookEvery = 24 * time.Hour

// rolesOf: the roles of j's machine as last learned (nil: none found, or
// not looked at yet).
func rolesOf(j *Job) []inventory.Role {
	if j == nil || j.GuestRoles == nil {
		return nil
	}
	return j.GuestRoles.Roles
}

// lookWanted: should this copy ask the new VM to look at the copied disks
// afterwards? For a source nothing of hcimig runs in, and for a Windows with
// an agent: that one says its roles itself, but not what will keep it from
// its next start (lookNotes). A Linux with an agent, or read from the boot
// image, says all itself but whether its programs run on the new VM's CPU:
// only a CPU below x86-64-v3, the most a distribution asks for, is a reason to
// look. Never on the way to a cutover (the final copy follows at once), and not
// again while the last look is recent, except for what a person cures on the
// new VM itself. m.mu held.
func (m *Manager) lookWanted(j *Job, src *Node, final bool) bool {
	if final || j.ThenCutover || j.cutoverNow || src == nil || src.Machine == nil {
		return false
	}
	if contains(j.LookSaid, inventory.NoteCPU) {
		return true
	}
	p, old := src.Machine.Platform, j.LookedAt == nil || time.Since(*j.LookedAt) > lookEvery
	if p == "linux" {
		n := m.Nodes[j.Receiver]
		return old && n != nil && n.Hardware != nil && n.Hardware.CPULevel > 0 && n.Hardware.CPULevel < 3
	}
	if src.Machine.BootImage {
		return false
	}
	if !platform.IsAgentless(p) && p != "image" {
		return p == "windows" && old
	}
	// LookedAt nil with roles known: a release before the notes looked.
	return j.GuestRoles == nil || j.LookedAt == nil || time.Since(j.GuestRoles.At) > lookEvery || lookOutdated(j)
}

// lookOutdated: the roles on record were judged on copied disks by older
// role rules.
func lookOutdated(j *Job) bool {
	g := j.GuestRoles
	return g != nil && g.From == "copied-disks" && g.Rules < roleRules
}

// rolesFromSource takes the roles a source reports of itself (an agent in
// it, or the boot image on it while it is off). quiet: the lines were
// written already (job creation: Preflight has them). m.mu held.
func (m *Manager) rolesFromSource(j *Job, src *Node, quiet bool) {
	if j == nil || src == nil || src.Machine == nil || j.State == "done" {
		return
	}
	mc := src.Machine
	if platform.IsAgentless(mc.Platform) || mc.Platform == "image" {
		return // nothing runs in it: the copied disks say (lookStatus)
	}
	if len(mc.Roles) == 0 && j.GuestRoles == nil {
		return
	}
	from := "source"
	if mc.BootImage {
		from = "source-disks"
	}
	m.setRoles(j, mc.Roles, from, time.Now().UTC(), quiet, mc)
}

// lookStatus takes what a new VM's look at its copied disks found, from
// the status it reports. m.mu held.
func (m *Manager) lookStatus(n *Node) {
	// Every report of every new VM comes through here: the time of the
	// look is read off the bytes, and the status is taken apart only when
	// that time is one this job has not seen.
	const key = `"guest_at":"`
	if n == nil || n.TestOf != "" {
		return // a test copy's disks are not looked at
	}
	i := bytes.Index(n.Status, []byte(key))
	if i < 0 {
		return
	}
	rest := n.Status[i+len(key):]
	k := bytes.IndexByte(rest, '"')
	if k <= 0 || k > 40 {
		return
	}
	j := m.Jobs[n.JobID]
	if j == nil || j.Receiver != n.ID || j.State == "done" || j.lookSeen == string(rest[:k]) {
		return
	}
	j.lookSeen = string(rest[:k])
	var st transfer.Status
	if json.Unmarshal(n.Status, &st) != nil || st.GuestAt == nil || st.Guest == nil {
		return
	}
	if j.LookedAt == nil || st.GuestAt.After(*j.LookedAt) {
		at := st.GuestAt.UTC()
		j.LookedAt = &at
		m.lookNotes(j, st.Guest)
		m.save()
	}
	src := m.Nodes[j.SourceNode]
	if src != nil && src.Machine != nil && !platform.IsAgentless(src.Machine.Platform) && src.Machine.Platform != "image" {
		return // the source says itself
	}
	if j.GuestRoles != nil && !st.GuestAt.After(j.GuestRoles.At) {
		return
	}
	m.osFromLook(j, src, st.Guest)
	var roles []inventory.Role
	if st.Guest.Facts != nil {
		f := *st.Guest.Facts
		f.Procs = nil // nothing runs on copied disks
		roles = f.Roles()
	}
	var mc *inventory.Machine
	if src != nil {
		mc = src.Machine
	}
	first := j.GuestRoles == nil
	if !first && st.Guest.Platform == "" && len(j.GuestRoles.Roles) > 0 {
		// This look recognised no system at all (a volume that could not
		// be mounted this time): it says nothing, and what an earlier look
		// found stands. A domain controller is not forgotten this way.
		m.jt(j).Event(trace.Info, "guest.roles", "the copied disks were looked at again and no system was recognised on them this time: what was found before stands", trace.F{"from": "copied-disks"})
		return
	}
	m.setRoles(j, roles, "copied-disks", st.GuestAt.UTC(), false, mc)
	if st.Guest.Platform != "" {
		j.RolesBlind, j.NoSystem = "", false // the system was read this time
	}
	if first && len(roles) == 0 {
		// Looked at, nothing found: one quiet line in the record, which
		// says so when no system could be read at all.
		msg := "the copied disks were looked at: no domain controller, SQL Server, Exchange, failover cluster or database server was found on them"
		if enc := blindBy(st.Guest, mc); enc != "" {
			// The system is on an encrypted volume: nothing was found
			// because nothing could be read (the lab, 2026-12-11: a domain
			// controller under BitLocker was recorded as nothing found).
			j.RolesBlind = enc
			m.jt(j).Event(trace.Warn, "guest.roles", rolesBlindLine(enc, m.rolesBlindMatters(j)), trace.F{"from": "copied-disks", "encrypted": enc})
			m.save()
			return
		}
		if st.Guest.Platform == "" {
			msg = "the copied disks were looked at: no Linux or Windows system was recognised on them (a system hcimig does not know), so nothing can be said of what the machine is used for"
			j.NoSystem = true
			if mc == nil || notAdaptableOS(mc) == "" { // else it was said when the machine was set up
				l, os := "", ""
				if mc != nil {
					os = mc.OS
				}
				l = "preflight: " + unseenSystemText(os)
				m.logEvent(j, l, trace.Event{Level: trace.Warn, Step: "preflight", Msg: l, F: trace.F{"no_system": true, "from": "copied-disks"}})
			}
		}
		m.jt(j).Event(trace.Info, "guest.roles", msg, trace.F{"from": "copied-disks"})
	}
	m.save()
}

// lookNotes says what the look found that a person should know of a system
// before its cutover: each thing once, as a line of the check before
// starting, and once in the record when it is gone. m.mu held.
func (m *Manager) lookNotes(j *Job, g *inventory.GuestLook) {
	if g.Platform == "" {
		return // no system was recognised this time: nothing is known
	}
	var notes []inventory.Note
	if g.Facts != nil {
		notes = g.Facts.Notes()
	}
	had, now := map[string]bool{}, map[string]bool{}
	for _, k := range j.LookSaid {
		had[k] = true
	}
	old := j.LookSaid
	j.LookSaid = nil
	for _, n := range notes {
		if strings.HasPrefix(n.Key, "oracle ") && j.Shadow != nil && len(j.Shadow.LeftOut) > 0 {
			continue // the agent keeps Oracle's writer out of its copies
		}
		now[n.Key] = true
		j.LookSaid = append(j.LookSaid, n.Key)
		if l := cpuShort(j, m.Nodes[j.Receiver]); n.Key == inventory.NoteCPU && l != "" && logHolds(j, "preflight: "+l) {
			continue // said when the new VM reported in (bind)
		}
		if !had[n.Key] {
			m.logEvent(j, "preflight: "+n.Text, trace.Event{Level: trace.Warn, Step: "preflight", Msg: "preflight: " + n.Text, F: trace.F{"from": "copied-disks", "about": n.Key}})
		}
	}
	for _, k := range old {
		if !now[k] {
			m.jt(j).Event(trace.Info, "guest.look", "said before and no longer so on the copied disks: "+k, trace.F{"about": k})
		}
	}
}

// blindBy: what is encrypted when a look at the copied disks recognised no
// system ("" = it is not that): the look's own word, else what the
// source's inventory names (a receiver older than that word).
func blindBy(g *inventory.GuestLook, mc *inventory.Machine) string {
	if g == nil || g.Platform != "" {
		return ""
	}
	if g.Encrypted != "" {
		return g.Encrypted
	}
	if mc == nil {
		return ""
	}
	var out []string
	for _, d := range mc.Disks {
		if d.Encrypted != "" {
			out = append(out, d.Name+" ("+d.Encrypted+")")
		}
	}
	return strings.Join(out, "; ")
}

// rolesBlindMatters: would a rule for such machines have changed the
// cutover of j as it is set up? The rule that does is the domain
// controller's: its source is shut down or taken off the network before
// the final copy. Not when that is so already. m.mu held.
func (m *Manager) rolesBlindMatters(j *Job) bool {
	ok, _ := dcSafe(j, m.Nodes[j.SourceNode])
	return !ok
}

// rolesBlindLine: the record's line when the copied system could not be
// looked at because it is encrypted. matters: a rule could have changed
// the cutover as it is set up (rolesBlindMatters).
func rolesBlindLine(enc string, matters bool) string {
	l := "the system volume is encrypted (" + enc + "), so hcimig could not see what this machine runs (a domain controller, a database, a cluster node) and has no advice for it"
	if matters {
		l += ". If it is a domain controller, choose at the cutover that its source is shut down or taken off the network: hcimig then does it before the final copy"
	}
	return l
}

// setRoles records the roles and says each new one once, as a line of the
// machine's check before starting. m.mu held.
func (m *Manager) setRoles(j *Job, roles []inventory.Role, from string, at time.Time, quiet bool, mc *inventory.Machine) {
	if len(roles) > 16 {
		roles = roles[:16]
	}
	had := map[string]bool{}
	for _, k := range j.RolesSaid {
		had[k] = true
	}
	var gone []string
	if old := j.GuestRoles; old != nil {
		for _, r := range old.Roles {
			if !inventory.HasRole(roles, r.Kind) {
				gone = append(gone, inventory.RoleLabel(r))
			}
		}
		if len(gone) > 0 && !quiet {
			// Said, so that nobody wonders where the role went (a rule that
			// was wrong before, or a role taken off the machine).
			why := "a look by the current rules no longer finds it"
			if old.From == "copied-disks" && old.Rules < roleRules {
				why = "it was judged by the rules of an older release, and the look by the current rules does not find it"
			}
			m.jt(j).Event(trace.Info, "guest.roles", "this machine is no longer taken for: "+strings.Join(gone, ", ")+" ("+why+"; "+roleFromWords(from)+")", trace.F{"from": from, "gone": gone})
			j.addLog("guest.roles: no longer taken for " + strings.Join(gone, ", ") + " (" + why + ")")
			// Said again should it come back.
			keep := j.RolesSaid[:0:0]
			for _, k := range j.RolesSaid {
				drop := false
				for _, r := range old.Roles {
					if !inventory.HasRole(roles, r.Kind) && inventory.RoleKey(r) == k {
						drop = true
					}
				}
				if !drop {
					keep = append(keep, k)
				}
			}
			j.RolesSaid = keep
		}
	}
	j.GuestRoles = &GuestRoles{At: at, From: from, Roles: append([]inventory.Role{}, roles...), Rules: roleRules}
	var fresh []inventory.Role
	for _, r := range roles {
		if k := inventory.RoleKey(r); !had[k] {
			had[k] = true
			j.RolesSaid = append(j.RolesSaid, k)
			fresh = append(fresh, r)
		}
	}
	if quiet {
		return
	}
	for _, l := range roleLinesOf(j, fresh, mc) {
		m.logEvent(j, "preflight: "+l, trace.Event{Level: trace.Warn, Step: "preflight", Msg: "preflight: " + l, F: trace.F{"role": true, "from": from}})
	}
	if len(fresh) > 0 {
		var names []string
		for _, r := range fresh {
			names = append(names, inventory.RoleLabel(r))
		}
		m.jt(j).Event(trace.Info, "guest.roles", "this machine is: "+strings.Join(names, ", ")+" ("+roleFromWords(from)+")", trace.F{"from": from, "roles": roles})
	}
	if j.RoleAck != nil && !inventory.HasRole(roles, j.RoleAck.Kind) {
		j.RoleAck = nil // the role the word was about is gone
	}
}

func roleFromWords(from string) string {
	switch from {
	case "source":
		return "read on the running source: its services and what it calls itself; nothing was changed"
	case "source-disks":
		return "read on the disks of the powered-off source; nothing was changed"
	}
	return "read on the copied disks in the new VM; nothing was changed"
}

// roleLines: one line per role for the check before starting, in plain
// words: what it means for this migration and what to do. mc: the machine
// (nil when not known).
func roleLines(roles []inventory.Role, mc *inventory.Machine) []string {
	return roleLinesOf(nil, roles, mc)
}

// roleLinesOf: roleLines for a job (nil: none yet), whose setting
// shadow_set and last copy's shadow copy set decide what is said of a
// Windows agent's databases.
func roleLinesOf(j *Job, roles []inventory.Role, mc *inventory.Machine) []string {
	var out []string
	for _, r := range roles {
		if l := roleLineOf(j, r, mc); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func roleLine(r inventory.Role, mc *inventory.Machine) string { return roleLineOf(nil, r, mc) }

// roleWriters: the names of the VSS writers that close a role's databases
// in a Windows agent's shadow copy set.
func roleWriters(r inventory.Role) []string {
	switch r.Kind {
	case inventory.RoleSQL:
		// Windows Internal Database has a writer of its own (vssadmin list
		// writers: "WIDWriter"); until release 142 its line named the SQL
		// Server writer.
		if strings.HasPrefix(strings.ToUpper(r.Name), "MICROSOFT##") {
			return []string{"WIDWriter"}
		}
		return []string{"SqlServerWriter"}
	case inventory.RoleExchange:
		return []string{"Microsoft Exchange Writer"}
	}
	return nil
}

// roleCover says what a Windows agent's shadow copy set does for a role's
// databases: covered when the copies are read with the applications'
// writers and (once a copy has said) the role's writer took part. words: the
// sentence for the role's line ("" for a source that is not a Windows
// machine read by its own agent: nothing to say).
func roleCover(j *Job, r inventory.Role, mc *inventory.Machine) (covered bool, words string) {
	ws := roleWriters(r)
	if mc == nil || mc.Platform != "windows" || mc.BootImage || len(ws) == 0 {
		return false, ""
	}
	// Only what the server has open: a database closed while idle (SQL
	// Server Express opens its databases only while they are used, auto
	// close) is in no writer's part, and on the copy as it is on disk,
	// closed.
	if directoryDown(j) {
		if len(notNamed(j, r)) == 0 {
			return false, "stopped for the final copy, as chosen, so its databases are closed when they are read"
		}
		return false, "not among the services to stop for the final copy (" + strings.Join(notNamed(j, r), ", ") + "), and it has to be: " + noSetWords(j) + ". The databases it has open then arrive as after a power cut, and one with files on two volumes may not fit together"
	}
	if j != nil && j.Params["shadow_set"] == "off" {
		return false, "the shadow copy set is switched off for this machine (shadow_set=off): each copy reads its volumes one after the other, without the applications' writers, so the databases it has open arrive as after a power cut"
	}
	var sn *ShadowNote
	if j != nil {
		sn = j.Shadow
	}
	if sn == nil {
		return true, "each copy reads one shadow copy set of this machine, for which its writer (" + strings.Join(ws, ", ") + ") closes the databases it has open, as for a backup; the log of each copy says whether it took part"
	}
	in := func(list []string) bool {
		for _, s := range list {
			for _, w := range ws {
				if s == w || strings.HasPrefix(s, w+" ") {
					return true
				}
			}
		}
		return false
	}
	if sn.Mode == "writers" && in(sn.Writers) {
		return true, "in the last copy its writer (" + strings.Join(ws, ", ") + ") took part in the shadow copy set and closed the databases it has open, as for a backup"
	}
	why := "the last copy was read without the applications' writers"
	switch {
	case sn.Mode == "writers" && in(sn.Failed):
		why = "in the last copy its writer (" + strings.Join(ws, ", ") + ") did not do its part"
	case sn.Mode == "writers":
		why = "in the last copy its writer (" + strings.Join(ws, ", ") + ") did not take part, because it was not running"
	}
	return false, why + ", so the databases it has open are on that copy as after a power cut"
}

func roleLineOf(j *Job, r inventory.Role, mc *inventory.Machine) string {
	what := inventory.RoleLabel(r)
	stop := strings.Join(r.Stop, ", ")
	switch r.Kind {
	case inventory.RoleDC:
		return "this machine is a domain controller (" + r.Evidence + "). Its copy must never run beside the original, nor with an older state than the other domain controllers have seen: that damages the directory (USN rollback), and it shows only days later. " +
			"hcimig cuts it over when its source is shut down or taken off the network before the final copy, when an agent inside it stops its directory service for the final copy, or when a person confirms the risk. " +
			"The usual way is another one: build a new domain controller on the destination, let it replicate, move the roles to it and retire this one. " + roleGuide
	case inventory.RoleSQL, inventory.RoleExchange:
		var l string
		switch r.State {
		case inventory.RoleRunning:
			l = "this machine runs " + what + " (" + r.Evidence + ")"
		case inventory.RoleStopped:
			l = "this machine has " + what + " set up, not running now (" + r.Evidence + "). While it stays stopped, nothing writes to its databases. The rest is for the case that it is started before the final copy"
		default:
			l = "this machine has " + what + " (" + r.Evidence + ")"
		}
		if covered, words := roleCover(j, r, mc); words != "" && directoryDown(j) {
			l += ". " + upperFirst(words) + ". "
		} else if covered {
			l += ". " + upperFirst(words) + ". What the server takes in after the final copy is not on the new VM. "
		} else if words != "" {
			l += ". " + upperFirst(words) + ". The server repairs that at its first start. What it takes in after the final copy is not on the new VM. "
		} else {
			l += ". Its databases are written while a copy reads them, so they arrive as after a power cut. The server repairs that at its first start. What it takes in after the final copy is not on the new VM. "
		}
		l += cleanCopyWays(stop, mc)
		return l + ". " + roleGuide
	case inventory.RoleDHCP, inventory.RoleCA, inventory.RoleWINS, inventory.RoleLDS:
		harm := partnersWords(r)
		switch r.Kind {
		case inventory.RoleDHCP:
			harm = "The new VM does not know the addresses that the source gives out after the final copy, and gives them to other machines as well."
		case inventory.RoleCA:
			harm = "The certificates that the source issues after the final copy are not in the new VM's database, so they cannot be revoked there like the others."
		}
		return "this machine has the role " + what + " (" + r.Evidence + "). " + harm + " To avoid that, " + stopWays(stop, mc) + ". Do not start the source again once the new VM runs"
	case inventory.RoleDFSR:
		return "this machine has " + what + " (" + r.Evidence + "). " + partnersWords(r) + " Files made on the new VM would look fine there and never reach the others. To avoid that, " + stopWays(stop, mc) + ". Do not start the source again once the new VM runs. " + roleGuide
	case inventory.RoleEtcd:
		ways := stopWays(stop, mc)
		if stop == "" { // in a container: no service of the system
			ways = "stop its container for the final copy (under Kubernetes: move its manifest away), or have the source shut down before the final copy where its platform can"
		}
		return "this machine runs " + what + " (" + r.Evidence + "). " + partnersWords(r) + " It then breaks what the cluster has agreed on. To avoid that, " + ways + ". Keeping writes paused until the source is off the network does the same. A cluster of one member needs none of this. " + roleGuide
	case inventory.RoleCluster:
		if mc != nil {
			for _, n := range mc.Notes {
				if strings.Contains(n, "failover cluster") {
					return "" // the source's own note says it
				}
			}
		}
		return "this machine is a Windows failover cluster node (" + r.Evidence + "): disks shared between the nodes are not copied by hcimig, and the cluster and its other nodes need a migration plan of their own; do not copy a shared disk from every node"
	case inventory.RoleLicence:
		return "this machine has a " + what + " (" + r.Evidence + "): " + licenceAhead + ". A licence that is bound to the MAC addresses alone goes on when the new VM gets the same ones (this machine's setting keep_mac)"
	case inventory.RolePostgres, inventory.RoleMySQL, inventory.RoleOracle, inventory.RoleMongo:
		l := "this machine runs " + what + " (" + r.Evidence + "). Its database is written while a copy reads it. When writes are paused for the final copy, the new VM gets a state that the database recovers from, as after a power cut. With \"Keep writes paused until the source is off the network\" (a Linux machine with an agent), nothing new is taken in after that. "
		l += cleanCopyWays(stop, mc)
		if r.Partners != "" {
			l += ". It replicates with other servers (" + r.Partners + "), so one of these ways, or keeping writes paused, is needed here. " + strings.TrimSuffix(partnersWords(r), ".")
		}
		return l + ". " + roleGuide
	case inventory.RoleSAP:
		return "this machine runs " + what + ": " + sapLicence + ". Its data is written while a copy reads it. " + cleanCopyWays("", nil) + ". Stop it with SAP's own tools (sapcontrol)"
	case inventory.RoleISCSI:
		return "this machine signs in by itself to iSCSI storage (" + r.Name + "), whose disks are not copied. " + iscsiTwice
	case inventory.RoleRedis:
		return "this machine runs " + what + " (" + r.Evidence + "): " + memFirst + ". Where it is only a cache, nothing of value is lost. " + cleanCopyWays(stop, mc)
	case inventory.RoleFiles:
		return "this machine is a " + what + " (" + r.Evidence + "). What users save in its shared folders after the final copy is not on the new VM. To lose nothing, whatever is done to the source at the cutover, " + stopWays(stop, mc) + ". " + filesClosed
	}
	return ""
}

// upperFirst: s as the beginning of a sentence.
func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// roleGuide: where the guides treat such machines.
const roleGuide = "See the guide, \"Domain controllers and database servers\""

// filesClosed: what stopping a file server's service means for its users.
const filesClosed = "Nobody can open the shared folders from then on; the new VM serves them when it is up"

// licenceAhead: what the owner of a licence service has to do while the old
// machine still runs.
const licenceAhead = "such licences are mostly bound to the hardware of the machine, and the new VM has other hardware. Ask the maker of the program for a move of the licence, or release it on the old machine, before that is switched off"

// sapLicence: what the SAP team has to know before the cutover. (The VM of a
// test start is another one, with another key.)
const sapLicence = "its licence belongs to the hardware key of the old machine, and the new VM has another one. Without a new licence a Java system stops after 30 minutes and an ABAP system after 28 days: have the new VM's key read right after the cutover (saplikey -get, or transaction SLICENSE; the VM of a test start has yet another key) and the licence ordered with it"

// memFirst: what no copy brings over of a program that confirms from memory.
const memFirst = "it confirms changes from its memory and writes them to disk later (as shipped after 1 to 60 minutes). What it has not written yet is on no copy, also when writes are paused for the final copy; a clean stop writes it all"

// cleanCopyWays: how the data of an application is closed when the final copy
// reads it, for a machine of this kind (mc nil: not known). Nobody is told to
// stop it before a cutover is asked for: a cutover whose last copy is older
// than catchUpAfter begins with another ordinary copy, and all of that would
// be outage.
func cleanCopyWays(stop string, mc *inventory.Machine) string {
	return "For data that was closed cleanly, " + stopWays(stop, mc)
}

// stopWays: how its services stand still for the final copy.
func stopWays(stop string, mc *inventory.Machine) string {
	if stop != "" {
		stop = " (" + stop + ")"
	}
	if mc != nil && !mc.BootImage && (mc.Platform == "linux" || mc.Platform == "windows") {
		return "name its services" + stop + " under \"Services to stop for the final copy\" when you cut over: hcimig stops them when all else is done, and starts them again if the cutover does not happen"
	}
	return "have the source shut down before the final copy where its platform can. To stop its services yourself" + stop + ", copy once more first, then stop them and cut over within " + minutesOf(catchUpAfter) + ": a cutover with an older last copy brings over the rest first, with the services already down"
}

// minutesOf: "10 minutes".
func minutesOf(d time.Duration) string { return fmt.Sprintf("%d minutes", int(d/time.Minute)) }

// roleStopNote: the same, in the Cut over dialog of j. what: what is said of
// the data when nothing is done about it.
func roleStopNote(j *Job, r inventory.Role, src *Node, what string) string {
	when, how := "right before it", "right before the final copy"
	if stopsLate(j, src) {
		when, how = "when little of it is left to read", "when little of the final copy is left to read"
	}
	if names := stopServices(j); len(names) > 0 {
		return what + ". These services are stopped " + when + ", as chosen: " + strings.Join(names, ", ")
	}
	stop := strings.Join(r.Stop, ", ")
	if stop != "" {
		stop = " (" + stop + ")"
	}
	if stopServicesSource(src) {
		return what + ". For data that was closed cleanly, name its services" + stop + " under \"Services to stop for the final copy\", and do not stop them yourself: hcimig brings over the rest first and stops them " + how
	}
	return what + ". For data that was closed cleanly, have the source shut down before the final copy, or stop its services" + stop + " yourself right after a copy has ended and confirm at once: a cutover whose last copy is over " + minutesOf(catchUpAfter) + " old brings over the rest first, with the services already down"
}

// partnersWords: what is at stake for a service that replicates with other
// machines, whatever it is.
func partnersWords(r inventory.Role) string {
	who := "its partners"
	switch r.Kind {
	case inventory.RoleDFSR, inventory.RoleEtcd, inventory.RoleWINS, inventory.RoleLDS:
		who = r.Partners
	}
	return "It numbers its changes, and " + who + " remember the numbers. If the source goes on after the final copy, they have seen numbers that the new VM does not know and gives out again for something else."
}

// dcSafe: is the source of j shut down, off the network, or not running at
// all, before the final copy reads it? Then the copy of a domain
// controller holds the last state the others saw of it.
func dcSafe(j *Job, src *Node) (bool, string) {
	if src == nil || src.Machine == nil {
		return false, ""
	}
	switch {
	case shutdownFirst(j, src):
		return true, "the source is shut down before the final copy"
	case disconnectFirst(j, src):
		return true, "the source is taken off the network before the final copy"
	case src.Machine.BootImage, src.Machine.Platform == "image":
		return true, "the source is powered off: its disks are read with the system not running"
	}
	return false, ""
}

// partnersSafe: why the machines that role r replicates with get nothing from
// the source of j that its final copy does not hold ("": they may).
func partnersSafe(j *Job, src *Node, r inventory.Role) string {
	if ok, how := dcSafe(j, src); ok {
		return how
	}
	if holdPause(j, src) {
		return "its writes stay paused until the source is off the network"
	}
	if !stopServicesSource(src) || len(r.Stop) == 0 {
		return ""
	}
	unit := func(s string) string { return strings.TrimSuffix(strings.ToLower(s), ".service") }
	chosen := map[string]bool{}
	for _, s := range stopServices(j) {
		chosen[unit(s)] = true
	}
	for _, s := range r.Stop {
		if !chosen[unit(s)] {
			return ""
		}
	}
	return "it is stopped on the source for the final copy"
}

// dcHold: why a cutover of j cannot start as it is set up, because its
// machine is a domain controller ("" = nothing in the way). m.mu held.
func (m *Manager) dcHold(j *Job) string {
	if !inventory.HasRole(rolesOf(j), inventory.RoleDC) {
		return ""
	}
	if j.RoleAck != nil && j.RoleAck.Kind == inventory.RoleDC {
		return ""
	}
	src := m.Nodes[j.SourceNode]
	if ok, _ := dcSafe(j, src); ok || dcStopped(j, src) {
		return ""
	}
	return dcWhy(j, src)
}

// dcStop: the service of the domain controller of j whose stop for the final
// copy makes its cutover safe, together with a source that goes off after it:
// from then on the other domain controllers get nothing from it that the new
// VM does not hold. nil: not here. It takes an agent inside the running
// Windows that looks after what it stopped (svcback.go): the cutover does not
// go on when the service ran again.
func dcStop(j *Job, src *Node) []string {
	if !stopServicesSource(src) || !contains(src.Knows, KnowsServices) {
		return nil
	}
	for _, r := range rolesOf(j) {
		if r.Kind == inventory.RoleDC {
			return r.Stop
		}
	}
	return nil
}

// dcStopped: that is how j is set up. Without the source going off after it
// the service would start again with the next restart, beside the new VM.
func dcStopped(j *Job, src *Node) bool {
	stop, after := dcStop(j, src), j.after()
	return len(stop) > 0 && containsFold(stopServices(j), stop[0]) && (after == "shutdown" || after == "disconnect")
}

// directoryDown: the final copy of j reads a domain controller whose directory
// service is stopped for it.
func directoryDown(j *Job) bool {
	return j != nil && containsFold(stopServices(j), inventory.DirectoryService) && inventory.HasRole(rolesOf(j), inventory.RoleDC)
}

// noSetWords: what Windows does not do from then on (event 26 of the source VSS,
// Windows Server 2025, the lab, 2026-12-25), and how the final copy reads the
// volumes instead. Said before the cutover: afterwards nobody can change it.
func noSetWords(j *Job) string {
	s := "while the directory service of a domain controller is stopped, Windows makes no shadow copy set and asks no application's writer"
	vols, n := volumesRead(j.Shadow)
	switch {
	case n == 0:
		return s + ", so the final copy reads each volume from a shadow copy of its own, seconds apart"
	case n == 1:
		return s
	}
	return s + ", so the final copy reads the " + vols + " each from a shadow copy of its own, seconds apart"
}

// volumesRead: the volumes the last copy read from shadow copies, and how many
// they are (0: not known yet). Those without a letter or a folder are only
// counted.
func volumesRead(n *ShadowNote) (string, int) {
	if n == nil {
		return "", 0
	}
	var named []string
	all := append(append([]string(nil), n.Volumes...), n.Apart...)
	for _, v := range all {
		if !strings.HasPrefix(v, `\\?\`) {
			named = append(named, v)
		}
	}
	s := fmt.Sprintf("%d volumes", len(all))
	switch rest := len(all) - len(named); {
	case len(named) > 0 && rest > 0:
		s += fmt.Sprintf(" (%s and %d without a letter)", strings.Join(named, ", "), rest)
	case len(named) > 0:
		s += " (" + strings.Join(named, ", ") + ")"
	}
	return s, len(all)
}

// notNamed: the services of r that hold its data and are not among those that
// are stopped for the final copy of j.
func notNamed(j *Job, r inventory.Role) (out []string) {
	for _, s := range r.Stop {
		if !containsFold(stopServices(j), s) {
			out = append(out, s)
		}
	}
	return out
}

// besideDirectory: what else this domain controller keeps in databases that
// would be read while they are written, now that no writer closes them: the
// programs found on it, with the services to name.
func besideDirectory(j *Job) string {
	var open []string
	for _, r := range rolesOf(j) {
		if left := notNamed(j, r); len(left) > 0 && r.Kind != inventory.RoleDC && r.Kind != inventory.RoleFiles && r.Kind != inventory.RoleLicence && r.State != inventory.RoleStopped {
			open = append(open, inventory.RoleLabel(r)+" ("+strings.Join(left, ", ")+")")
		}
	}
	if len(open) == 0 {
		return "Every other program here that keeps a database has to be among the services to stop as well"
	}
	return "Name the services of every other program here that keeps a database as well. Not named yet: " + strings.Join(open, "; ")
}

// dcWhy: what is refused and the ways to go on, whatever is chosen now.
func dcWhy(j *Job, src *Node) string {
	return "this machine is a domain controller, and as set up its source keeps running on the network until after the final copy: the new VM would start with a state the other domain controllers have moved past (USN rollback). " + dcWays(j, src)
}

// offFirstWith: would the source of j be shut down, or taken off the
// network, before the final copy if "after" were the choice for it at the
// cutover? The rule of shutdownFirst and disconnectFirst, asked for a
// choice not made yet (the Cut over dialog offers it).
func offFirstWith(j *Job, src *Node, after string) bool {
	if after != "shutdown" && after != "disconnect" || j.Params["shutdown_order"] == "after" {
		return false
	}
	if src == nil || src.Machine == nil || src.AgentFiles != nil {
		return false
	}
	if after == "disconnect" && src.Machine.BootImage {
		return false
	}
	return offFirst(src.Machine)
}

// dcWays: the ways to go on, for this source.
func dcWays(j *Job, src *Node) string {
	agentless := src != nil && src.Machine != nil && platform.IsAgentless(src.Machine.Platform) && offFirst(src.Machine)
	switch {
	case agentless && j.Params["shutdown_order"] == "after":
		return "Take the setting shutdown_order=after off this machine and choose that the source is shut down, or taken off the network, at the cutover (source-after shutdown or disconnect): hcimig then does it before the final copy. Or confirm that you want to go on as it is (accept-role domain-controller)"
	case agentless:
		return "Choose that the source is shut down, or taken off the network, at the cutover (source-after shutdown or disconnect): on this platform hcimig then does it before the final copy. Or confirm that you want to go on as it is (accept-role domain-controller)"
	}
	if stop := dcStop(j, src); len(stop) > 0 {
		return "Have its directory service stopped for the final copy (" + stop[0] + " under \"Services to stop for the final copy\") and choose that the source is shut down, or taken off the network, at the cutover: the other domain controllers then get nothing from it that the new VM does not have. Sign-in on this server, and as a rule its DNS, stop at that moment. And " + noSetWords(j) + ". " + besideDirectory(j) + ". Or shut the machine down and migrate it powered off from the boot image; or, if this is the only domain controller of its domain or you have stopped its replication, confirm that you want to go on as it is (accept-role domain-controller)"
	}
	return "hcimig cannot take this source off the network before the final copy (it reads it from inside, or its platform has no call for it). Shut the machine down and migrate it powered off from the boot image, or build a new domain controller on the destination and move the roles; or, if this is the only domain controller of its domain or you have stopped its replication, confirm that you want to go on as it is (accept-role domain-controller)"
}

// dcTestHold: why a test start of j is refused ("" = not). A clone of a
// domain controller on the network of the original is a second domain
// controller with the same identity. isolated: the person's word that the
// test network cannot reach production.
func (m *Manager) dcTestHold(j *Job, isolated bool) string {
	if isolated || !inventory.HasRole(rolesOf(j), inventory.RoleDC) {
		return ""
	}
	return "this machine is a domain controller: a test copy of it that reaches the other domain controllers, or their clients, damages the directory. hcimig starts the test VM without its network. Confirm that the test VM stays off every network that production can reach (test-start with arg isolated)"
}

// acceptRole is the job action accept-role: arg is the role's kind
// ("domain-controller"), or "off" to take the word back. m.mu held.
func (m *Manager) acceptRole(j *Job, arg string) error {
	if j.State == "cutover" || j.State == "done" {
		return errors.New("the cutover has started or is over")
	}
	switch arg {
	case inventory.RoleDC:
		if !inventory.HasRole(rolesOf(j), inventory.RoleDC) {
			return errors.New("this machine was not found to be a domain controller: there is nothing to confirm")
		}
		now := time.Now().UTC()
		j.RoleAck = &RoleAck{Kind: inventory.RoleDC, At: now}
		j.logStep(trace.Warn, "guest.role-accepted", trace.PhOK, "a person chose to cut over this domain controller although its source is not shut down or taken off the network before the final copy. That is right only for the only domain controller of its domain, or one that no longer replicates", trace.F{"role": inventory.RoleDC})
	case "off", "no":
		if j.RoleAck != nil {
			j.logStep(trace.Info, "guest.role-accepted", trace.PhSkip, "the choice to cut over this "+strings.ReplaceAll(j.RoleAck.Kind, "-", " ")+" as it is was taken back", trace.F{"role": j.RoleAck.Kind})
			j.RoleAck = nil
		}
	default:
		return fmt.Errorf("arg: %q (go on with this domain controller as it is) or \"off\"", inventory.RoleDC)
	}
	m.save()
	return nil
}

// cutoverRole is one role in cutover-check: the role, and the line for the
// Cut over dialog.
type cutoverRole struct {
	Kind     string   `json:"kind"`
	Name     string   `json:"name,omitempty"`
	Label    string   `json:"label"`
	Evidence string   `json:"evidence"`
	Stop     []string `json:"stop,omitempty"`
	Partners string   `json:"partners,omitempty"` // it replicates with other machines (inventory.Role)
	Copied   bool     `json:"copied,omitempty"`   // iscsi: the disks there are copied as well (iscsiLeft)
	// Note: what it means for a cutover chosen now, in words.
	Note string `json:"note"`
}

// roleHold: the machine is a domain controller whose source runs, so how
// the source is left at the cutover decides whether the cutover is taken.
// Holds: as set up now it is refused. Why: what is refused and the ways to
// go on. SafeAfter: the choices for the source ("shutdown", "disconnect")
// with which hcimig takes it off before the final copy, so no word is
// needed; [] when this source has none. Accepted: a person's word to go on
// as it is is recorded.
type roleHold struct {
	Kind      string   `json:"kind"`
	Holds     bool     `json:"holds"`
	Why       string   `json:"why"`
	SafeAfter []string `json:"safe_after"`
	// SafeStop: the services that, stopped for the final copy with
	// "shutdown" or "disconnect" chosen, make it safe as well (dcStop).
	SafeStop []string   `json:"safe_stop,omitempty"`
	Accepted bool       `json:"accepted"`
	At       *time.Time `json:"accepted_at,omitempty"`
}

// cutoverRoles: the roles for the Cut over dialog, and what holds the
// cutover. m.mu held.
func (m *Manager) cutoverRoles(j *Job) ([]cutoverRole, *roleHold) {
	out := []cutoverRole{}
	src := m.Nodes[j.SourceNode]
	var hold *roleHold
	for _, r := range rolesOf(j) {
		c := cutoverRole{Kind: r.Kind, Name: r.Name, Label: inventory.RoleLabel(r), Evidence: r.Evidence, Stop: r.Stop, Partners: r.Partners}
		switch r.Kind {
		case inventory.RoleDC:
			safe, how := dcSafe(j, src)
			acked := j.RoleAck != nil && j.RoleAck.Kind == inventory.RoleDC
			switch {
			case safe || dcStopped(j, src):
				if !safe {
					how = "its directory service is stopped right before the final copy, and the source goes off after it"
				}
				c.Note = "a domain controller: " + how + ", so the new VM holds the last state the other domain controllers saw. Do not start the source again once the new VM runs"
				if !safe {
					c.Note += ". Note: " + noSetWords(j) + ". " + besideDirectory(j)
				}
			case acked:
				c.Note = "a domain controller whose source keeps running on the network until after the final copy: a person confirmed to go on as it is"
			default:
				c.Note = "a domain controller whose source keeps running on the network until after the final copy: the cutover is refused as it is set up"
			}
			if src != nil && src.Machine != nil && (src.Machine.BootImage || src.Machine.Platform == "image") {
				break // powered off whatever is chosen: nothing to choose
			}
			hold = &roleHold{Kind: r.Kind, Holds: !safe && !dcStopped(j, src) && !acked, Why: dcWhy(j, src), SafeAfter: []string{}, SafeStop: dcStop(j, src), Accepted: acked}
			if acked {
				hold.At = &j.RoleAck.At
			}
			for _, a := range []string{"shutdown", "disconnect"} {
				if offFirstWith(j, src, a) {
					hold.SafeAfter = append(hold.SafeAfter, a)
				}
			}
		case inventory.RoleSQL, inventory.RoleExchange:
			var mc *inventory.Machine
			if src != nil {
				mc = src.Machine
			}
			covered, words := roleCover(j, r, mc)
			if ok, how := dcSafe(j, src); ok && !disconnectFirst(j, src) {
				c.Note = c.Label + ": " + how + ", so its databases are closed when they are read"
			} else if r.State == inventory.RoleStopped {
				c.Note = c.Label + ": not running when the source last reported, so its databases are closed; if it runs at the final copy, " + words
				if words == "" {
					c.Note = c.Label + ": not running when the source last reported, so its databases are closed"
				}
			} else if covered || words != "" && directoryDown(j) {
				c.Note = roleStopNote(j, r, src, c.Label+": "+words)
			} else {
				c.Note = roleStopNote(j, r, src, c.Label+": its databases are written while the final copy reads them")
			}
		case inventory.RoleCluster:
			c.Note = "a failover cluster node: disks shared between the nodes are not copied"
		case inventory.RoleDFSR, inventory.RoleEtcd, inventory.RoleDHCP, inventory.RoleCA, inventory.RoleWINS, inventory.RoleLDS:
			if how := partnersSafe(j, src, r); how != "" {
				c.Note = c.Label + ": " + how + ", so " + r.Partners + " have seen nothing newer than the new VM. Do not start the source again once the new VM runs"
			} else {
				c.Note = c.Label + ": what the source gives " + r.Partners + " after the final copy, the new VM does not have. "
				if stopServicesSource(src) && len(r.Stop) > 0 {
					c.Note += "Have it stopped for the final copy (\"Services to stop for the final copy\")"
				} else {
					c.Note += "Have the source shut down before the final copy, or stop it there yourself right after a copy has ended and confirm at once"
				}
				if len(r.Stop) > 0 {
					c.Note += ": " + strings.Join(r.Stop, ", ")
				}
			}
		case inventory.RoleLicence:
			c.Note = c.Label + ": " + licenceAhead
		case inventory.RoleSAP:
			c.Note = c.Label + ": " + sapLicence
		case inventory.RoleISCSI:
			c.Note = c.Label + ": its disks there are not copied. " + iscsiTwice
		case inventory.RoleFiles:
			switch {
			case netShutFits(j, src, j.after()):
				c.Note = c.Label + ": the source's network is shut right before the final copy, so nobody can save anything there that the new VM does not have"
			case r.State == inventory.RoleStopped:
				c.Note = c.Label + ": its service is stopped, so nobody saves anything there"
			case len(r.Stop) > 0 && containsFold(stopServices(j), r.Stop[0]):
				c.Note = c.Label + ": its service is stopped right before the final copy, as chosen. " + filesClosed
			default:
				ways := "name " + strings.Join(r.Stop, ", ") + " under \"Services to stop for the final copy\""
				if netShutReady(j, src) {
					ways = "have the source shut down or taken off the network, or " + ways
				}
				c.Note = c.Label + ": what users save in its shared folders after the final copy is not on the new VM. To lose nothing, " + ways + ". " + filesClosed
			}
		case inventory.RoleRedis:
			if ok, how := dcSafe(j, src); ok && !disconnectFirst(j, src) {
				c.Note = c.Label + ": " + how + ", so it has written what it held in memory"
			} else {
				c.Note = roleStopNote(j, r, src, c.Label+": "+memFirst)
			}
		default:
			if ok, how := dcSafe(j, src); ok && !disconnectFirst(j, src) {
				c.Note = c.Label + ": " + how + ", so the database is closed when it is read"
			} else {
				c.Note = roleStopNote(j, r, src, c.Label+": the database is written while the final copy reads it")
			}
			if r.Partners != "" && partnersSafe(j, src, r) == "" {
				c.Note += ". It replicates with other servers (" + r.Partners + "): what they get from the source after the final copy, the new VM does not have"
			}
		}
		out = append(out, c)
	}
	if src != nil && src.Machine != nil {
		if t, copied := iscsiLeft(j, src.Machine); len(t) > 0 {
			r := inventory.GuestFacts{ISCSI: t}.Roles()[0]
			l, disks := inventory.RoleLabel(r), "its disks there are not copied. "
			if copied {
				disks = "the new VM has a copy of its disks there and opens the originals too. "
			}
			out = append(out, cutoverRole{Kind: r.Kind, Name: r.Name, Label: l, Evidence: r.Evidence, Copied: copied, Note: l + ": " + disks + iscsiTwice})
		}
		if l := byHandLine(src.Machine, byHandShort); l != "" {
			out = append(out, cutoverRole{Kind: "by-hand", Label: byHandList(src.Machine, byHandShort), Note: l})
		}
	}
	return out, hold
}

// roleNames: the roles of a job in one line, for the report ("" = none).
func roleNames(roles []inventory.Role) string {
	var n []string
	for _, r := range roles {
		n = append(n, inventory.RoleLabel(r))
	}
	return strings.Join(n, "; ")
}
