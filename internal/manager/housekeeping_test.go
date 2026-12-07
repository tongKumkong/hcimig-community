package manager

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestArchiveBackupRestoreSlim(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	mapNode(m, "a1", "old-one", &Origin{Site: "local"})
	mapNode(m, "a2", "new-one", &Origin{Site: "local"})
	m.mu.Unlock()
	j1, err := m.CreateJob(&Job{SourceNode: "a1", Destination: "hci-a"})
	if err != nil {
		t.Fatal(err)
	}
	j2, _ := m.CreateJob(&Job{SourceNode: "a2", Destination: "hci-a"})
	m.mu.Lock()
	j1.State, j1.Passes, j1.Log = "done", []Pass{{Start: time.Now().Add(-40 * 24 * time.Hour), Seconds: 60, OK: true, Final: true}}, append(j1.Log, "a line")
	j2.State, j2.Passes = "done", []Pass{{Start: time.Now().Add(-time.Hour), Seconds: 60, OK: true, Final: true}}
	m.mu.Unlock()

	// Slim state: no logs, no passes; their count and the last one.
	_, b := apiDo(t, m, "GET", srv.URL+"/api/state?slim=1", "")
	var st struct{ Jobs []map[string]interface{} }
	json.Unmarshal(b, &st)
	for _, j := range st.Jobs {
		if j["log"] != nil || j["passes"] != nil || j["pass_count"] != float64(1) || j["last_pass"] == nil {
			t.Fatalf("slim: %v", j)
		}
	}
	if _, full := apiDo(t, m, "GET", srv.URL+"/api/state", ""); !strings.Contains(string(full), `"passes"`) {
		t.Fatal("the full form keeps the passes")
	}

	// Archive: only the one finished 40 days ago (default 30).
	code, b := apiPost(t, m, srv.URL+"/api/archive/run", `{}`)
	m.mu.Lock()
	_, gone := m.Jobs[j1.ID]
	_, kept := m.Jobs[j2.ID]
	reps := m.reportData("")
	m.mu.Unlock()
	if code != 200 || !strings.Contains(string(b), `"archived":1`) || gone || !kept {
		t.Fatalf("archive: %d %s", code, b)
	}
	if len(reps) != 2 {
		t.Fatalf("the report keeps the archived machine: %d", len(reps))
	}
	_, b = apiDo(t, m, "GET", srv.URL+"/api/archive?q=old", "")
	if !strings.Contains(string(b), `"total":1`) || !strings.Contains(string(b), j1.ID) {
		t.Fatalf("search: %s", b)
	}
	_, b = apiDo(t, m, "GET", srv.URL+"/api/machines", "")
	if strings.Contains(string(b), j1.ID) {
		t.Fatal("an archived machine is out of the default list")
	}

	// Backup without kept sign-ins: no admin token.
	m.mu.Lock()
	m.Options.ForgetSignins = true
	m.mu.Unlock()
	_, b = apiDo(t, m, "GET", srv.URL+"/api/backup", "")
	if strings.Contains(string(b), m.Admin) || !strings.Contains(string(b), m.ID) || strings.Contains(string(b), `"signins"`) {
		t.Fatalf("backup holds a secret or misses the id (%d bytes)", len(b))
	}

	// Restore on another manager: staged, applied at its next start.
	dir := t.TempDir()
	cfg := Config{DataDir: dir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard}
	m2, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewServer(m2.Handler())
	if code, rb := apiPost(t, m2, srv2.URL+"/api/restore", "not json"); code != 400 {
		t.Fatalf("a bad file: %d %s", code, rb)
	}
	code, rb := apiPost(t, m2, srv2.URL+"/api/restore", string(b))
	srv2.Close()
	admin2, id2 := m2.Admin, m2.ID
	m2.Close()
	if code != 200 || !strings.Contains(string(rb), "next start") {
		t.Fatalf("restore: %d %s", code, rb)
	}
	m3, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer m3.Close()
	m3.mu.Lock()
	defer m3.mu.Unlock()
	if m3.ID != m.ID || m3.ID == id2 || m3.Admin != admin2 || len(m3.archive) != 1 || m3.Jobs[j2.ID] == nil {
		t.Fatalf("restored: id %s admin kept %v archive %d jobs %d", m3.ID, m3.Admin == admin2, len(m3.archive), len(m3.Jobs))
	}
}
