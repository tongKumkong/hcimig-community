package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/scp/scptest"
)

// "handover" on many machines runs as an operation: 202 at once, the
// results streamed into GET /api/machines/act/{id}.
func TestActHandoverOperation(t *testing.T) {
	m, srv := testManagerSCP(t)
	f := scpTestFake
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "vpc:sub-1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	f.FailAllocations(1, "Resource pool Pool-A: insufficient quota for CPU")
	cutOver(t, m, f, j, 0)
	if !j.SCP.Pending {
		t.Fatalf("not pending: %+v", j.SCP)
	}
	// Jobs not handed to SCP are refused one by one; a missing id at once.
	ids := []string{j.ID, "nope"}
	m.mu.Lock()
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("plain%d", i)
		m.Jobs[id] = &Job{ID: id, Name: "plain-" + id, State: "ready", SourceNode: "s1"}
		ids = append(ids, id)
	}
	m.mu.Unlock()
	b, _ := json.Marshal(map[string]interface{}{"action": "handover", "ids": ids})
	code, body := apiPost(t, m, srv.URL+"/api/machines/act", string(b))
	var op ActOp
	json.Unmarshal(body, &op)
	if code != 202 || op.ID == "" || op.Matched != 8 || len(op.Refused) != 1 || op.Refused[0].ID != "nope" {
		t.Fatalf("start: %d %s", code, body)
	}
	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	deadline := time.Now().Add(20 * time.Second)
	for op.State == "running" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		_, s := get(t, srv.URL+"/api/machines/act/"+op.ID, hdr)
		json.Unmarshal([]byte(s), &op)
	}
	if op.State != "done" || len(op.Done) != 1 || op.Done[0].ID != j.ID || len(op.Refused) != 7 || op.Finished == nil ||
		!strings.Contains(op.Progress, "1 of 8 done, 7 refused") {
		t.Fatalf("end: %+v", op)
	}
	for _, it := range op.Refused[1:] {
		if it.Reason != "this machine does not go to an SCP tenant: there is nothing to hand over" {
			t.Fatalf("reason %+v", it)
		}
	}
	m.mu.Lock()
	pending := j.SCP.Pending
	m.mu.Unlock()
	if pending || f.Server("vm-"+j.ID).Project != scptest.Tenant1 {
		t.Fatalf("not handed over: %+v", j.SCP)
	}
	if r, _ := get(t, srv.URL+"/api/machines/act/zzz", hdr); r.StatusCode != 404 {
		t.Fatalf("unknown op %d", r.StatusCode)
	}
	// The audit has one record per machine, tagged with the operation.
	_, s := get(t, srv.URL+"/api/audit?action=machines.handover", hdr)
	if strings.Count(s, op.ID) != 7 {
		t.Fatalf("audit: %s", s)
	}
}
