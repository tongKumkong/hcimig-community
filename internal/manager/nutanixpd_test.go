package manager

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/nutanix"
)

// Tracking through a protection domain is a Nutanix machine's setting:
// auto unless set (also for a job made before the setting existed),
// existing or off; refused for other sources, carried to the reader with
// each copy, and what the short cutover says follows it and the domain the
// VM is already in.
func TestNutanixProtectionDomainSetting(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(),
		Machine: &inventory.Machine{Platform: "nutanix", Hostname: "web01", Tracking: &inventory.Tracking{How: "none (whole-disk compare)", Why: "x"}}}
	vsrc := &Node{ID: "v", Kind: "agent", Name: "vsrc", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "vmware", Hostname: "app01"}}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), IPs: []string{"192.0.2.9"}}
	m.Nodes["s"], m.Nodes["v"], m.Nodes["r"] = src, vsrc, rcv
	// j1 as a job stored by an earlier build: no nutanix_pd at all.
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t"}
	jv := &Job{ID: "j2", Name: "j2", SourceNode: "v", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t2"}
	m.Jobs["j1"], m.Jobs["j2"] = j, jv
	syncCmd := func(j *Job, n *Node) Command {
		t.Helper()
		n.queue = nil
		j.State = "ready"
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		for _, c := range n.queue {
			if c.Cmd == "sync" {
				return c
			}
		}
		t.Fatalf("no sync command queued: %+v", n.queue)
		return Command{}
	}
	if c := syncCmd(j, src); c.ProtectionDomain != "auto" {
		t.Fatalf("a job without the setting is not auto: %q", c.ProtectionDomain)
	}
	if b, _ := json.Marshal(syncCmd(jv, vsrc)); strings.Contains(string(b), "nutanix_pd") {
		t.Fatalf("a VMware source is told about protection domains: %s", b)
	}
	if s := m.shortCutover(src, j); !s.Short || s.How != nutanix.PDTrackingHow || !strings.Contains(s.Why, "for this VM alone") {
		t.Fatalf("auto, VM in no domain: %+v", s)
	}
	// The VM is in a domain of its own: auto compares the whole disk and
	// names the other value; existing says what it does there.
	src.Machine.ProtectionDomain = &inventory.ProtectionDomain{Name: "pd-finance", VMs: 3, Usable: true}
	if s := m.shortCutover(src, j); s.Short || !strings.Contains(s.Why, `"existing"`) || !strings.Contains(s.Why, "pd-finance") {
		t.Fatalf("auto, VM in a domain: %+v", s)
	}
	m.mu.Unlock()

	if err := m.Action("j1", "settings", `{"nutanix_pd": "existing"}`); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"nutanix_pd": true}`, `{"nutanix_pd": "on"}`} {
		if err := m.Action("j1", "settings", bad); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
	if err := m.Action("j2", "settings", `{"nutanix_pd": "off"}`); err == nil || !strings.Contains(err.Error(), "only for a VM read from a Nutanix") {
		t.Fatalf("another source: %v", err)
	}
	m.mu.Lock()
	if j.Params["nutanix_pd"] != "existing" || jv.Params["nutanix_pd"] != "" {
		t.Fatalf("params %v %v", j.Params, jv.Params)
	}
	if c := syncCmd(j, src); c.ProtectionDomain != "existing" {
		t.Fatalf("the copy is not told: %q", c.ProtectionDomain)
	}
	s := m.shortCutover(src, j)
	if !s.Short || s.How != nutanix.PDTrackingHow || s.Proven || !strings.Contains(s.Why, "cover all 3 VMs of it") {
		t.Fatalf("existing, VM in a domain: %+v", s)
	}
	src.Machine.ProtectionDomain.Usable, src.Machine.ProtectionDomain.Why = false, "it is a Metro Availability domain"
	if s := m.shortCutover(src, j); s.Short || !strings.Contains(s.Why, "Metro") {
		t.Fatalf("existing, metro domain: %+v", s)
	}
	said := false
	for _, l := range j.Log {
		if strings.Contains(l, "local snapshots in the VM's existing domain") {
			said = true
		}
	}
	if !said {
		t.Fatalf("not in the job's log: %v", j.Log)
	}
	m.mu.Unlock()
	if err := m.Action("j1", "settings", `{"nutanix_pd": "off"}`); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if j.Params["nutanix_pd"] != "off" || syncCmd(j, src).ProtectionDomain != "off" {
		t.Fatalf("not off: %v", j.Params)
	}
	src.Machine.ProtectionDomain = nil
	if s := m.shortCutover(src, j); s.Short || s.How == nutanix.PDTrackingHow {
		t.Fatalf("still short after it was switched off: %+v", s)
	}
	m.mu.Unlock()
	if err := m.Action("j1", "settings", `{"nutanix_pd": "auto"}`); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, set := j.Params["nutanix_pd"]; set {
		t.Fatalf("auto is stored as no setting: %v", j.Params)
	}
	for v, ok := range map[string]bool{"auto": true, "existing": true, "off": true, "on": false, "": false} {
		if err := checkJobParams(map[string]string{"nutanix_pd": v}); (err == nil) != ok {
			t.Fatalf("nutanix_pd=%q: %v", v, err)
		}
	}
}

// A kept sign-in written by a development build that had a Prism Central
// login on Nutanix connections (pc_url, pc_user, pc_box) still opens; the
// extra fields are ignored.
func TestSigninWithOldPrismCentralFieldsLoads(t *testing.T) {
	const pw = "Prism-Pass-5c2e80"
	dir := t.TempDir()
	m := managerAt(t, dir, false)
	m.addConnection(&Connection{Name: "ntnx1", Kind: "nutanix", URL: "https://ntnx1.example:9440", User: "admin", password: pw})
	fp := filepath.Join(dir, "signins.json")
	b, err := os.ReadFile(fp)
	if err != nil {
		t.Fatal(err)
	}
	var vf map[string]interface{}
	if err := json.Unmarshal(b, &vf); err != nil {
		t.Fatal(err)
	}
	it := vf["items"].(map[string]interface{})["ntnx1"].(map[string]interface{})
	it["pc_url"], it["pc_user"], it["pc_box"] = "https://pc1.example:9440", "admin", "c2VhbGVkLWJ5LWFuLW9sZGVyLWJ1aWxk"
	b, _ = json.Marshal(vf)
	if err := os.WriteFile(fp, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := managerAt(t, dir, false).Conns["ntnx1"].password; got != pw {
		t.Fatal("the sign-in with leftover Prism Central fields was not restored")
	}
}
