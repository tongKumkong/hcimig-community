package manager

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

func setHook(t *testing.T, m *Manager, srv *httptest.Server, body map[string]interface{}) map[string]interface{} {
	t.Helper()
	code, out := api(t, m, srv, "POST", "/api/hooks", body)
	if code != 200 {
		t.Fatalf("set a hook %v: %d %v", body, code, out)
	}
	return out
}

func hookBodies(t *testing.T, h *hookSrv) []HookBody {
	t.Helper()
	var out []HookBody
	for _, g := range h.calls() {
		var b HookBody
		if err := json.Unmarshal(g.body, &b); err != nil {
			t.Fatalf("not a hook document: %s", g.body)
		}
		out = append(out, b)
	}
	return out
}

func logHas(j *Job, s string) bool { return strings.Contains(strings.Join(j.Log, "\n"), s) }

// The hook before the cutover is a gate: only 2xx within the time limit
// lets a cutover start; a refusal or silence starts nothing and changes
// nothing; "on no answer: go on" is a choice; a wave or a machine can have
// its own hook or none.
func TestHookBeforeCutoverGatesTheCutover(t *testing.T) {
	h, h2 := newHookSrv(t), newHookSrv(t)
	trustSrv(t, h, h2)
	m, srv := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Waves = map[string]*Wave{"W1": {Name: "W1"}, "W2": {Name: "W2"}}
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Platform: "linux", OS: "Rocky Linux 9", NICs: []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:01", Addrs: []string{"192.0.2.21/24"}}}}}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	j := &Job{ID: "j1", Name: "web-01", SourceNode: "s", Receiver: "r", State: "synced", Destination: "manual", Path: "auto", Token: "t", Wave: "W1",
		Spec: &dest.VMSpec{Name: "j1"}, PassNo: 1, Passes: []Pass{{OK: true, Start: time.Now().Add(-20 * time.Second), Seconds: 10}}}
	m.Jobs["j1"] = j
	m.mu.Unlock()
	finals := func() (n int) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, c := range src.queue {
			if c.Cmd == "sync" && c.Final {
				n++
			}
		}
		return
	}
	setHook(t, m, srv, map[string]interface{}{"scope": "global", "point": hookBefore, "url": h.URL + "/awx/launch/SECRETJOB", "secret": "hook-secret", "timeout_seconds": 1})

	// Refused: nothing starts, nothing is changed, the answer is in the record.
	h.set(409, "change CHG0042 is not approved", 0)
	err := m.Action("j1", "cutover", "")
	if err == nil || !strings.Contains(err.Error(), "did not agree: HTTP 409: change CHG0042 is not approved") || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("a refusal: %v", err)
	}
	if strings.Contains(err.Error(), "SECRETJOB") {
		t.Fatalf("the hook's address is in the error: %v", err)
	}
	m.mu.Lock()
	if j.State != "synced" || j.busy != "" || !logHas(j, "The cutover hook before the cutover") || !logHas(j, "The cutover was not started; nothing was changed") || logHas(j, "SECRETJOB") {
		t.Fatalf("after a refusal: %q busy=%q\n%s", j.State, j.busy, strings.Join(j.Log, "\n"))
	}
	m.mu.Unlock()
	if finals() != 0 {
		t.Fatal("a final copy was ordered although the hook refused")
	}
	b := hookBodies(t, h)
	if len(b) != 1 || b[0].Point != hookBefore || b[0].Machine.Name != "web-01" || b[0].Machine.ID != "j1" || b[0].Wave != "W1" || b[0].Source.After != "keep" ||
		len(b[0].Source.Addresses) != 1 || b[0].Source.Addresses[0] != "192.0.2.21" || b[0].Source.MACs[0] != "00:50:56:00:00:01" || b[0].Manager.ID != m.ID || b[0].Test {
		t.Fatalf("the document: %+v", b)
	}
	if c := h.calls()[0]; c.event != "hook.before-cutover" || !strings.HasPrefix(c.sig, "sha256=") || c.path != "/awx/launch/SECRETJOB" {
		t.Fatalf("the call: %+v", c)
	}

	// Silent: stopped by default.
	h.reset()
	h.set(200, "", 3*time.Second)
	t0 := time.Now()
	err = m.Action("j1", "cutover", "")
	if err == nil || !strings.Contains(err.Error(), "gave no answer") || time.Since(t0) > 2500*time.Millisecond || finals() != 0 {
		t.Fatalf("silence: %v after %s", err, time.Since(t0))
	}
	// The wave says "none here": not asked, the cutover starts.
	setHook(t, m, srv, map[string]interface{}{"scope": "wave", "name": "W1", "point": hookBefore, "off": true})
	h.reset()
	h.set(500, "", 0)
	if err := m.Action("j1", "cutover", ""); err != nil || finals() != 1 || len(h.calls()) != 0 {
		t.Fatalf("the wave has none: %v finals=%d calls=%d", err, finals(), len(h.calls()))
	}
	// The machine's own hook wins over its wave and the manager's.
	m.mu.Lock()
	j.State, src.queue = "synced", nil
	m.mu.Unlock()
	setHook(t, m, srv, map[string]interface{}{"scope": "machine", "name": "j1", "point": hookBefore, "url": h2.URL + "/own", "on_silent": "go", "timeout_seconds": 1})
	h2.set(204, "", 0)
	if err := m.Action("j1", "cutover", ""); err != nil || finals() != 1 || len(h2.calls()) != 1 || len(h.calls()) != 0 {
		t.Fatalf("the machine's own hook: %v finals=%d own=%d global=%d", err, finals(), len(h2.calls()), len(h.calls()))
	}
	m.mu.Lock()
	if !logHas(j, "set for this machine) agreed: HTTP 204") {
		rec := strings.Join(j.Log, "\n")
		m.mu.Unlock() // Close, at the end of a failed test, takes it
		t.Fatalf("the record:\n%s", rec)
	}
	// "On no answer: go on", and the hook is silent: the cutover starts,
	// and the record says on what ground.
	j.State, src.queue = "synced", nil
	m.mu.Unlock()
	h2.set(200, "", 3*time.Second)
	if err := m.Action("j1", "cutover", ""); err != nil || finals() != 1 {
		t.Fatalf("on no answer go on: %v finals=%d", err, finals())
	}
	m.mu.Lock()
	if !logHas(j, "gave no answer") || !logHas(j, "The cutover goes on, as this hook is set (on no answer: go on)") {
		rec := strings.Join(j.Log, "\n")
		m.mu.Unlock() // Close, at the end of a failed test, takes it
		t.Fatalf("the record:\n%s", rec)
	}
	// A refusal stops even then.
	j.State, src.queue = "synced", nil
	m.mu.Unlock()
	h2.set(403, "", 0)
	if err := m.Action("j1", "cutover", ""); err == nil || finals() != 0 {
		t.Fatalf("a refusal with on_silent=go: %v", err)
	}

	// A planned cutover: the hook is asked outside the scheduler's round;
	// refused, the plan is dropped with the reason; agreed, it starts.
	if code, _ := api(t, m, srv, "DELETE", "/api/hooks?scope=machine&name=j1&point="+hookBefore, nil); code != 200 {
		t.Fatal("remove the machine's hook")
	}
	if code, _ := api(t, m, srv, "DELETE", "/api/hooks?scope=wave&name=W1&point="+hookBefore, nil); code != 200 {
		t.Fatal("remove the wave's")
	}
	h.set(409, "freeze period", 0)
	past := time.Now().Add(-time.Minute)
	for _, what := range []string{"the cutover planned for ", "the cutover ordered at "} { // (for now, and it waited)
		h.reset()
		m.mu.Lock()
		if j.CutoverPlan, j.PlanMissed = &past, nil; what == "the cutover ordered at " {
			j.CutoverOrdered = &past
		}
		n := len(j.Log)
		m.cutoverPlanTick()
		m.cutoverPlanTick() // a second round while it is asked: not asked twice
		m.mu.Unlock()
		waitSoon(t, "the plan to be dropped", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return j.PlanMissed != nil })
		m.mu.Lock()
		rec := strings.Join(j.Log[n:], "\n")
		plan, missed, state := j.CutoverPlan, j.PlanMissed, j.State
		m.mu.Unlock()
		if plan != nil || !strings.Contains(missed.Why, "did not agree: HTTP 409: freeze period") || state != "synced" || !strings.Contains(rec, what) || !strings.Contains(rec, " was not started: the cutover hook before the cutover") {
			t.Fatalf("%s, and the hook refused: plan=%v missed=%+v\n%s", what, plan, missed, rec)
		}
		if n := len(h.calls()); n != 1 || finals() != 0 {
			t.Fatalf("asked %d times, finals %d", n, finals())
		}
	}
	h.set(200, "ok", 0)
	past2 := time.Now().Add(-2 * time.Minute)
	m.mu.Lock()
	j.CutoverPlan, j.PlanMissed = &past2, nil
	m.cutoverPlanTick()
	m.mu.Unlock()
	waitSoon(t, "the planned cutover to start", func() bool { return finals() == 1 })
	m.mu.Lock()
	if j.CutoverPlan != nil || j.State != "cutover" || j.PlanMissed != nil {
		t.Fatalf("a planned cutover the hook agreed to: plan=%v state=%s", j.CutoverPlan, j.State)
	}
	m.mu.Unlock()
}

