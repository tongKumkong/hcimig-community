package manager

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFirstSentence(t *testing.T) {
	for in, want := range map[string]string{
		"read PhysicalDrive1 at offset 128849018880: The device is not ready. (already copied blocks are kept)": "read PhysicalDrive1 at offset 128849018880: The device is not ready",
		"the source 192.0.2.7 went silent. It is asked again":                                                   "the source 192.0.2.7 went silent",
		"no room, e.g. A or B, is left.":                                                                        "no room, e.g. A or B, is left",
		"first line\nsecond line":                                                                               "first line",
		"":                                                                                                      "",
		strings.Repeat("word ", 60) + "end. Then":                                                               strings.TrimSpace(strings.Repeat("word ", 32)) + "…",
	} {
		if got := firstSentence(in, reasonLen); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

// Two machines that stopped at the same step for two reasons show two
// reasons; machines with one reason say it once for all of them, whatever
// their names and numbers.
func TestAProblemSaysItsReason(t *testing.T) {
	m, srv := testManager(t)
	js := []*Job{}
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	for _, k := range []string{"shop-one", "shop-two"} {
		mapNode(m, k, k, &Origin{Site: "local"})
	}
	m.mu.Unlock()
	for _, k := range []string{"shop-one", "shop-two"} {
		j, err := m.CreateJob(&Job{SourceNode: k, Name: k, Destination: "hci-a"})
		if err != nil {
			t.Fatal(err)
		}
		js = append(js, j)
	}
	look := func(d1, d2 string) (map[string]string, string, string) {
		t.Helper()
		m.mu.Lock()
		for i, d := range []string{d1, d2} {
			js[i].State, js[i].FailedStep, js[i].Detail = "failed", "pass.done", d
		}
		m.mu.Unlock()
		m.mc.mu.Lock()
		m.mc.set = nil // the rows are kept for a moment
		m.mc.mu.Unlock()
		var l struct {
			Machines []struct{ Name, Cause, Why string }
			Texts    map[string]string `json:"cause_text"`
		}
		_, b := apiDo(t, m, "GET", srv.URL+"/api/machines", "")
		if err := json.Unmarshal(b, &l); err != nil {
			t.Fatalf("%v %s", err, b)
		}
		why := map[string]string{}
		for _, r := range l.Machines {
			if r.Cause != "failed:pass.done" {
				t.Fatalf("the key of the filter: %+v", r)
			}
			why[r.Name] = r.Why
		}
		var s struct {
			Problems []struct{ Cause, Text, Why string }
		}
		_, b = apiDo(t, m, "GET", srv.URL+"/api/summary", "")
		if err := json.Unmarshal(b, &s); err != nil || len(s.Problems) != 1 || s.Problems[0].Text != l.Texts["failed:pass.done"] {
			t.Fatalf("%v %s", err, b)
		}
		return why, s.Problems[0].Text, s.Problems[0].Why
	}
	why, text, shared := look("read sda of shop-one at 4096: input/output error. Tried 3 times", "read sda of shop-two at 8192: input/output error. Tried 3 times")
	if text != "The copy stopped" || why["shop-one"] != "read sda of shop-one at 4096: input/output error" || shared != "read sda of … at …: input/output error" {
		t.Fatalf("one reason: %q %v %q", text, why, shared)
	}
	why, _, shared = look("the new VM went silent", "the source's disk is gone")
	if why["shop-one"] != "the new VM went silent" || why["shop-two"] != "the source's disk is gone" || shared != "" {
		t.Fatalf("two reasons: %v %q", why, shared)
	}
	if _, _, shared = look("the new VM went silent", "the new VM went silent"); shared != "the new VM went silent" {
		t.Fatalf("the same words: %q", shared)
	}
}
