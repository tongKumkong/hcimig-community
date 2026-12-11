package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

func dcRoles() []inventory.Role {
	return inventory.GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS", "MSSQLSERVER", "SQLSERVERAGENT"}}.Roles()
}

func preflightLines(j *Job, has string) int {
	n := 0
	for _, l := range j.Log {
		if strings.Contains(l, "preflight: ") && strings.Contains(l, has) {
			n++
		}
	}
	return n
}

// A source hcimig runs in says what it is with its inventory: the machine's
// check before starting has one line per role, the job keeps the roles, and
// later reports of the same roles add no line.
func TestRolesOfAnAgentSourceAreSaidOnce(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "dc-01", &Origin{Site: "local"})
	n.Conn, n.VMRef = "", ""
	n.Machine.Platform, n.Machine.OS = "windows", "Windows Server 2019 Standard"
	n.AgentFiles = &inventory.AgentFiles{}
	n.Machine.Roles = dcRoles()
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.GuestRoles == nil || j.GuestRoles.From != "source" || len(j.GuestRoles.Roles) != 2 {
		t.Fatalf("roles on the job: %+v", j.GuestRoles)
	}
	if preflightLines(j, "is a domain controller") != 1 || preflightLines(j, "has SQL Server (default instance)") != 1 {
		t.Fatalf("one line per role expected:\n%s", strings.Join(j.Log, "\n"))
	}
	if preflightLines(j, "SQLSERVERAGENT, MSSQLSERVER") != 1 {
		t.Fatalf("the services to stop, in order, are named:\n%s", strings.Join(j.Log, "\n"))
	}
	// The same roles again (every copy asks): no new line.
	m.rolesFromSource(j, n, false)
	m.rolesFromSource(j, n, false)
	if preflightLines(j, "is a domain controller") != 1 {
		t.Fatal("a role was said twice")
	}
	// A role that appears later (Exchange was installed) is said then.
	n.Machine.Roles = append(n.Machine.Roles, inventory.GuestFacts{Services: []string{"MSExchangeIS"}}.Roles()...)
	m.rolesFromSource(j, n, false)
	if preflightLines(j, "has Exchange server") != 1 || len(j.GuestRoles.Roles) != 3 {
		t.Fatalf("a new role is said when it is found:\n%s", strings.Join(j.Log, "\n"))
	}
	// A cluster node whose source already notes it gets no second line.
	if l := roleLine(inventory.Role{Kind: inventory.RoleCluster, Evidence: "service ClusSvc"}, &inventory.Machine{Notes: []string{"this machine is a failover cluster node: shared disks are not copied"}}); l != "" {
		t.Fatalf("the source's own note says it: %q", l)
	}
	if l := roleLine(inventory.Role{Kind: inventory.RoleCluster, Evidence: "service ClusSvc"}, nil); !strings.Contains(l, "shared between the nodes are not copied") {
		t.Fatalf("cluster line: %q", l)
	}
	// A Linux database: what the pause gives, and the unit to stop.
	if l := roleLine(inventory.GuestFacts{Units: []string{"postgresql-15.service"}}.Roles()[0], nil); !strings.Contains(l, "systemctl stop postgresql-15.service") || !strings.Contains(l, "keep writes paused") {
		t.Fatalf("database line: %q", l)
	}
}

