package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

func addAgent(t *testing.T, m *Manager, name, mac string) *Node {
	t.Helper()
	n, err := m.register(&RegisterReq{Kind: "agent", Name: name, Version: "test", Machine: &inventory.Machine{
		Hostname: name, OS: "Debian 12", Firmware: "bios", CPUs: 2, MemoryMB: 2048,
		Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true, Bootable: true}},
		NICs:  []inventory.NIC{{Name: "eth0", MAC: mac}}}}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func addJob(t *testing.T, m *Manager, n *Node) *Job {
	t.Helper()
	j, err := m.CreateJob(&Job{SourceNode: n.ID})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// ship posts a batch to /api/node/logs as node n.
func ship(t *testing.T, srv *httptest.Server, n *Node, stream string, evs ...trace.Event) (int, uint64) {
	t.Helper()
	var lines [][]byte
	for i := range evs {
		lines = append(lines, trace.MarshalLine(&evs[i]))
	}
	return post(t, srv, n, trace.EncodeBatch(stream, 1, lines))
}

func post(t *testing.T, srv *httptest.Server, n *Node, body []byte) (int, uint64) {
	t.Helper()
	req, _ := http.NewRequest("POST", srv.URL+"/api/node/logs", bytes.NewReader(body))
	if n != nil {
		req.Header.Set("X-Hcimig-Node", n.ID+":"+n.Secret)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var rep trace.BatchReply
	json.NewDecoder(r.Body).Decode(&rep)
	return r.StatusCode, rep.Acked
}

func readEvents(t *testing.T, path string) []trace.Event {
	t.Helper()
	var out []trace.Event
	scanFiles(trace.Segments(path), func(e *trace.Event, _ []byte) bool { out = append(out, *e); return true })
	return out
}

func TestNodeLogsDedupeAndSpoofing(t *testing.T) {
	m, srv := testManager(t)
	a := addAgent(t, m, "web01", "00:11:22:33:44:01")
	b := addAgent(t, m, "db01", "00:11:22:33:44:02")
	ja, jb := addJob(t, m, a), addJob(t, m, b)

	ev := func(seq uint64, job, msg string) trace.Event {
		return trace.Event{Seq: seq, T: time.Now(), Level: trace.Info, Job: job, Msg: msg, Node: "forged-name", Role: "manager"}
	}
	two, three := ev(2, "", "two"), ev(3, jb.ID, "spoofed into another job")
	code, acked := ship(t, srv, a, "streamA", ev(1, ja.ID, "one"), two, three)
	if code != 200 || acked != 3 {
		t.Fatalf("ship: %d acked %d", code, acked)
	}
	// Resend after a "lost ack": duplicates are dropped, new ones kept.
	code, acked = ship(t, srv, a, "streamA", two, three, ev(4, ja.ID, "four"))
	if code != 200 || acked != 4 {
		t.Fatalf("resend: %d acked %d", code, acked)
	}
	got := readEvents(t, m.store.jobPath(ja.ID))
	var msgs []string
	for _, e := range got {
		if e.NodeID != a.ID {
			continue // the manager's own events of the job
		}
		msgs = append(msgs, e.Msg)
		if e.Node != "web01" || e.Role != "source" || e.RT.IsZero() {
			t.Errorf("node claims must be replaced: %+v", e)
		}
		if e.Msg == "spoofed into another job" && e.F["claimed_job"] != jb.ID {
			t.Errorf("claimed job not recorded: %+v", e)
		}
	}
	if strings.Join(msgs, ",") != "one,two,spoofed into another job,four" {
		t.Errorf("job A log from the node: %v", msgs)
	}
	for _, e := range readEvents(t, m.store.jobPath(jb.ID)) {
		if strings.Contains(e.Msg, "spoofed") {
			t.Errorf("a node wrote into another node's job: %+v", e)
		}
	}
	// Unauthenticated or wrong secret.
	if code, _ := post(t, srv, nil, trace.EncodeBatch("x", 1, nil)); code != http.StatusUnauthorized {
		t.Errorf("no auth: %d", code)
	}
	bad := *a
	bad.Secret = "wrong-secret-123"
	if code, _ := post(t, srv, &bad, trace.EncodeBatch("x", 1, nil)); code != http.StatusUnauthorized {
		t.Errorf("wrong secret: %d", code)
	}
	// Too large a batch.
	var lines [][]byte
	for i := 0; i < trace.BatchMaxEvents+1; i++ {
		e := ev(uint64(100+i), "", "x")
		lines = append(lines, trace.MarshalLine(&e))
	}
	if code, _ := post(t, srv, a, trace.EncodeBatch("streamA", 100, lines)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized batch: %d", code)
	}
	// Warnings reach the console's short job log; a failed step is remembered.
	ship(t, srv, a, "streamA", trace.Event{Seq: 10, T: time.Now(), Level: trace.Error, Step: "disk.send", Ph: trace.PhFail, Err: "read /dev/sda at 4096: input/output error", Msg: "disk.send FAILED"})
	m.mu.Lock()
	logged := strings.Join(ja.Log, "\n")
	fs := ja.FailedStep
	m.mu.Unlock()
	if !strings.Contains(logged, "source: disk.send FAILED: read /dev/sda at 4096") || fs != "disk.send" {
		t.Errorf("job log %q, failed step %q", logged, fs)
	}
}

// A node that keeps its events in a spool and restarts resumes shipping
// where it stopped: no gaps and no duplicates at the manager.
func TestAgentRestartResumesFromSpool(t *testing.T) {
	m, srv := testManager(t)
	a := addAgent(t, m, "web01", "00:11:22:33:44:01")
	j := addJob(t, m, a)
	send := func(ctx context.Context, body []byte) (uint64, error) {
		req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/api/node/logs", bytes.NewReader(body))
		req.Header.Set("X-Hcimig-Node", a.ID+":"+a.Secret)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err
		}
		defer r.Body.Close()
		if r.StatusCode != 200 {
			return 0, fmt.Errorf("HTTP %d", r.StatusCode)
		}
		var rep trace.BatchReply
		return rep.Acked, json.NewDecoder(r.Body).Decode(&rep)
	}
	dir := t.TempDir()
	sp, _ := trace.OpenSpool(dir, 8<<20)
	l := trace.New(trace.Options{Spool: sp, Stderr: io.Discard})
	sh := trace.NewShipper(l, send)
	for i := 0; i < 700; i++ {
		l.With(j.ID, 1).Infof("run1 %d", i)
	}
	if err := sh.Flush(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	for i := 700; i < 900; i++ {
		l.With(j.ID, 1).Infof("run1 %d", i)
	}
	l.SyncFiles(5 * time.Second) // crash: 200 events never shipped

	sp2, _ := trace.OpenSpool(dir, 8<<20)
	l2 := trace.New(trace.Options{Spool: sp2, Stderr: io.Discard})
	sh2 := trace.NewShipper(l2, send)
	for i := 0; i < 100; i++ {
		l2.With(j.ID, 1).Infof("run2 %d", i)
	}
	if err := sh2.Flush(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	var seqs []uint64
	for _, e := range readEvents(t, m.store.jobPath(j.ID)) {
		if e.NodeID == a.ID {
			seqs = append(seqs, e.Seq)
		}
	}
	if len(seqs) != 1000 {
		t.Fatalf("manager stored %d events, want 1000", len(seqs))
	}
	for i, s := range seqs {
		if s != uint64(i+1) {
			t.Fatalf("event %d has seq %d (gap or duplicate)", i, s)
		}
	}
}

func TestStoreFilesRotationAndCap(t *testing.T) {
	old := logSegmentSize
	logSegmentSize = 4 << 10
	defer func() { logSegmentSize = old }()
	dir := t.TempDir()
	s, err := newLogStore(dir, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]bool{"live1": true}
	s.isLive = func(id string) bool { return live[id] }
	pad := strings.Repeat("p", 200)
	for i := 0; i < 400; i++ {
		s.append(&trace.Event{T: time.Now(), Seq: uint64(i + 1), Level: trace.Info, Job: "live1", Msg: fmt.Sprintf("live %d %s", i, pad)})
		s.append(&trace.Event{T: time.Now(), Seq: uint64(i + 1), Level: trace.Info, Job: "done1", Msg: fmt.Sprintf("done %d %s", i, pad)})
	}
	s.append(&trace.Event{T: time.Now(), Seq: 1, Level: trace.Info, NodeID: "manager", Msg: "manager line"})
	s.append(&trace.Event{T: time.Now(), Seq: 1, Level: trace.Info, NodeID: "n1", Msg: "node line"})
	s.closeAll()
	// Per-job files with everything in arrival order, rotated in segments.
	evs := readEvents(t, s.jobPath("live1"))
	if len(evs) != 400 || !strings.HasPrefix(evs[0].Msg, "live 0 ") || !strings.HasPrefix(evs[399].Msg, "live 399 ") {
		t.Fatalf("live1: %d events", len(evs))
	}
	for i := 1; i < len(evs); i++ {
		if !evs[i].RT.After(evs[i-1].RT) {
			t.Fatal("receive times must increase strictly")
		}
	}
	if segs := s.jobFiles("live1"); len(segs) < 5 {
		t.Errorf("expected rotation into several segments, got %v", segs)
	}
	if e := readEvents(t, filepath.Join(s.dir, "manager.jsonl")); len(e) != 1 || e[0].Msg != "manager line" {
		t.Errorf("manager.jsonl: %+v", e)
	}
	if e := readEvents(t, filepath.Join(s.dir, "node-n1.jsonl")); len(e) != 1 || e[0].Msg != "node line" {
		t.Errorf("node-n1.jsonl: %+v", e)
	}
	filepath.Walk(s.dir, func(p string, fi os.FileInfo, err error) error {
		if fi.IsDir() && fi.Mode().Perm() != 0o700 || !fi.IsDir() && fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v", p, fi.Mode().Perm())
		}
		return nil
	})
	// The cap removes the finished job's log first. The live job alone is
	// over the cap too: its oldest segments go, its newest events stay, in
	// one piece up to the last one.
	s.enforce()
	if len(s.jobFiles("done1")) != 0 {
		t.Error("finished job's log should be deleted first")
	}
	evs = readEvents(t, s.jobPath("live1"))
	if n := len(evs); n == 400 || n < 100 || !strings.HasPrefix(evs[n-1].Msg, "live 399 ") {
		t.Fatalf("live job's log: %d events", n)
	}
	for i := 1; i < len(evs); i++ {
		var a, b int
		fmt.Sscanf(evs[i-1].Msg, "live %d", &a)
		fmt.Sscanf(evs[i].Msg, "live %d", &b)
		if b != a+1 {
			t.Fatalf("a gap in the live job's log between %d and %d", a, b)
		}
	}
	if total, _ := s.usage(); total > 64<<10 {
		t.Errorf("still %d bytes", total)
	}
}

// Thousands of logs written at once do not mean thousands of open files.
func TestStoreKeepsFewFilesOpen(t *testing.T) {
	s, err := newLogStore(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	s.maxOpen = 10
	for i := 0; i < 50; i++ {
		s.append(&trace.Event{T: time.Now(), Seq: 1, Level: trace.Info, Job: fmt.Sprintf("j%d", i), Msg: "first"})
	}
	s.closeOldest()
	if len(s.files) != 10 {
		t.Fatalf("%d open", len(s.files))
	}
	// A closed one is opened again by its next event; nothing is lost.
	s.append(&trace.Event{T: time.Now(), Seq: 2, Level: trace.Info, Job: "j0", Msg: "second"})
	s.closeAll()
	if evs := readEvents(t, s.jobPath("j0")); len(evs) != 2 {
		t.Fatalf("j0: %d events", len(evs))
	}
}

func TestTrailAndBundleNeedAdmin(t *testing.T) {
	m, srv := testManager(t)
	j := addJob(t, m, addAgent(t, m, "web01", "00:11:22:33:44:01"))
	for _, p := range []string{"/api/jobs/" + j.ID + "/trail", "/api/jobs/" + j.ID + "/bundle"} {
		r, _ := get(t, srv.URL+p, nil)
		if r.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s without sign-in: %d", p, r.StatusCode)
		}
		r, _ = get(t, srv.URL+p, map[string]string{"Authorization": "Bearer not-the-token-0000000000"})
		if r.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s with a wrong token: %d", p, r.StatusCode)
		}
		r, _ = get(t, srv.URL+p, map[string]string{"Authorization": "Bearer " + m.Admin})
		if r.StatusCode != 200 {
			t.Errorf("%s as admin: %d", p, r.StatusCode)
		}
	}
	r, body := get(t, srv.URL+"/api/jobs/"+j.ID+"/trail?level=info&step=job", map[string]string{"Authorization": "Bearer " + m.Admin})
	var out struct {
		Events []trace.Event
	}
	json.Unmarshal([]byte(body), &out)
	if r.StatusCode != 200 || len(out.Events) != 1 || out.Events[0].Step != "job.create" {
		t.Errorf("trail filter by step: %s", body)
	}
}

func untar(t *testing.T, b []byte) map[string][]byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	out := map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		c, _ := io.ReadAll(tr)
		out[h.Name[strings.Index(h.Name, "/")+1:]] = c
	}
	return out
}

