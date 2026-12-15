package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// A final copy ended by the agent because its connection was lost while
// the writes were paused is tried again by the manager as a new final copy
// (with a new pause), not treated as a failed freeze.
func TestPausedLostFinalCopyIsTriedAgain(t *testing.T) {
	text := transfer.PausedLostText + " (10:00:00) and did not come back within 30s: the writes were let go on after 31s and this final copy ends, nothing is adapted. A new final copy pauses them again: dial tcp: connection refused"
	if !transfer.IsPausedLost(text) || !networkFailure(text) {
		t.Fatalf("not taken as a lost connection: %q", text)
	}
	if networkFailure("freeze /var: operation not supported") {
		t.Fatal("a failed freeze is not a lost connection")
	}
}

// G1: preselected only where it fits and a database was found or the
// machine is in an application group; a person's "off" stays off.
func TestPauseHoldPreselected(t *testing.T) {
	m, j, src := pauseRig(t, "shutdown")
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(j.Params, "pause_hold")
	if holdPause(j, src) {
		t.Fatal("no database, no group: not preselected")
	}
	j.GuestRoles = &GuestRoles{At: time.Now(), From: "look", Roles: []inventory.Role{{Kind: inventory.RolePostgres, Evidence: "postgresql.service"}}}
	if !holdPause(j, src) {
		t.Fatal("PostgreSQL found: preselected")
	}
	v := pauseHoldViewOf(j, src)
	if v == nil || !v.On || v.Chosen != "" || !strings.Contains(v.Preset, "was found on it") {
		t.Fatalf("view %+v", v)
	}
	if l, held := pauseHoldLine(j, src); !strings.Contains(l, "preselected") || !held {
		t.Fatalf("line %q held %v", l, held)
	}
	if err := m.setSettings(j, settingsBy(`{"pause_hold": false}`, "anna")); err != nil {
		t.Fatal(err)
	}
	if holdPause(j, src) || j.PauseHoldBy != "anna" {
		t.Fatalf("turned off by a person: %v by %q", holdPause(j, src), j.PauseHoldBy)
	}
	if l, held := pauseHoldLine(j, src); !strings.Contains(l, "turned off by anna") || held {
		t.Fatalf("line %q held %v", l, held)
	}
	delete(j.Params, "pause_hold")
	j.GuestRoles = nil
	j.AppGroup = "shop"
	if !holdPause(j, src) {
		t.Fatal("in an application group: preselected")
	}
	if err := j.setAfter("keep"); err != nil {
		t.Fatal(err)
	}
	if holdPause(j, src) {
		t.Fatal("a source that stays in use is not kept paused")
	}
}

func srcEvent(j *Job, step, ph string, at time.Time) *trace.Event {
	return &trace.Event{T: at, Role: "source", Pass: j.PassNo, Step: step, Ph: ph, Level: trace.Info}
}

// G3 / G1(b): while the writes are paused the job says since when; the
// thaw ends that; a source shut down later says how long it ran on, as a
// warning with a database on it, and the report row is not "checked".
func TestWritesPausedAndRanOn(t *testing.T) {
	m, j, src := pauseRig(t, "shutdown")
	m.mu.Lock()
	defer m.mu.Unlock()
	j.Params = map[string]string{"pause_hold": "off"}
	j.GuestRoles = &GuestRoles{At: time.Now(), From: "look", Roles: []inventory.Role{{Kind: inventory.RoleMySQL, Evidence: "mariadb.service"}}}
	j.PassNo, j.final, j.State, j.Detail = 3, true, "cutover", "final pass running"
	t0 := time.Date(2026, 12, 10, 18, 28, 0, 0, time.UTC)
	if !m.sourceMoment(j, srcEvent(j, "source.freeze", trace.PhOK, t0)) || j.WritesPaused == nil || !strings.Contains(j.Detail, "writes on the source paused since") {
		t.Fatalf("after the freeze: %v %q", j.WritesPaused, j.Detail)
	}
	m.sourceMoment(j, srcEvent(j, "source.thaw", trace.PhOK, t0.Add(20*time.Second)))
	if j.WritesPaused != nil || j.Detail != "final pass running" || j.FinalLetGo == nil {
		t.Fatalf("after the thaw: %v %q", j.WritesPaused, j.Detail)
	}
	// Started from the boot image: the source's own system is off.
	src.Machine.BootImage = true
	m.recordRanOn(j, t0.Add(80*time.Second), false)
	if j.RanOn != nil {
		t.Fatalf("a boot image does not run on: %+v", j.RanOn)
	}
	src.Machine.BootImage = false
	m.recordRanOn(j, t0.Add(80*time.Second), false)
	if r := j.RanOn; r == nil || r.Seconds != 60 || r.Kept || r.DB == "" {
		t.Fatalf("ran on %+v", j.RanOn)
	}
	if !loggedIn(j, "the source went on running for 1 min 0 s after its final copy") || !loggedIn(j, "is not on the new VM") {
		t.Fatalf("record:\n%s", strings.Join(j.Log, "\n"))
	}
	j.State = "done"
	r := m.reportOf(j)
	r.Done, r.TrailRead = true, true
	found := false
	for _, g := range (reportCtx{w: reportWords["en"], z: time.UTC}).checks(r) {
		for _, row := range g.Rows {
			if strings.Contains(row.Ev, "went on running") {
				found = true
				if row.K != rsBad {
					t.Fatalf("the row for a database that ran on is %q", row.K)
				}
			}
		}
	}
	if !found {
		t.Fatal("the report does not say the source ran on")
	}
	_ = src
}