// W6 of the lab (2026-12-10): the role line of a database on a Windows
// machine read by its own agent said "written while a copy reads them … as
// after a power cut" although the agent's shadow copy set with the
// applications' writers closed them, and "runs" of a service that was
// stopped. The line now says what is true, and promises no more than the
// databases the server has open (SQL Server Express closes idle ones).
func TestRoleLineFollowsTheWriterSetAndTheServiceState(t *testing.T) {
	win := &inventory.Machine{Platform: "windows", OS: "Windows Server 2022 Standard"}
	f := inventory.GuestFacts{ProductType: "ServerNT", Services: []string{"MSSQL$SQLEXPRESS", "MSSQL$MICROSOFT##WID"}, Running: []string{"MSSQL$SQLEXPRESS"}, Stopped: []string{"MSSQL$MICROSOFT##WID"}}
	rs := f.Roles()
	if len(rs) != 2 {
		t.Fatalf("%+v", rs)
	}
	var express, wid inventory.Role
	for _, r := range rs {
		if r.Name == "SQLEXPRESS" {
			express = r
		} else {
			wid = r
		}
	}
	if express.State != inventory.RoleRunning || wid.State != inventory.RoleStopped {
		t.Fatalf("states: %+v %+v", express, wid)
	}
	// No copy yet: the writer set will close what is open.
	l := roleLineOf(&Job{Params: map[string]string{}}, express, win)
	if !strings.Contains(l, "this machine runs SQL Server (instance SQLEXPRESS)") || !strings.Contains(l, "SqlServerWriter") || !strings.Contains(l, "the databases it has open") || strings.Contains(l, "power cut") {
		t.Fatalf("no copy yet: %q", l)
	}
	// The last copy's writer took part.
	j := &Job{Params: map[string]string{}, Shadow: &ShadowNote{Mode: "writers", Writers: []string{"NTDS", "SqlServerWriter"}}}
	if l := roleLineOf(j, express, win); !strings.Contains(l, "took part") || strings.Contains(l, "power cut") || strings.Contains(l, "written while a copy reads") {
		t.Fatalf("took part: %q", l)
	}
	// It failed: as after a power cut, and said why.
	j.Shadow = &ShadowNote{Mode: "writers", Writers: []string{"NTDS"}, Failed: []string{"SqlServerWriter (no longer answered after the snapshot: its program may have ended)"}}
	if l := roleLineOf(j, express, win); !strings.Contains(l, "did NOT do its part") || !strings.Contains(l, "as after a power cut") {
		t.Fatalf("failed: %q", l)
	}
	// A set without writers, and the set switched off.
	j.Shadow = &ShadowNote{Mode: "set"}
	if l := roleLineOf(j, express, win); !strings.Contains(l, "without the applications' writers") || !strings.Contains(l, "as after a power cut") {
		t.Fatalf("no writers: %q", l)
	}
	j.Shadow, j.Params["shadow_set"] = nil, "off"
	if l := roleLineOf(j, express, win); !strings.Contains(l, "shadow_set=off") || !strings.Contains(l, "as after a power cut") {
		t.Fatalf("off: %q", l)
	}
	// A stopped service is not said to run.
	if l := roleLineOf(nil, wid, win); strings.Contains(l, "runs") || !strings.Contains(l, "NOT running now") {
		t.Fatalf("stopped: %q", l)
	}
	// Windows Internal Database has its own writer (release 141 named the
	// SQL Server writer in its line).
	if l := roleLineOf(nil, wid, win); !strings.Contains(l, "its writer (WIDWriter)") || strings.Contains(l, "SqlServerWriter") {
		t.Fatalf("WID's writer: %q", l)
	}
	j.Params["shadow_set"] = ""
	j.Shadow = &ShadowNote{Mode: "writers", Writers: []string{"NTDS", "WIDWriter"}}
	if l := roleLineOf(j, wid, win); !strings.Contains(l, "took part") {
		t.Fatalf("WID took part: %q", l)
	}
	// A source read through its platform: the old words.
	if l := roleLineOf(nil, express, &inventory.Machine{Platform: "vmware"}); !strings.Contains(l, "written while a copy reads them") || !strings.Contains(l, "as after a power cut") {
		t.Fatalf("platform source: %q", l)
	}
}

