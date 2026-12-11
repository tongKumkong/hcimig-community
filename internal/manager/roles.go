package manager

// What a machine is used for, where that decides how it may be migrated
// (inventory/roles.go): a domain controller, SQL Server, Exchange, a
// failover cluster node, the common Linux databases.
//
// Where the manager learns it:
//   - from the source itself, when hcimig runs in it (an agent) or reads
//     its disks with the system off (the boot image on a powered-off
//     source): Machine.Roles, with every report of the source;
//   - from the copied disks, for a source that is read through its
//     platform (nothing runs in it): the boot image in the new VM looks at
//     them after a copy, read only, when the manager asks (lookWanted),
//     and says what it found in its status. Known after the first copy,
//     long before the cutover.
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
const roleRules = 2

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
// afterwards? Only for a source nothing of hcimig runs in, never on the
// way to a cutover (the final copy follows at once), and not again while
// the last look is recent. m.mu held.
func (m *Manager) lookWanted(j *Job, src *Node, final bool) bool {
	if final || j.ThenCutover || j.cutoverNow || src == nil || src.Machine == nil || src.Machine.BootImage {
		return false
	}
	if p := src.Machine.Platform; !platform.IsAgentless(p) && p != "image" {
		return false
	}
	return j.GuestRoles == nil || time.Since(j.GuestRoles.At) > lookEvery || lookOutdated(j)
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
	if j.GuestRoles != nil && !st.GuestAt.After(j.GuestRoles.At) {
		return
	}
	src := m.Nodes[j.SourceNode]
	if src != nil && src.Machine != nil && !platform.IsAgentless(src.Machine.Platform) && src.Machine.Platform != "image" {
		return // the source says itself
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
		j.RolesBlind = "" // the system was read this time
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
		}
		m.jt(j).Event(trace.Info, "guest.roles", msg, trace.F{"from": "copied-disks"})
	}
	m.save()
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
	l := "the copied disks were looked at, but the system volume is encrypted (" + enc + "): what this machine runs (a directory server, a database, a cluster member) could NOT be looked at, so the rules for such machines were not applied. You decide"
	if matters {
		l += ": if it is a domain controller, choose that its source is shut down or taken off the network at the cutover (hcimig then does it before the final copy)"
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
		j.addLog("preflight: " + l)
		m.jt(j).Event(trace.Warn, "preflight", "preflight: "+l, trace.F{"role": true, "from": from})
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
	const open = "the databases it has open at that moment"
	if j != nil && j.Params["shadow_set"] == "off" {
		return false, "this machine's shadow copy set is switched off (shadow_set=off): each copy reads its volumes one after the other without the applications' writers, so " + open + " are as after a power cut"
	}
	var sn *ShadowNote
	if j != nil {
		sn = j.Shadow
	}
	if sn == nil {
		return true, "each copy reads this machine from one shadow copy set with the applications' writers, and its writer (" + strings.Join(ws, ", ") + ") closes " + open + " as for a backup; the record of each copy says whether it took part"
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
		return true, "in the last copy its writer (" + strings.Join(ws, ", ") + ") took part in the shadow copy set: " + open + " were closed as for a backup"
	}
	why := "the last copy was read without the applications' writers"
	switch {
	case sn.Mode == "writers" && in(sn.Failed):
		why = "in the last copy its writer (" + strings.Join(ws, ", ") + ") did NOT do its part"
	case sn.Mode == "writers":
		why = "in the last copy its writer (" + strings.Join(ws, ", ") + ") was not among those that took part (not running then)"
	}
	return false, why + ", so " + open + " are on that copy as after a power cut"
}

