package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestJobNamesTimeZone(t *testing.T) {
	for s, off := range map[string]int{"+07:00": 7 * 3600, "-0330": -(3*3600 + 1800), "+5": 5 * 3600, "Asia/Bangkok": 7 * 3600} {
		l := zoneOf(s)
		if l == nil {
			t.Fatalf("%s not read", s)
		}
		if _, o := time.Now().In(l).Zone(); o != off {
			t.Fatalf("%s: offset %d", s, o)
		}
	}
	for _, bad := range []string{"", "Local", "Mars/Base", "+99:00", "+7x"} {
		if zoneOf(bad) != nil {
			t.Fatalf("%q read", bad)
		}
	}
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	for _, id := range []string{"z1", "z2", "z3"} {
		mapNode(m, id, "app-"+id, &Origin{Site: "local"})
	}
	m.mu.Unlock()
	stamp := func(l *time.Location) []string {
		now := time.Now().In(l)
		// the minute may turn while the test runs
		return []string{now.Format("20060102-1504"), now.Add(time.Minute).Format("20060102-1504")}
	}
	has := func(name string, want []string) bool {
		return strings.HasSuffix(name, want[0]) || strings.HasSuffix(name, want[1])
	}
	// The zone of whoever asks. Each stamp is taken before its name is made: taken
	// after it, a minute that turned between the two was a failure.
	asker, utc, set := stamp(time.FixedZone("", 7*3600)), stamp(time.UTC), stamp(time.FixedZone("", -(3*3600+1800)))
	req, _ := http.NewRequest("POST", srv.URL+"/api/jobs", bytes.NewBufferString(`{"source_node":"z1","destination":"hci-a"}`))
	req.Header.Set("Authorization", "Bearer "+m.Admin)
	req.Header.Set("X-Hcimig", "1")
	req.Header.Set("X-Hcimig-TZ", "+07:00")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ ID string }
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	m.mu.Lock()
	n1 := m.Jobs[out.ID].Name
	m.mu.Unlock()
	if !has(n1, asker) {
		t.Fatalf("asker's zone: %s", n1)
	}
	// Nobody says: UTC.
	j2, _ := m.CreateJob(&Job{SourceNode: "z2", Destination: "hci-a"})
	if !has(j2.Name, utc) {
		t.Fatalf("UTC: %s", j2.Name)
	}
	// Settings win.
	if code, b := apiPost(t, m, srv.URL+"/api/options", `{"time_zone":"-03:30"}`); code != 200 {
		t.Fatalf("options: %d %s", code, b)
	}
	if code, _ := apiPost(t, m, srv.URL+"/api/options", `{"time_zone":"Mars/Base"}`); code != 400 {
		t.Fatal("a wrong zone accepted")
	}
	j3, _ := m.CreateJob(&Job{SourceNode: "z3", Destination: "hci-a", zone: time.FixedZone("", 7*3600)})
	if !has(j3.Name, set) {
		t.Fatalf("settings: %s", j3.Name)
	}
}