// A domain controller whose source would keep running on the network past
// the final copy is not cut over (now, or planned, or by a final copy asked
// some other way) until a person says so; the word is recorded, shown by
// cutover-check and in the report, and can be taken back.
func TestDomainControllerCutoverNeedsTheSourceOffOrAWord(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "dc-01", &Origin{Site: "local"})
	n.Conn, n.VMRef = "", ""
	n.Machine.Platform = "windows"
	n.AgentFiles = &inventory.AgentFiles{}
	n.Machine.Roles = dcRoles()
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d", ShutdownSrc: true})
	if err != nil {
		t.Fatal(err)
	}
	// An agent cannot be shut down before the final copy it sends: even
	// "shut the source down" leaves it running until after it.
	var why string
	var c *cutoverCheck
	var cutErr error
	withLock(m, func() {
		why = m.dcHold(j)
		cutErr = m.startCutover(j)
		c = m.cutoverCheckOf(j)
	})
	if !strings.Contains(why, "domain controller") || !strings.Contains(why, "accept-role") || !strings.Contains(why, "build a new domain controller") {
		t.Fatalf("hold: %q", why)
	}
	if cutErr == nil || cutErr.Error() != why {
		t.Fatalf("the cutover must be refused: %v", cutErr)
	}
	if c.RoleHold == nil || !c.RoleHold.Holds || c.RoleHold.Accepted || len(c.RoleHold.SafeAfter) != 0 || c.RoleHold.Why != why {
		t.Fatalf("cutover-check hold: %+v", c.RoleHold)
	}
	if len(c.Roles) != 2 || c.Roles[0].Kind != inventory.RoleDC || !strings.Contains(c.Roles[0].Note, "refused") ||
		!strings.Contains(c.Roles[1].Note, "SQLSERVERAGENT, MSSQLSERVER") {
		t.Fatalf("cutover-check roles: %+v", c.Roles)
	}
	if err := m.Action(j.ID, "cutover-at", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); err == nil || !strings.Contains(err.Error(), "domain controller") {
		t.Fatalf("a planned cutover must be refused while a person is there: %v", err)
	}
	if err := m.Action(j.ID, "accept-role", "sql-server"); err == nil {
		t.Fatal("only a domain controller has a word to give")
	}

	// The person's word.
	if err := m.Action(j.ID, "accept-role", inventory.RoleDC); err != nil {
		t.Fatal(err)
	}
	var rm *reportMachine
	said, acked := false, false
	withLock(m, func() {
		acked, why = j.RoleAck != nil, m.dcHold(j)
		c = m.cutoverCheckOf(j)
		rm = m.reportOf(j)
		for _, e := range m.fullLog(j) {
			said = said || strings.Contains(e, "a person chose to cut over this domain controller")
		}
	})
	if !acked || why != "" {
		t.Fatalf("after the word: recorded %v, hold %q", acked, why)
	}
	if c.RoleHold == nil || c.RoleHold.Holds || !c.RoleHold.Accepted || c.RoleHold.At == nil {
		t.Fatalf("cutover-check after the word: %+v", c.RoleHold)
	}
	if !said {
		t.Fatal("the word is not in the machine's record")
	}
	out, _ := renderReportCSV([]*reportMachine{rm})
	if !strings.Contains(string(out), "domain controller; SQL Server (default instance),true") || !strings.Contains(string(out), ",roles,role_accepted") {
		t.Fatalf("report CSV: %s", out)
	}
	if len(rm.Roles) != 2 || !strings.Contains(strings.Join(rm.Warnings, "\n"), "a person chose to cut over that way") {
		t.Fatalf("report: roles %v, warnings %v", rm.Roles, rm.Warnings)
	}
	for lang, word := range map[string]string{"en": "Found to be", "th": "พบว่าเป็น"} {
		html, err := renderReport([]*reportMachine{rm}, lang, "v", time.Now(), reportOptions{})
		if err != nil || !strings.Contains(string(html), word) || !strings.Contains(string(html), "domain controller: ") {
			t.Fatalf("report page (%s): %v", lang, err)
		}
	}
	if err := m.Action(j.ID, "cutover-at", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); err != nil && strings.Contains(err.Error(), "domain controller") {
		t.Fatalf("with the word a cutover can be planned: %v", err)
	}

	// Taken back: refused again.
	if err := m.Action(j.ID, "accept-role", "off"); err != nil {
		t.Fatal(err)
	}
	withLock(m, func() {
		if j.RoleAck != nil || m.dcHold(j) == "" {
			t.Fatal("the word was not taken back")
		}
		// The word falls with the role: no longer a domain controller.
		j.RoleAck = &RoleAck{Kind: inventory.RoleDC, At: time.Now()}
		n.Machine.Roles = nil
		m.rolesFromSource(j, n, false)
		if j.RoleAck != nil || m.dcHold(j) != "" {
			t.Fatalf("no role, no word, no hold: %+v %q", j.RoleAck, m.dcHold(j))
		}
	})
}

// withLock runs f with the manager's lock held, and gives it back when f
// ends a test early.
func withLock(m *Manager, f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f()
}

