package manager

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// A job's params never change where the manager signs in or what it boots:
// the destination's connection, address, pin, login variables and ISO win,
// also for a job stored before the API refused such keys. A job's own
// placement (storage) still applies.
func TestJobParamsCannotOverrideDestination(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Conns["hci-a"] = &Connection{Name: "hci-a", Kind: "hci", URL: "https://192.0.2.10", User: "admin", password: "pw-a", Thumbprint: "AA"}
	m.Conns["hci-b"] = &Connection{Name: "hci-b", Kind: "hci", URL: "https://192.0.2.99", User: "other", password: "pw-b"}
	byConn := &Destination{Name: "d1", Driver: "hci", Params: map[string]string{"connection": "hci-a", "storage": "DS1", "iso": "site.iso"}}
	byEnv := &Destination{Name: "d2", Driver: "hci", Params: map[string]string{"url": "https://192.0.2.11", "thumbprint": "BB", "user_env": "HCI_USER", "pass_env": "HCI_PASS"}}
	p1, err1 := m.destParams(byConn, map[string]string{"connection": "hci-b", "url": "https://203.0.113.5", "_user": "x", "_pass": "y",
		"iso": "evil.iso", "iso_unlisted": "1", "storage": "DS2", "virtio": "off"})
	p2, err2 := m.destParams(byEnv, map[string]string{"url": "https://203.0.113.5", "thumbprint": "", "user_env": "PATH", "pass_env": "HOME", "user": "u", "pass": "p"})
	m.mu.Unlock()
	if err1 != nil || err2 != nil {
		t.Fatalf("destParams: %v / %v", err1, err2)
	}
	if p1["url"] != "https://192.0.2.10" || p1["_user"] != "admin" || p1["_pass"] != "pw-a" || p1["thumbprint"] != "AA" || p1["connection"] != "hci-a" {
		t.Errorf("the job's params changed the sign-in: %v", p1)
	}
	if p1["iso"] != "site.iso" || p1["iso_unlisted"] != "" {
		t.Errorf("the job's params changed the ISO: %v", p1)
	}
	if p1["storage"] != "DS2" || p1["virtio"] != "off" {
		t.Errorf("the job's own settings were dropped: %v", p1)
	}
	if p2["url"] != "https://192.0.2.11" || p2["thumbprint"] != "BB" || p2["user_env"] != "HCI_USER" || p2["pass_env"] != "HCI_PASS" || p2["user"] != "" || p2["pass"] != "" {
		t.Errorf("the job's params changed the sign-in by variables: %v", p2)
	}
}

// The API refuses a job param the destination owns, or one hcimig does not
// know, at POST /api/jobs and at a batch; the job's own settings pass.
func TestJobParamsRefusedAtAPI(t *testing.T) {
	m, url, pim, _ := lowWorld(t)
	for _, c := range []struct{ params, want string }{
		{`{"connection":"vc-a"}`, `may not set \"connection\"`},
		{`{"url":"https://203.0.113.5","thumbprint":""}`, `may not set \"thumbprint\"`},
		{`{"iso":"x.iso"}`, `may not set \"iso\"`},
		{`{"_pass":"x"}`, `may not set \"_pass\"`},
		{`{"colour":"red"}`, `has no setting \"colour\"`},
		{`{"fix_linux":"off"}`, `is 0 (leave this part of the adaptation out) or 1`},
		{`{"fix_everything":"0"}`, `has no setting \"fix_everything\"`},
		{`{"drop_dead_shadow_storage":"0"}`, `is off (the unread stores`},
	} {
		if code, b := asTok(t, "POST", url+"/api/jobs", pim, `{"source_node":"n2","destination":"hci-a","params":`+c.params+`}`); code != 400 || !strings.Contains(b, c.want) {
			t.Errorf("POST /api/jobs %s: %d %s", c.params, code, b)
		}
		if code, b := apiPost(t, m, url+"/api/jobs/batch", `{"connection":"vc-a","refs":["vm-1"],"setup":{"destination":"hci-a","params":`+c.params+`}}`); code != 400 || !strings.Contains(string(b), c.want) {
			t.Errorf("batch %s: %d %s", c.params, code, b)
		}
	}
	if code, b := asTok(t, "POST", url+"/api/jobs", pim, `{"source_node":"n2","destination":"hci-a","params":{"virtio":"off","storage":"DS1"}}`); code != 200 {
		t.Fatalf("the job's own settings: %d %s", code, b)
	}
}

