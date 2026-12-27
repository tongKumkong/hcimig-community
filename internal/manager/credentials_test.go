package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// Round 11: who may create which node, with what. These are audit-style
// tests: each names a credential and checks everything it may NOT do.

// waitingJob: a job whose new VM the manager created (with the current
// key generation) and that waits for its first report.
func waitingJob(t *testing.T, m *Manager, src string, macs ...string) *Job {
	t.Helper()
	m.mu.Lock()
	if m.Dests["d"] == nil {
		m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	}
	mapNode(m, src, src+"-vm", &Origin{Site: "local", Connection: "vc"})
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: src, Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State, j.VM, j.ImageGen = "provisioned", &dest.VM{ID: "vm-" + src, MACs: macs}, m.receiverKey().Gen
	m.mu.Unlock()
	return j
}

func regRcv(m *Manager, cred, name, remote string, macs ...string) (*Node, error) {
	return m.registerWith(&RegisterReq{Kind: "receiver", Name: name, MACs: macs}, remote, cred, false)
}

func regAgent(m *Manager, cred, name, remote string, public bool) (*Node, error) {
	return m.registerWith(&RegisterReq{Kind: "agent", Name: name, MACs: []string{"00:11:22:00:00:01"}}, remote, cred, public)
}

// Addendum rule 4: a receiver needs BOTH the key of an image the manager
// uploaded AND the MACs of a new VM still waiting for its first report.
func TestReceiverNeedsKeyAndWaitingMACs(t *testing.T) {
	m, _ := testManager(t)
	j := waitingJob(t, m, "s1", "00:50:56:00:00:01")
	key := rkey(m)
	for what, try := range map[string]func() (*Node, error){
		"the key with unknown MACs":    func() (*Node, error) { return regRcv(m, key, "x", "192.0.2.9", "00:50:56:99:99:99") },
		"the key without MACs":         func() (*Node, error) { return regRcv(m, key, "x", "192.0.2.9") },
		"the MACs with no credential":  func() (*Node, error) { return regRcv(m, "", "x", "192.0.2.9", "00:50:56:00:00:01") },
		"the MACs with the agent key":  func() (*Node, error) { return regRcv(m, m.AgentKey, "x", "192.0.2.9", "00:50:56:00:00:01") },
		"the MACs with the old secret": func() (*Node, error) { return regRcv(m, m.Enroll, "x", "192.0.2.9", "00:50:56:00:00:01") },
	} {
		if n, err := try(); err == nil {
			t.Fatalf("%s admitted a receiver %s", what, n.ID)
		}
	}
	n, err := regRcv(m, key, "new-1", "192.0.2.9", "00:50:56:00:00:01")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	bound := j.Receiver == n.ID
	m.mu.Unlock()
	if !bound {
		t.Fatal("key + MACs did not bind the new VM")
	}
	if !strings.Contains(auditText(t, m), "node.refused") {
		t.Fatal("refused enrolments are not audited")
	}
}

// The receiver key creates nothing else: no agent, no collector, no
// Hyper-V host; and never from the public listener.
func TestReceiverKeyCreatesOnlyReceivers(t *testing.T) {
	m, _ := testManager(t)
	key := rkey(m)
	for _, kind := range []string{"agent", "collector", "hyperv-host"} {
		if _, err := m.registerWith(&RegisterReq{Kind: kind, Name: "k-" + kind}, "192.0.2.9", key, false); err == nil {
			t.Fatalf("the receiver key created a %s", kind)
		}
	}
	waitingJob(t, m, "s1", "00:50:56:00:00:02")
	if _, err := m.registerWith(&RegisterReq{Kind: "receiver", Name: "r", MACs: []string{"00:50:56:00:00:02"}}, "192.0.2.9", key, true); err == nil {
		t.Fatal("the receiver key was accepted on the public listener")
	}
}