func roleLineOf(j *Job, r inventory.Role, mc *inventory.Machine) string {
	what := inventory.RoleLabel(r)
	stop := strings.Join(r.Stop, ", ")
	switch r.Kind {
	case inventory.RoleDC:
		return "this machine is a domain controller (" + r.Evidence + "). A copy of a domain controller that starts while the original still runs, or that holds an older state than the other domain controllers have already received from it, damages the directory (USN rollback), and it shows days later. " +
			"hcimig cuts it over only when the source is shut down, or taken off the network, BEFORE the final copy, or on a person's recorded word; a test start is refused unless the test network is isolated. " +
			"The usual alternative: build a new domain controller on the destination, let it replicate, move the roles to it and retire this one. See the guide, \"Domain controllers and database servers\""
	case inventory.RoleSQL, inventory.RoleExchange:
		var l string
		switch r.State {
		case inventory.RoleRunning:
			l = "this machine runs " + what + " (" + r.Evidence + ")"
		case inventory.RoleStopped:
			l = "this machine has " + what + " set up, NOT running now (" + r.Evidence + "): while it stays stopped its databases are closed and nothing writes to them. Should it run at the final copy"
		default:
			l = "this machine has " + what + " (" + r.Evidence + ")"
		}
		if covered, words := roleCover(j, r, mc); covered {
			l += ": " + words + ". What reaches the new VM is the state of the moment the final copy's set was taken; what the server took in after that moment is not on the new VM. "
		} else if words != "" {
			l += ": " + words + "; the server repairs that at its first start, and what it took in after that moment is not on the new VM. "
		} else {
			l += ": its databases are written while a copy reads them. What reaches the new VM is the state of the moment the final copy read it, as after a power cut; the server repairs that at its first start, and what it took in after that moment is not on the new VM. "
		}
		if stop != "" {
			l += "For a clean copy stop its services for the final copy, in this order: " + stop + ", or shut the source down before the final copy where its platform can"
		} else {
			l += "For a clean copy stop its services for the final copy, or shut the source down before the final copy where its platform can"
		}
		return l + ". See the guide, \"Domain controllers and database servers\""
	case inventory.RoleCluster:
		if mc != nil {
			for _, n := range mc.Notes {
				if strings.Contains(n, "failover cluster") {
					return "" // the source's own note says it
				}
			}
		}
		return "this machine is a Windows failover cluster node (" + r.Evidence + "): disks shared between the nodes are not copied by hcimig, and the cluster and its other nodes need a migration plan of their own; do not copy a shared disk from every node"
	case inventory.RolePostgres, inventory.RoleMySQL, inventory.RoleOracle, inventory.RoleMongo:
		l := "this machine runs " + what + " (" + r.Evidence + "): the database is written while a copy reads it. With writes paused for the final copy the new VM gets a state the database recovers from as after a power cut; with \"keep writes paused until the source is off the network\" (a Linux machine with an agent) nothing is taken in after it either. "
		if stop != "" {
			l += "For a database that was closed cleanly, stop it for the final copy (systemctl stop " + strings.Join(r.Stop, " ") + "), or shut the source down before the final copy where its platform can"
		} else {
			l += "For a database that was closed cleanly, stop it for the final copy, or shut the source down before the final copy where its platform can"
		}
		return l + ". See the guide, \"Domain controllers and database servers\""
	}
	return ""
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
	if ok, _ := dcSafe(j, src); ok {
		return ""
	}
	return dcWhy(j, src)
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
	return offFirstPlatform(src.Machine.Platform)
}

