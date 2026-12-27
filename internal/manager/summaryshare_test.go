package manager

import (
	"encoding/json"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// Every open start page asks for the summary when something has changed, all at the same
// moment. Those that come while it is worked out share one, which is never from before they
// came; at a large site each took the manager's lock for itself.
func TestOpenPagesShareTheSummary(t *testing.T) {
	const pages = 10
	m, _ := gateRig(t, 3)
	ask := func() (total int, took float64) {
		w := httptest.NewRecorder()
		m.hSummary(w, httptest.NewRequest("GET", "/api/summary", nil))
		var s struct {
			Total int     `json:"total"`
			Took  float64 `json:"took_ms"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &s); w.Code != 200 || err != nil {
			t.Errorf("%d %v: %.200s", w.Code, err, w.Body.String())
		}
		return s.Total, s.Took
	}
	var mu sync.Mutex
	made := map[float64]int{} // by how long each took: no two take the same
	var over sync.WaitGroup
	page := func() {
		defer over.Done()
		_, took := ask()
		mu.Lock()
		made[took]++
		mu.Unlock()
	}
	over.Add(pages)
	m.mu.Lock() // the first one waits here
	go page()
	time.Sleep(20 * time.Millisecond)
	for i := 1; i < pages; i++ {
		go page()
	}
	time.Sleep(20 * time.Millisecond)
	m.mu.Unlock()
	over.Wait()
	if len(made) > 3 { // the second serves all others; a third for one that was slow
		t.Errorf("worked out %d times for %d pages: %v", len(made), pages, made)
	}
	before, _ := ask()
	m.mu.Lock()
	m.Nodes["n-new"] = &Node{ID: "n-new", Kind: "agent", Name: "n-new", Machine: &inventory.Machine{Hostname: "n-new"}}
	m.gen++
	m.mu.Unlock()
	atomic.StoreInt32(&m.mc.stale, 1)
	if after, _ := ask(); after != before+1 {
		t.Errorf("%d machines, and %d after one was added", before, after)
	}
}
