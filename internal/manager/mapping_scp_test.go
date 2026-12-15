package manager

import (
	"encoding/json"
	"strings"
	"testing"

	"hcimig/internal/scp/scptest"
)

// A rule's SCP target is stored by id: names are accepted and echoed as
// *_name; its scp is filled in with one SCP connection and required once
// there are several.
func TestMappingSCPTargetsByID(t *testing.T) {
	m, srv := testManagerSCP(t)
	body := `{"version": 0, "rules": [{"name": "fin", "match": {"folder": "Finance"},
	  "target": {"pool": "pool-a", "tenant": "tenant-one", "group": "default group", "networks": {"*": "one-vpc/one-subnet"}}}]}`
	// A tenant's name is its exact name: another letter case names none.
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/mappings", strings.Replace(body, `"tenant-one"`, `"TENANT-ONE"`, 1)); code != 400 || !strings.Contains(string(b), "letter case") {
		t.Fatalf("put in another letter case: %d %s", code, b)
	}
	code, b := apiDo(t, m, "PUT", srv.URL+"/api/mappings", body)
	if code != 200 {
		t.Fatalf("put: %d %s", code, b)
	}
	var mp Mappings
	json.Unmarshal(b, &mp)
	tg := mp.Rules[0].Target
	if tg.SCP != "scp" || tg.Pool != scptest.PoolA || tg.PoolName != "Pool-A" || tg.Tenant != scptest.Tenant1 || tg.TenantName != "tenant-one" ||
		tg.Group != "grp-one-default" || tg.GroupName != "Default group" || tg.Networks["*"] != "vpc:sub-1" || tg.NetworkNames["*"] == "" {
		t.Fatalf("stored: %s", b)
	}
	// Sent back as read (ids and names): the same.
	mp.Version = 1
	again, _ := json.Marshal(mp)
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/mappings", string(again)); code != 200 || !strings.Contains(string(b), `"tenant":"`+scptest.Tenant1+`"`) {
		t.Fatalf("again: %d %s", code, b)
	}
	// A network the tenant does not have: refused with its networks.
	bad := strings.Replace(strings.Replace(body, "one-vpc/one-subnet", "nope-net", 1), `"version": 0`, `"version": 2`, 1)
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/mappings", bad); code != 400 || !strings.Contains(string(b), "nope-net") || !strings.Contains(string(b), "one-subnet") {
		t.Fatalf("bad network: %d %s", code, b)
	}
	// A second SCP connection: a rule without scp is refused, naming both.
	m.mu.Lock()
	m.Conns["scp-b"] = &Connection{Name: "scp-b", Kind: "scp", URL: "https://198.51.100.9", password: "x"}
	m.mu.Unlock()
	two := strings.Replace(body, `"version": 0`, `"version": 2`, 1)
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/mappings", two); code != 400 || !strings.Contains(string(b), "scp, scp-b") {
		t.Fatalf("two SCPs: %d %s", code, b)
	}
	named := strings.Replace(two, `"pool": "pool-a"`, `"scp": "scp", "pool": "pool-a"`, 1)
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/mappings", named); code != 200 {
		t.Fatalf("named: %d %s", code, b)
	}
}
