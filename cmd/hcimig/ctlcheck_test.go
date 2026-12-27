package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// The lab, 2026-12-11: ctl check printed the host's report of two hours
// before as if it were the answer (the manager hands back the last report
// until the host agent's new one comes). Only a report made after the
// request is printed, with its time; without one in time, the last one is
// printed and said to be that.
func TestCtlCheckPrintsOnlyANewReport(t *testing.T) {
	asked := time.Now().UTC()
	report := func(when time.Time, detail string) map[string]interface{} {
		return map[string]interface{}{"kind": "hyperv", "target": "hv01", "when": when.Format(time.RFC3339Nano), "verdict": "ok",
			"checks": []interface{}{map[string]interface{}{"id": "reference-points", "title": "Reference points kept by hcimig", "status": "ok", "detail": detail}}}
	}
	oldRep := report(asked.Add(-2*time.Hour), "points of two hours before")
	newRep := report(asked.Add(time.Second), "points of now")
	run := func(answerAfter int) string {
		var mu sync.Mutex
		gets := 0
		var body map[string]interface{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.URL.Path == "/api/state":
				json.NewEncoder(w).Encode(map[string]interface{}{"options": map[string]interface{}{"version": Version}, "connections": []interface{}{map[string]interface{}{"name": "hv01", "kind": "hyperv"}}})
			case r.URL.Path == "/api/connections/hv01/check" && r.Method == "POST":
				json.NewDecoder(r.Body).Decode(&body)
				json.NewEncoder(w).Encode(map[string]interface{}{"report": oldRep, "asked": asked.Format(time.RFC3339Nano)})
			case r.URL.Path == "/api/connections/hv01/check":
				gets++
				rep := oldRep
				if answerAfter >= 0 && gets > answerAfter {
					rep = newRep
				}
				json.NewEncoder(w).Encode(map[string]interface{}{"report": rep})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		op := checkPoll
		checkPoll = 5 * time.Millisecond
		defer func() { checkPoll = op }()
		c := &ctl{base: srv.URL, hc: srv.Client()}
		rd, wr, _ := os.Pipe()
		stdout := os.Stdout
		os.Stdout = wr
		timeout := 1
		c.check("hv01", false, "", timeout, true)
		os.Stdout = stdout
		wr.Close()
		out, _ := io.ReadAll(rd)
		if body["remove_left_over"] != true {
			t.Fatalf("the clean-up was not asked for: %v", body)
		}
		return string(out)
	}
	out := run(2)
	if strings.Contains(out, "two hours before") || !strings.Contains(out, "points of now") || !strings.Contains(out, "report made "+asked.Add(time.Second).Local().Format("2006-01-02 15:04:05")) {
		t.Fatalf("printed:\n%s", out)
	}
	out = run(-1) // no new report within the wait
	if !strings.Contains(out, "no new report came within the wait: this is the last one, made "+asked.Add(-2*time.Hour).Local().Format("2006-01-02 15:04:05")+" (2h0m0s before this request)") || !strings.Contains(out, "points of two hours before") {
		t.Fatalf("printed:\n%s", out)
	}
}

// The lab, 2026-12-11, release 150: ctl check on a Hyper-V host printed
// nothing for 15 minutes although the answer was there a second after the
// request: the host's clock was a little behind the manager's, so the
// report's own time was before the manager's time of the request. The
// manager says when it took the report in ("got"), and that decides.
func TestCtlCheckWithAHostClockBehind(t *testing.T) {
	asked := time.Now().UTC()
	rep := map[string]interface{}{"kind": "hyperv", "target": "hv01", "verdict": "ok",
		"when": asked.Add(-5 * time.Minute).Format(time.RFC3339Nano), "got": asked.Add(time.Second).Format(time.RFC3339Nano),
		"checks": []interface{}{map[string]interface{}{"id": "powershell", "title": "PowerShell answers", "status": "ok", "detail": "the answer"}}}
	if staleReport(rep, asked) {
		t.Fatal("a report the manager took in after the request is called stale because the host's clock is behind")
	}
	if l := reportTimeLine(rep, asked); !strings.HasPrefix(l, "report made ") {
		t.Fatalf("said of a fresh report: %q", l)
	}
	old := map[string]interface{}{"when": asked.Add(time.Minute).Format(time.RFC3339Nano), "got": asked.Add(-time.Hour).Format(time.RFC3339Nano)}
	if !staleReport(old, asked) {
		t.Fatal("a report taken in an hour before the request is called fresh because the host's clock is ahead")
	}
	if l := reportTimeLine(old, asked); !strings.Contains(l, "no new report came within the wait") || !strings.Contains(l, "(1h0m0s before this request)") {
		t.Fatalf("said of the old report: %q", l)
	}
}

// An HCI and its sign-in have the same name as a rule: the check is the one of the destination,
// which has its settings (on the lab the network for the copies was never looked at). Where the
// destination cannot be checked, or what an old check left is to be removed, it is the
// connection's.
func TestCtlCheckTakesTheDestination(t *testing.T) {
	for _, c := range []struct {
		driver string
		left   bool
		want   string
	}{{"hci", false, "destinations"}, {"scp", false, "destinations"}, {"manual", false, "connections"}, {"hci", true, "connections"}} {
		asked := ""
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/state" {
				json.NewEncoder(w).Encode(map[string]interface{}{"options": map[string]interface{}{"version": Version}, "connections": []interface{}{map[string]interface{}{"name": "hci-a", "kind": "hci"}},
					"destinations": []interface{}{map[string]interface{}{"name": "hci-a", "driver": c.driver}}})
				return
			}
			asked = r.URL.Path
			json.NewEncoder(w).Encode(map[string]interface{}{"report": map[string]interface{}{"kind": "hci", "target": "hci-a", "verdict": "ready", "when": time.Now().UTC().Format(time.RFC3339Nano), "checks": []interface{}{}}})
		}))
		stdout := os.Stdout
		os.Stdout, _ = os.Open(os.DevNull)
		(&ctl{base: srv.URL, hc: srv.Client()}).check("hci-a", false, "", 1, c.left)
		os.Stdout = stdout
		srv.Close()
		if asked != "/api/"+c.want+"/hci-a/check" {
			t.Errorf("%+v: asked %s", c, asked)
		}
	}
}
