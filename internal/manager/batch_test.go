package manager

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

func apiPost(t *testing.T, m *Manager, url, body string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest("POST", url, bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+m.Admin)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hcimig", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	b.ReadFrom(resp.Body)
	return resp.StatusCode, b.Bytes()
}

// Who renames a destination or a wave holds the manager's lock and asks for that of the
// batches. A batch that adds machines must not ask for them the other way round: both
// waited for ever then, and with them every agent and every page.
func TestABatchKeepsTheOrderOfTheLocks(t *testing.T) {
	m, srv := testManager(t)
	var calls int32
	var rows []vmRow
	for i := 1; i <= 8; i++ {
		rows = append(rows, vmRow{Ref: fmt.Sprintf("vm-%d", i), Name: fmt.Sprintf("web%02d", i), Power: "poweredOn", Origin: &Origin{Cluster: "A"}})
	}
	connKinds["batch-locks"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "batch-locks") })
	m.locked(func() {
		m.Conns["lab"] = &Connection{Name: "lab", Kind: "batch-locks", URL: "https://vc.example.test/sdk", password: "x"}
		m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	})
	m.attachFn = func(c *Connection, ref, name string) error {
		m.register(&RegisterReq{Kind: "agent", Name: name, SourceURL: c.URL, VMRef: ref, Machine: &inventory.Machine{Platform: "vmware", OS: "Debian",
			Firmware: "bios", CPUs: 1, MemoryMB: 512, Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}, "127.0.0.1")
		return nil
	}
	code, body := apiPost(t, m, srv.URL+"/api/jobs/batch", `{"connection":"lab","select":{"cluster":"A"},"setup":{"destination":"hci-a"}}`)
	var b Batch
	json.Unmarshal(body, &b)
	if code != 202 || b.Total != 8 {
		t.Fatalf("%d %s", code, body)
	}
	// The agents that ask for work: with them the manager's lock goes to whoever waited longest.
	var over atomic.Bool
	defer over.Store(true)
	for i := 0; i < 8; i++ {
		go func() {
			for !over.Load() {
				m.locked(func() { time.Sleep(300 * time.Microsecond) })
			}
		}()
	}
	free, state := true, "running"
	for end := time.Now().Add(20 * time.Second); free && state == "running" && time.Now().Before(end); {
		m.mu.Lock() // as whoever renames
		free = m.bt.mu.TryLock()
		for i := 0; i < 100 && !free; i++ {
			time.Sleep(time.Millisecond)
			free = m.bt.mu.TryLock()
		}
		if free {
			state = m.bt.byID[b.ID].State
			m.bt.mu.Unlock()
		}
		m.mu.Unlock()
	}
	over.Store(true)
	if b = waitBatch(t, m, srv.URL, b.ID); !free || b.State != "done" || b.Added != 8 {
		t.Errorf("the lock of the batches was free for whoever has the manager's: %v. The batch: %s, %s", free, b.State, b.Progress)
	}
}

