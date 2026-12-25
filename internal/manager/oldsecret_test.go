package manager

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// The lab, release 184: a source was set back to a snapshot after two copies.
// Its agent was refused for good, and the page said only that the source does
// not report.
func TestASourceThatWasSetBackIsNamed(t *testing.T) {
	m, j, src, _ := strayJob(t)
	m.mu.Lock()
	src.AgentFiles, src.Knows = &inventory.AgentFiles{InGuest: true}, []string{KnowsRekey}
	first := m.newSecret("s", time.Now().Add(-time.Hour))
	src.Secret = first
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	if err := m.report("s", first, &Report{Job: "j1", Pass: 1, Done: true, Result: &transfer.SendResult{}}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	second := src.NextSecret
	m.mu.Unlock()
	poll := func(secret string) error { _, err := m.poll("s", secret, nil, 0); return err }
	if err := poll(second); err != nil {
		t.Fatal(err)
	}
	if poll(first) == nil {
		t.Fatal("the replaced secret still counts")
	}
	ask := func(secret string) string {
		t.Helper()
		_, err := m.registerWith(&RegisterReq{Kind: "agent", Name: "src", ID: "s", Secret: secret}, "192.0.2.7", "", false)
		if err == nil {
			t.Fatal("it was let in")
		}
		return err.Error()
	}
	row := func() *machineRow {
		m.mu.Lock()
		defer m.mu.Unlock()
		cx := m.rowContext()
		return m.jobRow(j, cx)
	}
	if said := ask(strings.Repeat("ab", secretAll/2)); strings.Contains(said, "set back") || src.SetBack != nil {
		t.Fatalf("a made-up secret: %s, %+v", said, src.SetBack)
	}

	end := j.Passes[0].Start.Add(time.Duration(j.Passes[0].Seconds * float64(time.Second)))
	for i := 0; i < 3; i++ {
		if err := poll(second); err != nil || src.SetBack != nil { // the source goes on: it is a clone
			t.Fatalf("%v, %+v", err, src.SetBack)
		}
		if said := ask(first); !strings.Contains(said, "it was set back to a snapshot or restored") || !strings.Contains(said, "install the agent again") {
			t.Fatalf("the machine is told: %s", said)
		}
	}
	if b := src.SetBack; b == nil || b.Before == nil || !b.Before.Equal(end) || b.From != "192.0.2.7" {
		t.Fatalf("%+v, the copy ended at %s", b, end)
	}
	if n := strings.Count(strings.Join(j.Log, "\n"), "a machine that is this source as it was before the copy that ended at"); n != 1 {
		t.Errorf("said %d times in its record:\n%s", n, strings.Join(j.Log, "\n"))
	}
	if r := row(); r.Cause == causeSetBack {
		t.Errorf("the source reports, and its row says %q", r.Cause)
	}
	m.locked(func() { src.LastSeen = time.Now().Add(-time.Hour) })
	if r := row(); r.Status != "src-offline" || r.Cause != causeSetBack || r.Group != "problem" || !strings.HasPrefix(r.Why, "a machine that is this source as it was before") {
		t.Errorf("its row: %s, %s, %s: %s", r.Status, r.Group, r.Cause, r.Why)
	}
	if w := causeText(causeSetBack); w == causeSetBack {
		t.Error("the cause has no words")
	}

	// At another site it asks through the public listener.
	m.locked(func() { src.SetBack = nil })
	for i := 0; i < 20; i++ { // and is not locked out: the install command comes from that address too
		req := httptest.NewRequest(http.MethodPost, "/api/node/register", strings.NewReader("{}"))
		req.Header.Set("X-Hcimig-Node", "s:"+first)
		w := httptest.NewRecorder()
		m.hRegisterOn(true)(w, req)
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "set back to a snapshot") || src.SetBack == nil {
			t.Fatalf("try %d through the public listener: %d %s", i+1, w.Code, w.Body.String())
		}
	}

	// The source itself is back.
	if err := poll(second); err != nil || src.SetBack != nil {
		t.Fatalf("%v, %+v", err, src.SetBack)
	}
}
