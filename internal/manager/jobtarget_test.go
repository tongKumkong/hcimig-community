package manager

import (
	"net/http/httptest"
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/scp/scptest"
)

func TestJobTargetChange(t *testing.T) {
	m, _ := scpSetup(t, t.TempDir())
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:31")
	scpNode(m, "s2", "00:50:56:00:00:32")
	m.Dests["hci-b"] = &Destination{Name: "hci-b", Driver: "auto-test"}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Destination: "hci-b"})
	if err != nil {
		t.Fatal(err)
	}
	// To an SCP tenant: checked as at creation (tenant, networks, class).
	code, b := apiDo(t, m, "PUT", srv.URL+"/api/jobs/"+j.ID+"/target",
		`{"pool":"`+scptest.PoolA+`","tenant":"tenant-one","group":"finance","create_group":true,"cards":[{"network":"one-vpc / one-subnet (192.168.77.0/24)","ip":"192.168.77.51"}]}`)
	m.mu.Lock()
	ok := j.Target != nil && j.Target.Tenant == scptest.Tenant1 && j.SCP != nil && j.SCP.State == "waiting" && j.Destination == "hci-itg"
	m.mu.Unlock()
	if code != 200 || !ok {
		t.Fatalf("to SCP: %d %s %+v", code, b, j.Target)
	}
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/jobs/"+j.ID+"/target", `{"pool":"`+scptest.PoolA+`","tenant":"no-such-tenant"}`); code != 400 {
		t.Fatalf("a wrong tenant: %d %s", code, b)
	}
	// Back to a plain destination.
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/jobs/"+j.ID+"/target", `{"destination":"hci-b"}`); code != 200 || !strings.Contains(string(b), `"destination":"hci-b"`) {
		t.Fatalf("back: %d %s", code, b)
	}
	m.mu.Lock()
	if j.SCP != nil {
		t.Fatal("the hand-over stays after leaving SCP")
	}
	// The new VM exists: another destination needs a new VM.
	j.VM = &dest.VM{ID: "vm-1", Name: j.Name}
	m.mu.Unlock()
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/jobs/"+j.ID+"/target", `{"destination":"hci-itg"}`); code != 400 || !strings.Contains(string(b), "already exists") {
		t.Fatalf("with a VM: %d %s", code, b)
	}
	// Through act. A datastore for a VM that exists would move nothing:
	// refused with the reason, also from "as the destination".
	code, b = apiPost(t, m, srv.URL+"/api/machines/act", `{"action":"set-target","arg":"{\"destination\":\"hci-b\",\"datastore\":\"DS2\"}","ids":["`+j.ID+`"]}`)
	if code != 200 || !strings.Contains(string(b), `"done":[]`) || !strings.Contains(string(b), "already exists on the datastore its destination chose, and hcimig does not move it") {
		t.Fatalf("act, a datastore for a made VM: %d %s", code, b)
	}
	// Without one it is taken; then the cutover closes it.
	code, b = apiPost(t, m, srv.URL+"/api/machines/act", `{"action":"set-target","arg":"{\"destination\":\"hci-b\"}","ids":["`+j.ID+`"]}`)
	if code != 200 || !strings.Contains(string(b), `"done":[{"id":"`+j.ID) {
		t.Fatalf("act: %d %s", code, b)
	}
	m.mu.Lock()
	j.State = "cutover"
	m.mu.Unlock()
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/jobs/"+j.ID+"/target", `{"destination":"hci-b"}`); code != 400 || !strings.Contains(string(b), "cutover has started") {
		t.Fatalf("during the cutover: %d %s", code, b)
	}
	_, a := apiDo(t, m, "GET", srv.URL+"/api/audit?action=job.target", "")
	if strings.Count(string(a), `"action":"job.target"`) < 4 {
		t.Fatalf("audit: %s", a)
	}
}

// Corrected mapping rules are applied again to the machines they placed,
// when a person asks, and only until the new VM is made; a place chosen for
// a machine is never overridden; All machines filters by the rule.
func TestApplyTheRulesAgain(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.Dests["hci-b"] = &Destination{Name: "hci-b", Driver: "auto-test"}
	for _, id := range []string{"r1", "r2", "r3"} {
		mapNode(m, id, "web-"+id, &Origin{Site: "local", Folder: "Web"})
	}
	// The rule as first written: the Web folder to hci-a (the mistake).
	m.Mappings = &Mappings{Version: 1, Rules: []*MappingRule{{Name: "web", Match: MappingMatch{Folder: "Web"}, Target: Target{Destination: "hci-a"}}}}
	m.mu.Unlock()
	j1, err := m.CreateJob(&Job{SourceNode: "r1"})
	if err != nil || j1.Destination != "hci-a" || ruleName(j1.Target.Rule) != "web" {
		t.Fatalf("placed by the rule: %v %+v", err, j1)
	}
	j2, _ := m.CreateJob(&Job{SourceNode: "r2"})
	// r3: a person chose its place.
	j3, err := m.CreateJob(&Job{SourceNode: "r3", Target: &Target{Destination: "hci-a"}})
	if err != nil {
		t.Fatal(err)
	}
	// j2's new VM exists already.
	m.mu.Lock()
	m.Jobs[j2.ID].VM = &dest.VM{ID: "9", Name: "web-r2"}
	// The rule is corrected: the Web folder goes to hci-b.
	m.Mappings.Rules[0].Target.Destination = "hci-b"
	m.mu.Unlock()

	// The list filters by the rule that placed a machine.
	code, b := apiDo(t, m, "GET", srv.URL+"/api/machines?rule=web", "")
	if code != 200 || !strings.Contains(string(b), `"total":2`) || !strings.Contains(string(b), `"rule":"web"`) {
		t.Fatalf("filter by rule: %d %s", code, b)
	}
	code, b = apiPost(t, m, srv.URL+"/api/machines/act", `{"action":"apply-rules","ids":["`+j1.ID+`","`+j2.ID+`","`+j3.ID+`"]}`)
	if code != 200 {
		t.Fatalf("apply-rules: %d %s", code, b)
	}
	out := string(b)
	if !strings.Contains(out, "already exists: the rules are applied again only to machines whose new VM is not made yet") ||
		!strings.Contains(out, "was chosen for it, not by a rule") {
		t.Fatalf("the two refusals: %s", out)
	}
	m.mu.Lock()
	a, bb, c := m.Jobs[j1.ID], m.Jobs[j2.ID], m.Jobs[j3.ID]
	if a.Destination != "hci-b" || a.Target.Destination != "hci-b" || ruleName(a.Target.Rule) != "web" {
		t.Fatalf("r1 was not placed again: %+v", a.Target)
	}
	if bb.Destination != "hci-a" || c.Destination != "hci-a" {
		t.Fatalf("a made VM or a chosen place was moved: %s %s", bb.Destination, c.Destination)
	}
	said := false
	for _, l := range a.Log {
		if strings.Contains(l, "the mapping rules were applied again") {
			said = true
		}
	}
	m.mu.Unlock()
	if !said {
		t.Fatal("the machine's record does not say the rules were applied again")
	}
	// Again: nothing changes, and the answer says so.
	code, b = apiPost(t, m, srv.URL+"/api/machines/act", `{"action":"apply-rules","ids":["`+j1.ID+`"]}`)
	if code != 200 || !strings.Contains(string(b), `"note":"unchanged"`) {
		t.Fatalf("unchanged: %d %s", code, b)
	}
}