func TestBundleHasNoSecrets(t *testing.T) {
	m, srv := testManager(t)
	a := addAgent(t, m, "web01", "00:11:22:33:44:01")
	j := addJob(t, m, a)
	const platformPass = "Pl@tformPass-9911"
	const hciTicket = "PVE:admin@local:6570A1B2::hciTicketSignatureXYZ"
	const csrf = "6570A1B2:csrfTokenValue42"
	m.addConnection(&Connection{Name: "hci1", Kind: "hci", URL: "https://hci.example", User: "admin", About: "Sangfor HCI 6.12.0", password: platformPass})
	trace.Secret(hciTicket, csrf) // what hci.LoginTraced registers after signing in
	// Events that, carelessly written, would carry every kind of secret.
	ship(t, srv, a, "s1",
		trace.Event{Seq: 1, T: time.Now(), Level: trace.Info, Step: "connect", Ph: trace.PhStart, Msg: "dialing with token " + j.Token},
		trace.Event{Seq: 2, T: time.Now(), Level: trace.Error, Step: "connect", Ph: trace.PhFail, Msg: "connect FAILED", Err: "handshake: HCIMIG_ENROLL=" + m.Enroll + " rejected", DurMS: 1500,
			F: trace.F{"admin": m.Admin, "password": platformPass, "note": "Cookie: LoginAuthCookie=" + hciTicket}},
		trace.Event{Seq: 3, T: time.Now(), Level: trace.Info, Msg: "plain " + m.Admin + " and " + platformPass + " and ticket " + hciTicket},
	)
	m.mu.Lock()
	m.jt(j).Log(trace.Event{Level: trace.Warn, Step: "api.hci", Msg: "HCI call failed", Err: "CSRFPreventionToken: " + csrf + " expired"})
	j.logf("admin token is %s", m.Admin)
	m.mu.Unlock()
	// A receiver whose finalize failed in the initramfs step.
	rcv, _ := m.register(&RegisterReq{Kind: "receiver", Name: "vm-10.0.0.9", Version: "test", MACs: []string{"52:54:00:00:00:01"}, IPs: []string{"10.0.0.9"}, DiskMB: []int64{2048}}, "10.0.0.9")
	m.mu.Lock()
	m.bind(j, rcv)
	m.mu.Unlock()
	ship(t, srv, rcv, "r1",
		trace.Event{Seq: 1, T: time.Now(), Level: trace.Debug, Step: "finalize", Ph: trace.PhStart, Msg: "finalize started"},
		trace.Event{Seq: 2, T: time.Now(), Level: trace.Debug, Step: "finalize.initramfs", Ph: trace.PhStart, Msg: "started"},
		trace.Event{Seq: 3, T: time.Now(), Level: trace.Error, Step: "finalize.initramfs", Ph: trace.PhFail, Msg: "finalize.initramfs FAILED", Err: "dracut failed for kernel 3.10.0-1160.el7.x86_64", DurMS: 4200},
		trace.Event{Seq: 4, T: time.Now(), Level: trace.Info, Step: "finalize", Ph: trace.PhOK, Msg: "finalize done", DurMS: 9000},
	)

	r, body := get(t, srv.URL+"/api/jobs/"+j.ID+"/bundle", map[string]string{"Authorization": "Bearer " + m.Admin})
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "application/gzip" {
		t.Fatalf("bundle: %d %s", r.StatusCode, body)
	}
	if cd := r.Header.Get("Content-Disposition"); !strings.Contains(cd, `filename="hcimig-mig_web01_`) || !strings.HasSuffix(cd, `.tar.gz"`) {
		t.Errorf("file name: %s", cd)
	}
	files := untar(t, []byte(body))
	for _, want := range bundleOrder {
		if _, ok := files[want]; !ok {
			t.Errorf("bundle lacks %s", want)
		}
	}
	for name, c := range files {
		for what, secret := range map[string]string{"admin token": m.Admin, "enrollment secret": m.Enroll, "job token": j.Token,
			"platform password": platformPass, "HCI ticket": hciTicket, "CSRF token": csrf, "node secret": a.Secret} {
			if bytes.Contains(c, []byte(secret)) {
				t.Errorf("%s contains the %s", name, what)
			}
		}
	}
	steps := string(files["steps.txt"])
	if !strings.Contains(steps, "finalize.initramfs") || !strings.Contains(steps, "FAILED") || !strings.Contains(steps, "dracut failed for kernel 3.10.0-1160.el7.x86_64") {
		t.Errorf("steps.txt does not show the failed step:\n%s", steps)
	}
	if !strings.Contains(string(files["trail.txt"]), "receiver/vm-10.0.0.9") || !strings.Contains(string(files["versions.txt"]), "Sangfor HCI 6.12.0") {
		t.Errorf("trail.txt / versions.txt incomplete:\n%s\n%s", files["trail.txt"], files["versions.txt"])
	}
	var jj map[string]interface{}
	if err := json.Unmarshal(files["job.json"], &jj); err != nil || jj["job"] == nil {
		t.Errorf("job.json: %v %s", err, files["job.json"])
	}
}