func TestBatchAddAndAct(t *testing.T) {
	m, srv := testManager(t)
	var calls int32
	var rows []vmRow
	for i := 1; i <= 30; i++ {
		cl := "A"
		if i > 20 {
			cl = "B"
		}
		rows = append(rows, vmRow{Ref: fmt.Sprintf("vm-%d", i), Name: fmt.Sprintf("web%02d", i), Power: "poweredOn", Origin: &Origin{Cluster: cl}})
	}
	rows[4].Blocked = "hs.blk.unread"
	connKinds["batch-test"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "batch-test") })
	m.mu.Lock()
	m.Conns["lab"] = &Connection{Name: "lab", Kind: "batch-test", URL: "https://vc.lab/sdk", password: "x"}
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.Dests["hci-b"] = &Destination{Name: "hci-b", Driver: "auto-test"}
	m.mu.Unlock()
	var attached int32
	m.attachFn = func(c *Connection, ref, name string) error {
		atomic.AddInt32(&attached, 1)
		if ref == "vm-7" {
			return errors.New("the platform refused")
		}
		go func() {
			time.Sleep(20 * time.Millisecond)
			m.register(&RegisterReq{Kind: "agent", Name: name, SourceURL: c.URL, VMRef: ref, Machine: &inventory.Machine{Platform: "vmware", OS: "Debian",
				Firmware: "bios", CPUs: 1, MemoryMB: 512, Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}, "127.0.0.1")
		}()
		return nil
	}

	// Several real destinations and none named: refused with their names.
	if code, body := apiPost(t, m, srv.URL+"/api/jobs/batch", `{"connection":"lab","select":{"cluster":"A"}}`); code != 400 || !bytes.Contains(body, []byte("hci-a, hci-b")) {
		t.Fatalf("%d %s", code, body)
	}
	code, body := apiPost(t, m, srv.URL+"/api/jobs/batch", `{"key":"k1","connection":"lab","select":{"cluster":"A"},"setup":{"destination":"hci-a","interval_min":60}}`)
	var b Batch
	json.Unmarshal(body, &b)
	if code != 202 || b.Total != 20 || b.Refused != 1 || b.ID == "" {
		t.Fatalf("%d %s", code, body)
	}
	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	deadline := time.Now().Add(20 * time.Second)
	for b.State == "running" && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		_, s := get(t, srv.URL+"/api/jobs/batch/"+b.ID, hdr)
		json.Unmarshal([]byte(s), &b)
	}
	if b.State != "done" || b.Added != 18 || b.Refused != 2 || b.Progress != "18 of 20 added (0 already there, 2 not added)" {
		t.Fatalf("batch %+v", b)
	}
	for _, it := range b.Items {
		if it.Ref == "vm-7" && (it.State != "refused" || it.Reason != "the platform refused") {
			t.Fatalf("vm-7: %+v", it)
		}
	}
	// With rows=1 the answer carries what the page adds to its lists.
	_, s := get(t, srv.URL+"/api/jobs/batch/"+b.ID+"?rows=1", hdr)
	var br struct {
		JobIDs []string     `json:"job_ids"`
		Rows   []machineRow `json:"rows"`
	}
	json.Unmarshal([]byte(s), &br)
	if len(br.JobIDs) != 18 || len(br.Rows) != 18 || br.Rows[0].ID == "" || br.Rows[0].Destination != "hci-a" || br.Rows[0].Status == "" {
		t.Fatalf("rows=1: %d ids, %d rows: %.300s", len(br.JobIDs), len(br.Rows), s)
	}
	// The same key again: the same batch, nothing started twice.
	before := atomic.LoadInt32(&attached)
	code, body = apiPost(t, m, srv.URL+"/api/jobs/batch", `{"key":"k1","connection":"lab","select":{"cluster":"A"},"setup":{"destination":"hci-a"}}`)
	var b2 Batch
	json.Unmarshal(body, &b2)
	if code != 200 || b2.ID != b.ID {
		t.Fatalf("again: %d %s", code, body)
	}
	// Without the key: the added VMs are skipped, not added twice.
	code, body = apiPost(t, m, srv.URL+"/api/jobs/batch", `{"connection":"lab","refs":["vm-1","vm-2","vm-404"],"setup":{"destination":"hci-a"}}`)
	json.Unmarshal(body, &b2)
	if code != 202 || b2.Skipped != 2 || b2.Refused != 1 || b2.State != "done" || atomic.LoadInt32(&attached) != before {
		t.Fatalf("again without key: %d %s", code, body)
	}
	m.mu.Lock()
	jobs := len(m.Jobs)
	var one *Job
	for _, j := range m.Jobs {
		one = j
	}
	m.mu.Unlock()
	if jobs != 18 || one.Destination != "hci-a" || one.IntervalMin != 60 || one.Origin == nil || one.Origin.Cluster != "A" {
		t.Fatalf("%d jobs, %+v", jobs, one)
	}

	// Act on a filter: the count must be what the caller saw.
	if code, body := apiPost(t, m, srv.URL+"/api/machines/act", `{"action":"pause","filter":{"cluster":["A"]},"expect":5}`); code != 409 {
		t.Fatalf("%d %s", code, body)
	}
	code, body = apiPost(t, m, srv.URL+"/api/machines/act", `{"action":"pause","filter":{"cluster":["A"]},"expect":18}`)
	var res ActResult
	json.Unmarshal(body, &res)
	if code != 200 || res.Matched != 18 || len(res.Done) != 18 || len(res.Refused) != 0 {
		t.Fatalf("pause: %d %s", code, body)
	}
	m.mu.Lock()
	paused := one.Paused
	m.mu.Unlock()
	if !paused {
		t.Fatal("not paused")
	}
	code, body = apiPost(t, m, srv.URL+"/api/machines/act", fmt.Sprintf(`{"action":"remove","ids":[%q,"nope"]}`, one.ID))
	json.Unmarshal(body, &res)
	if code != 200 || len(res.Done) != 1 || len(res.Refused) != 1 || res.Refused[0].Reason != "no such machine" {
		t.Fatalf("remove: %d %s", code, body)
	}
	_, s = get(t, srv.URL+"/api/audit?action=machines.remove", hdr)
	if !bytes.Contains([]byte(s), []byte(one.ID)) {
		t.Fatalf("audit %s", s)
	}
}
