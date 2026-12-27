package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// copy_priority: low unless chosen, sent with every copy. The record says what it does
// to this source: its own programs are concerned only where hcimig runs beside them.
func TestCopyPrioritySetting(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "linux", Hostname: "web01"}}
	m.Nodes["s"] = src
	m.Nodes["r"] = &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), IPs: []string{"192.0.2.9"}}
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t"}
	m.Jobs["j1"] = j
	order := func() string {
		t.Helper()
		src.queue, j.State = nil, "ready"
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		for _, c := range src.queue {
			if c.Cmd == "sync" {
				b, _ := json.Marshal(c)
				j.State = "ready"
				return string(b)
			}
		}
		t.Fatal("no sync command queued")
		return ""
	}
	if s := order(); strings.Contains(s, "normal_priority") {
		t.Fatalf("normal without being chosen: %s", s)
	}
	if err := m.setSettings(j, `{"copy_priority":"normal"}`); err != nil {
		t.Fatal(err)
	}
	if s := order(); !strings.Contains(s, `"normal_priority":true`) {
		t.Fatalf("chosen, not sent: %s", s)
	}
	if !loggedIn(j, "copies run at normal priority on the source") {
		t.Fatalf("not in the record: %v", j.Log)
	}
	for _, bad := range []string{`{"copy_priority":"high"}`, `{"copy_priority":true}`} {
		if err := m.setSettings(j, bad); err == nil || !strings.Contains(err.Error(), "low or normal") {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	if err := m.setSettings(j, `{"copy_priority":"low"}`); err != nil {
		t.Fatal(err)
	}
	if _, set := j.Params["copy_priority"]; set || strings.Contains(order(), "normal_priority") {
		t.Fatalf("back to low: %v", j.Params)
	}
	for _, c := range []struct {
		mach     *inventory.Machine
		programs bool
	}{
		{&inventory.Machine{Platform: "windows"}, true}, {&inventory.Machine{Platform: "hyperv"}, true},
		{&inventory.Machine{Platform: "linux", BootImage: true}, false}, {&inventory.Machine{Platform: "vmware"}, false},
		{&inventory.Machine{Platform: "nutanix"}, false}, {&inventory.Machine{Platform: "scp"}, false}, {nil, false},
	} {
		src.Machine, j.Params = c.mach, nil
		for _, v := range []string{"normal", "low"} {
			j.Log = nil
			if err := m.setSettings(j, `{"copy_priority":"`+v+`"}`); err != nil || copyPriority(j) != v {
				t.Fatalf("%+v %s: %v, it is %s", c.mach, v, err, copyPriority(j))
			}
			if !loggedIn(j, "other traffic on the link to the new VM") || loggedIn(j, "its own programs") != c.programs || loggedIn(j, "do not give way") != (v == "normal") {
				t.Fatalf("%+v %s: the record says %v", c.mach, v, j.Log)
			}
		}
	}
	// A VM that is read through its platform: the reader hears of it as well.
	src.Machine, j.Params = &inventory.Machine{Platform: "vmware"}, map[string]string{"copy_priority": "normal"}
	if s := order(); !strings.Contains(s, `"normal_priority":true`) {
		t.Fatalf("a VMware VM: chosen, not sent: %s", s)
	}
	for v, ok := range map[string]bool{"low": true, "normal": true, "": false, "high": false} {
		if err := checkJobParams(map[string]string{"copy_priority": v}); (err == nil) != ok {
			t.Fatalf("copy_priority=%q: %v", v, err)
		}
	}
}