// The hook before the start is asked when the new VM is on its own disk
// and the source has been dealt with. If it does not agree the new VM is
// not started and the machine is held; a person asks again, or starts on
// their own word. The hook after the cutover is told, in the background.
func TestHookBeforeStartHoldsTheNewVM(t *testing.T) {
	oldWait, oldPoll, oldAgent, oldRetry := SourceOffWait, sourceOffPoll, AgentHeadStart, hookAfterRetry
	SourceOffWait, sourceOffPoll, AgentHeadStart = 60*time.Millisecond, 2*time.Millisecond, map[string]time.Duration{"linux": 20 * time.Millisecond}
	hookAfterRetry = []time.Duration{0, 5 * time.Millisecond, 5 * time.Millisecond}
	defer func() {
		SourceOffWait, sourceOffPoll, AgentHeadStart, hookAfterRetry = oldWait, oldPoll, oldAgent, oldRetry
	}()
	h, after := newHookSrv(t), newHookSrv(t)
	trustSrv(t, h, after)
	var calls []string
	var drv orderDriver
	dest.Register("hook-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, srv := collectorManager(t, t.TempDir())
	setHook(t, m, srv, map[string]interface{}{"scope": "global", "point": hookStart, "url": h.URL + "/dns/switch", "timeout_seconds": 1})
	setHook(t, m, srv, map[string]interface{}{"scope": "global", "point": hookAfter, "url": after.URL + "/cmdb", "timeout_seconds": 1})
	m.mu.Lock()
	m.Dests["o"] = &Destination{Name: "o", Driver: "hook-test"}
	run := func(id string, start bool) (*Job, *Node) {
		calls = nil
		src := &Node{ID: "src-" + id, Name: id, Kind: "agent", LastSeen: time.Now(), tookAt: takesOrders, Machine: &inventory.Machine{Platform: "linux"}, wake: make(chan struct{}, 1)}
		m.Nodes[src.ID] = src
		drv = orderDriver{calls: &calls, src: src}
		j := &Job{ID: id, Name: id, Destination: "o", State: "cutover", StartDest: start, ShutdownSrc: true, SourceNode: src.ID,
			VM: &dest.VM{ID: "1", Name: id, MACs: []string{"fe:fc:fe:00:00:01"}}, Spec: &dest.VMSpec{Name: id}, Passes: []Pass{{Final: true, OK: true, Start: time.Now()}}}
		m.Jobs[id] = j
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
		return j, src
	}
	told := func(n *Node) bool {
		for _, c := range n.queue {
			if c.Cmd == "shutdown-source" {
				return true
			}
		}
		return false
	}

	// Agreed: asked after the source was told, before the start; then the
	// hook after the cutover is told that it started.
	j, src := run("good", true)
	m.mu.Unlock()
	m.hookWG.Wait()
	m.mu.Lock()
	if got := strings.Join(calls, "; "); got != "switch (source not told); start (source told)" || j.State != "done" || j.HookHold != nil {
		t.Fatalf("agreed: %s %q", got, j.State)
	}
	b := hookBodies(t, h)
	if len(b) != 1 || b[0].Point != hookStart || b[0].NewVM.ID != "1" || b[0].NewVM.MACs[0] != "fe:fc:fe:00:00:01" || b[0].Source.After != "shutdown" || b[0].NewVM.Started != nil {
		t.Fatalf("before the start: %+v", b)
	}
	ab := hookBodies(t, after)
	if len(ab) != 1 || ab[0].Point != hookAfter || ab[0].NewVM.Started == nil || !*ab[0].NewVM.Started {
		t.Fatalf("after the cutover: %+v", ab)
	}
	if !logHas(j, "the cutover hook before the new VM is started") || !logHas(j, "the cutover hook after the cutover") || !logHas(j, "was told: HTTP 200") {
		t.Fatalf("the record:\n%s", strings.Join(j.Log, "\n"))
	}
	_ = src

	// Refused: the new VM is on its own disk, the source was dealt with,
	// nothing is started; the machine is held and says why.
	h.reset()
	after.reset()
	h.set(503, "the DNS change failed", 0)
	j, src = run("held", true)
	if got := strings.Join(calls, "; "); got != "switch (source not told)" {
		t.Fatalf("held: the destination was asked: %s", got)
	}
	if j.State != "failed" || j.FailedStep != "hook.before-start" || j.HookHold == nil || j.HookHold.Why != "refused" || j.HookHold.Status != 503 || j.HookHold.Answer != "the DNS change failed" ||
		!told(src) || !strings.Contains(j.Detail, "was not started: the cutover hook before the start did not agree (HTTP 503: the DNS change failed)") || !logHas(j, "The new VM was not started") {
		t.Fatalf("held: %q step=%q hold=%+v told=%v\n%s", j.State, j.FailedStep, j.HookHold, told(src), j.Detail)
	}
	if len(after.calls()) != 0 {
		t.Fatal("the hook after the cutover was told of a cutover that is held")
	}
	// The list calls it a held cutover (what the notifications tell).
	if row := m.jobRow(j, m.rowContext()); row.Group != "problem" || row.Cause != "failed:hook.before-start" {
		t.Fatalf("the row: %+v", row)
	} else if k, c := notifyKind(row); k != "cutover.held" || c != "problem" {
		t.Fatalf("the kind: %s %s", k, c)
	}
	// Asked again by a person, still refused: still held.
	m.mu.Unlock()
	err := m.Action("held", "boot", "")
	if err == nil || !strings.Contains(err.Error(), "did not agree: HTTP 503") || len(calls) != 1 {
		t.Fatalf("asked again, refused again: %v %v", err, calls)
	}
	// Now the hook's side is in order: asked again, started, done.
	h.set(200, "", 0)
	if err := m.Action("held", "boot", ""); err != nil {
		t.Fatal(err)
	}
	m.hookWG.Wait()
	m.mu.Lock()
	if j.State != "done" || j.HookHold != nil || !strings.Contains(strings.Join(calls, "; "), "start") || len(h.calls()) != 3 || len(after.calls()) != 1 {
		t.Fatalf("asked again and agreed: %q hold=%+v %v hook=%d after=%d", j.State, j.HookHold, calls, len(h.calls()), len(after.calls()))
	}

	// Silent, held; a person starts on their own word: the hook is not
	// asked again and the record says who decided.
	h.reset()
	h.set(200, "", 3*time.Second)
	j, _ = run("word", true)
	if j.HookHold == nil || j.HookHold.Why != "silent" || !strings.Contains(j.Detail, "gave no answer") {
		t.Fatalf("silent: %+v %q", j.HookHold, j.Detail)
	}
	m.mu.Unlock()
	n := len(h.calls())
	if err := m.Action("word", "boot", "without-hook"); err != nil {
		t.Fatal(err)
	}
	m.hookWG.Wait()
	m.mu.Lock()
	if j.State != "done" || j.HookHold != nil || len(h.calls()) != n || !logHas(j, "a person started the new VM although the cutover hook before the start had not agreed") {
		t.Fatalf("on a person's word: %q calls %d -> %d", j.State, n, len(h.calls()))
	}
	// R2b, the lab, release 144: the time line blamed the source ("the
	// source was not confirmed off") for a hold that was the hook's.
	if !logHas(j, "waited for a person (the cutover hook before the start did not agree)") || logHas(j, "(the source was not confirmed") {
		m.mu.Unlock()
		t.Fatalf("the cutover's time line:\n%s", strings.Join(j.Log, "\n"))
	}

	// A machine that is left off: the gate before the start is not asked
	// (hcimig starts nothing), the hook after the cutover says so.
	h.reset()
	after.reset()
	h.set(500, "", 0)
	j, _ = run("left-off", false)
	m.mu.Unlock()
	m.hookWG.Wait()
	m.mu.Lock()
	ab = hookBodies(t, after)
	if j.State != "done" || len(h.calls()) != 0 || len(ab) != 1 || ab[0].NewVM.Started == nil || *ab[0].NewVM.Started {
		t.Fatalf("left off: %q gate=%d after=%+v", j.State, len(h.calls()), ab)
	}

	// The hook after the cutover fails every time: tried three times, said
	// in the record, and the cutover is finished all the same.
	h.set(200, "", 0)
	after.reset()
	after.set(500, "cmdb down", 0)
	j, _ = run("after-fails", true)
	m.mu.Unlock()
	m.hookWG.Wait()
	m.mu.Lock()
	if j.State != "done" || len(after.calls()) != 3 || !logHas(j, "could not be told (3 tries): HTTP 500") || !logHas(j, "The cutover is finished all the same") {
		t.Fatalf("after fails: %q tries=%d\n%s", j.State, len(after.calls()), strings.Join(j.Log, "\n"))
	}

	// Held for its source first. A person gives their word on the source,
	// and the hook refuses: from then on the hook alone holds the new VM,
	// and the word on the source is not asked for a second time.
	h.set(503, "not yet", 0)
	after.set(200, "", 0)
	j, _ = run("both", true)
	j.HookHold, j.SourceHold = nil, &SourceHold{At: time.Now(), Why: "silent", After: "shutdown"}
	m.mu.Unlock()
	if err := m.Action("both", "boot", ""); err == nil || !strings.Contains(err.Error(), "did not agree: HTTP 503") {
		t.Fatalf("the hook refused after the word on the source: %v", err)
	}
	m.mu.Lock()
	if j.SourceHold != nil || j.HookHold == nil || j.State != "failed" || j.FailedStep != "hook.before-start" {
		t.Fatalf("held by the hook alone: source hold %+v hook hold %+v state %q", j.SourceHold, j.HookHold, j.State)
	}
	m.mu.Unlock()
	h.set(200, "", 0)
	if err := m.Action("both", "boot", ""); err != nil {
		t.Fatal(err)
	}
	m.hookWG.Wait()
	m.mu.Lock()
	if j.State != "done" || j.HookHold != nil {
		t.Fatalf("asked again and agreed: %q %+v", j.State, j.HookHold)
	}
	m.mu.Unlock()
}

// The settings: what is refused, what the API shows (never an address in
// full or a secret), where the address is kept, a wave's hooks following
// its new name, a test call.
func TestHookSettingsAPI(t *testing.T) {
	h := newHookSrv(t)
	trustSrv(t, h)
	m, srv := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Waves = map[string]*Wave{"W1": {Name: "W1"}}
	m.Jobs["j1"] = &Job{ID: "j1", Name: "web-01", State: "synced", Destination: "manual", Wave: "W1", Spec: &dest.VMSpec{Name: "j1"}}
	m.mu.Unlock()
	for _, bad := range []map[string]interface{}{
		{"scope": "global", "point": "during", "url": "https://192.0.2.1/x"},
		{"scope": "global", "point": hookBefore, "url": "http://192.0.2.1/x"},
		{"scope": "global", "point": hookBefore},
		{"scope": "global", "point": hookBefore, "off": true},
		{"scope": "wave", "name": "nope", "point": hookBefore, "url": "https://192.0.2.1/x"},
		{"scope": "machine", "name": "nope", "point": hookBefore, "url": "https://192.0.2.1/x"},
		{"scope": "global", "point": hookBefore, "url": "https://192.0.2.1/x", "timeout_seconds": 600},
		{"scope": "global", "point": hookAfter, "url": "https://192.0.2.1/x", "on_silent": "go"},
		{"scope": "global", "point": hookBefore, "url": "https://192.0.2.1/x", "on_silent": "maybe"},
		{"scope": "site", "point": hookBefore, "url": "https://192.0.2.1/x"},
	} {
		if code, out := api(t, m, srv, "POST", "/api/hooks", bad); code != 400 {
			t.Fatalf("accepted %v: %d %v", bad, code, out)
		}
	}
	out := setHook(t, m, srv, map[string]interface{}{"scope": "wave", "name": "W1", "point": hookStart, "url": h.URL + "/lb/drain/SECRETPATH", "secret": "wave-secret", "fingerprint": h.fp()})
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "SECRETPATH") || strings.Contains(string(raw), "wave-secret") {
		t.Fatalf("the address or the secret is in the answer: %s", raw)
	}
	w := out["waves"].(map[string]interface{})["W1"].(map[string]interface{})[hookStart].(map[string]interface{})
	if w["has_secret"] != true || w["address_kept"] != true || w["timeout_seconds"].(float64) != hookGateDefault || w["on_silent"] != "stop" || !strings.HasSuffix(w["where"].(string), "/…PATH") {
		t.Fatalf("the view: %v", w)
	}
	// Which hook applies to a machine.
	_, out = api(t, m, srv, "GET", "/api/hooks?job=j1", nil)
	eff := out["effective"].(map[string]interface{})
	if e, _ := eff[hookStart].(map[string]interface{}); e == nil || e["from"] != "wave" || len(eff) != 1 {
		t.Fatalf("effective: %v", eff)
	}
	// A test call: marked as a test, signed, answered.
	h.set(200, "pong", 0)
	code, res := api(t, m, srv, "POST", "/api/hooks/test", map[string]interface{}{"scope": "wave", "name": "W1", "point": hookStart})
	b := hookBodies(t, h)
	if code != 200 || res["ok"] != true || res["answer"] != "pong" || len(b) != 1 || !b[0].Test || b[0].Wave != "W1" || h.calls()[0].sig == "" {
		t.Fatalf("test call: %d %v %+v", code, res, b)
	}
	// The wave is renamed: its hook and the kept address follow.
	if code, _ := api(t, m, srv, "POST", "/api/waves/W1/rename", map[string]interface{}{"to": "night-1"}); code != 200 {
		t.Fatal("rename")
	}
	m.mu.Lock()
	j := m.Jobs["j1"]
	hk, from, _ := m.hookFor(j, hookStart)
	c := m.hookCall(j, hookStart, nil)
	if hk == nil || from != "wave" || j.Wave != "night-1" || c == nil || c.missing || c.out.URL != h.URL+"/lb/drain/SECRETPATH" || c.out.Secret != "wave-secret" {
		t.Fatalf("after the rename: %+v from=%q call=%+v", hk, from, c)
	}
	// Sign-ins are not kept and the manager restarted: the address is gone,
	// and a gate that cannot be asked stops (it does not pass silently).
	delete(m.secrets, hookSecretName("wave:night-1", hookStart, "url"))
	c = m.hookCall(j, hookStart, nil)
	res2 := c.do()
	if !c.missing || c.agreed(res2) || !strings.Contains(res2.Err, "is not kept on this manager any more") {
		t.Fatalf("a hook without its address: %+v %+v", c, res2)
	}
	m.mu.Unlock()
	// Removed: nothing applies any more; the audit record has the changes
	// and neither the address nor the secret.
	if code, _ := api(t, m, srv, "DELETE", "/api/hooks?scope=wave&name=night-1&point="+hookStart, nil); code != 200 {
		t.Fatal("remove")
	}
	if code, _ := api(t, m, srv, "DELETE", "/api/hooks?scope=wave&name=night-1&point="+hookStart, nil); code != 404 {
		t.Fatal("removed twice")
	}
	m.mu.Lock()
	if m.hookApplies(j, hookStart) || len(m.secrets) != 0 {
		t.Fatalf("after the removal: %v", m.secrets)
	}
	m.mu.Unlock()
	code, aud := api(t, m, srv, "GET", "/api/audit?limit=50", nil)
	rawAud, _ := json.Marshal(aud)
	if code != 200 || !strings.Contains(string(rawAud), "hooks.set") || !strings.Contains(string(rawAud), "hooks.remove") || !strings.Contains(string(rawAud), "hooks.test") ||
		strings.Contains(string(rawAud), "SECRETPATH") || strings.Contains(string(rawAud), "wave-secret") {
		t.Fatalf("the audit record: %s", rawAud)
	}
}
