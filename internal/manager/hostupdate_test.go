package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/compat"
)

// A: the Hyper-V host service updates itself as an agent does: asked only
// when nothing needs the host, asked again before it stops its readers (a
// copy that started meanwhile wins), copies and cutovers wait while it is
// replaced, the end is seen at its registration, a failure is said once
// and leaves the old service, and a build that cannot do it is told to
// be installed again.
func TestHypervHostUpdatesItselfWhenNothingNeedsIt(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.cfg.Version = "2026.12.11.0900"
	// The service enrols with its node file (its id and secret) from its
	// second start on.
	var last *Node
	reg := func(ver string, knows ...string) *Node {
		r := &RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: ver, Service: true, Knows: knows}
		if last != nil {
			m.mu.Lock()
			r.ID, r.Secret = last.ID, last.Secret
			m.mu.Unlock()
		}
		n, err := m.register(r, "10.1.1.5")
		if err != nil {
			t.Fatal(err)
		}
		last = n
		return n
	}
	cmds := func(n *Node) []string {
		q, err := m.poll(n.ID, n.Secret, hostStatus(time.Now()), time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range q {
			if c.Cmd == "update" {
				if c.Options["version"] != m.cfg.Version {
					t.Fatalf("update to %v", c.Options)
				}
			}
			out = append(out, c.Cmd)
		}
		return out
	}
	has := func(l []string, s string) bool {
		for _, x := range l {
			if x == s {
				return true
			}
		}
		return false
	}
	ready := func(n *Node) map[string]interface{} {
		m.mu.Lock()
		out, err := m.installReport(n, &InstallReport{Phase: "update-ready", Version: m.cfg.Version}, time.Now())
		m.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	// A build that cannot update itself: its row and its check say what to do.
	host := reg("2026.12.10.0800")
	if c := cmds(host); has(c, "update") {
		t.Fatalf("an older build without self-update was asked: %v", c)
	}
	m.mu.Lock()
	cv := map[string]interface{}{}
	m.hypervView(m.Conns["HV01"], cv)
	u, _ := cv["host"].(map[string]interface{})["update"].(map[string]interface{})
	chk := m.Conns["HV01"].Check.Get("host-build")
	m.mu.Unlock()
	if u == nil || u["state"] != "manual" || u["text"] != hostManualUpdate {
		t.Fatalf("the row: %v", cv["host"])
	}
	if chk == nil || chk.Status != compat.Warn || chk.Fix != hostManualUpdate {
		t.Fatalf("the check: %+v", chk)
	}
	if !strings.Contains(hostManualUpdate, "run the install command again on the host: this build is older than the manager and cannot update itself") {
		t.Fatal(hostManualUpdate)
	}

	// The build that can, while a copy runs through it: not asked.
	vm := agentWithFiles(t, m, "erp-hv", "00:15:5d:00:00:01", nil)
	m.mu.Lock()
	vm.Via = "HV01"
	m.mu.Unlock()
	j, _ := readyJob(t, m, vm, &Job{})
	m.mu.Lock()
	j.State = "syncing"
	m.mu.Unlock()
	host = reg("2026.12.10.0800", KnowsSelfUpdate)
	if c := cmds(host); has(c, "update") {
		t.Fatalf("asked during a copy: %v", c)
	}
	m.mu.Lock()
	still := m.Conns["HV01"].Check.Get("host-build") != nil
	m.mu.Unlock()
	if still {
		t.Fatal("the check still says install again")
	}
	// A held cutover whose source the host brings back if it is given up.
	m.mu.Lock()
	j.State, j.SourceHold, j.SrcOffFinal = "failed", &SourceHold{Why: "address"}, "off"
	m.mu.Unlock()
	if c := cmds(host); has(c, "update") {
		t.Fatalf("asked while a held cutover needs the host: %v", c)
	}
	// A cutover planned soon.
	m.mu.Lock()
	soon := time.Now().Add(10 * time.Minute)
	j.State, j.SourceHold, j.SrcOffFinal, j.CutoverPlan = "synced", nil, "", &soon
	m.mu.Unlock()
	if c := cmds(host); has(c, "update") {
		t.Fatalf("asked with a cutover planned soon: %v", c)
	}
	// Switched off: not asked.
	m.mu.Lock()
	j.CutoverPlan = nil
	m.Options.NoCollectorAutoUpdate = true
	m.mu.Unlock()
	if c := cmds(host); has(c, "update") {
		t.Fatalf("asked with automatic updates off: %v", c)
	}
	// Nothing needs it: asked once.
	m.mu.Lock()
	m.Options.NoCollectorAutoUpdate = false
	m.mu.Unlock()
	if c := cmds(host); !has(c, "update") {
		t.Fatalf("not asked: %v", c)
	}
	if c := cmds(host); has(c, "update") {
		t.Fatalf("asked twice: %v", c)
	}
	m.mu.Lock()
	cv = map[string]interface{}{}
	m.hypervView(m.Conns["HV01"], cv)
	m.mu.Unlock()
	if u, _ := cv["host"].(map[string]interface{})["update"].(map[string]interface{}); u == nil || u["state"] != "updating" {
		t.Fatalf("the row while updating: %v", cv["host"])
	}
	// A copy started while it downloaded: put off, not a failed try.
	m.mu.Lock()
	j.State = "syncing"
	m.mu.Unlock()
	if out := ready(host); out["go"] != false || !strings.Contains(out["why"].(string), "a copy of "+j.Name+" runs through it") {
		t.Fatalf("ready during a copy: %v", out)
	}
	m.mu.Lock()
	if u := host.Updating; u.Tries != 0 || u.Error != "" || u.PutOff == "" || u.committed {
		t.Fatalf("put off: %+v", u)
	}
	// Later, nothing runs: asked again, and told to go.
	j.State = "synced"
	host.Updating.At = time.Now().Add(-2 * agentUpdateGap)
	m.mu.Unlock()
	if c := cmds(host); !has(c, "update") {
		t.Fatalf("not asked again after the put-off: %v", c)
	}
	if out := ready(host); out["go"] != true {
		t.Fatalf("ready: %v", out)
	}
	// While it is replaced: a copy waits, a cutover is planned for when it is back.
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if j.State == "syncing" || !strings.Contains(j.Detail, "is updating itself") {
		m.mu.Unlock()
		t.Fatalf("a copy during the update: %s %q", j.State, j.Detail)
	}
	m.mu.Unlock()
	if err := m.Action(j.ID, "cutover", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	plan, log := j.CutoverPlan, strings.Join(j.Log, "\n")
	j.CutoverPlan = nil
	m.mu.Unlock()
	if plan == nil || !strings.Contains(log, "it starts by itself as soon as the host service is back") {
		t.Fatalf("a cutover during the update: plan %v\n%s", plan, log)
	}
	// It comes back on the new build: over, the gate opens.
	host = reg("2026.12.11.0900", KnowsSelfUpdate)
	m.mu.Lock()
	gate := m.hostUpdateGate(vm)
	m.mu.Unlock()
	if host.Updating != nil || gate != "" || !hasEvent(m, "hyperv-host.updated", "") {
		t.Fatalf("after the update: %+v gate %q", host.Updating, gate)
	}

	// A failed try: said once, the old service goes on, nothing waits.
	m.cfg.Version = "2026.12.12.0900"
	if c := cmds(host); !has(c, "update") {
		t.Fatalf("not asked for the next build: %v", c)
	}
	if out := ready(host); out["go"] != true {
		t.Fatalf("ready: %v", out)
	}
	m.mu.Lock()
	_, err := m.installReport(host, &InstallReport{Phase: "update-failed", Version: m.cfg.Version, Reason: "the new program could not be put in place: access denied"}, time.Now())
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	gate = m.hostUpdateGate(vm)
	u2 := *host.Updating
	cv = map[string]interface{}{}
	m.hypervView(m.Conns["HV01"], cv)
	m.mu.Unlock()
	if gate != "" || u2.committed || !strings.Contains(u2.Error, "access denied") {
		t.Fatalf("after a failure: %+v gate %q", u2, gate)
	}
	if u, _ := cv["host"].(map[string]interface{})["update"].(map[string]interface{}); u == nil || u["state"] != "failed" {
		t.Fatalf("the row after a failure: %v", cv["host"])
	}
	n := 0
	for _, e := range m.tr.Recent(3000) {
		if e.Step == "hyperv-host.update-failed" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the failure is said %d times", n)
	}
}
