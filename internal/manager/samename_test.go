package manager

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// namedAt: a server of an estate with this computer name, whose new VM comes into the
// network net of the head office. n tells the machines apart.
func namedAt(m *Manager, id, called string, n byte, net string) *Job {
	ip := "192.0.2." + string('0'+n)
	mac := "00:50:56:00:00:0" + string('0'+n)
	m.Nodes["n"+id] = &Node{ID: "n" + id, Kind: "agent", Name: called, JobID: id, WAN: true, Remote: "198.51.100." + string('0'+n),
		Machine: &inventory.Machine{Platform: "windows", Hostname: called, OS: "Windows Server 2019 Standard", MachineID: "guid=" + id, NICs: []inventory.NIC{{MAC: mac, Addrs: []string{ip + "/24"}}}}}
	j := &Job{ID: id, Name: "estate-" + id, State: "synced", SourceNode: "n" + id, Destination: "hq", Created: time.Now().UTC(), Target: &Target{Cards: []CardTarget{{Network: net}}}}
	m.Jobs[id] = j
	return j
}

func nameRig(t *testing.T) (m *Manager, a, b *Job) {
	m, _ = testManager(t)
	m.mu.Lock()
	t.Cleanup(m.mu.Unlock)
	m.Dests["hq"] = &Destination{Name: "hq", Driver: "manual"}
	return m, namedAt(m, "1", "SERVER", 1, "Servers"), namedAt(m, "2", "server.estate.example", 2, "Servers")
}

func sameNow(m *Manager, j *Job) *sameName { m.pairsOld = nil; return m.aheadViewOf(j).SameName }

// The servers of two estates are called SERVER, and both come into the network of the head
// office: \\SERVER was one of them, now the one and now the other.
func TestTwoMachinesOfOneName(t *testing.T) {
	m, a, b := nameRig(t)
	if got := sameNow(m, a); !reflect.DeepEqual(got, &sameName{Name: "SERVER", With: []string{"estate-2"}, Network: "Servers"}) {
		t.Fatalf("%+v", got)
	}
	if got := sameNow(m, b); got == nil || got.Name != "server" || got.With[0] != "estate-1" {
		t.Fatalf("the other one: %+v", got)
	}
	out := map[string]interface{}{}
	m.putRight(out, []*Job{a, b})
	if s := out["same_name"].(*someJobs); s == nil || s.Count != 2 || s.Names[0] != "estate-1" {
		t.Fatalf("the wave: %+v", s)
	}
	// In a tenant of SCP the network has a name for people, and the VMs are made on another one.
	was := []*Target{a.Target, b.Target}
	for _, j := range []*Job{a, b} {
		j.Target = &Target{Pool: "p", Cards: []CardTarget{{Network: "vpc:1", Label: "HQ / Servers (192.0.2.0/24)"}}}
	}
	a.Made = &MadeWith{Networks: []string{"net-1"}}
	if got := sameNow(m, a); got == nil || got.Network != "HQ / Servers (192.0.2.0/24)" {
		t.Fatalf("in a tenant: %+v", got)
	}
	a.Made, a.Target, b.Target = nil, was[0], was[1]
	// One is there: the other one still hears it, the first one has it in the report.
	a.State = "cutover"
	if sameNow(m, a) != nil || sameNow(m, b) == nil {
		t.Fatal("during the cutover of one of them")
	}
	text := SameNameText("SERVER", []string{"estate-2", "estate-3"}, "Servers")
	if !strings.HasPrefix(text, "estate-2, estate-3 have the same computer name (SERVER) and the same network for their new VMs (Servers). ") {
		t.Fatal(text)
	}
}

