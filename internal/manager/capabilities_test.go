package manager

import (
	"encoding/json"
	"testing"
)

func TestCapabilities(t *testing.T) {
	m, srv := testManager(t)
	r, body := get(t, srv.URL+"/api/capabilities", map[string]string{"Authorization": "Bearer " + m.Admin})
	var c struct {
		Release  string   `json:"release"`
		API      int      `json:"api"`
		Features []string `json:"features"`
	}
	json.Unmarshal([]byte(body), &c)
	has := map[string]bool{}
	for _, f := range c.Features {
		has[f] = true
	}
	if r.StatusCode != 200 || c.API != apiLevel || !has["machines.pipeline"] || !has["capabilities"] || !has["machines.act.operations"] {
		t.Fatalf("%d %s", r.StatusCode, body)
	}
	if r, _ := get(t, srv.URL+"/api/capabilities", nil); r.StatusCode != 401 {
		t.Fatalf("without sign-in: %d", r.StatusCode)
	}
}
