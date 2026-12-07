package main

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
)

func TestPrintReport(t *testing.T) {
	var rep map[string]interface{}
	json.Unmarshal([]byte(`{"target":"esx","about":"VMware ESXi 7.0.3","version":"7.0.3","tested":false,"verdict":"limited","leftover":"",
	 "checks":[{"id":"licence","title":"Licence","status":"fail","detail":"VMware vSphere 7 Hypervisor (esxBasic): the free licence","blocks":"running VMs cannot be copied","fix":"apply a paid licence"},
	 {"id":"version","title":"Product and version","status":"warn","detail":"not tested with this version"},
	 {"id":"signin","title":"Sign in","status":"ok","detail":"signed in as root"},
	 {"id":"snapshot","title":"Take and remove a snapshot","status":"skip","detail":"only the deep check"}]}`), &rep)
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	printReport(rep)
	w.Close()
	os.Stdout = old
	b, _ := io.ReadAll(r)
	out := string(b)
	for _, want := range []string{"esx  LIMITED - 1 of 3 checks passed", "not tested with this version", "FAIL     Licence", "blocks: running VMs cannot be copied", "fix:    apply a paid licence", "SKIP"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if running(rep) {
		t.Error("nothing is running")
	}
	rep["checks"] = append(rep["checks"].([]interface{}), map[string]interface{}{"status": "running"})
	if !running(rep) {
		t.Error("a running check")
	}
}