// "bind" never takes another machine's new VM; a limited account is not
// told whose it is when that machine is outside its scope. A new VM of no
// machine may be bound.
func TestBindRefusesAnotherJobsNewVM(t *testing.T) {
	m, url, pim, j := lowWorld(t)
	m.mu.Lock()
	m.Dests["hci-b"] = &Destination{Name: "hci-b", Driver: "auto-test"}
	mapNode(m, "n3", "app-3", &Origin{Site: "local", Connection: "vc-a"})
	m.mu.Unlock()
	jb, err := m.CreateJob(&Job{SourceNode: "n2", Destination: "hci-a", Name: "job-b"})
	if err != nil {
		t.Fatal(err)
	}
	jc, err := m.CreateJob(&Job{SourceNode: "n3", Destination: "hci-b", Name: "job-c"})
	if err != nil {
		t.Fatal(err)
	}
	big := []int64{1 << 20, 1 << 20, 1 << 20}
	m.mu.Lock()
	for _, x := range []struct {
		id  string
		job *Job
	}{{"rb", jb}, {"rc", jc}, {"rfree", nil}} {
		n := &Node{ID: x.id, Kind: "receiver", Name: x.id, DiskMB: big, MACs: []string{"fe:fc:fe:00:00:" + x.id}, wake: make(chan struct{}, 1)}
		m.Nodes[x.id] = n
		if x.job != nil {
			x.job.Receiver, n.JobID = n.ID, x.job.ID
		}
	}
	m.mu.Unlock()
	if code, b := apiDo(t, m, "POST", url+"/api/jobs/"+j.ID+"/bind?arg=rb", ""); code != 400 || !strings.Contains(string(b), "belongs to job-b: release it there first") {
		t.Errorf("admin, job B's VM: %d %s", code, b)
	}
	if code, b := asTok(t, "POST", url+"/api/jobs/"+j.ID+"/bind?arg=rc", pim, ""); code != 403 || strings.Contains(b, "job-c") {
		t.Errorf("operator, a VM outside the scope: %d %s", code, b)
	}
	m.mu.Lock()
	rbJob, rcJob := m.Nodes["rb"].JobID, m.Nodes["rc"].JobID
	m.mu.Unlock()
	if rbJob != jb.ID || rcJob != jc.ID {
		t.Fatalf("rebound: rb %s rc %s", rbJob, rcJob)
	}
	if code, b := asTok(t, "POST", url+"/api/jobs/"+j.ID+"/bind?arg=rfree", pim, ""); code != 200 {
		t.Errorf("a new VM of no machine: %d %s", code, b)
	}
}

