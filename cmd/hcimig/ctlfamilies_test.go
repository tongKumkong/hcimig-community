package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// One real call per command family added since round 3, through ctlMain
// against a fake manager: a clash of flags panics every command, and a
// wrong body is only seen when the command runs. Checks what each sends.
func TestCtlFamiliesSendTheRightBody(t *testing.T) {
	var mu sync.Mutex
	bodies := map[string]map[string]interface{}{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		if r.Body != nil {
			var b map[string]interface{}
			if json.NewDecoder(r.Body).Decode(&b) == nil {
				mu.Lock()
				bodies[key] = b
				mu.Unlock()
			}
		}
		switch key {
		case "GET /api/nodes":
			w.Write([]byte(`{"nodes":[{"id":"n1","name":"web01","kind":"agent"}]}`))
		case "POST /api/jobs":
			w.Write([]byte(`{"id":"j9"}`))
		case "POST /api/jobs/batch":
			w.Write([]byte(`{"id":"b1","state":"done","added":[],"refused":[]}`))
		case "POST /api/machines/act":
			w.Write([]byte(`{"done":[{"id":"j1"}],"refused":[]}`))
		case "GET /api/manager/network":
			w.Write([]byte(`{"nic":"eth0","net":"dhcp"}`))
		case "PUT /api/manager/network":
			w.Write([]byte(`{"ok":true,"rolls_back_at":"later"}`))
		case "GET /api/manager/address":
			w.Write([]byte(`{"name":"","ip":"192.0.2.1","called":"192.0.2.1:8443"}`))
		case "POST /api/manager/address":
			w.Write([]byte(`{"name":"hcimig.example.com","called":"hcimig.example.com:8443","moved":{"was":"192.0.2.9","not":[{"name":"app01","kind":"agent","do":"install","last_seen":"2026-12-26T01:00:00Z"}]}}`))
		case "GET /api/backup":
			w.Write([]byte(`{"format":"hcimig-backup","notice":"only an admin"}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Quiet: the commands print what they did.
	stdout := os.Stdout
	devnull, _ := os.Open(os.DevNull)
	os.Stdout = devnull
	defer func() { os.Stdout = stdout; devnull.Close() }()
	base := []string{"--manager", srv.URL, "--token-file", tok, "--json"}
	scp := []string{"--pool", "pool-a", "--tenant", "tenant-one", "--vm-group", "finance", "--network", "vpc:sub-1=192.0.2.50"}
	run := func(args ...string) { ctlMain(append(append([]string{}, base...), args...)) }

	run(append([]string{"batch", "vc-a", "--refs", "vm-1,vm-2", "--no-wait"}, scp...)...)
	mu.Lock()
	b := bodies["POST /api/jobs/batch"]
	mu.Unlock()
	run("batch", "hci-a", "--refs", "101", "--no-wait", "--disk-may-move")
	run(append([]string{"create", "--source", "web01"}, scp...)...)
	run("act", "set-target", "--ids", "j1", "--destination", "hci-a", "--datastore", "DS2", "--yes")
	run("network")
	run("network", "--dhcp")
	run("network", "--name", "hcimig.example.com", "--anyway")
	mu.Lock()
	named := bodies["POST /api/manager/address"]
	mu.Unlock()
	run("network", "--name", "none")
	backup := filepath.Join(dir, "backup.json")
	run("backup", backup)
	os.Stdout = stdout

	mu.Lock()
	defer mu.Unlock()
	scpOK := func(tg interface{}) bool {
		m, _ := tg.(map[string]interface{})
		cards, _ := m["cards"].([]interface{})
		c0, _ := func() (map[string]interface{}, bool) {
			if len(cards) == 1 {
				c, ok := cards[0].(map[string]interface{})
				return c, ok
			}
			return nil, false
		}()
		return m["pool"] == "pool-a" && m["tenant"] == "tenant-one" && m["group"] == "finance" && c0["network"] == "vpc:sub-1" && c0["ip"] == "192.0.2.50"
	}
	setup, _ := b["setup"].(map[string]interface{})
	if b == nil || b["connection"] != "vc-a" || setup == nil || !scpOK(setup["target"]) {
		t.Fatalf("batch: %v", b)
	}
	// The word that a disk may be moved is a person's: never sent by itself.
	said, _ := bodies["POST /api/jobs/batch"]["setup"].(map[string]interface{})
	if _, sent := setup["disk_may_move"]; sent || said["disk_may_move"] != true {
		t.Fatalf("disk_may_move without the switch: %v; with it: %v", setup["disk_may_move"], said["disk_may_move"])
	}
	if j := bodies["POST /api/jobs"]; j == nil || j["source_node"] != "n1" || !scpOK(j["target"]) || j["destination"] != nil {
		t.Fatalf("create: %v", j)
	}
	a := bodies["POST /api/machines/act"]
	arg, _ := a["arg"].(map[string]interface{})
	if a == nil || a["action"] != "set-target" || arg["destination"] != "hci-a" || arg["datastore"] != "DS2" {
		t.Fatalf("act set-target (arg must be an object): %v", a)
	}
	if named["name"] != "hcimig.example.com" || named["anyway"] != true {
		t.Fatalf("network --name: %v", named)
	}
	if n := bodies["POST /api/manager/address"]; n["name"] != "" || n["anyway"] != false {
		t.Fatalf("network --name none: %v", n)
	}
	if n := bodies["PUT /api/manager/network"]; n == nil || n["net"] != "dhcp" {
		t.Fatalf("network: %v", n)
	}
	if _, ok := bodies["POST /api/manager/network/confirm"]; !ok {
		t.Fatalf("network change not confirmed: %v", bodies)
	}
	fb, err := os.ReadFile(backup)
	if err != nil || !strings.Contains(string(fb), "hcimig-backup") {
		t.Fatalf("backup file: %v %s", err, fb)
	}
	if fi, _ := os.Stat(backup); fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode %v", fi.Mode())
	}
}
