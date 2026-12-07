package nutanix

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"hcimig/internal/compat"
)

func probeN(f *fake, pass string) (*compat.Report, map[string]compat.Check) {
	r := Probe(Config{URL: f.srv.URL, User: testUser, Password: pass, Insecure: true}, "ntnx")
	m := map[string]compat.Check{}
	for _, c := range r.Checks {
		m[c.ID] = c
	}
	return r, m
}

func TestProbeAHV(t *testing.T) {
	f := newFake(t)
	r, c := probeN(f, testPass)
	if r.Verdict != compat.Ready || r.Tested || r.Version != "6.5.2" {
		t.Fatalf("%s tested=%v %q %+v", r.Verdict, r.Tested, r.Version, r.Checks)
	}
	for _, id := range []string{"signin", "prism-element", "hypervisor", "list-vms", "snapshots", "images", "v3-images"} {
		if c[id].Status != compat.OK {
			t.Errorf("%s: %+v", id, c[id])
		}
	}
	if c["version"].Status != compat.Warn || !strings.Contains(c["version"].Detail, "untested") || c["role"].Status != compat.Skip {
		t.Errorf("%+v %+v", c["version"], c["role"])
	}
	if f.count("POST") != 0 || f.count("DELETE") != 0 {
		t.Fatalf("the check must not write: %v", f.calls)
	}
}

func TestProbeESXiClusterAndCentral(t *testing.T) {
	f := newFake(t)
	f.hypervisors = []string{"kVMware"}
	r, c := probeN(f, testPass)
	if r.Verdict != compat.Blocked || c["hypervisor"].Status != compat.Fail || !strings.Contains(c["hypervisor"].Fix, "VMware connection") {
		t.Fatalf("%s %+v", r.Verdict, c["hypervisor"])
	}
	f.hypervisors = []string{"kKvm"}
	f.multicluster = true
	r, c = probeN(f, testPass)
	if r.Verdict != compat.Blocked || c["prism-element"].Status != compat.Fail {
		t.Fatalf("%s %+v", r.Verdict, c["prism-element"])
	}
}

func TestProbeWrongPassword(t *testing.T) {
	f := newFake(t)
	r, c := probeN(f, "Bad-Nx-pass-77")
	if r.Verdict != compat.Blocked || c["signin"].Status != compat.Fail || c["list-vms"].Status != compat.Skip {
		t.Fatalf("%s %+v", r.Verdict, c["signin"])
	}
	if b, _ := json.Marshal(r); bytes.Contains(b, []byte("Bad-Nx-pass-77")) || bytes.Contains(b, []byte(testPass)) {
		t.Fatal("password in the report")
	}
}