// A source read through its platform: the new VM's look at the copied
// disks says what the machine is. hcimig can take such a source off before
// the final copy, so the choice for the source decides: shut down or
// disconnected first, no word is needed.
func TestRolesFromTheCopiedDisksAndTheSafeChoices(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "dc-02", &Origin{Site: "local", Connection: "vc"})
	n.Machine.OS = "Windows Server 2022 Standard"
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.GuestRoles != nil || m.dcHold(j) != "" {
		t.Fatalf("nothing is known before the first copy: %+v", j.GuestRoles)
	}
	// The copy asks for the look: not on the way to a cutover, not final.
	if !m.lookWanted(j, n, false) || m.lookWanted(j, n, true) {
		t.Fatal("a copy of a platform-read source asks for the look; a final copy never does")
	}
	j.ThenCutover = true
	if m.lookWanted(j, n, false) {
		t.Fatal("a catch-up copy before the cutover must not be followed by a look")
	}
	j.ThenCutover = false

	// The new VM reports what it found, as the receiver marshals it.
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), JobID: j.ID}
	m.Nodes["r"] = rcv
	j.Receiver = "r"
	at := time.Now().UTC().Add(-time.Minute)
	status := func(at time.Time, f *inventory.GuestFacts) {
		raw, err := json.Marshal(&transfer.Status{Phase: "idle", Guest: &inventory.GuestLook{Platform: "windows", Facts: f}, GuestAt: &at})
		if err != nil {
			t.Fatal(err)
		}
		rcv.Status = raw
		m.lookStatus(rcv)
	}
	status(at, &inventory.GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS"}, Procs: []string{"postgres"}})
	if j.GuestRoles == nil || j.GuestRoles.From != "copied-disks" || len(j.GuestRoles.Roles) != 1 || !j.GuestRoles.At.Equal(at) {
		t.Fatalf("roles from the look: %+v", j.GuestRoles)
	}
	if preflightLines(j, "is a domain controller") != 1 {
		t.Fatalf("the line of the check before starting:\n%s", strings.Join(j.Log, "\n"))
	}
	// The same report again and again (every poll): nothing more.
	m.lookStatus(rcv)
	m.lookStatus(rcv)
	if preflightLines(j, "is a domain controller") != 1 {
		t.Fatal("said again on a later report")
	}
	if m.lookWanted(j, n, false) {
		t.Fatal("the look is recent: the next copy does not ask again")
	}
	old := lookEvery
	lookEvery = time.Second
	if !m.lookWanted(j, n, false) {
		t.Fatal("an old look is asked for again")
	}
	lookEvery = old

	// Source left running: refused. Shut down or disconnected first: taken.
	hold := func(after string) (string, *roleHold) {
		j.SourceAfter, j.ShutdownSrc = after, after == "shutdown"
		return m.dcHold(j), m.cutoverCheckOf(j).RoleHold
	}
	why, rh := hold("keep")
	if why == "" || rh == nil || !rh.Holds || strings.Join(rh.SafeAfter, ",") != "shutdown,disconnect" || !strings.Contains(why, "source-after shutdown or disconnect") {
		t.Fatalf("left running: %q %+v", why, rh)
	}
	for _, a := range []string{"shutdown", "disconnect"} {
		if why, rh := hold(a); why != "" || rh == nil || rh.Holds {
			t.Fatalf("%s first: %q %+v", a, why, rh)
		}
		if !offFirstWith(j, n, a) || offFirstWith(j, n, a) != (shutdownFirst(j, n) || disconnectFirst(j, n)) {
			t.Fatalf("offFirstWith(%s) must say what shutdownFirst/disconnectFirst say", a)
		}
	}
	if c := m.cutoverCheckOf(j); len(c.Roles) != 1 || !strings.Contains(c.Roles[0].Note, "taken off the network before the final copy") {
		t.Fatalf("the dialog line for a safe cutover: %+v", c.Roles)
	}
	// The old order asked for by a setting: the source runs on, refused.
	j.Params = map[string]string{"shutdown_order": "after"}
	if why, rh := hold("shutdown"); why == "" || len(rh.SafeAfter) != 0 || !strings.Contains(why, "shutdown_order=after") {
		t.Fatalf("shutdown_order=after: %q %+v", why, rh)
	}
	j.Params = nil

	// A later look that recognises no system at all says nothing: the
	// domain controller found before is not forgotten.
	at = at.Add(10 * time.Second)
	raw, _ := json.Marshal(&transfer.Status{Phase: "idle", Guest: &inventory.GuestLook{}, GuestAt: &at})
	rcv.Status = raw
	m.lookStatus(rcv)
	if len(j.GuestRoles.Roles) != 1 {
		t.Fatalf("a look that read nothing erased what was found: %+v", j.GuestRoles)
	}
	if why, _ := hold("keep"); why == "" {
		t.Fatal("the hold must stand after a look that read nothing")
	}

	// A later look that reads the system and finds no role (it was
	// demoted): the hold is gone.
	later := at.Add(30 * time.Second)
	at = later
	status(later, nil)
	if len(j.GuestRoles.Roles) != 0 || m.dcHold(j) != "" {
		t.Fatalf("after a look that found nothing: %+v", j.GuestRoles)
	}
	if why, _ := hold("keep"); why != "" {
		t.Fatalf("no role, no hold: %q", why)
	}

	// A source that is powered off (the boot image on it): nothing to choose.
	n.Machine.Platform, n.Machine.BootImage, n.Conn, n.VMRef = "linux", true, "", ""
	n.Machine.Roles = dcRoles()
	j.GuestRoles = nil
	m.rolesFromSource(j, n, false)
	if j.GuestRoles == nil || j.GuestRoles.From != "source-disks" || m.dcHold(j) != "" {
		t.Fatalf("a powered-off source: %+v, hold %q", j.GuestRoles, m.dcHold(j))
	}
	if c := m.cutoverCheckOf(j); c.RoleHold != nil || !strings.Contains(c.Roles[0].Note, "powered off") {
		t.Fatalf("a powered-off source has nothing to choose: %+v %+v", c.RoleHold, c.Roles)
	}
}