func TestOneNameThatDisturbsNobody(t *testing.T) {
	for name, change := range map[string]func(m *Manager, a, b *Job, na, nb *Node){
		"another network":     func(m *Manager, a, b *Job, na, nb *Node) { b.Target.Cards[0].Network = "Guests" },
		"another destination": func(m *Manager, a, b *Job, na, nb *Node) { b.Destination = "branch" },
		"two tenants": func(m *Manager, a, b *Job, na, nb *Node) {
			a.Target = &Target{Pool: "p", Cards: []CardTarget{{Network: "vpc:1", Label: "VPC 1 / Subnet 1 (192.0.2.0/24)"}}}
			b.Target = &Target{Pool: "p", Cards: []CardTarget{{Network: "vpc:2", Label: "VPC 1 / Subnet 1 (192.0.2.0/24)"}}}
		},
		"another name":              func(m *Manager, a, b *Job, na, nb *Node) { nb.Machine.Hostname = "SERVER2" },
		"one machine, set up again": func(m *Manager, a, b *Job, na, nb *Node) { nb.Machine.NICs[0].MAC = na.Machine.NICs[0].MAC },
		"it cannot be told":         func(m *Manager, a, b *Job, na, nb *Node) { nb.Machine.NICs = nil },
		"in one network already":    func(m *Manager, a, b *Job, na, nb *Node) { nb.Remote = na.Remote },
		"a Linux that shares no folders": func(m *Manager, a, b *Job, na, nb *Node) {
			nb.Machine.Platform, nb.Machine.OS = "linux", "Ubuntu 22.04.4 LTS"
		},
		"a boot image that found no name": func(m *Manager, a, b *Job, na, nb *Node) {
			na.Machine.BootImage, nb.Machine.BootImage, na.Machine.Hostname, nb.Machine.Hostname = true, true, imageName, imageName
		},
		"what a platform calls its VM": func(m *Manager, a, b *Job, na, nb *Node) { nb.Machine.Platform = "vmware" },
		"those of another customer": func(m *Manager, a, b *Job, na, nb *Node) {
			a.Account, b.Account = "north", "south"
			to := Scope{Destinations: []string{"hq"}}
			m.Accounts = map[string]*Account{"north": {Name: "north", Role: RoleOperator, Scope: to}, "south": {Name: "south", Role: RoleOperator, Scope: to}}
		},
	} {
		m, _ := testManager(t)
		m.mu.Lock()
		m.Dests["hq"] = &Destination{Name: "hq", Driver: "manual"}
		a, b := namedAt(m, "1", "SERVER", 1, "Servers"), namedAt(m, "2", "SERVER", 2, "Servers")
		if sameNow(m, a) == nil {
			t.Fatalf("%s: nothing said before", name)
		}
		change(m, a, b, m.Nodes["n1"], m.Nodes["n2"])
		if got := sameNow(m, a); got != nil {
			t.Errorf("%s: %+v", name, got)
		}
		m.mu.Unlock()
	}
}

// Of a VM read through its platform the name is known when its disks are copied; and a
// Linux that shares folders is looked for by its name like a Windows.
func TestTheNameOnTheCopiedDisks(t *testing.T) {
	m, a, b := nameRig(t)
	n := m.Nodes["n2"]
	n.Machine.Platform, n.Machine.Hostname, n.Machine.OS = "vmware", "Estate 2 server", "Ubuntu 22.04.4 LTS"
	n.Machine.Listens = []inventory.Listen{{Port: 445, By: "smbd"}}
	if got := sameNow(m, a); got != nil {
		t.Fatalf("%+v", got)
	}
	b.Receiver = "r"
	m.Nodes["r"] = &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), JobID: b.ID}
	looked(m, b, time.Now(), &inventory.GuestLook{Hostname: "SERVER", OS: n.Machine.OS, Platform: "linux"})
	if got := sameNow(m, a); n.SeenName != "SERVER" || got == nil {
		t.Fatalf("%q %+v", n.SeenName, got)
	}
}

// The one that came later has it in the report, with the one that was there; it goes by
// itself when the new system says that it has another name.
func TestANameThatIsTakenIsInTheReport(t *testing.T) {
	m, a, b := nameRig(t)
	now := time.Now().UTC()
	over := func(j *Job, at time.Time) {
		j.State, j.NewLook = "done", &NewLook{Placed: true}
		j.Passes = []Pass{{Start: at, Seconds: 60, Final: true, OK: true}}
		j.Check = &AfterCheck{State: checkOK, Since: at}
	}
	over(a, now.Add(-2*time.Hour))
	over(b, now.Add(-time.Hour))
	m.pairsOld = nil
	if keys, _ := openKeys(m, a); contains(keys, "samename") {
		t.Fatalf("the first one: %v", keys)
	}
	if keys, _ := openKeys(m, b); !contains(keys, "samename") {
		t.Fatalf("the second one: %v", keys)
	}
	for _, l := range []string{"en", "th"} {
		if got := strings.Join(m.reportFacts(b).todo(reportWords[l]), "\n"); strings.Count(got, "(estate-1: server)") != 1 {
			t.Errorf("%s: %s", l, got)
		}
	}
	if again := m.nameSaid(b, "SERVER", now); again != openAgainLate {
		t.Fatalf("again %s", again)
	}
	if again := m.nameSaid(b, "ESTATE2.example", now.Add(time.Minute)); again != 0 || !strings.Contains(b.Log[len(b.Log)-1], "the new VM has another computer name now: ESTATE2.example (it was SERVER)") {
		t.Fatalf("again %s %q", again, b.Log)
	}
	if keys, _ := openKeys(m, b); contains(keys, "samename") {
		t.Fatalf("renamed: %v", keys)
	}
}

// The new system says its name with every word (cmd/hcimig-report, look).
func TestTheNewSystemSaysItsName(t *testing.T) {
	var in toolsReportIn
	if err := json.Unmarshal([]byte(`{"job": "1", "event": "look", "name": "ESTATE2", "open": {}}`), &in); err != nil || in.Name != "ESTATE2" {
		t.Fatalf("%+v %v", in, err)
	}
	m, _, b := nameRig(t)
	b.State = "done"
	w := httptest.NewRecorder()
	writeJSON(w, 200, m.nodeRowOf(m.Nodes["n2"]))
	if s := w.Body.String(); !strings.Contains(s, `"migrated":true`) && !strings.Contains(s, `"migrated": true`) || !strings.Contains(s, "00:50:56:00:00:02") {
		t.Fatal(s)
	}
}
