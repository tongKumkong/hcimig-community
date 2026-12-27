package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// A provider's ticket system gets a message and has to give it to a customer: the message
// said a machine and a wave, and neither the owner of the list, nor the tenant, nor the
// service the machine belongs to.
func TestAMessageSaysWhoseMachineItIs(t *testing.T) {
	h := newHookSrv(t)
	m, srv, _ := notifyTestManager(t, h, nil)
	m.mu.Lock()
	m.Nodes["s"] = &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now().Add(time.Hour), wake: make(chan struct{}, 1)}
	mk := func(id, owner, tenant string) *Job {
		j := &Job{ID: id, Name: id, SourceNode: "s", State: "synced", Destination: "manual", AppGroup: "shop", Spec: &dest.VMSpec{Name: id},
			Passes: []Pass{{OK: true, Start: time.Now().Add(-time.Minute), Seconds: 5}}}
		if owner != "" {
			j.Plan = &JobPlan{List: "l1", Key: id, Owner: owner}
		}
		if tenant != "" {
			j.Target = &Target{SCP: "scp-one", Pool: "p1", Tenant: "id-" + tenant, TenantName: tenant}
		}
		m.Jobs[id] = j
		return j
	}
	a, b, c := mk("web01", "Acme", "prod-7"), mk("db01", "", "beta"), mk("own01", "", "")
	c.AppGroup = ""
	m.save()
	m.mu.Unlock()
	m.testRound()
	// The same word finds the customer's machines in the list, and so makes their report.
	if code, out := api(t, m, srv, "GET", "/api/machines?q=acme+co", nil); code != 200 || len(out["machines"].([]interface{})) != 0 {
		t.Errorf("another customer: %d %v", code, out["machines"])
	}
	if code, out := api(t, m, srv, "GET", "/api/machines?q=ACME", nil); code != 200 || len(out["machines"].([]interface{})) != 1 {
		t.Errorf("the owner does not find its machine: %d %v", code, out["machines"])
	}
	fail := func(step string, l ...*Job) *NotifyMessage {
		t.Helper()
		was := len(h.msgs(t))
		m.mu.Lock()
		for _, j := range l {
			j.State, j.FailedStep = "failed", step
		}
		m.save()
		m.mu.Unlock()
		m.testRound()
		if got := h.msgs(t); len(got) == was+1 {
			return &got[was]
		}
		t.Fatalf("%d messages, want one more than %d", len(h.msgs(t)), was)
		return nil
	}
	one := fail("finalize", a)
	if w := one.Machine; w == nil || w.Owner != "Acme" || w.Tenant != "prod-7" || w.TenantID != "id-prod-7" || w.AppGroup != "shop" || !strings.HasPrefix(one.Text, "web01 (owner Acme) needs you") {
		t.Errorf("one machine: %+v %q", w, one.Text)
	}
	two := fail("disk.send", b, c)
	if !strings.Contains(two.Text, "db01 (tenant beta)") || !strings.Contains(two.Text, "own01") || strings.Contains(two.Text, "own01 (") || !strings.HasPrefix(two.Text, "2 machines need you") {
		t.Errorf("two of different customers: %q", two.Text)
	}
	raw, _ := json.Marshal(two.Machines)
	if s := string(raw); !strings.Contains(s, `"tenant":"beta","tenant_id":"id-beta","app_group":"shop"`) || !strings.Contains(s, `{"id":"own01","name":"own01"}`) {
		t.Errorf("the list of them: %s", s)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	hook := string(m.hookBody(a, "before-start", nil, false))
	if !strings.Contains(hook, `"name":"web01","owner":"Acme","tenant":"prod-7","tenant_id":"id-prod-7","app_group":"shop"}`) {
		t.Errorf("the hook: %s", hook)
	}
	if hook = string(m.hookBody(c, "before-start", nil, false)); !strings.Contains(hook, `"machine":{"id":"own01","name":"own01"}`) {
		t.Errorf("nothing is known of it, and the hook says something: %s", hook)
	}
}

// The words in the text of a message: one customer stands once, with the wave.
func TestOneCustomerStandsOnceInAMessage(t *testing.T) {
	of := func(name, wave, owner string) notifyEvent {
		return notifyEvent{Kind: "cutover.done", Category: "cutover-done", ID: name, Name: name, Wave: wave, whose: whose{Owner: owner}}
	}
	for want, evs := range map[string][]notifyEvent{
		"a (wave w1, owner Acme) is cut over":                             {of("a", "w1", "Acme")},
		"a (owner Acme) is cut over":                                      {of("a", "", "Acme")},
		"2 machines (wave w1, owner Acme) are cut over: a, b":             {of("a", "w1", "Acme"), of("b", "w1", "Acme")},
		"2 machines (wave w1) are cut over: a (owner Acme), b (owner Be)": {of("a", "w1", "Acme"), of("b", "w1", "Be")},
		"2 machines are cut over: a, b":                                   {of("a", "w1", ""), of("b", "w2", "")},
	} {
		if got := notifyMessages(evs, "id", "", "", time.Now(), time.UTC); len(got) != 1 || got[0].Text != want {
			t.Errorf("%q, want %q", got[0].Text, want)
		}
	}
}

// The report of a wave says whose machines it is of, and its files who has to be told of
// which night: the CSV had no owner.
func TestTheReportSaysWhoseMachinesTheyAre(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	for _, id := range []string{"sql", "web"} {
		m.Jobs[id].Plan = &JobPlan{List: "l1", Key: id, Owner: "Acme Co."}
	}
	all := m.reportData("")
	m.mu.Unlock()
	for lang, want := range map[string]string{"en": "Owner (your list)</span> <b>Acme Co. (2)</b>", "th": "</span> <b>Acme Co. (2)</b>"} {
		b, err := renderReport(all, lang, "v", time.Now(), reportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), want) {
			t.Errorf("%s: the first page does not name the owner", lang)
		}
	}
	b, _ := renderReportCSV(all)
	rows, n := csvRows(t, b), 0
	if rows[0][len(rows[0])-1] != "owner" {
		t.Errorf("the CSV ends with %q", rows[0][len(rows[0])-1])
	}
	for _, r := range rows[1:] {
		if r[len(r)-1] == "Acme Co." {
			n++
		}
	}
	if n != 2 {
		t.Errorf("the CSV has the owner of %d machines, want 2", n)
	}
}
