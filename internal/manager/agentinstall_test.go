package manager

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

type installWorld struct {
	t   *testing.T
	m   *Manager
	url string
	n   *Node
}

func newInstallWorld(t *testing.T) *installWorld {
	t.Helper()
	m, srv := testManager(t)
	w := &installWorld{t: t, m: m, url: srv.URL}
	w.n = w.reg(false)
	return w
}

// reg: the installer (service false) or the service (true) registering.
func (w *installWorld) reg(service bool) *Node {
	w.t.Helper()
	n, err := w.m.registerWith(&RegisterReq{Kind: "agent", Name: "app-three", Version: "test", Service: service,
		Machine: &inventory.Machine{Hostname: "app-three", OS: "Rocky Linux 9.6", Kernel: "5.14.0-570.el9.x86_64", Arch: "x86_64", Firmware: "uefi", Platform: "linux",
			NICs: []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:41"}}}}, "192.0.2.41", w.m.AgentKey, false)
	if err != nil {
		w.t.Fatal(err)
	}
	if w.n != nil && n.ID != w.n.ID {
		w.t.Fatalf("the service registered as another node: %s, %s", n.ID, w.n.ID)
	}
	return n
}

func (w *installWorld) post(base, secret string, in interface{}) (int, map[string]interface{}) {
	w.t.Helper()
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest("POST", base+"/api/node/install", bytes.NewReader(b))
	req.Header.Set("X-Hcimig-Node", w.n.ID+":"+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var out map[string]interface{}
	json.Unmarshal(body, &out)
	return resp.StatusCode, out
}

func (w *installWorld) send(in *InstallReport) map[string]interface{} {
	w.t.Helper()
	c, out := w.post(w.url, w.n.Secret, in)
	if c != 200 {
		w.t.Fatalf("%s: %d %v", in.Phase, c, out)
	}
	return out
}

func (w *installWorld) row() *machineRow {
	w.m.mc.mu.Lock()
	w.m.mc.set = nil // the list is cached for a moment
	w.m.mc.mu.Unlock()
	for _, r := range w.m.machines().rows {
		if r.Kind == "source" && r.SourceID == w.n.ID {
			return r
		}
	}
	w.t.Fatal("no row for the node")
	return nil
}

func eventMsg(m *Manager, step string) string {
	var out []string
	for _, e := range m.tr.Recent(3000) {
		if e.Step == step {
			out = append(out, e.Msg)
		}
	}
	return strings.Join(out, "\n")
}

// The service registers a while after the install began: "wait" says so,
// "done" records it, nothing is a problem, and the bundle has a line.
func TestAgentInstallSeen(t *testing.T) {
	w := newInstallWorld(t)
	w.send(&InstallReport{Phase: "begin", How: "systemd", Program: "/usr/local/sbin/hcimig"})
	if out := w.send(&InstallReport{Phase: "wait"}); out["seen"] != false {
		t.Fatalf("seen before the service registered: %v", out)
	}
	w.reg(true)
	out := w.send(&InstallReport{Phase: "wait"})
	if out["seen"] != true {
		t.Fatalf("not seen after the service registered: %v", out)
	}
	w.send(&InstallReport{Phase: "done", Outcome: "installed", How: "systemd",
		Env: map[string]string{"os_id": "rocky", "selinux": "enforcing", "bogus": "x"}})
	w.m.mu.Lock()
	i := w.n.Install
	w.m.mu.Unlock()
	if i == nil || i.State != "installed" || i.OK == nil || !*i.OK || i.Seconds == nil || i.Env["selinux"] != "enforcing" || i.Env["bogus"] != "" || i.Env["kernel"] == "" {
		t.Fatalf("install %+v", i)
	}
	if !strings.Contains(eventMsg(w.m, "agent.install"), "reached the manager") {
		t.Fatal("no agent.install event")
	}
	if r := w.row(); r.Cause == "agent-service" {
		t.Fatalf("a seen service is a problem: %+v", r)
	}
	// The node API has it.
	if _, st := get(t, w.url+"/api/state", map[string]string{"Authorization": "Bearer " + w.m.Admin}); !strings.Contains(st, `"install":{`) || !strings.Contains(st, `"how":"systemd"`) {
		t.Fatal("/api/state lacks the node's install")
	}
	w.m.mu.Lock()
	lines := string(w.m.osResultsJSONL(nil))
	w.m.mu.Unlock()
	if !strings.Contains(lines, `"kind":"agent-install"`) || !strings.Contains(lines, `"how":"systemd"`) || !strings.Contains(lines, `"ok":true`) || strings.Contains(lines, "app-three") {
		t.Fatalf("os-results: %s", lines)
	}
}

// Never seen: the evidence is kept (masked), the machine is a problem
// until the service comes after all.
func TestAgentInstallNotSeen(t *testing.T) {
	w := newInstallWorld(t)
	w.send(&InstallReport{Phase: "begin", How: "windows-task"})
	w.send(&InstallReport{Phase: "done", Outcome: "not-seen", Reason: "its service did not register with the manager within 10m0s",
		Evidence: "Status: Ready\npassword=hunter2-secret\nlast line"})
	w.m.mu.Lock()
	i := w.n.Install
	w.m.mu.Unlock()
	if i.State != "not-seen" || i.OK == nil || *i.OK || strings.Contains(i.Text, "hunter2-secret") || !strings.Contains(i.Text, "Status: Ready") {
		t.Fatalf("install %+v", i)
	}
	if !strings.Contains(eventMsg(w.m, "agent.install-failed"), "installed on app-three, but its service has not reached the manager: its service did not register") {
		t.Fatalf("event: %q", eventMsg(w.m, "agent.install-failed"))
	}
	r := w.row()
	if r.Group != "problem" || r.Cause != "agent-service" || !strings.Contains(r.Detail, "What to do") {
		t.Fatalf("row %+v", r)
	}
	if causeText(r.Cause) == "" {
		t.Fatal("no text for the cause")
	}
	w.m.mu.Lock()
	lines := string(w.m.osResultsJSONL(nil))
	w.m.mu.Unlock()
	if !strings.Contains(lines, `"ok":false`) || !strings.Contains(lines, `"reason":"not-seen"`) {
		t.Fatalf("os-results: %s", lines)
	}
	// Late after all.
	w.reg(true)
	w.m.mu.Lock()
	st := w.n.Install.State
	w.m.mu.Unlock()
	if st != "installed-late" || w.row().Cause == "agent-service" {
		t.Fatalf("late service: %s %+v", st, w.row())
	}
}

// An install that began and never said how it ended is a problem only
// after a generous while.
func TestAgentInstallSilent(t *testing.T) {
	w := newInstallWorld(t)
	w.send(&InstallReport{Phase: "begin", How: "rc.local"})
	if w.row().Cause == "agent-service" {
		t.Fatal("a problem right after the install began")
	}
	w.m.mu.Lock()
	w.n.Install.At = time.Now().Add(-installNotSeenAfter - time.Minute)
	w.m.mu.Unlock()
	if r := w.row(); r.Cause != "agent-service" || !strings.Contains(r.Detail, "did not say how it ended") {
		t.Fatalf("row %+v", r)
	}
}

// Node credentials only; also through the public listener; the other
// phases.
func TestAgentInstallAuthAndPhases(t *testing.T) {
	w := newInstallWorld(t)
	if c, _ := w.post(w.url, "wrong", &InstallReport{Phase: "begin"}); c != 401 {
		t.Fatalf("wrong secret: %d", c)
	}
	if c, _ := w.post(w.url, w.n.Secret, &InstallReport{Phase: "what"}); c != 400 {
		t.Fatalf("unknown phase: %d", c)
	}
	if c, _ := w.post(w.url, w.n.Secret, &InstallReport{Phase: "wait"}); c != 400 {
		t.Fatalf("wait before begin: %d", c)
	}
	pub := httptest.NewServer(w.m.PublicHandler())
	defer pub.Close()
	if c, out := w.post(pub.URL, w.n.Secret, &InstallReport{Phase: "begin", How: "systemd"}); c != 200 {
		t.Fatalf("public listener: %d %v", c, out)
	}
	w.send(&InstallReport{Phase: "uninstall", Removed: []string{"/usr/local/sbin/hcimig"}, Left: []string{"/var/lib/hcimig: not empty, kept (x)"}})
	if !strings.Contains(eventMsg(w.m, "agent.uninstall"), "1 left: /var/lib/hcimig") {
		t.Fatalf("uninstall event %q", eventMsg(w.m, "agent.uninstall"))
	}
	w.m.mu.Lock()
	w.n.Updating = &AgentUpdate{At: time.Now(), To: "2026.12.03.0900"}
	w.m.mu.Unlock()
	w.send(&InstallReport{Phase: "update-failed", Version: "2026.12.03.0900", Reason: "the new program did not start: exec format error"})
	w.m.mu.Lock()
	e := w.n.Updating.Error
	w.m.mu.Unlock()
	if !strings.Contains(e, "exec format error") || !strings.Contains(eventMsg(w.m, "agent.update-failed"), "exec format error") {
		t.Fatalf("update error %q", e)
	}
}

// A body over 64 KiB is refused; long evidence is capped; a node that was
// deleted cannot report.
func TestAgentInstallSizeAndDeletedNode(t *testing.T) {
	w := newInstallWorld(t)
	w.send(&InstallReport{Phase: "begin", How: "systemd"})
	if c, _ := w.post(w.url, w.n.Secret, &InstallReport{Phase: "done", Outcome: "not-seen", Evidence: strings.Repeat("x", 70<<10)}); c != 400 {
		t.Fatalf("oversized body: %d", c)
	}
	w.send(&InstallReport{Phase: "done", Outcome: "not-seen", Reason: strings.Repeat("r", 5000), Evidence: strings.Repeat("e\n", 12<<10)})
	w.m.mu.Lock()
	n := len(w.n.Install.Text)
	w.m.mu.Unlock()
	if n > 17<<10 {
		t.Fatalf("evidence kept at %d bytes", n)
	}
	w.m.mu.Lock()
	delete(w.m.Nodes, w.n.ID)
	w.m.mu.Unlock()
	if c, _ := w.post(w.url, w.n.Secret, &InstallReport{Phase: "wait"}); c != 401 {
		t.Fatalf("deleted node: %d", c)
	}
}