func TestFailStepPrefersSpecific(t *testing.T) {
	j := &Job{}
	j.failStep("finalize.initramfs")
	j.failStep("finalize")
	j.failStep("pass.done")
	if j.FailedStep != "finalize.initramfs" {
		t.Errorf("got %q", j.FailedStep)
	}
	j2 := &Job{}
	j2.failStep("pass.done")
	j2.failStep("connect")
	if j2.FailedStep != "connect" {
		t.Errorf("got %q", j2.FailedStep)
	}
	_ = errors.New
}

// A copy that stops because the connection between the two machines ended says so: the disk
// that was being read or written at that moment is not what failed. A disk that answers with
// an error is, also when the other side then only sees its connection close.
func TestLostConnectionIsNoFailedDisk(t *testing.T) {
	m, srv := testManager(t)
	a := addAgent(t, m, "web01", "00:11:22:33:44:01")
	j := addJob(t, m, a)
	rcv := &Node{ID: "rcv1", Kind: "receiver", Name: "web01-new", Secret: "s3", JobID: j.ID, LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.mu.Lock()
	m.Nodes[rcv.ID] = rcv
	j.Receiver, j.PassNo = rcv.ID, 1
	m.mu.Unlock()
	const (
		reset = "giving up after 21 attempts: read tcp 192.0.2.5:7443->192.0.2.9:51522: connection reset by peer"
		full  = "write errors on /dev/vda: write /dev/vda: input/output error"
	)
	type said struct{ step, err string }
	seq := uint64(0)
	for _, c := range []struct {
		was  string
		said []said
		want string
	}{
		{"", []said{{"disk.write", "unexpected EOF"}}, "pass.done"},
		{"", []said{{"disk.write", "the sender disconnected before finishing"}, {"disk.send", reset}}, "pass.done"},
		{"", []said{{"disk.write", full}, {"disk.send", reset}}, "disk.write"},
		{"", []said{{"disk.send", reset}, {"disk.write", full}}, "disk.write"},
		{"", []said{{"disk.write", "write errors on /dev/vda: write /dev/vda: connection timed out"}}, "disk.write"},
		{"", []said{{"disk.send", `read \\.\PhysicalDrive1 at 4096: The semaphore timeout period has expired.`}}, "disk.send"},
		{"source.freeze", []said{{"disk.write", "unexpected EOF"}}, "source.freeze"},
		{"", []said{{"connect", "connection refused"}}, "connect"},
	} {
		m.mu.Lock()
		j.FailedStep = c.was
		m.mu.Unlock()
		for _, s := range c.said {
			seq++
			ev := trace.Event{Seq: seq, T: time.Now(), Level: trace.Error, Job: j.ID, Step: s.step, Ph: trace.PhFail, Pass: 1, Msg: "it failed", Err: s.err, Role: "receiver"}
			if code, _ := ship(t, srv, rcv, "rcv", ev); code != 200 {
				t.Fatal(code)
			}
		}
		m.mu.Lock()
		got := j.FailedStep
		m.mu.Unlock()
		if got != c.want {
			t.Errorf("%q, then %q: stopped at %q, want %q", c.was, c.said, got, c.want)
		}
	}
}

// How long the new VM took to adapt the copied system is kept with the
// job, and the state gives the typical time: the console says it while the
// next adaptation runs, which cannot be stopped.
func TestAdaptationTimeIsMeasured(t *testing.T) {
	m, srv := testManager(t)
	a := addAgent(t, m, "web01", "00:11:22:33:44:01")
	j := addJob(t, m, a)
	m.mu.Lock()
	rcv := &Node{ID: "rcv1", Kind: "receiver", Name: "web01-new", Secret: "s3", JobID: j.ID, LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[rcv.ID] = rcv
	j.Receiver, j.PassNo = rcv.ID, 2
	if v := m.adaptInView(); v["of"] != 0 {
		t.Fatalf("before any cutover: %v", v)
	}
	m.mu.Unlock()
	ev := func(seq uint64, role, ph string, pass int, ms int64) trace.Event {
		return trace.Event{Seq: seq, T: time.Now(), Level: trace.Info, Job: j.ID, Step: "finalize", Ph: ph, Pass: pass, DurMS: ms, Msg: "adapted", Role: role}
	}
	// The source's events and an earlier copy's do not count.
	if code, _ := ship(t, srv, a, "src", ev(1, "receiver", trace.PhOK, 2, 9000)); code != 200 {
		t.Fatal(code)
	}
	if code, _ := ship(t, srv, rcv, "rcv", ev(1, "receiver", trace.PhOK, 1, 9000), ev(2, "receiver", trace.PhStart, 2, 0)); code != 200 {
		t.Fatal(code)
	}
	m.mu.Lock()
	if j.AdaptSec != 0 {
		t.Fatalf("counted an event that is not this copy's adaptation: %v", j.AdaptSec)
	}
	m.mu.Unlock()
	if code, _ := ship(t, srv, rcv, "rcv", ev(3, "receiver", trace.PhOK, 2, 47500)); code != 200 {
		t.Fatal(code)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.AdaptSec != 47.5 {
		t.Fatalf("adaptation time: %v", j.AdaptSec)
	}
	if v := m.adaptInView(); v["of"] != 1 || v["typical_seconds"] != 48 || v["longest_seconds"] != 48 {
		t.Fatalf("view: %v", v)
	}
}