// A system on an encrypted volume cannot be looked at: the record said
// "nothing found" of a domain controller under BitLocker (the lab,
// 2026-12-11). It now says that nothing could be read and that no rule
// was applied, once, as a warning; the report puts it under what needs
// you only when the rule for a domain controller would have changed the
// cutover as it is set up.
func TestEncryptedSystemRolesAreNotKnownNotAbsent(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "dc-01", &Origin{Site: "local", Connection: "vc"})
	n.Machine.OS = "Windows Server 2022 Standard"
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), JobID: j.ID}
	m.Nodes["r"] = rcv
	j.Receiver = "r"
	at := time.Now().UTC().Add(-time.Minute)
	raw, _ := json.Marshal(&transfer.Status{Phase: "idle", Guest: &inventory.GuestLook{Encrypted: "/dev/sdb: BitLocker, partition 3"}, GuestAt: &at})
	rcv.Status = raw
	m.lookStatus(rcv)
	m.lookStatus(rcv)
	at2 := at.Add(time.Minute)
	raw, _ = json.Marshal(&transfer.Status{Phase: "idle", Guest: &inventory.GuestLook{Encrypted: "/dev/sdb: BitLocker, partition 3"}, GuestAt: &at2})
	rcv.Status = raw
	m.lookStatus(rcv)
	blind := j.RolesBlind
	m.mu.Unlock()
	if blind != "/dev/sdb: BitLocker, partition 3" {
		t.Fatalf("the job does not keep that the system could not be read: %q", blind)
	}
	var warns, nothing int
	for _, e := range readEvents(t, m.store.jobPath(j.ID)) {
		if e.Step != "guest.roles" {
			continue
		}
		if e.Level == "warn" && strings.Contains(e.Msg, "system volume is encrypted (/dev/sdb: BitLocker, partition 3)") && strings.Contains(e.Msg, "could NOT be looked at") &&
			strings.Contains(e.Msg, "rules for such machines were not applied. You decide") && strings.Contains(e.Msg, "if it is a domain controller") {
			warns++
		}
		if strings.Contains(e.Msg, "no domain controller") || strings.Contains(e.Msg, "nothing can be said") {
			nothing++
		}
	}
	if warns != 1 || nothing != 0 {
		t.Fatalf("the record: %d warning(s), %d line(s) saying nothing was found", warns, nothing)
	}
	h := reportPageOf(t, m, "job="+j.ID)
	if !strings.Contains(h, "Decide how this machine may be cut over") || !strings.Contains(h, "not known: the system volume is encrypted") || strings.Contains(h, "nothing found that decides") {
		t.Fatal("the report does not say it under what needs you, as the source keeps running")
	}
	// Shut down before the final copy: no rule would change the cutover.
	m.mu.Lock()
	j.SourceAfter, j.ShutdownSrc = "shutdown", true
	m.mu.Unlock()
	h = reportPageOf(t, m, "job="+j.ID)
	if strings.Contains(h, "Decide how this machine may be cut over") || !strings.Contains(h, "not known: the system volume is encrypted") {
		t.Fatal("said under what needs you although the source is shut down before the final copy")
	}
}

