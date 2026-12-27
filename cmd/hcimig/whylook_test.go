package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
)

// "look" is an answer like the others: it ends the question, and says that the disks are
// only read. Without what to look for it is none.
func TestDecideRoleLook(t *testing.T) {
	n := 0
	var said []string
	got := decideRole(func([]string) (*manager.RoleAnswer, error) {
		if n++; n == 1 {
			return &manager.RoleAnswer{Role: "look", Name: "db01"}, nil
		}
		return &manager.RoleAnswer{Role: "look", Name: "db01", Look: &manager.LookTask{Job: "j", Code: "c"}}, nil
	}, func() []string { return []string{"fe:fc:fe:00:00:01"} }, func(s string) { said = append(said, s) }, func(time.Duration, bool) {})
	all := strings.Join(said, "\n")
	if got != "look" || n != 2 || !strings.Contains(all, "new VM of db01, which does not start: its disks are only read") {
		t.Fatalf("%s after %d questions\n%s", got, n, all)
	}
}

// The image says that it can look, and takes the manager's time by the clock of its VM.
func TestRoleAsksWithWhatItKnows(t *testing.T) {
	since := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	var in manager.RoleReq
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&in)
		// The clock of this VM is seven hours and four minutes ahead: local time, and wrong.
		w.Header().Set(manager.NowHeader, time.Now().Add(-7*time.Hour-4*time.Minute).UTC().Format(time.RFC3339Nano))
		json.NewEncoder(w).Encode(manager.RoleAnswer{Role: "look", Look: &manager.LookTask{Since: since}})
	}))
	defer s.Close()
	a, err := roleAsker(s.URL, "key")([]string{"fe:fc:fe:00:00:01"})
	if err != nil || len(in.Knows) != 1 || in.Knows[0] != manager.KnowsLook {
		t.Fatalf("%v, asked with %+v", err, in)
	}
	if off := a.Look.Since.Sub(since) - 4*time.Minute; off < -5*time.Second || off > 5*time.Second {
		t.Fatalf("started at %s by the clock of this VM", a.Look.Since)
	}
	for _, c := range []struct{ ahead, want time.Duration }{
		{0, 0}, {3 * time.Minute, 3 * time.Minute}, {-6 * time.Minute, -6 * time.Minute}, {5*time.Hour + 30*time.Minute, 0}, {-3*time.Hour - time.Minute, -time.Minute}} {
		if got := vmTime(since, since, since.Add(c.ahead)); got != since.Add(c.want) {
			t.Errorf("a clock %s ahead: %s", c.ahead, got)
		}
	}
}

func TestLookTellsTheManagerOnce(t *testing.T) {
	look := func(code string) *manager.RoleAnswer {
		return &manager.RoleAnswer{Role: "look", Look: &manager.LookTask{Code: code}}
	}
	hold := &manager.RoleAnswer{Role: "hold", Reason: "it gets its own disk back"}
	gone := errors.New("connection refused")
	type step struct {
		found  bool // the disks are read now; else the manager is asked
		answer *manager.RoleAnswer
		err    error
	}
	for _, c := range []struct {
		name  string
		steps []step
		send  map[string]error // by the code; none: taken
		sent  string           // the codes that were tried
		says  string
	}{
		{"as it goes", []step{{answer: look("b")}, {found: true}, {answer: hold}, {answer: hold}}, nil, "b", "done: the manager has what was found"},
		{"the manager is away for a while", []step{{found: true}, {err: gone}, {answer: look("b")}}, map[string]error{"a": gone}, "a a b", "cannot be reached yet"},
		{"the first code is no longer good", []step{{found: true}, {answer: look("b")}, {answer: hold}}, map[string]error{"a": errRoleStatus{401, "nobody waits"}}, "a b", "done:"},
		{"the manager lost the report", []step{{found: true}, {answer: look("b")}, {answer: hold}}, nil, "a b", "done:"},
		{"a person ended it before the disks were read", []step{{answer: hold}, {found: true}, {answer: hold}}, nil, "", "waiting: it gets its own disk back"},
		// The one that must never happen: whatever the manager says later, this start of the
		// image reads and reports, and nothing else.
		{"it is told to be something else", []step{{answer: &manager.RoleAnswer{Role: "receiver"}}, {found: true}, {answer: &manager.RoleAnswer{Role: "source"}}}, nil, "", "Nothing is done here"},
	} {
		var sent, said []string
		i := 0
		l := &looker{found: make(chan manager.LookReport, 1), say: func(s string) { said = append(said, s) }}
		l.tick = func() <-chan time.Time {
			ch := make(chan time.Time, 1)
			switch {
			case i == len(c.steps):
				close(ch)
			case c.steps[i].found:
				i++
				l.found <- manager.LookReport{Job: "j"}
				return nil
			default:
				ch <- time.Time{}
			}
			return ch
		}
		l.ask = func() (*manager.RoleAnswer, error) { i++; return c.steps[i-1].answer, c.steps[i-1].err }
		l.send = func(code string, r manager.LookReport) error {
			if r.Job != "j" {
				t.Fatalf("%s: %+v", c.name, r)
			}
			sent = append(sent, code)
			return c.send[code]
		}
		l.run("a")
		all := strings.Join(said, "\n")
		if got := strings.Join(sent, " "); got != c.sent || !strings.Contains(all, c.says) || !strings.HasPrefix(all, "look: reading the disks of this VM. Nothing is written to them") {
			t.Errorf("%s: sent %q, want %q\n%s", c.name, got, c.sent, all)
		}
	}
}

