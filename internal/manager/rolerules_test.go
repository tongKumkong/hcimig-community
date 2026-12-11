package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// V3, the lab 2026-12-11: a domain controller found on the copied disks by
// release 140 (a plain server with an empty NTDS key) stayed on the job
// after the update: the look is repeated only after 24 hours, so the
// cutover stayed refused and the report said domain controller. A look
// judged by older role rules (or with no version) is taken again at the
// next copy, and what it no longer finds is said.
func TestOldRoleRulesAreJudgedAgain(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "g1", &Origin{Site: "local", Connection: "vc"})
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// What release 140 left: judged an hour ago, no version.
	j.GuestRoles = &GuestRoles{At: time.Now().UTC().Add(-time.Hour), From: "copied-disks", Roles: []inventory.Role{{Kind: inventory.RoleDC, Evidence: "service NTDS (Active Directory Domain Services)"}}}
	j.RolesSaid = []string{inventory.RoleKey(j.GuestRoles.Roles[0])}
	if !m.lookWanted(j, n, false) {
		t.Fatal("a look judged by older role rules is taken again at the next copy")
	}
	if m.lookWanted(j, n, true) {
		t.Fatal("never by a final copy")
	}
	// The look by the current rules: a plain Windows Server.
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), JobID: j.ID}
	m.Nodes["r"] = rcv
	j.Receiver = "r"
	at := time.Now().UTC()
	raw, _ := json.Marshal(&transfer.Status{Phase: "idle", Guest: &inventory.GuestLook{Platform: "windows", OS: "Windows Server 2022 Standard", Facts: &inventory.GuestFacts{ProductType: "ServerNT"}}, GuestAt: &at})
	rcv.Status = raw
	m.lookStatus(rcv)
	if j.GuestRoles == nil || len(j.GuestRoles.Roles) != 0 || j.GuestRoles.Rules != roleRules {
		t.Fatalf("judged again: %+v", j.GuestRoles)
	}
	if m.dcHold(j) != "" {
		t.Fatal("the cutover is no longer refused")
	}
	if !strings.Contains(strings.Join(j.Log, "\n"), "no longer taken for domain controller (it was judged by the rules of an older release") {
		t.Fatalf("said: %v", j.Log)
	}
	if m.lookWanted(j, n, false) {
		t.Fatal("judged by the current rules and recent: not again")
	}
	// A role a person's machine has by the current rules stays as before.
	j.GuestRoles.Rules = roleRules
	if lookOutdated(j) {
		t.Fatal("current rules")
	}
	// Roles the source says of itself (an agent) are not a look: no version needed.
	j.GuestRoles = &GuestRoles{At: time.Now(), From: "source"}
	if lookOutdated(j) {
		t.Fatal("a source's own word is not a look at copied disks")
	}
}
