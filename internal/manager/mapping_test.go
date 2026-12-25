package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

func apiDo(t *testing.T, m *Manager, method, url, body string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, url, bytes.NewBufferString(body))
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

// mapNode adds an enrolled source with an origin and two cards.
func mapNode(m *Manager, id, name string, o *Origin) *Node {
	n := &Node{ID: id, Kind: "agent", Name: name, LastSeen: time.Now(), wake: make(chan struct{}, 1), Origin: o,
		Machine: &inventory.Machine{Hostname: name, Platform: "vmware", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 2, MemoryMB: 2048,
			Disks: []inventory.Disk{{Name: "sda", Size: 10 << 30, Boot: true}},
			NICs:  []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:01", Network: "VM Network"}, {Name: "eth1", MAC: "00:50:56:00:00:02", Network: "Backup"}}}}
	if o.Connection == "" {
		o.Connection = "vc"
	}
	n.Conn, n.VMRef = o.Connection, "ref-"+id // read through a platform: its origin is kept
	m.Nodes[id] = n
	return n
}

func TestMappingRules(t *testing.T) {
	mp := &Mappings{Rules: []*MappingRule{
		{Name: "fin", Match: MappingMatch{Connection: "VC-BKK", Folder: "Finance", Name: "fin-*"}, Target: Target{Destination: "a"}},
		{Name: "backup-net", Match: MappingMatch{Network: "backup"}, Target: Target{Destination: "b"}},
		{Name: "cl", Match: MappingMatch{Cluster: "Prod", Host: "esx1"}, Target: Target{Destination: "c"}},
	}, Defaults: map[string]*Target{"cnx": {Destination: "d"}, "*": {Destination: "e"}}}
	cases := []struct {
		o    *Origin
		name string
		want string
		rule string
	}{
		{&Origin{Connection: "vc-bkk", Folder: "Finance/Payroll", Networks: []string{"Backup"}}, "FIN-db", "a", "rule fin (1 of 3)"},
		{&Origin{Connection: "vc-bkk", Folder: "Finances", Networks: []string{"Backup"}}, "fin-db", "b", "rule backup-net (2 of 3)"},
		{&Origin{Cluster: "prod", Host: "ESX1"}, "x", "c", "rule cl (3 of 3)"},
		{&Origin{Cluster: "prod", Host: "esx2", Site: "CNX"}, "x", "d", "default for site CNX"},
		{&Origin{Site: "bkk"}, "x", "e", "default for every site"},
		{nil, "x", "e", "default for every site"},
	}
	for _, c := range cases {
		got, rule := mp.pick(c.o, c.name)
		if got == nil || got.Destination != c.want || rule != c.rule {
			t.Errorf("%+v %s: %+v %q, want %s %q", c.o, c.name, got, rule, c.want, c.rule)
		}
	}
	if got, _ := (&Mappings{}).pick(&Origin{}, "x"); got != nil {
		t.Errorf("no rules: %+v", got)
	}
}

func TestMappingAPIAndJobs(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test", Params: map[string]string{"storage": "DS0", "network": "Edge"}}
	m.Dests["hci-b"] = &Destination{Name: "hci-b", Driver: "auto-test"}
	mapNode(m, "s1", "fin-db", &Origin{Site: "local", Connection: "vc", Folder: "Finance"})
	mapNode(m, "s2", "web", &Origin{Site: "local", Connection: "vc", Folder: "Web"})
	mapNode(m, "s3", "web2", &Origin{Site: "local", Connection: "vc", Folder: "Web"})
	mapNode(m, "s4", "other", &Origin{Site: "far", Connection: "vc2"})
	m.mu.Unlock()

	// Without rules and with two destinations: refused, naming them.
	if _, err := m.CreateJob(&Job{SourceNode: "s2"}); err == nil || !strings.Contains(err.Error(), "hci-a, hci-b") {
		t.Fatalf("no rules: %v", err)
	}
	// Rules: a wrong version is refused, a bad rule is refused.
	body := `{"version": 0, "rules": [
	  {"name": "fin", "match": {"folder": "finance"}, "target": {"destination": "hci-a", "datastore": "DS9", "networks": {"VM Network": "Edge/vlan30", "*": "copy-net"}}}],
	  "defaults": {"local": {"destination": "hci-b"}}}`
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/mappings", strings.Replace(body, `"version": 0`, `"version": 3`, 1)); code != 409 {
		t.Fatalf("stale version: %d %s", code, b)
	}
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/mappings", strings.Replace(body, "hci-a", "nope", 1)); code != 400 || !strings.Contains(string(b), "nope") {
		t.Fatalf("unknown destination: %d %s", code, b)
	}
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/mappings", body); code != 200 || !strings.Contains(string(b), `"version":1`) {
		t.Fatalf("put: %d %s", code, b)
	}
	if code, b := apiDo(t, m, "GET", srv.URL+"/api/mappings", ""); code != 200 || !strings.Contains(string(b), `"fin"`) {
		t.Fatalf("get: %d %s", code, b)
	}

	// A job without a destination: the rule decides, its datastore and
	// networks per card reach the driver's parameters.
	j, err := m.CreateJob(&Job{SourceNode: "s1"})
	if err != nil || j.Destination != "hci-a" || j.Target == nil || j.Target.Rule != "rule fin (1 of 1)" {
		t.Fatalf("rule: %v %+v", err, j)
	}
	if len(j.Target.Cards) != 2 || j.Target.Cards[0].Network != "Edge/vlan30" || j.Target.Cards[1].Network != "copy-net" || j.Target.Cards[1].SourceNetwork != "Backup" {
		t.Fatalf("cards: %+v", j.Target.Cards)
	}
	m.mu.Lock()
	extra := map[string]string{}
	targetParams(j.Target, extra)
	params, _ := m.destParams(m.Dests[j.Destination], extra)
	m.mu.Unlock()
	if params["storage"] != "DS9" || params["networks"] != "Edge/vlan30\ncopy-net" || params["network"] != "Edge" {
		t.Fatalf("params: %v", params)
	}
	// The site default; a destination given wins over the rules.
	if j, err := m.CreateJob(&Job{SourceNode: "s2"}); err != nil || j.Destination != "hci-b" || j.Target.Rule != "default for site local" {
		t.Fatalf("site default: %v %+v", err, j)
	}
	if j, err := m.CreateJob(&Job{SourceNode: "s3", Destination: "hci-a"}); err != nil || j.Destination != "hci-a" || j.Target != nil {
		t.Fatalf("given: %v %+v", err, j)
	}
	// Nothing matches and no default for that site: refused with the reason.
	if _, err := m.CreateJob(&Job{SourceNode: "s4"}); err == nil || !strings.Contains(err.Error(), "no rule matches") {
		t.Fatalf("no match: %v", err)
	}
	// A target given in the request, with cards and a datastore.
	m.mu.Lock()
	mapNode(m, "s5", "given", &Origin{Site: "far"})
	m.mu.Unlock()
	j, err = m.CreateJob(&Job{SourceNode: "s5", Target: &Target{Destination: "hci-b", Datastore: "DS2", Cards: []CardTarget{{Network: "X"}}}})
	if err != nil || j.Destination != "hci-b" || j.Target.Rule != "given" || j.Target.Cards[0].Network != "X" || j.Target.Cards[1].Network != "" {
		t.Fatalf("given target: %v %+v", err, j.Target)
	}

	// The dry run: per machine and totals per destination.
	m.mu.Lock()
	mapNode(m, "s6", "fin-app", &Origin{Site: "local", Folder: "Finance/App"})
	mapNode(m, "s7", "lost", &Origin{Site: "nowhere"})
	m.mu.Unlock()
	code, b := apiPost(t, m, srv.URL+"/api/mappings/resolve", `{"nodes": ["s6", "s7", "zz"]}`)
	if code != 200 {
		t.Fatalf("resolve: %d %s", code, b)
	}
	var res struct {
		Items []struct {
			Name     string
			Rule     string
			Target   *Target
			Problems []string
		}
		Totals []struct {
			Destination string
			Machines    int
			CPUs        int
			MemoryMB    int64 `json:"memory_mb"`
			DiskMB      int64 `json:"disk_mb"`
		}
		Unmatched int
	}
	json.Unmarshal(b, &res)
	if len(res.Items) != 3 || res.Items[0].Rule != "rule fin (1 of 1)" || res.Unmatched != 2 || len(res.Totals) != 1 ||
		res.Totals[0].Destination != "hci-a" || res.Totals[0].CPUs != 2 || res.Totals[0].MemoryMB != 2048 || res.Totals[0].DiskMB != 10240 {
		t.Fatalf("resolve: %s", b)
	}
	// Against rules not stored yet.
	code, b = apiPost(t, m, srv.URL+"/api/mappings/resolve", `{"nodes": ["s7"], "mappings": {"defaults": {"*": {"destination": "hci-b"}}}}`)
	if code != 200 || !strings.Contains(string(b), `"unmatched":0`) || !strings.Contains(string(b), "default for every site") {
		t.Fatalf("preview: %d %s", code, b)
	}
	// Networks per card: one mapped, one not.
	code, b = apiPost(t, m, srv.URL+"/api/mappings/resolve", `{"nodes": ["s7"], "mappings": {"defaults": {"*": {"destination": "hci-b", "networks": {"VM Network": "LAN-A"}}}}}`)
	var nr struct {
		Items []struct {
			Networks []resolveCard `json:"networks"`
			Unmapped int           `json:"unmapped_cards"`
		}
	}
	json.Unmarshal(b, &nr)
	if code != 200 || len(nr.Items) != 1 || nr.Items[0].Unmapped != 1 || len(nr.Items[0].Networks) != 2 ||
		nr.Items[0].Networks[0] != (resolveCard{Card: 1, SourceNetwork: "VM Network", Network: "LAN-A", Mapped: true}) ||
		nr.Items[0].Networks[1] != (resolveCard{Card: 2, SourceNetwork: "Backup", Text: "not mapped"}) {
		t.Fatalf("networks: %d %s", code, b)
	}
}

// The log and the command line name a target in words, not as JSON.
func TestTargetInWords(t *testing.T) {
	for _, c := range []struct {
		t    *Target
		want string
	}{
		{nil, ""},
		{&Target{Destination: "hci-a", Datastore: "ds1", Networks: map[string]string{"VLAN 20": "net-b", "VLAN 10": "net-a"}}, "hci-a, datastore ds1, network net-a for VLAN 10, network net-b for VLAN 20"},
		{&Target{Destination: "scp-1", Pool: "p1", PoolName: "Pool A", Tenant: "t1", TenantName: "Sales", Cards: []CardTarget{{Network: "vpc:1", Label: "vpc-web", IP: "192.0.2.9"}, {Network: "vpc:2"}}},
			"scp-1, resource pool Pool A, tenant Sales, network vpc-web with IP 192.0.2.9, network vpc:2"},
	} {
		if got := c.t.Words(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.t, got, c.want)
		}
	}
}