// An HCI source VM's code is given once, while the manager waits for that
// VM; a second ask with its MACs (the new VMs' key is in every image) is
// held. A second machine with its MACs is never bound in place of the
// node that reads it; the refusal is traced naming both.
func TestHCISourceCodeOnceAndNoSecondNode(t *testing.T) {
	m, srv, _ := hciSourceSetup(t)
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101&name=web01", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "web01 started", func() bool { return hsRecord(m, "101").State == hsStarting && !hsBusy(m, "101") })
	if code, a := askRole(t, srv, rkey(m), macWeb); code != 200 || a.Role != "source" || a.Enroll == "" {
		t.Fatalf("first ask: %d %+v", code, a)
	}
	if code, a := askRole(t, srv, rkey(m), macWeb, "fe:fc:fe:66:66:66"); code != 200 || a.Role != "hold" || a.Enroll != "" || !strings.Contains(a.Reason, "once") {
		t.Fatalf("second ask: %d %+v", code, a)
	}
	n := bootSource(t, m, "web01", macWeb)
	if s := hsRecord(m, "101"); s.NodeID != n.ID {
		t.Fatalf("not bound: %+v", s)
	}
	// The same node again is fine; another machine (the VM's MAC and one
	// of its own) is refused and the record keeps its node.
	m.mu.Lock()
	id, secret := n.ID, n.Secret
	m.mu.Unlock()
	again, err := m.register(&RegisterReq{ID: id, Secret: secret, Kind: "agent", Name: "web01", Version: "test", MACs: []string{macWeb},
		Machine: &inventory.Machine{Hostname: "web01", BootImage: true, Disks: []inventory.Disk{{Name: "sda", Size: 40 << 30}}}}, "10.0.0.5:1")
	if err != nil || again.ID != n.ID {
		t.Fatalf("the same node again: %v", err)
	}
	_, err = m.register(&RegisterReq{Kind: "agent", Name: "intruder", Version: "test", MACs: []string{macWeb, "fe:fc:fe:66:66:66"},
		Machine: &inventory.Machine{Hostname: "intruder", BootImage: true, Disks: []inventory.Disk{{Name: "sda", Size: 40 << 30}}}}, "10.0.0.66:1")
	if err == nil || !strings.Contains(err.Error(), "already read by the source") {
		t.Fatalf("second machine: %v", err)
	}
	m.mu.Lock()
	s := *m.hciSourceByMAC([]string{macWeb})
	var intruder *Node
	for _, x := range m.Nodes {
		if x.Name == "intruder" {
			intruder = x
		}
	}
	m.mu.Unlock()
	if s.NodeID != n.ID || intruder != nil {
		t.Fatalf("re-pointed: record node %s (want %s), intruder node %v", s.NodeID, n.ID, intruder)
	}
	if code, a := askRole(t, srv, rkey(m), macWeb); a.Role != "hold" || a.Enroll != "" {
		t.Fatalf("ask after bind: %d %+v", code, a)
	}
	if msg := eventMsg(m, "hci-source.second-node"); !strings.Contains(msg, "intruder") || !strings.Contains(msg, n.ID) {
		t.Errorf("trace of the second machine: %q", msg)
	}
	if msg := eventMsg(m, "hci-source.role-refused"); !strings.Contains(msg, "web01") {
		t.Errorf("trace of the second ask: %q", msg)
	}
}

