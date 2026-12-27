package manager

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/transfer"
)

// The console's reads run while reports, polls and the scheduler change the
// same jobs, nodes, checks and destinations. Run with the race detector
// (scripts/go.sh header) to see a read after the lock was let go.
func TestConsoleReadsWhileTheStateChanges(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	scaleFill(m, 40)
	m.mu.Lock()
	var src *Node
	var job *Job
	for _, j := range m.Jobs {
		if j.State == "syncing" {
			job, src = j, m.Nodes[j.SourceNode]
			break
		}
	}
	m.mu.Unlock()
	h := m.Handler()
	get := func(path string) {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+m.Admin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != 200 {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	loop := func(f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					f()
				}
			}
		}()
	}
	loop(func() { get("/api/state") })
	loop(func() { get("/api/connections/hci-000/check") })
	loop(func() { get("/api/destinations/dest-hci-000/check") })
	w := newStateLook()
	loop(func() { m.changedSince(w) })
	n := 0
	loop(func() {
		n++
		p := transfer.Progress{Disk: 0, Disks: 2, Scanned: int64(n) << 20, Phase: "syncing", ReadBytes: int64(n) << 20, ReadMS: int64(n)}
		m.report(src.ID, src.Secret, &Report{Job: job.ID, Progress: &p, Pass: job.PassNo, Log: "still copying"})
	})
	loop(func() {
		m.mu.Lock()
		m.Conns["hci-000"].Check.Set(compat.Check{ID: "check-1", Status: compat.OK, Detail: time.Now().String()})
		m.Dests["dest-hci-000"].Image.Progress++
		m.save()
		m.mu.Unlock()
	})
	loop(func() { m.schedulerTick() })
	time.Sleep(300 * time.Millisecond)
	close(stop)
	wg.Wait()
	var v map[string]json.RawMessage
	if err := json.Unmarshal(m.View(), &v); err != nil || len(v["jobs"]) == 0 {
		t.Fatalf("the view does not read back: %v", err)
	}
	_ = http.StatusOK
}
