package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

func portList(ps []AnswerPort) string {
	var l []string
	for _, p := range ps {
		l = append(l, p.String())
	}
	return strings.Join(l, " ")
}

// tickUntil lets the scheduler look until ok; the lock is not held.
func tickUntil(t *testing.T, m *Manager, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 1000; i++ {
		m.mu.Lock()
		m.checkTick()
		done := ok()
		m.mu.Unlock()
		if done {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("waited in vain for %s", what)
}

// "Checked" means that what accepted connections before the cutover accepts
// them again. File sharing and Remote Desktop accept as soon as Windows
// runs: until 2026-12-24 that was enough, the page said "Migrated, checked"
// and the next tier of a group started while the database was still down.
func TestCheckedMeansTheServicesAnswerAgain(t *testing.T) {
	oldSoon, oldWait := answerSoon, groupTierWait
	answerSoon, groupTierWait = 5*time.Millisecond, 0
	t.Cleanup(func() { answerSoon, groupTierWait = oldSoon, oldWait })
	for _, x := range []struct {
		name  string
		comes bool // the database starts, later than its system
	}{{"late", true}, {"never", false}} {
		t.Run(x.name, func(t *testing.T) {
			r := newCheckRig(t)
			m := r.m
			setDial(t, map[string]string{"192.0.2.50:3389": "accepted", "192.0.2.50:445": "accepted", "192.0.2.50:1433": "accepted"})
			src := r.source("src-db", "192.0.2.50", false, "Windows Server 2019")
			src.Machine.Listens = []inventory.Listen{{Port: 445, By: "System"}, {Port: 1433, By: "sqlservr"}, {Port: 8443, By: "tomcat9"}} // 8443: the manager may not get there
			j := &Job{ID: "db", Name: "db", Destination: "d", State: "synced", StartDest: true, SourceNode: src.ID, SourceAfter: "shutdown",
				VM: &dest.VM{ID: "1", Name: "db"}, Spec: &dest.VMSpec{Name: "db", DiskMB: []int64{1000}}, Passes: []Pass{{Final: true}}}
			m.mu.Lock()
			m.Jobs[j.ID] = j
			m.answerBeforeStart(j)
			m.mu.Unlock()
			tickUntil(t, m, "the look before the cutover", func() bool { return j.AnswerBefore != nil })

			m.mu.Lock()
			if got := portList(j.AnswerBefore.Open); got != "3389 445 (System) 1433 (sqlservr)" {
				t.Fatalf("accepted before: %q", got)
			}
			setDial(t, map[string]string{"192.0.2.50:3389": "accepted", "192.0.2.50:445": "accepted"})
			j.State = "cutover"
			m.passDone(j, &transfer.SendResult{FinalizeOK: true}, "")
			g, mem := &AppGroup{Name: "g"}, &GroupMember{}
			j.Tools = "running"
			m.checkUp(j, "the platform reports its guest tools from inside the VM")
			if up, why := m.memberUp(g, j, mem, time.Now()); j.Check.State != checkPending || up || !strings.Contains(why, "1433 (sqlservr)") {
				t.Fatalf("the tools answer, the ports were not asked yet: %s, up %v (%s)", j.Check.State, up, why)
			}
			m.mu.Unlock()

			tickUntil(t, m, "a look that finds a port missing", func() bool { return strings.HasPrefix(j.Check.row(rowAnswers).Text, answersPartly) })
			m.mu.Lock()
			up, why := m.memberUp(g, j, mem, time.Now())
			if j.Check.State != checkPending || up || !strings.Contains(why, "but port 1433 (sqlservr), which accepted connections before the cutover, does not yet") || j.Check.Looks != 0 {
				t.Fatalf("the database is down: %s, up %v (%s), %d looks", j.Check.State, up, why, j.Check.Looks)
			}
			m.mu.Unlock()

			if x.comes {
				setDial(t, map[string]string{"192.0.2.50:3389": "accepted", "192.0.2.50:445": "accepted", "192.0.2.50:1433": "accepted"})
				tickUntil(t, m, "the check", func() bool { return j.Check.State == checkOK })
				m.mu.Lock()
				defer m.mu.Unlock()
				rowIs(t, j, rowAnswers, rowChecked, "That is every port on which the source accepted before the cutover")
				if up, _ := m.memberUp(g, j, mem, time.Now()); !up || j.Check.answerOpen() {
					t.Fatalf("the tier is up now: %v %+v", up, j.Check)
				}
				return
			}
			// It never comes: the last look says so, by name.
			m.mu.Lock()
			j.Check.Since = time.Now().Add(-answerAt[len(answerAt)-1] - time.Second)
			m.mu.Unlock()
			tickUntil(t, m, "the last look", func() bool { return j.Check.State == checkLook })
			m.mu.Lock()
			defer m.mu.Unlock()
			rowIs(t, j, rowAnswers, rowLook, "does not accept connections on port 1433 (sqlservr), as the source did before the cutover")
			if n := logCount(j, "not yet with everything"); n != 1 {
				t.Fatalf("%d lines about the looks in between, want 1", n)
			}
		})
	}
}

// A manager that has no way into the new VM's network does not keep a
// machine unchecked, or a tier waiting, for longer than a few looks.
func TestAMuteAddressDoesNotKeepTheCheckOpen(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	r.source("src-far", "192.0.2.50", false, "Windows Server 2019")
	j := r.cut(t, "far", "", func(j *Job) {
		j.SourceAfter = "shutdown"
		j.AnswerBefore = &AnswerLook{Addr: "192.0.2.50", Port: 1433, How: "accepted", At: time.Now().UTC(), Open: []AnswerPort{{Port: 1433, By: "sqlservr"}}}
	})
	m.checkUp(j, "the platform reports its guest tools from inside the VM")
	none := AnswerLook{Addr: "192.0.2.50", How: "none", At: time.Now().UTC()}
	for n := 1; n <= answerMute; n++ {
		if j.Check.State != checkPending {
			t.Fatalf("before look %d: %s", n, j.Check.State)
		}
		m.answerSaid(j, none, n)
	}
	if j.Check.State != checkOK || !j.Check.answerOpen() {
		t.Fatalf("after %d mute looks: %+v", answerMute, j.Check)
	}
	// Something answers after all: a port that is missing then does not take
	// the word back before the last look.
	some := AnswerLook{Addr: "192.0.2.50", Port: 445, How: "accepted", At: time.Now().UTC(), Open: []AnswerPort{{Port: 445}}}
	m.answerSaid(j, some, answerMute+1)
	if j.Check.State != checkOK || j.checkNext.Before(j.Check.Since.Add(answerAt[answerMute+1])) {
		t.Fatalf("a word taken back: %+v", j.Check)
	}
	m.answerSaid(j, some, len(answerAt))
	rowIs(t, j, rowAnswers, rowLook, "port 1433 (sqlservr)")
}

// What is asked: the usual ports, where its roles listen (a source read
// through its platform lists none), what the agent says; never a range.
func TestPortsBeforeTheCutover(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	src := r.source("src-p", "192.0.2.50", true, "Windows Server 2019")
	j := &Job{ID: "p", SourceNode: src.ID, GuestRoles: &GuestRoles{Roles: []inventory.Role{
		{Kind: inventory.RoleSQL, Name: "MSSQLSERVER"}, {Kind: inventory.RoleSQL, Name: "ERP"}, {Kind: inventory.RoleCluster}}}}
	if got, want := portList(m.portsBefore(j)), "3389 445 135 5985 443 80 1433 (SQL Server (default instance))"; got != want {
		t.Fatalf("read through its platform: %q, want %q", got, want)
	}
	src.Machine.Listens = []inventory.Listen{{Port: 1433, By: "sqlservr"}, {Port: 445, By: "System"}}
	if got, want := portList(m.portsBefore(j)), "3389 445 (System) 135 5985 443 80 1433 (sqlservr)"; got != want {
		t.Fatalf("with an agent: %q, want %q", got, want)
	}
	for p := 2000; p < 2100; p++ {
		src.Machine.Listens = append(src.Machine.Listens, inventory.Listen{Port: p})
	}
	if got := m.portsBefore(j); len(got) != answerPortsMost {
		t.Fatalf("%d ports", len(got))
	}
	// A look from before this version, or none: the usual ports, and the
	// first that accepts is enough, as it was.
	j.AnswerBefore = &AnswerLook{Addr: "192.0.2.50", Port: 3389, How: "accepted"}
	if ports, all := m.portsAfter(j); all || fmt.Sprint(portList(ports)) != "3389 445 135 5985 443 80" {
		t.Fatalf("after: %v %v", ports, all)
	}
}

// A new VM with a new address from DHCP: the looks begin when its system
// names the address, and its ports are compared with those of the old one.
func TestLooksBeginWhenTheNewSystemNamesItsAddress(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	setDial(t, map[string]string{"192.0.2.77:22": "accepted", "192.0.2.77:5432": "accepted"})
	m.mu.Lock()
	r.source("src-dhcp", "192.0.2.50", false, "Rocky Linux 9")
	j := r.cut(t, "dhcp", "[finalize] RESULT network=dhcp (nothing to restore)\n", func(j *Job) {
		j.SourceAfter = "shutdown"
		j.AnswerBefore = &AnswerLook{Addr: "192.0.2.50", Port: 22, How: "accepted", At: time.Now().UTC(), Open: []AnswerPort{{Port: 22}, {Port: 5432, By: "postgres"}}}
	})
	rowIs(t, j, rowAnswers, rowUnknown, notLookedAt+"the source had 192.0.2.50 from DHCP")
	m.toolsReportIn(j, &toolsReportIn{Event: "start", Env: map[string]string{"addrs": "52:54:00:00:00:02=192.0.2.77/24"}}, time.Now())
	if j.Check.State != checkPending {
		t.Errorf("its ports were not asked yet: %+v", j.Check)
	}
	m.mu.Unlock()
	tickUntil(t, m, "the look at the new address", func() bool { return j.Check.State == checkOK })
	m.mu.Lock()
	defer m.mu.Unlock()
	rowIs(t, j, rowAnswers, rowChecked, "192.0.2.77 accepted connections on ports 22 and 5432 (postgres)")
}
