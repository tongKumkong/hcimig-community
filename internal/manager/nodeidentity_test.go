package manager

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/proto"
)

// The Hyper-V host command of Add a machine carries a join code for one
// Hyper-V host, not the enrollment secret; the secret cannot make one, the
// code makes one host once, and the page then shows a new code.
func TestHypervHostEnrollsOnlyWithItsCode(t *testing.T) {
	m, srv := testManager(t)
	_, e := api(t, m, srv, "GET", "/api/enroll", nil)
	cmd, _ := e["hyperv"].(string)
	if strings.Contains(cmd, m.Enroll) {
		t.Fatalf("the Hyper-V command carries the enrollment secret")
	}
	code := regexp.MustCompile(`HCIMIG_ENROLL='([^']+)'`).FindStringSubmatch(cmd)
	if code == nil || !proto.IsJoinCode(code[1]) {
		t.Fatalf("no join code in %q", cmd)
	}
	if _, err := m.registerWith(&RegisterReq{Kind: "hyperv-host", Name: "HV-A"}, "192.0.2.20", m.Enroll, false); err == nil {
		t.Fatal("the enrollment secret made a Hyper-V host")
	}
	n, err := m.registerWith(&RegisterReq{Kind: "hyperv-host", Name: "HV-A"}, "192.0.2.20", code[1], false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.registerWith(&RegisterReq{Kind: "hyperv-host", Name: "HV-B"}, "192.0.2.21", code[1], false); err == nil {
		t.Fatal("one code made two Hyper-V hosts")
	}
	// The same host after a restart (it forgot its secret, and was silent
	// meanwhile): the same node.
	nodeSilent(m, n.ID)
	if again, err := m.registerWith(&RegisterReq{Kind: "hyperv-host", Name: "HV-A"}, "192.0.2.20", code[1], false); err != nil || again.ID != n.ID {
		t.Fatalf("rejoin: %v", err)
	}
	_, e2 := api(t, m, srv, "GET", "/api/enroll", nil)
	if e2["hyperv"] == cmd {
		t.Fatal("the used code is still offered")
	}
}

// A new VM is bound once (round 11, item D): a second machine with the
// image's key and the new VM's MACs is refused, audited, and pauses the
// job until a person chooses; a restarted new VM is taken back only with
// the key and its MACs while the bound one is silent, never by name and
// address; "keep" lets the copies go on.
func TestNewVMBoundOnce(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	mapNode(m, "src", "payroll-db", &Origin{Site: "local", Connection: "vc"})
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	key := rkey(m)
	m.mu.Lock()
	j.State, j.VM, j.ImageGen = "provisioned", &dest.VM{ID: "vm-9", MACs: []string{"00:50:56:aa:bb:cc"}}, m.receiverKey().Gen
	m.mu.Unlock()
	reg := func(name, remote string) (*Node, error) {
		return m.registerWith(&RegisterReq{Kind: "receiver", Name: name, MACs: []string{"00:50:56:aa:bb:cc"}}, remote, key, false)
	}
	rcv, err := reg("new-1", "198.51.100.7:4000")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	bound := j.Receiver == rcv.ID
	m.mu.Unlock()
	if !bound {
		t.Fatal("the first new VM was not bound")
	}
	// Another machine with the same key and MAC, while the first reports.
	if _, err := reg("other", "203.0.113.50:4000"); err == nil {
		t.Fatal("a second claim took the new VM's place")
	}
	m.mu.Lock()
	recv, claimed := j.Receiver, j.Claimed
	passErr := m.startPass(j, false)
	m.mu.Unlock()
	if recv != rcv.ID || claimed == nil || claimed.From != "203.0.113.50" {
		t.Fatalf("receiver %s, claim %+v", recv, claimed)
	}
	if passErr == nil || !strings.Contains(passErr.Error(), "Two machines say that they are the new VM") {
		t.Fatalf("a copy starts while two machines claim the new VM: %v", passErr)
	}
	if !strings.Contains(auditText(t, m), "node.refused") {
		t.Fatal("the refused claim is not audited")
	}
	if !strings.Contains(fullLogText(m, j), "Two machines say that they are the new VM") {
		t.Fatal("the claim is not in the job's log")
	}
	// The same name and address, without the key: refused.
	if _, err := m.registerWith(&RegisterReq{Kind: "receiver", Name: "new-1", MACs: []string{"00:50:56:aa:bb:cc"}}, "198.51.100.7:4100", "", false); err == nil {
		t.Fatal("a new VM was taken back without the key")
	}
	// The new VM restarted (it lost its node secret) while the bound one
	// is silent: the key and its MACs take it back as the same node.
	m.mu.Lock()
	m.Nodes[rcv.ID].LastSeen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if again, err := reg("new-1", "198.51.100.7:4100"); err != nil || again.ID != rcv.ID {
		t.Fatalf("the bound VM after a restart: %v", err)
	}
	// The person keeps the bound one: copies may start again.
	m.mu.Lock()
	err = m.resolveClaim(j, "claim-keep")
	still := j.Claimed
	m.mu.Unlock()
	if err != nil || still != nil {
		t.Fatalf("keep: %v %+v", err, still)
	}
}

// A poll waiting when its node enrolls again (a new secret) gets nothing
// queued after that: an attach (with the platform password) goes only to a
// poll that proved the present secret.
func TestPollAfterReEnrolGetsNothing(t *testing.T) {
	m, _ := testManager(t)
	col, err := m.register(&RegisterReq{Kind: "collector", Name: "hcimig-collector-p1"}, "192.0.2.6")
	if err != nil {
		t.Fatal(err)
	}
	oldSecret := col.Secret
	got := make(chan error, 1)
	go func() {
		_, err := m.poll(col.ID, oldSecret, nil, 5*time.Second)
		got <- err
	}()
	time.Sleep(100 * time.Millisecond)
	// It was restarted (silent meanwhile) while its old poll still waits.
	nodeSilent(m, col.ID)
	if _, err := m.register(&RegisterReq{Kind: "collector", Name: "hcimig-collector-p1"}, "192.0.2.6"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.enqueue(col, Command{Cmd: "attach"})
	m.mu.Unlock()
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("the poll with the old secret took the queue")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("poll did not return")
	}
}

func fullLogText(m *Manager, j *Job) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Join(m.fullLog(j), "\n")
}

func auditText(t *testing.T, m *Manager) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(m.cfg.DataDir, "logs", "audit.jsonl"))
	return string(b)
}

// A node's kind and a collector's name are fixed; a refusal is audited.
func TestNodeKindAndNameFixed(t *testing.T) {
	m, _ := testManager(t)
	ag, err := m.register(&RegisterReq{Kind: "agent", Name: "web-1", MACs: []string{"00:50:56:00:00:01"}}, "192.0.2.5")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.registerWith(&RegisterReq{ID: ag.ID, Secret: ag.Secret, Kind: "receiver", Name: "web-1"}, "192.0.2.5", "", false); err == nil {
		t.Fatal("an agent became a receiver")
	}
	col, err := m.register(&RegisterReq{Kind: "collector", Name: "hcimig-collector-c1"}, "192.0.2.6")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.registerWith(&RegisterReq{ID: col.ID, Secret: col.Secret, Kind: "collector", Name: "hcimig-collector-c2"}, "192.0.2.6", "", false); err == nil {
		t.Fatal("a collector renamed itself")
	}
	if !strings.Contains(auditText(t, m), "node.refused") {
		t.Fatal("not audited")
	}
}
