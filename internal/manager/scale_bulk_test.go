package manager

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// bulkBudget: what one many-machine action through the real handler, with
// saving on, may take (the console's round 7 measured 11.6 s for 900
// machines, 74 % of it in one fsync per job file). Round 10 writes the
// changed job files of a save as one group. Measured on an Apple M-series
// Mac (APFS, the contract server's platform), until on disk: 900 machines
// 3.06 s before, 0.33 s after; 5,000 machines 19.4 s before, 4.5 s after
// (Linux in a container: 0.38 s and 2.05 s). The budget leaves room for a
// slower disk.
var bulkBudget = map[int]time.Duration{900: 1500 * time.Millisecond, 5000: 8 * time.Second}

// TestScaleBulkPlanCutover: plan-cutover for 900 and 5,000 machines through
// POST /api/machines/act, saving on, until the change is on disk.
// HCIMIG_SCALE=1; HCIMIG_SCALE_SIZES=900,5000 to choose.
func TestScaleBulkPlanCutover(t *testing.T) {
	scaleOn(t)
	sizes := []int{900, 5000}
	if v := os.Getenv("HCIMIG_SCALE_SIZES"); v != "" {
		sizes = nil
		for _, s := range strings.Split(v, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
				sizes = append(sizes, n)
			}
		}
	}
	for _, n := range sizes {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			took, onDisk, saves := bulkPlanCutover(t, n)
			t.Logf("BULK plan-cutover %d machines: answer %s, on disk %s, %d saves (budget %s)", n, took.Round(time.Millisecond), onDisk.Round(time.Millisecond), saves, bulkBudget[n])
			if b, ok := bulkBudget[n]; ok && onDisk > b {
				t.Errorf("plan-cutover for %d machines took %s with saving on; budget %s", n, onDisk, b)
			}
		})
	}
}

// bulkOrders: what the other orders on 5,000 machines may take, until on disk. Measured
// on a Linux VM with 12 cores: start 8.2 s, verify 6.7 s and remove 4.0 s while each of
// them walked the whole list for each machine; 3.3, 1.7 and 0.6 s since they do not
// (manyorder.go).
var bulkOrders = []struct {
	action string
	budget time.Duration
}{{"start", 7 * time.Second}, {"stop", 4 * time.Second}, {"verify", 5 * time.Second}, {"pause", 4 * time.Second}, {"resume", 4 * time.Second}, {"stop", 4 * time.Second}, {"remove", 3 * time.Second}}

// TestScaleBulkOrders: each of them on 5,000 machines. HCIMIG_SCALE=1.
func TestScaleBulkOrders(t *testing.T) {
	scaleOn(t)
	const n = 5000
	m := newScaleManager(t, t.TempDir())
	scaleFill(m, n)
	m.mu.Lock()
	m.save()
	var ids []string
	for id := range m.Jobs {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	m.Flush()
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	for _, o := range bulkOrders {
		body, _ := json.Marshal(map[string]interface{}{"action": o.action, "ids": ids})
		t0 := time.Now()
		code, out := apiDo(t, m, "POST", srv.URL+"/api/machines/act", string(body))
		took := time.Since(t0)
		m.Flush()
		onDisk := time.Since(t0)
		var res ActResult
		json.Unmarshal(out, &res)
		t.Logf("BULK %s %d machines: %d done, %d refused; answer %s, on disk %s (budget %s)", o.action, n, len(res.Done), len(res.Refused), took.Round(time.Millisecond), onDisk.Round(time.Millisecond), o.budget)
		if code != 200 || len(res.Done) < n/3 || onDisk > o.budget {
			t.Errorf("%s: %d, %d done, %s", o.action, code, len(res.Done), onDisk)
		}
	}
}

func bulkPlanCutover(t *testing.T, n int) (answer, onDisk time.Duration, saves int64) {
	m := newScaleManager(t, t.TempDir())
	scaleFill(m, n)
	m.mu.Lock()
	m.save()
	var ids []string
	for id := range m.Jobs {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	m.Flush() // everything on disk before: only the action's changes are measured
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	body, _ := json.Marshal(map[string]interface{}{"action": "plan-cutover", "arg": time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339), "ids": ids})
	before := atomic.LoadInt64(&writeCount)
	t0 := time.Now()
	code, out := apiDo(t, m, "POST", srv.URL+"/api/machines/act", string(body))
	answer = time.Since(t0)
	if code != 200 {
		t.Fatalf("act: %d %.300s", code, out)
	}
	var res ActResult
	json.Unmarshal(out, &res)
	// scaleFill's mix has machines already cut over: refused, as they should be.
	if len(res.Done) < n/2 {
		t.Fatalf("done %d of %d: %+v", len(res.Done), n, res.Refused[:minInt(3, len(res.Refused))])
	}
	t.Logf("%d planned, %d refused (cut over already)", len(res.Done), len(res.Refused))
	m.Flush()
	onDisk = time.Since(t0)
	return answer, onDisk, atomic.LoadInt64(&writeCount) - before
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
