package hci

import (
	"strings"
	"testing"

	"hcimig/internal/compat"
	"hcimig/internal/dest"
)

// A cluster that came from an older HCI still has core2duo (Hygon: phenom)
// as its setting for new VMs, on which current systems do not start. The
// new VM then gets a newer model, one that every node runs; nothing else
// about the choice changes, and the destination's own setting stays.
func TestCPUModelFollowsWhatTheSystemNeeds(t *testing.T) {
	all := []string{"core2duo", "Nehalem", "Westmere", "SandyBridge", "IvyBridge", "Haswell-noTSX", "Broadwell-noTSX", "Skylake-Server-noTSX", "phenom", "Dhyana", "EPYC"}
	for _, c := range []struct {
		name, def, set string
		runs           []string
		need           int
		model, from    string
		held           bool // refused before anything is made
	}{
		{"an old default, newer nodes", "core2duo", "", []string{"core2duo", "Nehalem", "Haswell-noTSX"}, 2, "Haswell-noTSX", "newer", false},
		{"the same for a system that says nothing", "core2duo", "", []string{"core2duo", "Haswell-noTSX"}, 0, "Haswell-noTSX", "newer", false},
		{"nodes older than Haswell", "core2duo", "", []string{"core2duo", "Nehalem", "SandyBridge"}, 2, "SandyBridge", "newer", false},
		{"Hygon", "phenom", "", []string{"phenom", "Dhyana"}, 2, "Dhyana", "newer", false},
		{"the cluster's own newer setting stays", "IvyBridge", "", []string{"core2duo", "IvyBridge", "Haswell-noTSX"}, 2, "IvyBridge", "cluster", false},
		{"unless the system needs more", "IvyBridge", "", []string{"core2duo", "IvyBridge", "Haswell-noTSX"}, 3, "Haswell-noTSX", "newer", false},
		{"the nodes have some of it", "core2duo", "", []string{"core2duo", "Westmere"}, 3, "Westmere", "newer", true},
		{"the nodes have none of it", "core2duo", "", []string{"core2duo"}, 2, "core2duo", "cluster", true},
		{"an older system on such nodes", "core2duo", "", []string{"core2duo"}, 0, "core2duo", "cluster", false},
		{"the operator's word", "core2duo", "core2duo", []string{"core2duo", "Haswell-noTSX"}, 2, "core2duo", "destination", false},
		{"a model without a known level", "Custom-Model", "", []string{"Custom-Model", "Haswell-noTSX"}, 2, "Custom-Model", "cluster", false},
	} {
		f, u := newProbeFake(t)
		f.vcpuType, f.vcpuAll, f.vcpuSupported, f.isos = c.def, all, c.runs, []string{"hcimig-site.iso"}
		cl, err := Login(u, "admin", probePass, "")
		if err != nil {
			t.Fatal(err)
		}
		got := cl.cpuFor(c.set, c.need)
		if got.Model != c.model || got.From != c.from || !got.ok() && c.from != "cluster" {
			t.Errorf("%s: %s from %s, want %s from %s", c.name, got.Model, got.From, c.model, c.from)
		}
		d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge", "cpu": c.set}, c: cl}
		err = d.Check(&dest.VMSpec{Name: "x", CPUs: 2, MemoryMB: 4096, DiskMB: []int64{1024}, CPULevel: c.need, NICs: []dest.NICSpec{{Connect: true}}})
		if held := err != nil && strings.Contains(err.Error(), "does not start on this cluster"); held != c.held || err != nil && !held {
			t.Errorf("%s: check says %v, want held %v", c.name, err, c.held)
		}
	}
}

// The destination's check names the choice and its reason, and warns where
// the nodes have nothing newer.
func TestProbeSaysTheNewerModel(t *testing.T) {
	f, u := newProbeFake(t)
	f.vcpuType, f.vcpuAll, f.vcpuSupported = "core2duo", []string{"core2duo", "Haswell-noTSX"}, []string{"core2duo", "Haswell-noTSX"}
	o := ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci", Deep: true, Params: map[string]string{"storage": "DS1", "network": "DefaultEdge"}}
	created := map[string]string{}
	f.onCreate = func(form map[string]string) { created = form }
	if cm := byID(Probe(o))["cpu-model"]; cm.Status != compat.OK || !strings.HasPrefix(cm.Detail, "Haswell-noTSX, chosen instead of the cluster's own setting for new VMs, core2duo") || !strings.Contains(cm.Detail, "SSE4.2") {
		t.Fatalf("%+v", cm)
	}
	if created["cpu"] != "Haswell-noTSX" {
		t.Fatalf("made with cpu=%q", created["cpu"])
	}
	f.vcpuSupported = []string{"core2duo"}
	o.Deep = false
	if cm := byID(Probe(o))["cpu-model"]; cm.Status != compat.Warn || !strings.Contains(cm.Detail, "do not start on it") || cm.Fix == "" {
		t.Fatalf("%+v", cm)
	}
}