// The manager's own key for its local readers: agents only, not public.
func TestAgentKeyCreatesOnlyAgents(t *testing.T) {
	m, _ := testManager(t)
	waitingJob(t, m, "s1", "00:50:56:00:00:03")
	if _, err := regRcv(m, m.AgentKey, "r", "192.0.2.9", "00:50:56:00:00:03"); err == nil {
		t.Fatal("the agent key created a receiver")
	}
	if _, err := m.registerWith(&RegisterReq{Kind: "collector", Name: "c"}, "192.0.2.9", m.AgentKey, false); err == nil {
		t.Fatal("the agent key created a collector")
	}
	if _, err := regAgent(m, m.AgentKey, "a", "192.0.2.9", true); err == nil {
		t.Fatal("the agent key was accepted on the public listener")
	}
	if _, err := regAgent(m, m.AgentKey, "a", "192.0.2.9", false); err != nil {
		t.Fatal(err)
	}
}

// /api/enroll: the commands carry an install code (agents only, scoped,
// expiring, reused while good); never a permanent secret or the new VMs'
// key. An expired or revoked code gets one plain sentence.
func TestInstallCodeFromEnroll(t *testing.T) {
	m, srv := testManager(t)
	code, out := api(t, m, srv, "GET", "/api/enroll", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	b, _ := json.Marshal(out)
	for what, s := range map[string]string{"old secret": m.Enroll, "receiver key": rkey(m), "agent key": m.AgentKey} {
		if strings.Contains(string(b), s) {
			t.Fatalf("/api/enroll shows the %s", what)
		}
	}
	ic, _ := out["install_code"].(map[string]interface{})
	if ic == nil || ic["valid"] != "24h" {
		t.Fatalf("install_code: %v", out["install_code"])
	}
	_, again := api(t, m, srv, "GET", "/api/enroll", nil)
	if again["install_code"].(map[string]interface{})["id"] != ic["id"] {
		t.Fatal("a new code each time the dialog opens: one is reused while it is good")
	}
	_, week := api(t, m, srv, "GET", "/api/enroll?valid=7d", nil)
	wc := week["install_code"].(map[string]interface{})
	exp, _ := time.Parse(time.RFC3339Nano, wc["expires"].(string))
	if wc["id"] == ic["id"] || exp.Sub(time.Now()) < 6*24*time.Hour {
		t.Fatalf("7d: %v", wc)
	}
	if c, _ := api(t, m, srv, "GET", "/api/enroll?valid=1y", nil); c != 400 {
		t.Fatal("an unknown life is refused")
	}
	m.mu.Lock()
	plain := m.installCodes["|24h"].code
	m.mu.Unlock()
	if !strings.Contains(string(b), plain) {
		t.Fatal("the command does not carry the install code")
	}
	// Many machines, one code; agents only.
	for _, name := range []string{"web01", "web02", "web03"} {
		if _, err := regAgent(m, plain, name, "192.0.2.10", false); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	waitingJob(t, m, "s1", "00:50:56:00:00:04")
	if _, err := regRcv(m, plain, "r", "192.0.2.9", "00:50:56:00:00:04"); err == nil {
		t.Fatal("an install code created a receiver")
	}
	// Expired: the sentence, with the console's address, in both languages.
	m.mu.Lock()
	m.Codes[ic["id"].(string)].Expires = time.Now().Add(-time.Minute)
	m.mu.Unlock()
	_, err := regAgent(m, plain, "web04", "192.0.2.10", false)
	if err == nil || !strings.Contains(err.Error(), "This install command has expired") || !strings.Contains(err.Error(), "https://127.0.0.1:8443") || !strings.Contains(err.Error(), "หมดอายุ") {
		t.Fatalf("expired: %v", err)
	}
}

// A named account's install code enrols agents into that account's
// source scope only.
func TestInstallCodeScopedToAccount(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	defer func() { pbkdf2Iter = old }()
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.mu.Unlock()
	pw := "a long enough secret"
	for _, a := range []string{"noi", "lek"} {
		if code, b := apiPost(t, m, srv.URL+"/api/accounts", `{"name":"`+a+`","role":"operator","password":"`+pw+`","scope":{"destinations":["hci-a"]}}`); code != 200 {
			t.Fatalf("%d %s", code, b)
		}
	}
	noi := login(t, srv.URL, "noi", pw)
	if code, b := asTok(t, "GET", srv.URL+"/api/enroll", noi, ""); code != 200 || strings.Contains(b, rkey(m)) {
		t.Fatalf("operator enroll: %d", code)
	}
	m.mu.Lock()
	plain := m.installCodes["noi|24h"].code
	m.mu.Unlock()
	n, err := regAgent(m, plain, "app-noi", "192.0.2.11", false)
	if err != nil || n.Account != "noi" {
		t.Fatalf("%v %+v", err, n)
	}
	m.mu.Lock()
	acc := m.Accounts
	errNoi := m.mayUse(acc["noi"], &Job{Destination: "hci-a"}, n)
	errLek := m.mayUse(acc["lek"], &Job{Destination: "hci-a"}, n)
	m.mu.Unlock()
	if errNoi != nil || errLek == nil {
		t.Fatalf("scope: noi %v, lek %v", errNoi, errLek)
	}
}

// After an upgrade the old shared secret enrols agents for the grace only,
// with a notice that says until when; receivers only as generation 0 (a
// new VM created before the upgrade, with its MACs). Then it is refused.
func TestLegacySecretGrace(t *testing.T) {
	m, _ := testManager(t)
	if _, err := regAgent(m, m.Enroll, "a0", "192.0.2.12", false); err == nil {
		t.Fatal("a fresh manager accepts the old secret")
	}
	m.mu.Lock()
	m.LegacyUntil = time.Now().Add(legacyGrace)
	m.mu.Unlock()
	if ns := m.notices(); len(ns) != 1 || ns[0].ID != "legacy-install" || ns[0].TextTH == "" {
		t.Fatalf("notices: %+v", ns)
	}
	if _, err := regAgent(m, m.Enroll, "a1", "192.0.2.12", false); err != nil {
		t.Fatal(err)
	}
	if _, err := regAgent(m, m.Enroll, "a2", "192.0.2.12", true); err == nil {
		t.Fatal("the old secret from the internet")
	}
	j := waitingJob(t, m, "s1", "00:50:56:00:00:05")
	if _, err := regRcv(m, m.Enroll, "r", "192.0.2.9", "00:50:56:00:00:05"); err == nil {
		t.Fatal("the old secret admitted a new VM created after the upgrade")
	}
	m.mu.Lock()
	j.ImageGen = 0 // created before the upgrade, with the old image
	m.mu.Unlock()
	if _, err := regRcv(m, m.Enroll, "r", "192.0.2.9", "00:50:56:00:00:05"); err != nil {
		t.Fatalf("an old-image new VM: %v", err)
	}
	m.mu.Lock()
	m.LegacyUntil = time.Now().Add(-time.Second)
	m.mu.Unlock()
	if _, err := regAgent(m, m.Enroll, "a3", "192.0.2.12", false); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("after the grace: %v", err)
	}
	if len(m.notices()) != 0 {
		t.Fatal("the notice stays after the grace")
	}
}

// Renewal: a new generation at once; a new VM created with the older one
// is still admitted until it reports; the image name changes; when no new
// VM uses the old generation it is dropped.
func TestRenewReceiverKey(t *testing.T) {
	m, srv := testManager(t)
	j := waitingJob(t, m, "s1", "00:50:56:00:00:06")
	oldKey := rkey(m)
	m.mu.Lock()
	oldGen := m.receiverKey().Gen
	m.mu.Unlock()
	code, out := api(t, m, srv, "POST", "/api/enroll/renew", nil)
	if code != 200 || int(out["gen"].(float64)) != oldGen+1 {
		t.Fatalf("%d %v", code, out)
	}
	if rkey(m) == oldKey {
		t.Fatal("the key did not change")
	}
	if b, _ := json.Marshal(out); strings.Contains(string(b), rkey(m)) || strings.Contains(string(b), oldKey) {
		t.Fatal("the renewal shows a key")
	}
	if _, err := regRcv(m, oldKey, "r", "192.0.2.9", "00:50:56:00:00:06"); err != nil {
		t.Fatalf("a new VM made with the old image: %v", err)
	}
	m.mu.Lock()
	j.State = "done"
	m.credentialTick()
	gens := len(m.ReceiverKeys)
	m.mu.Unlock()
	if gens != 1 {
		t.Fatalf("%d generations after the last old new VM is done", gens)
	}
	waitingJob(t, m, "s2", "00:50:56:00:00:07")
	if _, err := regRcv(m, oldKey, "r2", "192.0.2.9", "00:50:56:00:00:07"); err == nil {
		t.Fatal("a dropped generation admitted a new VM")
	}
}

// A manual destination's image carries a one-use code for that job's new
// VM only; it binds that job and nothing else.
func TestManualJobCode(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hand"] = &Destination{Name: "hand", Driver: "manual"}
	mapNode(m, "s1", "erp", &Origin{Site: "local", Connection: "vc"})
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Destination: "hand"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State, j.VM, j.Spec = "provisioned", &dest.VM{ID: "manual"}, &dest.VMSpec{DiskMB: []int64{50000}}
	code, jc, err := m.makeCodeLocked("receiver", "test", int(jobCodeLife/time.Hour), 1, true)
	jc.Job = j.ID
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := regAgent(m, code, "a", "192.0.2.9", false); err == nil {
		t.Fatal("a job code created an agent")
	}
	n, err := m.registerWith(&RegisterReq{Kind: "receiver", Name: "hand-vm", MACs: []string{"00:50:56:00:00:08"}, DiskMB: []int64{100000}, DiskData: []bool{false}}, "192.0.2.9", code, false)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	bound := j.Receiver == n.ID
	m.mu.Unlock()
	if !bound {
		t.Fatal("the job code did not bind its job")
	}
	if _, err := m.registerWith(&RegisterReq{Kind: "receiver", Name: "other", MACs: []string{"00:50:56:00:00:09"}}, "192.0.2.9", code, false); err == nil {
		t.Fatal("a one-use job code admitted a second machine")
	}
	_ = srv
}

// The source image a person downloads carries an agent code: it adds
// sources, never a new VM.
func TestDownloadedImageAddsSourcesOnly(t *testing.T) {
	m, _ := testManager(t)
	_, code := sourceISOCode(t, m)
	waitingJob(t, m, "s1", "00:50:56:00:00:0a")
	if _, err := regRcv(m, code, "r", "192.0.2.9", "00:50:56:00:00:0a"); err == nil {
		t.Fatal("the downloaded image's code created a new VM")
	}
	if _, err := regAgent(m, code, "cold-1", "192.0.2.9", false); err != nil {
		t.Fatal(err)
	}
}

func sourceISOCode(t *testing.T, m *Manager) (*JoinCode, string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	code, jc, err := m.makeCodeLocked("source-iso", "test", int(sourceISOLife/time.Hour), 100000, true)
	if err != nil {
		t.Fatal(err)
	}
	return jc, code
}

// N: the cut-over copy of an agent source that starts its copy of the
// agent is refused as "the migrated copy", even with the source's own id
// and secret; the source itself (its own MACs) is not.
func TestMigratedCopyIsNotASecondSource(t *testing.T) {
	m, _ := testManager(t)
	src, err := m.register(&RegisterReq{Kind: "agent", Name: "rocky", Machine: &inventory.Machine{Hostname: "rocky", NICs: []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:20"}}}}, "192.0.2.30")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: src.ID, Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State, j.VM = "done", &dest.VM{ID: "vm-c", MACs: []string{"fe:fc:fe:00:00:21"}}
	m.mu.Unlock()
	copyReq := func(id, secret string) error {
		_, err := m.registerWith(&RegisterReq{Kind: "agent", Name: "rocky", ID: id, Secret: secret,
			Machine: &inventory.Machine{Hostname: "rocky", NICs: []inventory.NIC{{Name: "eth0", MAC: "FE:FC:FE:00:00:21"}}}}, "198.51.100.40", m.AgentKey, false)
		return err
	}
	if err := copyReq("", ""); err == nil || !strings.Contains(err.Error(), "migrated copy") {
		t.Fatalf("new enrolment of the copy: %v", err)
	}
	if err := copyReq(src.ID, src.Secret); err == nil {
		t.Fatal("the copy with the source's own node file was taken as the source")
	}
	if _, err := m.registerWith(&RegisterReq{Kind: "agent", Name: "rocky", ID: src.ID, Secret: src.Secret,
		Machine: &inventory.Machine{Hostname: "rocky", NICs: []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:20"}}}}, "192.0.2.30", "", false); err != nil {
		t.Fatalf("the source itself: %v", err)
	}
}

// The new VM of a finished migration can be migrated onward: an agent that
// enrols there with an install command made after the cutover is a source
// of its own, and stays one when it restarts. An install command from
// before the cutover (it may have come over with the disks) is not enough,
// and neither is any command while the cutover still runs.
func TestMigratedCopyBecomesASourceWithAFreshInstall(t *testing.T) {
	m, _ := testManager(t)
	src, err := m.register(&RegisterReq{Kind: "agent", Name: "rocky", Machine: &inventory.Machine{Hostname: "rocky", NICs: []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:20"}}}}, "192.0.2.30")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: src.ID, Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	old, _, err := m.makeCodeLocked("agent", "before the cutover", 24, 5, false)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	cut := time.Now().Add(time.Hour)
	m.mu.Lock()
	j.VM = &dest.VM{ID: "vm-c", MACs: []string{"fe:fc:fe:00:00:21"}}
	j.State, j.Passes = "cutover", []Pass{{Start: cut.Add(-time.Minute), Seconds: 60}}
	m.mu.Unlock()
	m.mu.Lock()
	fresh, jc, err := m.makeCodeLocked("agent", "after the cutover", 24, 5, false)
	if err == nil {
		jc.Created = cut.Add(time.Minute)
	}
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	reg := func(id, secret, cred string) (*Node, error) {
		return m.registerWith(&RegisterReq{Kind: "agent", Name: "rocky-new", ID: id, Secret: secret,
			Machine: &inventory.Machine{Hostname: "rocky-new", NICs: []inventory.NIC{{Name: "eth0", MAC: "FE:FC:FE:00:00:21"}}}}, "198.51.100.40", cred, false)
	}
	if _, err := reg("", "", fresh); err == nil || !strings.Contains(err.Error(), "migrated copy") {
		t.Fatalf("while the cutover runs: %v", err)
	}
	m.mu.Lock()
	j.State = "done"
	m.mu.Unlock()
	if _, err := reg("", "", old); err == nil || !strings.Contains(err.Error(), "a command made after that cutover is accepted") {
		t.Fatalf("an install command from before the cutover: %v", err)
	}
	// What it says to remove the agent there runs as it stands.
	if _, err := m.registerWith(&RegisterReq{Kind: "agent", Name: "rocky-new", AgentFiles: &inventory.AgentFiles{OS: "windows", Program: `C:\Program Files\hcimig\hcimig.exe`},
		Machine: &inventory.Machine{Hostname: "rocky-new", NICs: []inventory.NIC{{Name: "eth0", MAC: "FE:FC:FE:00:00:21"}}}}, "198.51.100.40", old, false); err == nil ||
		!strings.Contains(err.Error(), `remove it there (& 'C:\Program Files\hcimig\hcimig.exe' agent --uninstall).`) {
		t.Fatalf("the command that removes it: %v", err)
	}
	if _, err := reg("", "", m.AgentKey); err == nil || !strings.Contains(err.Error(), "migrated copy") {
		t.Fatalf("the manager's standing key: %v", err)
	}
	if _, err := reg(src.ID, src.Secret, fresh); err == nil {
		t.Fatal("the source's own node file with a fresh command was taken as a new source")
	}
	n, err := reg("", "", fresh)
	if err != nil {
		t.Fatalf("a fresh install command on the new VM: %v", err)
	}
	if n.ID == src.ID || n.MigratedFrom != j.ID {
		t.Fatalf("the new source: id %s (the old source is %s), migrated from %q", n.ID, src.ID, n.MigratedFrom)
	}
	// Its agent restarts: its own identity, no code.
	again, err := reg(n.ID, n.Secret, "")
	if err != nil || again.ID != n.ID {
		t.Fatalf("the new source enrolling again with its own identity: %v", err)
	}
	// And it can be migrated; the record says it was migrated before only
	// for the old source, not for this one (another machine).
	if _, err := m.CreateJob(&Job{SourceNode: n.ID, Destination: "d"}); err != nil {
		t.Fatalf("a migration of the new source: %v", err)
	}
	// The same new VM started from the source boot image is no copied
	// agent either: it is taken with the image's own code.
	_, iso := sourceISOCode(t, m)
	b, err := m.registerWith(&RegisterReq{Kind: "agent", Name: "rocky-img",
		Machine: &inventory.Machine{Hostname: "rocky-img", BootImage: true, NICs: []inventory.NIC{{Name: "eth0", MAC: "fe:fc:fe:00:00:21"}}}}, "198.51.100.41", iso, false)
	if err != nil {
		t.Fatalf("the new VM started from the source boot image: %v", err)
	}
	if b.ID == src.ID {
		t.Fatal("the boot image on the new VM was taken as the old source")
	}
}

// The console's install command is a new one once a cutover has ended after
// the last one was made: the refusal of a migrated copy sends people to Add
// a machine for a command "made after that cutover", and the page went on
// showing the one from before it (the lab, 2026-12-06). The older command
// stays valid for those who already have it.
func TestInstallCommandIsNewAfterACutover(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	first, c1, err := m.installCode(nil, "", "24h", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if again, _, _ := m.installCode(nil, "", "24h", 24*time.Hour); again != first {
		t.Fatal("no cutover in between: the same command is expected")
	}
	c1.Created = m.now().Add(-10 * time.Minute)
	m.Jobs["jx"] = &Job{ID: "jx", Name: "moved", State: "done", VM: &dest.VM{ID: "vm-x"},
		Passes: []Pass{{Start: m.now().Add(-3 * time.Minute), Seconds: 60}}}
	second, c2, err := m.installCode(nil, "", "24h", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if second == first || !c2.Created.After(doneAt(m.Jobs["jx"])) {
		t.Fatalf("after a cutover the command must be a new one (same: %v)", second == first)
	}
	if c1.state(m.now()) != "active" {
		t.Fatal("the older command was ended")
	}
	if again, _, _ := m.installCode(nil, "", "24h", 24*time.Hour); again != second {
		t.Fatal("no further cutover: the new command is expected again")
	}
}

// H: an older boot image stays (not removable) while an unfinished job's
// new VM was created with it; then it is listed as removable.
func TestOldImageKeptWhileANewVMBootsFromIt(t *testing.T) {
	m, _ := testManager(t)
	j := waitingJob(t, m, "s1", "00:50:56:00:00:0b")
	m.mu.Lock()
	j.BootImage = "hcimig-site-0000000001.iso"
	m.Images = append(m.Images, UploadedImage{Name: j.BootImage, Datastore: "DS1", Destination: "d", At: time.Now()})
	removable := func() bool {
		b, _ := json.Marshal(m.managerView()["images"])
		var imgs []struct {
			Name      string
			Removable bool
		}
		json.Unmarshal(b, &imgs)
		for _, im := range imgs {
			if im.Name == j.BootImage {
				return im.Removable
			}
		}
		t.Fatal("image not listed")
		return false
	}
	before := removable()
	j.State = "done"
	after := removable()
	m.mu.Unlock()
	if before || !after {
		t.Fatalf("removable while a new VM boots from it: %v; after the job is done: %v", before, after)
	}
}
