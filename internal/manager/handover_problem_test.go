package manager

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/scp/scptest"
)

// A cutover whose hand-over failed is a problem for somebody: in the
// problem group with turn "you", cause handover:<tenant>, the two actions,
// counted in the summary and its wave; it leaves the group once "start
// anyway" is chosen (done, with a note) or a hand-over works.
func TestHandoverFailedIsAProblem(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	srv := httptest.NewServer(m.Handler())
	t.Cleanup(srv.Close)
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	if m.Waves == nil {
		m.Waves = map[string]*Wave{}
	}
	m.Waves["wave-one"] = &Wave{Name: "wave-one"}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Wave: "wave-one", Target: &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "vpc:sub-1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	f.FailAllocations(1, "Resource pool "+scptest.PoolA+": insufficient quota for CPU")
	cutOver(t, m, f, j, 0)
	if !j.SCP.Pending || strings.Contains(j.Detail, scptest.PoolA) || !strings.Contains(j.Detail, "Resource pool Pool-A") {
		t.Fatalf("detail: %q %+v", j.Detail, j.SCP)
	}
	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	row := func() machineRow {
		_, s := get(t, srv.URL+"/api/machines?q="+j.Name, hdr)
		var out struct {
			Rows []machineRow `json:"machines"`
		}
		json.Unmarshal([]byte(s), &out)
		for _, r := range out.Rows {
			if r.ID == j.ID {
				return r
			}
		}
		t.Fatalf("no row: %s", s)
		return machineRow{}
	}
	m.mu.Lock()
	m.gen++
	m.mu.Unlock()
	m.mc.mu.Lock()
	m.mc.set = nil
	m.mc.mu.Unlock()
	r := row()
	if r.Status != "handover-failed" || r.Group != "problem" || r.Turn != "you" || r.Cause != "handover:tenant-one" ||
		strings.Join(r.Actions, ",") != "handover,start-anyway" || causeText(r.Cause) != "Cut over, not yet in tenant tenant-one" {
		t.Fatalf("row: %+v", r)
	}
	var sum struct {
		Groups   map[string]int `json:"groups"`
		Turns    map[string]int `json:"turns"`
		Problems []struct {
			Cause string `json:"cause"`
			Count int    `json:"count"`
		} `json:"problems"`
	}
	_, s := get(t, srv.URL+"/api/summary", hdr)
	json.Unmarshal([]byte(s), &sum)
	if sum.Groups["problem"] != 1 || sum.Turns["you"] < 1 || len(sum.Problems) != 1 || sum.Problems[0].Cause != "handover:tenant-one" {
		t.Fatalf("summary: %s", s)
	}
	var wv struct {
		Waves []waveView `json:"waves"`
	}
	_, s = get(t, srv.URL+"/api/waves", hdr)
	json.Unmarshal([]byte(s), &wv)
	if len(wv.Waves) != 1 || wv.Waves[0].Counts.Problems != 1 || wv.Waves[0].Counts.Done != 0 || wv.Waves[0].State == "done" {
		t.Fatalf("wave: %s", s)
	}
	// Start outside the tenant: done, with a quiet note; no problem any more.
	req, _ := http.NewRequest("POST", srv.URL+"/api/machines/act", strings.NewReader(`{"action":"start-anyway","ids":["`+j.ID+`"]}`))
	req.Header.Set("Authorization", "Bearer "+m.Admin)
	req.Header.Set("X-Hcimig", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("start-anyway: %v %v", err, resp)
	}
	resp.Body.Close()
	m.mu.Lock()
	m.gen++
	m.mu.Unlock()
	m.mc.mu.Lock()
	m.mc.set = nil
	m.mc.mu.Unlock()
	r = row()
	if r.Status != "done" || r.Group != "done" || r.Cause != "" || !strings.Contains(r.Note, "not yet in tenant tenant-one") {
		t.Fatalf("after start anyway: %+v", r)
	}
	_, s = get(t, srv.URL+"/api/summary", hdr)
	sum.Problems = nil
	json.Unmarshal([]byte(s), &sum)
	if sum.Groups["problem"] != 0 || len(sum.Problems) != 0 {
		t.Fatalf("summary after: %s", s)
	}
	if got := poolNamed(&Target{Pool: "2ec9-pool-id", PoolName: "Pool-A"}, "no VM in pool 2ec9-pool-id"); got != "no VM in pool Pool-A" {
		t.Fatal(got)
	}
}

// The Cut over dialog's check asks SCP first: a tenant whose quota no
// longer takes the machine is said before a person confirms, and a tenant
// with room is said too.
func TestCutoverCheckAsksSCP(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "vpc:sub-1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	// As after its copies: in sync, waiting for the hand-over.
	j.State, j.SCP = "synced", &Handover{Connection: "scp", State: "waiting"}
	c := m.cutoverCheckOf(j)
	m.mu.Unlock()
	if !c.SCPAsked || c.SCP != "" {
		t.Fatalf("a tenant with room: %+v", c)
	}
	// The tenant's CPU quota is used up since.
	f.SetQuota(scptest.Tenant1, "cores", scptest.PoolA, 8, 8, "")
	m.scpc.forget("scp")
	if _, err := m.scpReadInventory("scp", 0); err != nil {
		t.Fatal(err)
	}
	// The manager's copy of the tenant is read again in the background;
	// until it is there the check does not claim a refusal.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		m.mu.Lock()
		c = m.cutoverCheckOf(j)
		m.mu.Unlock()
		if c.SCP != "" || time.Now().After(deadline) {
			break
		}
	}
	if !c.SCPAsked || !strings.Contains(c.SCP, "cores left") || c.Can || !strings.HasPrefix(c.NotNow, "the source is not reporting") && !strings.HasPrefix(c.NotNow, "the new VM is not reporting") && !strings.HasPrefix(c.NotNow, "SCP would not take the new VM: ") {
		t.Fatalf("a tenant without room: asked %v scp %q can %v not_now %q", c.SCPAsked, c.SCP, c.Can, c.NotNow)
	}
}
