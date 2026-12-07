package manager

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// TestScaleMachines measures GET /api/machines and /api/summary
// (HCIMIG_SCALE=1, HCIMIG_SCALE_SIZES="5000,20000").
func TestScaleMachines(t *testing.T) {
	scaleOn(t)
	for _, n := range scaleSizes() {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			m := newScaleManager(t, t.TempDir())
			scaleFill(m, n)
			m.mu.Lock()
			i := 0
			for _, j := range m.Jobs {
				j.Origin = &Origin{Site: fmt.Sprintf("site-%d", i%12), Connection: fmt.Sprintf("vc-%03d", i%300), Platform: "vsphere",
					Datacenter: "DC", Cluster: fmt.Sprintf("cl-%d", i%200), Host: fmt.Sprintf("esx-%d", i%500), Folder: "Fin/Web"}
				i++
			}
			m.mu.Unlock()
			h := m.Handler()
			call := func(path string) (time.Duration, int) {
				r := httptest.NewRequest("GET", path, nil)
				r.Header.Set("Authorization", "Bearer "+m.Admin)
				w := httptest.NewRecorder()
				t0 := time.Now()
				h.ServeHTTP(w, r)
				if w.Code != http.StatusOK {
					t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
				}
				return time.Since(t0), w.Body.Len()
			}
			// Cold: the rows are built (under the lock).
			m.mu.Lock()
			m.gen++
			m.mu.Unlock()
			cold, _ := call("/api/machines?page_size=100")
			build := m.mc.set.build
			paths := []string{
				"/api/machines?page_size=100",
				"/api/machines?page_size=100&group=problem&sort=-created",
				"/api/machines?page_size=50&q=web-1&cluster=cl-7",
				"/api/machines?page_size=100&page=20&sort=site&facets=0",
				"/api/summary",
			}
			for _, p := range paths {
				var ds []time.Duration
				var size int
				for k := 0; k < 30; k++ {
					d, s := call(p)
					ds = append(ds, d)
					size = s
				}
				t.Logf("[%d jobs] %-60s median %s, p95 %s, %d bytes", n, p, ms(median(ds)), ms(pct(ds, 0.95)), size)
			}
			t.Logf("[%d jobs] first page after start (rows built): %s; building the rows under the lock: %s", n, ms(cold), ms(build))
			// After every change the rows are built again.
			var builds, pages []time.Duration
			for k := 0; k < 20; k++ {
				m.mu.Lock()
				m.gen++
				m.mu.Unlock()
				atomic.StoreInt32(&m.mc.stale, 1)
				d, _ := call("/api/machines?page_size=100")
				pages = append(pages, d)
				builds = append(builds, m.mc.set.build)
			}
			t.Logf("[%d jobs] page after a change: median %s, p95 %s; of it under the lock: median %s, p95 %s", n,
				ms(median(pages)), ms(pct(pages, 0.95)), ms(median(builds)), ms(pct(builds, 0.95)))
		})
	}
}