// dcWays: the ways to go on, for this source.
func dcWays(j *Job, src *Node) string {
	agentless := src != nil && src.Machine != nil && platform.IsAgentless(src.Machine.Platform) && offFirstPlatform(src.Machine.Platform)
	switch {
	case agentless && j.Params["shutdown_order"] == "after":
		return "Take the setting shutdown_order=after off this machine and choose that the source is shut down, or taken off the network, at the cutover (source-after shutdown or disconnect: hcimig then does it before the final copy), or confirm that you want to go on as it is (accept-role domain-controller)"
	case agentless:
		return "Choose that the source is shut down, or taken off the network, at the cutover (source-after shutdown or disconnect): on this platform hcimig then does it before the final copy. Or confirm that you want to go on as it is (accept-role domain-controller)"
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
	return "this machine is a domain controller: a test copy of it that reaches the other domain controllers, or their clients, damages the directory. hcimig starts the test VM with its network cards disconnected; the test start is made only on your word that the test VM stays off every network production can reach (test-start with arg isolated)"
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
		j.logStep(trace.Warn, "guest.role-accepted", trace.PhOK, "a person chose to cut over this domain controller although its source is not shut down or taken off the network before the final copy: theirs to have checked that it is the only domain controller of its domain, or that it no longer replicates", trace.F{"role": inventory.RoleDC})
	case "off", "no":
		if j.RoleAck != nil {
			j.logStep(trace.Info, "guest.role-accepted", trace.PhSkip, "the word to cut over this "+strings.ReplaceAll(j.RoleAck.Kind, "-", " ")+" as it is was taken back", trace.F{"role": j.RoleAck.Kind})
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
	Kind      string     `json:"kind"`
	Holds     bool       `json:"holds"`
	Why       string     `json:"why"`
	SafeAfter []string   `json:"safe_after"`
	Accepted  bool       `json:"accepted"`
	At        *time.Time `json:"accepted_at,omitempty"`
}

// cutoverRoles: the roles for the Cut over dialog, and what holds the
// cutover. m.mu held.
func (m *Manager) cutoverRoles(j *Job) ([]cutoverRole, *roleHold) {
	out := []cutoverRole{}
	src := m.Nodes[j.SourceNode]
	var hold *roleHold
	for _, r := range rolesOf(j) {
		c := cutoverRole{Kind: r.Kind, Name: r.Name, Label: inventory.RoleLabel(r), Evidence: r.Evidence, Stop: r.Stop}
		switch r.Kind {
		case inventory.RoleDC:
			safe, how := dcSafe(j, src)
			acked := j.RoleAck != nil && j.RoleAck.Kind == inventory.RoleDC
			switch {
			case safe:
				c.Note = "a domain controller: " + how + ", so the new VM holds the last state the other domain controllers saw. Do not start the source again once the new VM runs"
			case acked:
				c.Note = "a domain controller whose source keeps running on the network until after the final copy: a person confirmed to go on as it is"
			default:
				c.Note = "a domain controller whose source keeps running on the network until after the final copy: the cutover is refused as it is set up"
			}
			if src != nil && src.Machine != nil && (src.Machine.BootImage || src.Machine.Platform == "image") {
				break // powered off whatever is chosen: nothing to choose
			}
			hold = &roleHold{Kind: r.Kind, Holds: !safe && !acked, Why: dcWhy(j, src), SafeAfter: []string{}, Accepted: acked}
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
			} else if covered {
				c.Note = c.Label + ": " + words + ". For a final copy after which nothing more is taken in, stop its services on the source before you confirm"
				if len(r.Stop) > 0 {
					c.Note += ": " + strings.Join(r.Stop, ", ")
				}
			} else if len(r.Stop) > 0 {
				c.Note = c.Label + ": its databases are written while the final copy reads them. For a clean copy stop these services on the source before you confirm: " + strings.Join(r.Stop, ", ")
			} else {
				c.Note = c.Label + ": its databases are written while the final copy reads them. For a clean copy stop its services on the source before you confirm"
			}
		case inventory.RoleCluster:
			c.Note = "a failover cluster node: disks shared between the nodes are not copied"
		default:
			if ok, how := dcSafe(j, src); ok && !disconnectFirst(j, src) {
				c.Note = c.Label + ": " + how + ", so the database is closed when it is read"
			} else if len(r.Stop) > 0 {
				c.Note = c.Label + ": the database is written while the final copy reads it. For a cleanly closed database stop it on the source before you confirm: systemctl stop " + strings.Join(r.Stop, " ")
			} else {
				c.Note = c.Label + ": the database is written while the final copy reads it. For a cleanly closed database stop it on the source before you confirm"
			}
		}
		out = append(out, c)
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