// The LAN install command pins the manager's key where curl can, and in
// every case runs the program only when its SHA-256 is one of this
// manager's builds; PowerShell checks the certificate. Run here with a
// fake curl (old: no --pinnedpubkey) and a fake sudo.
func TestLANInstallCommandChecksTheDownload(t *testing.T) {
	m, _ := testManager(t)
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	good := []byte("the real hcimig build\n")
	if err := os.WriteFile(filepath.Join(m.cfg.DistDir, "hcimig-linux-amd64"), good, 0o644); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	cmds := m.enrollCommands(false, "CODE")
	fp := strings.ToUpper(m.fp)
	m.mu.Unlock()
	sum := sha256.Sum256(good)
	lin, win := cmds["linux_old"], cmds["windows_old"]
	if strings.Contains(lin, "-fkLo") || !strings.Contains(lin, "--pinnedpubkey") || !strings.Contains(lin, hex.EncodeToString(sum[:])) || strings.Contains(lin, "\n") {
		t.Fatalf("linux command: %s", lin)
	}
	if strings.Contains(win, "{$true}") || !strings.Contains(win, fp) || strings.Contains(cmds["hyperv_old"], "{$true}") {
		t.Fatalf("windows command: %s", win)
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh here")
	}
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "curl"), []byte(`#!/bin/sh
case "$1" in --help) echo "usage: curl [options] (an old curl)"; exit 0;; esac
while [ $# -gt 0 ]; do case "$1" in --pinnedpubkey) echo "unknown option" >&2; exit 2;; -o) out=$2; shift;; esac; shift; done
printf '%s\n' "$FAKE_BODY" > "$out"
`), 0o755)
	os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\necho ran > ran\n"), 0o755)
	// The command asks who runs it (no sudo for root) and which kernel
	// this is (too old for the agent?): both answered by stand-ins.
	os.WriteFile(filepath.Join(bin, "id"), []byte("#!/bin/sh\necho \"${FAKE_UID:-1000}\"\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "uname"), []byte("#!/bin/sh\ncase \"$1\" in -m) echo x86_64;; *) echo \"${FAKE_KERNEL:-5.14.0-427.el9.x86_64}\";; esac\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "env"), []byte("#!/bin/sh\necho ran-as-root > ran\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "wget"), []byte("#!/bin/sh\nwhile [ $# -gt 0 ]; do case \"$1\" in -O) out=$2; shift;; esac; shift; done\nprintf '%s\\n' \"$FAKE_BODY\" > \"$out\"; echo wget > used-wget\n"), 0o755)
	run := func(extra ...string) (string, string) {
		dir := t.TempDir()
		cmd := exec.Command("sh", "-c", lin)
		cmd.Dir = dir
		cmd.Env = append(append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH")), extra...)
		out, _ := cmd.CombinedOutput()
		return dir, string(out)
	}
	has := func(dir, name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	// Root needs no sudo (a minimal system may not have one).
	if dir, out := run("FAKE_BODY=the real hcimig build", "FAKE_UID=0"); !has(dir, "ran") || !strings.Contains(readFileString(filepath.Join(dir, "ran")), "ran-as-root") {
		t.Errorf("as root the program must be started without sudo: %s", out)
	}
	// A system older than the agent can run on is told so, in words, and
	// nothing is downloaded or run (CentOS 5: 2.6.18; CentOS 3: 2.4.21).
	for _, k := range []string{"2.6.18-164.el5", "2.4.21-50.EL", "2.6.9-89.EL", "2.6.5-7.244-default", "2.6.31.5"} {
		dir, out := run("FAKE_BODY=the real hcimig build", "FAKE_KERNEL="+k)
		if has(dir, "ran") || has(dir, "hcimig") || !strings.Contains(out, "older than the agent can run on") || !strings.Contains(out, "boot image") || !strings.Contains(out, k) {
			t.Errorf("kernel %s: ran=%v downloaded=%v output: %s", k, has(dir, "ran"), has(dir, "hcimig"), out)
		}
	}
	for _, k := range []string{"2.6.32-504.el6.x86_64", "2.6.39", "3.10.0-1160.el7.x86_64", "6.8.0-45-generic", "2.6.32.59-0.7-default"} {
		if dir, out := run("FAKE_BODY=the real hcimig build", "FAKE_KERNEL="+k); !has(dir, "ran") {
			t.Errorf("kernel %s is not too old, yet the program was not run: %s", k, out)
		}
	}
	// A curl that cannot connect at all (too old for TLS 1.2: exit 35 on
	// CentOS 6.6) leaves the download to wget; the SHA-256 check still
	// decides whether the file is run.
	os.WriteFile(filepath.Join(bin, "curl"), []byte("#!/bin/sh\ncase \"$1\" in --help) echo \"usage: curl [options] (an old curl)\"; exit 0;; esac\necho 'curl: (35) SSL connect error' >&2; exit 35\n"), 0o755)
	if dir, out := run("FAKE_BODY=the real hcimig build"); !has(dir, "ran") || !has(dir, "used-wget") || !strings.Contains(out, "trying wget") {
		t.Errorf("curl without TLS 1.2: wget must fetch the build: ran=%v wget=%v output: %s", has(dir, "ran"), has(dir, "used-wget"), out)
	}
	if dir, out := run("FAKE_BODY=a substituted program"); has(dir, "ran") || has(dir, "hcimig") || !strings.Contains(out, "not a build of this manager") {
		t.Errorf("a substituted program fetched by wget must not run: ran=%v kept=%v output: %s", has(dir, "ran"), has(dir, "hcimig"), out)
	}
	os.WriteFile(filepath.Join(bin, "curl"), []byte(`#!/bin/sh
case "$1" in --help) echo "usage: curl [options] (an old curl)"; exit 0;; esac
while [ $# -gt 0 ]; do case "$1" in --pinnedpubkey) echo "unknown option" >&2; exit 2;; -o) out=$2; shift;; esac; shift; done
printf '%s\n' "$FAKE_BODY" > "$out"
`), 0o755)
	for _, c := range []struct {
		body string
		runs bool
	}{{"the real hcimig build", true}, {"a substituted program", false}} {
		dir := t.TempDir()
		cmd := exec.Command("sh", "-c", lin)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "FAKE_BODY="+c.body)
		out, _ := cmd.CombinedOutput()
		_, ranErr := os.Stat(filepath.Join(dir, "ran"))
		_, fileErr := os.Stat(filepath.Join(dir, "hcimig"))
		if (ranErr == nil) != c.runs || (!c.runs && fileErr == nil) {
			t.Errorf("%q: ran=%v file kept=%v output: %s", c.body, ranErr == nil, fileErr == nil, out)
		}
		if !c.runs && !strings.Contains(string(out), "not a build of this manager") {
			t.Errorf("%q: no reason said: %s", c.body, out)
		}
	}
}

func readFileString(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

// The adaptation's switches a job sets reach the cutover as they are, and
// "do not delete the unread stores of shadow copies" as the adaptation's
// own switch; a migration without them sends neither.
func TestJobSwitchesOfTheAdaptationReachTheCutover(t *testing.T) {
	m, _ := testManager(t)
	src := agentWithFiles(t, m, "web07", "00:50:56:00:00:07", linuxFiles())
	j, _ := readyJob(t, m, src, &Job{Params: map[string]string{"fix_names": "0", "fix_rebuild_ramdisk": "1", "drop_dead_shadow_storage": "off"}})
	final := cutover(t, m, src, j, "[finalize] finished\n")
	if final.Options["fix_names"] != "0" || final.Options["fix_rebuild_ramdisk"] != "1" || final.Options["drop_dead_shadow_storage"] != "0" {
		t.Fatalf("the job's switches did not reach the cutover: %q", final.Options)
	}
	src2 := agentWithFiles(t, m, "web08", "00:50:56:00:00:08", linuxFiles())
	j2, _ := readyJob(t, m, src2, &Job{Params: map[string]string{"drop_dead_shadow_storage": "on"}})
	final = cutover(t, m, src2, j2, "[finalize] finished\n")
	for _, k := range []string{"fix_names", "fix_rebuild_ramdisk", "drop_dead_shadow_storage"} {
		if v, ok := final.Options[k]; ok {
			t.Errorf("a migration that did not turn %s sends it: %q", k, v)
		}
	}
	for _, p := range []map[string]string{{"fix_linux": "no"}, {"drop_dead_shadow_storage": "0"}, {"fix_everything": "0"}} {
		if err := checkJobParams(p); err == nil {
			t.Errorf("%v was accepted", p)
		}
	}
	if err := checkJobParams(map[string]string{"fix_linux": "0", "fix_windows": "1", "fix_uefi": "0", "fix_linkdelay": "0", "fix_cloud_init": "0", "guest_tools": "off"}); err != nil {
		t.Errorf("the documented switches are refused: %v", err)
	}
}