// I5 of release 141 (2026-12-11), a Windows domain controller with SQL
// Server and a stopped Windows Internal Database read by its agent: the
// warning named WID ("stopped") and not Active Directory, which ran and
// took writes, and advised pause_hold, which this kind of source cannot
// keep. Now: only what ran at the final copy, the directory included, and
// the advice that fits the source.
func TestRanOnNamesWhatRanAndFitsTheSource(t *testing.T) {
	m, j, src := pauseRig(t, "shutdown")
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Machine.Platform = "windows"
	j.Freeze = false
	j.Params = map[string]string{}
	j.GuestRoles = &GuestRoles{At: time.Now(), From: "source", Roles: []inventory.Role{
		{Kind: inventory.RoleDC, Evidence: "ProductType LanmanNT"},
		{Kind: inventory.RoleSQL, Name: "MICROSOFT##WID", Stop: []string{"MSSQL$MICROSOFT##WID"}, State: inventory.RoleStopped},
		{Kind: inventory.RoleSQL, Name: "SQLEXPRESS", Stop: []string{"MSSQL$SQLEXPRESS"}, State: inventory.RoleRunning},
	}}
	j.SrcSvcStopped = []string{"mssql$sqlexpress"} // stopped for the final copy
	j.PassNo, j.final, j.State = 6, true, "cutover"
	t0 := time.Date(2026, 12, 11, 5, 45, 48, 0, time.UTC)
	j.FinalMoment = &t0
	m.recordRanOn(j, t0.Add(6*time.Minute), false)
	r := j.RanOn
	if r == nil || r.DB != "Active Directory (domain controller)" || r.Advice != "services" {
		t.Fatalf("ran on %+v", r)
	}
	if !loggedIn(j, "Running on it at the final copy: Active Directory (domain controller)") || !loggedIn(j, "Services to stop before the final copy") || loggedIn(j, "pause_hold") || loggedIn(j, "Windows Internal Database") {
		t.Fatalf("record:\n%s", strings.Join(j.Log, "\n"))
	}
	j.State = "done"
	rep := m.reportOf(j)
	rep.Done, rep.TrailRead = true, true
	found := false
	for _, g := range (reportCtx{w: reportWords["en"], z: time.UTC}).checks(rep) {
		for _, row := range g.Rows {
			if strings.Contains(row.Ev, "went on running") {
				found = strings.Contains(row.Ev, "Active Directory") && strings.Contains(row.Ev, "migrate it powered off from the boot image") && !strings.Contains(row.Ev, "pause_hold")
			}
		}
	}
	if !found {
		t.Fatal("the report's row is not as wanted")
	}
	// SQL Server not stopped for it: named too; a Linux agent: pause_hold;
	// read through its platform: shut down before.
	j.SrcSvcStopped = nil
	if s := ranOnRoles(j, src); s != "Active Directory (domain controller), SQL Server (instance SQLEXPRESS)" {
		t.Fatal(s)
	}
	for p, want := range map[string]string{"linux": "pause_hold", "vmware": "shutdown", "windows": "services"} {
		if got := ranOnAdvice(&Node{Machine: &inventory.Machine{Platform: p}}); got != want {
			t.Errorf("%s: %q", p, got)
		}
	}
	if got := ranOnAdvice(&Node{Machine: &inventory.Machine{Platform: "windows", BootImage: true}}); got != "" {
		t.Errorf("boot image: %q", got)
	}
}