func TestLookReadsTheDisks(t *testing.T) {
	probe := func(body string) string {
		p := filepath.Join(t.TempDir(), "probe")
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	r := readDisks(probe(`echo "{\"hostname\":\"$HCIMIG_PROBE_WHY\",\"why\":{\"found\":[{\"code\":\"relabel\"}],\"log\":\"l\",\"log_from\":\"f\",\"bus\":\"ide\"}}"`), "task.json", "j", time.Minute)
	if r.Error != "" || r.Job != "j" || len(r.Found) != 1 || r.Found[0].Code != "relabel" || r.Log != "l" || r.LogFrom != "f" || r.Bus != "ide" {
		t.Fatalf("%+v", r)
	}
	if h := inventory.ReadHardware(""); h != nil && (h.Firmware == "" || r.Firmware != h.Firmware) {
		t.Fatalf("how this VM was started: %q, want %q", r.Firmware, h.Firmware)
	}
	if r := readDisks(probe(`echo '{"why":{}}'`), "", "j", time.Minute); r.Error != "" || len(r.Found) != 0 {
		t.Fatalf("nothing was found, and that is no error: %+v", r)
	}
	for body, want := range map[string]string{`echo '{}'`: "cannot be understood", "exit 3": "failed: exit status 3"} {
		if r := readDisks(probe(body), "", "j", time.Minute); !strings.Contains(r.Error, want) {
			t.Fatalf("%s: %+v", body, r)
		}
	}
	// A disk that does not answer: what it started may hang on.
	began := time.Now()
	if r := readDisks(probe("sleep 30"), "", "j", 100*time.Millisecond); !strings.HasSuffix(r.Error, "took longer than 0 min") || time.Since(began) > 10*time.Second {
		t.Fatalf("%+v after %s", r, time.Since(began))
	}
}

// The report goes with the code of the answer, and a refusal is told from a manager that
// cannot be reached.
func TestLookSender(t *testing.T) {
	var auth string
	var in manager.LookReport
	status := 200
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization")
		json.NewDecoder(r.Body).Decode(&in)
		w.WriteHeader(status)
		w.Write([]byte(`{"error":"nobody waits for this report"}`))
	}))
	send := lookSender(s.URL)
	if err := send("c0de", manager.LookReport{Job: "j", Bus: "ide"}); err != nil || auth != "POST /api/node/look HcimigLook c0de" || in.Job != "j" || in.Bus != "ide" {
		t.Fatalf("%v, %s, %+v", err, auth, in)
	}
	status = 401
	var st errRoleStatus
	if err := send("c0de", in); !errors.As(err, &st) || st.status != 401 || st.msg != "nobody waits for this report" {
		t.Fatalf("%v", err)
	}
	s.Close()
	if err := send("c0de", in); err == nil || errors.As(err, &st) {
		t.Fatalf("%v", err)
	}
}