// A test start of a domain controller's copy is refused unless the person
// says the test VM stays off every network production can reach.
func TestDomainControllerTestStartNeedsAnIsolatedNetwork(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "dc-03", &Origin{Site: "local", Connection: "vc"})
	_ = n
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	// Not a domain controller: the usual answer (here: no copy yet).
	if err := m.Action(j.ID, "test-start", ""); err == nil || strings.Contains(err.Error(), "domain controller") {
		t.Fatalf("a machine without the role: %v", err)
	}
	m.mu.Lock()
	m.setRoles(j, dcRoles(), "copied-disks", time.Now().UTC(), false, n.Machine)
	m.mu.Unlock()
	if err := m.Action(j.ID, "test-start", ""); err == nil || !strings.Contains(err.Error(), "domain controller") || !strings.Contains(err.Error(), "isolated") {
		t.Fatalf("a domain controller's test start must be refused: %v", err)
	}
	if err := m.Action(j.ID, "test-start", "yes"); err == nil || !strings.Contains(err.Error(), "isolated") {
		t.Fatalf("only the word asked for counts: %v", err)
	}
	// With the word, the test start goes on to its own checks.
	if err := m.Action(j.ID, "test-start", "isolated"); err == nil || strings.Contains(err.Error(), "domain controller") {
		t.Fatalf("with the word: %v", err)
	}
}

// The copy's command carries the wish for a look only where it is wanted.
func TestLookIsAskedWithTheCopy(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "image", Disks: []inventory.Disk{{Name: "d0", Size: 1 << 30}}}}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), IPs: []string{"192.0.2.9"}}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t"}
	m.Jobs["j1"] = j
	opts := func(final bool) map[string]string {
		t.Helper()
		src.queue = nil
		j.State = "ready"
		if err := m.startPass(j, final); err != nil {
			t.Fatal(err)
		}
		for _, c := range src.queue {
			if c.Cmd == "sync" {
				return c.Options
			}
		}
		t.Fatal("no sync command")
		return nil
	}
	if o := opts(false); o[transfer.LookOption] != "1" {
		t.Fatalf("a copy of a source nothing runs in asks for the look: %v", o)
	}
	if o := opts(true); o[transfer.LookOption] != "" {
		t.Fatalf("a final copy must not: %v", o)
	}
	// A source hcimig runs in says it itself: never asked.
	src.Machine.Platform = "windows"
	if o := opts(false); o[transfer.LookOption] != "" {
		t.Fatalf("an agent's copy must not ask: %v", o)
	}
	// It turns out to be a domain controller: a final copy asked for in
	// any way is refused before anything is touched, a copy is not.
	src.Machine.Roles = dcRoles()
	if o := opts(false); o == nil {
		t.Fatal("a copy of a domain controller is a copy like any other")
	}
	m.passDone(j, &transfer.SendResult{}, "")
	passes := len(j.Passes)
	src.queue = nil
	err := m.startPass(j, true)
	if err == nil || !strings.Contains(err.Error(), "domain controller") || len(src.queue) != 0 || len(j.Passes) != passes || j.State == "cutover" {
		t.Fatalf("a final copy of a domain controller whose source runs on: %v (state %s, %d passes, %d commands)", err, j.State, len(j.Passes), len(src.queue))
	}
	j.RoleAck = &RoleAck{Kind: inventory.RoleDC, At: time.Now()}
	if err := m.startPass(j, true); err != nil {
		t.Fatalf("with the person's word: %v", err)
	}
}
