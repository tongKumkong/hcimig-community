package manager

import (
	"bufio"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// lowWorld: an operator "pim" with vc-a -> hci-a in scope and one job there.
func lowWorld(t *testing.T) (*Manager, string, string, *Job) {
	t.Helper()
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	t.Cleanup(func() { pbkdf2Iter = old })
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "vsphere", URL: "https://192.0.2.20"}
	mapNode(m, "n1", "app-1", &Origin{Site: "local", Connection: "vc-a"})
	mapNode(m, "n2", "app-2", &Origin{Site: "local", Connection: "vc-a"})
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "n1", Destination: "hci-a"})
	if err != nil {
		t.Fatal(err)
	}
	pw := "a long enough secret"
	if code, b := apiPost(t, m, srv.URL+"/api/accounts", `{"name":"pim","role":"operator","password":"`+pw+`","scope":{"connections":["vc-a"],"destinations":["hci-a"]}}`); code != 200 {
		t.Fatalf("create: %d %s", code, b)
	}
	return m, srv.URL, login(t, srv.URL, "pim", pw), j
}

// Only an admin may set the change record to trusted, per job (action,
// many-machine action, create) and in Settings.
func TestOnlyAnAdminSetsTrusted(t *testing.T) {
	m, url, pim, j := lowWorld(t)
	if code, b := asTok(t, "POST", url+"/api/jobs/"+j.ID+"/change-record?arg=trusted", pim, ""); code != 403 || !strings.Contains(b, "only an admin") {
		t.Fatalf("job action: %d %s", code, b)
	}
	if code, b := asTok(t, "POST", url+"/api/jobs", pim, `{"source_node":"n2","destination":"hci-a","params":{"change_record":"trusted"}}`); code < 400 || !strings.Contains(b, "only an admin") {
		t.Fatalf("create: %d %s", code, b)
	}
	if code, b := asTok(t, "POST", url+"/api/options", pim, `{"change_record":{"vsphere":"trusted"}}`); code != 403 && code != 404 {
		t.Fatalf("settings: %d %s", code, b)
	}
	// Lowering the trust stays open to the operator; an admin may raise it.
	if code, b := asTok(t, "POST", url+"/api/jobs/"+j.ID+"/change-record?arg=checked", pim, ""); code != 200 {
		t.Fatalf("checked: %d %s", code, b)
	}
	if code, b := apiDo(t, m, "POST", url+"/api/jobs/"+j.ID+"/change-record?arg=trusted", ""); code != 200 {
		t.Fatalf("admin: %d %s", code, b)
	}
}

// The access log names the account that made the call.
func TestAccessLogNamesTheAccount(t *testing.T) {
	m, url, pim, j := lowWorld(t)
	asTok(t, "POST", url+"/api/jobs/"+j.ID+"/pause", pim, "")
	want := "pim POST /api/jobs/" + j.ID + "/pause"
	for i := 0; i < 50; i++ {
		found := false
		filepath.Walk(m.cfg.DataDir, func(p string, fi os.FileInfo, err error) error {
			if err == nil && !fi.IsDir() && !found {
				b, _ := os.ReadFile(p)
				found = strings.Contains(string(b), want)
			}
			return nil
		})
		if found || strings.Contains(fullLogText(m, j), want) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no %q in the logs", want)
}

// A named account reads its connection, and its events stream outlives
// the first heartbeat.
func TestNamedAccountConnectionAndEvents(t *testing.T) {
	oldCheck, oldBeat := eventsCheckEvery, heartbeatEvery
	eventsCheckEvery, heartbeatEvery = 100*time.Millisecond, 200*time.Millisecond
	defer func() { eventsCheckEvery, heartbeatEvery = oldCheck, oldBeat }()
	_, url, pim, _ := lowWorld(t)
	if code, b := asTok(t, "GET", url+"/api/connections/vc-a", pim, ""); code != 200 || !strings.Contains(b, "vc-a") {
		t.Fatalf("own connection: %d %s", code, b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", url+"/api/events", nil)
	req.Header.Set("Authorization", "Bearer "+pim)
	r, err := http.DefaultClient.Do(req)
	if err != nil || r.StatusCode != 200 {
		t.Fatalf("events: %v %v", err, r)
	}
	defer r.Body.Close()
	beats := 0
	sc := bufio.NewScanner(r.Body)
	for sc.Scan() && beats < 3 {
		if sc.Text() == "event: heartbeat" {
			beats++
		}
	}
	if beats < 3 {
		t.Fatalf("the stream closed after %d heartbeats", beats)
	}
}
