package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

const apartWords = "a ping from the source's site to the new VM takes 21 ms"

// A machine with a database or shared folders whose new VM is at another site: it is said
// once in the check before starting and stands in the dialogs, whichever of the two places
// the manager is at. Otherwise nothing is said.
func TestANewVMFarFromWhatWorksWithItsSource(t *testing.T) {
	db := []inventory.Role{{Kind: inventory.RoleSQL, Name: "POS", State: inventory.RoleRunning}}
	for _, c := range []struct {
		name     string
		src, dst float64
		roles    []inventory.Role
		listens  []inventory.Listen
		via      string // the source is read there
		want     bool
	}{
		{"the manager is at the new place", 21.4, 0.3, db, nil, "", true},
		{"the manager is at the old place", 0.3, 21.4, db, nil, "", true},
		{"read by a collector over there", 21.4, 0.3, db, nil, "col1", true},
		{"both in one building", 0.3, 0.2, db, nil, "", false},
		{"another building of the town", 4.9, 0.3, db, nil, "", false},
		{"the manager is at a third place", 21.4, 9, db, nil, "", false},
		{"the source's distance is not known", 0, 0.3, db, nil, "", false},
		{"the new VM's is not", 21.4, 0, db, nil, "", false},
		{"an ordinary server", 21.4, 0.3, nil, nil, "", false},
		{"its database is stopped", 21.4, 0.3, []inventory.Role{{Kind: inventory.RoleSQL, State: inventory.RoleStopped}}, nil, "", false},
		{"only the machine itself asks it", 21.4, 0.3, []inventory.Role{{Kind: inventory.RoleMySQL}}, []inventory.Listen{{Port: 443, By: "nginx"}}, "", false},
		{"others ask it", 21.4, 0.3, []inventory.Role{{Kind: inventory.RoleMySQL}}, []inventory.Listen{{Port: 443, By: "nginx"}, {Port: 3306, By: "mysqld"}}, "", true},
	} {
		m, srv := testManager(t)
		j, n := agentRig(t, m, inventory.Machine{}, Job{})
		m.mu.Lock()
		now := m.now()
		m.now = func() time.Time { return now }
		n.Via, n.Machine.Listens = c.via, c.listens
		j.GuestRoles = &GuestRoles{Roles: c.roles}
		m.Nodes["new"] = &Node{ID: "new", Kind: "receiver", Remote: "198.51.100.20:1", RoundMS: c.dst, JobID: j.ID}
		j.Receiver = "new"
		// Another machine there says how far it is, too: the nearest counts.
		m.Nodes["by"] = &Node{ID: "by", Kind: "agent", Remote: "192.0.2.11:1", RoundMS: c.src}
		n.RoundMS = c.src * 3
		round := func() {
			m.mu.Unlock()
			m.schedulerTick()
			m.mu.Lock()
		}
		if c.via != "" {
			m.Nodes["by"].Via = c.via
		}
		round()
		round()
		now = now.Add(apartEvery)
		round()
		now = now.Add(apartEvery)
		round()
		said := preflightLines(j, apartWords)
		m.mu.Unlock()
		_, body := apiDo(t, m, "GET", srv.URL+"/api/jobs/"+j.ID+"/cutover-check", "")
		var k struct{ Roles []cutoverRole }
		json.Unmarshal(body, &k)
		r, want := dialogRow(k.Roles, "far"), 0
		if c.want {
			want = 1
		}
		if said != want || (r != nil) != c.want || r != nil && (r.Label != "21 ms" || !strings.HasPrefix(r.Note, apartWords)) {
			t.Errorf("%s: said %d time(s), in the dialog: %+v\n%s", c.name, said, r, strings.Join(j.Log, "\n"))
		}
	}
}

// It is said while it can still be tried: not when the cutover runs or is over, and not
// again after the manager was started again.
func TestAFarNewVMIsToldBeforeTheCutoverOnly(t *testing.T) {
	m, srv := testManager(t)
	j, n := agentRig(t, m, inventory.Machine{}, Job{})
	m.mu.Lock()
	now := m.now()
	m.now = func() time.Time { return now }
	n.RoundMS = 21.4
	j.GuestRoles = &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RoleFiles, State: inventory.RoleRunning}}}
	m.Nodes["new"] = &Node{ID: "new", Kind: "receiver", Remote: "198.51.100.20:1", RoundMS: 0.3, JobID: j.ID}
	j.Receiver = "new"
	for i, state := range []string{"cutover", "done", "synced"} {
		j.State = state
		m.apartTick()
		if i > 0 && preflightLines(j, apartWords) != 0 {
			t.Errorf("%s: the machines were gone through again within a minute", state)
		}
		now = now.Add(apartEvery)
		m.apartTick()
		if got := preflightLines(j, apartWords); got != i/2 {
			t.Errorf("%s: said %d time(s)", state, got)
		}
	}
	b, err := json.Marshal(j)
	m.mu.Unlock()
	if err != nil || !strings.Contains(string(b), `"apart_said":true`) {
		t.Errorf("not kept: %s (%v)", b, err)
	}
	if _, list := apiDo(t, m, "GET", srv.URL+"/api/state?slim=1", ""); strings.Contains(string(list), "apart_said") {
		t.Error("the manager's own note is in the list")
	}
}
