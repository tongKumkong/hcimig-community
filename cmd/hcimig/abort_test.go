package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/hyperv"
	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/receiver"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

func TestPassCtlRules(t *testing.T) {
	var nilCtl *passCtl
	if nilCtl.stopped() || !nilCtl.setConn(nil) || !nilCtl.setRelease(nil) || !nilCtl.markFinalizing() || !nilCtl.sleep(time.Millisecond) {
		t.Fatal("a nil handle must behave like a pass nobody can stop")
	}
	p := newPassCtl("j", 1)
	if !p.markFinalizing() {
		t.Fatal("finalizing")
	}
	if ok, why := p.abort(); ok || !strings.Contains(why, "adapting the guest") {
		t.Fatalf("abort during the adaptation: %v %q", ok, why)
	}
	if p.stopped() {
		t.Fatal("refused abort marked the pass stopped")
	}
	q := newPassCtl("j", 2)
	a, b := net.Pipe()
	defer b.Close()
	q.setConn(a)
	if ok, _ := q.abort(); !ok || !q.stopped() {
		t.Fatal("abort")
	}
	if _, err := a.Write([]byte("x")); err == nil {
		t.Fatal("abort did not close the data connection")
	}
	if q.markFinalizing() || q.setConn(b) || q.setRelease(func() {}) || q.sleep(time.Hour) {
		t.Fatal("after an abort nothing new may start")
	}
}

// fakeSource stands for a source that holds something while a pass runs
// (a VMware snapshot, a Hyper-V checkpoint, frozen filesystems): held is
// true between open and its cleanup, and cleanups counts the cleanups.
type fakeSource struct {
	img      string
	held     int32
	cleanups int32
	openGate chan struct{} // when set, open waits for it (a slow snapshot)
	hang     chan struct{} // when set, reads after the first MiB block until closed
	stuck    int32         // how many reads did
}

type hangDisk struct {
	transfer.SourceDisk
	hang  chan struct{}
	stuck *int32
}

func (d hangDisk) ReadAt(p []byte, off int64) (int, error) {
	if off >= 1<<20 {
		atomic.AddInt32(d.stuck, 1)
		<-d.hang // a read that never returns until the source is released
		return 0, io.ErrUnexpectedEOF
	}
	return d.SourceDisk.ReadAt(p, off)
}

func (f *fakeSource) pass() *passSource {
	return &passSource{inventory: func() (*inventory.Machine, error) { return &inventory.Machine{Hostname: "fake"}, nil },
		open: func(tl *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			if f.openGate != nil {
				<-f.openGate
			}
			d, err := transfer.OpenImage(f.img, 0)
			if err != nil {
				return nil, nil, nil, err
			}
			atomic.StoreInt32(&f.held, 1)
			var sd transfer.SourceDisk = d
			if f.hang != nil {
				sd = hangDisk{d, f.hang, &f.stuck}
			}
			return &inventory.Machine{Hostname: "fake", Disks: []inventory.Disk{d.Info()}}, []transfer.SourceDisk{sd}, func() error {
				atomic.StoreInt32(&f.held, 0)
				atomic.AddInt32(&f.cleanups, 1)
				if f.hang != nil {
					select {
					case <-f.hang:
					default:
						close(f.hang)
					}
				}
				return d.Close()
			}, nil
		}}
}

// e2eReceiver serves an image target on a test port; it returns the address.
func e2eReceiver(t *testing.T, out string, size int64, job, token string) string {
	return e2eReceiverThat(t, out, size, job, token, nil)
}

// e2eReceiverThat: the new VM adapts the system it received with finalize.
func e2eReceiverThat(t *testing.T, out string, size int64, job, token string, finalize transfer.FinalizeFunc) string {
	t.Helper()
	tgt, err := transfer.OpenImageTarget(out, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tgt.Close() })
	return e2eServe(t, &transfer.Receiver{Disks: []transfer.TargetDisk{tgt}, Finalize: finalize}, job, token)
}

func e2eServe(t *testing.T, r *transfer.Receiver, job, token string) string {
	t.Helper()
	ln := e2eListen(t)
	addr := ln.Addr().String()
	ln.Close()
	srv := &receiver.Server{R: r, Job: job, Token: token, Logf: logUntilTheEnd(t)}
	go srv.Listen(addr)
	for i := 0; i < 50; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return addr
}

// logUntilTheEnd is t.Logf for a server, whose last session may end just after
// the test has: t.Logf panics then, and the run of the whole package with it.
func logUntilTheEnd(t *testing.T) func(string, ...interface{}) {
	var mu sync.Mutex
	ended := false
	t.Cleanup(func() { mu.Lock(); defer mu.Unlock(); ended = true })
	return func(format string, a ...interface{}) {
		mu.Lock()
		defer mu.Unlock()
		if !ended {
			t.Logf(format, a...)
		}
	}
}

func randImage(t *testing.T, dir string, size int) string {
	b := make([]byte, size)
	rand.Read(b)
	p := filepath.Join(dir, "src.img")
	os.WriteFile(p, b, 0o600)
	return p
}

// A copy without a manager (agent --target, and "Send this machine's disks" of the
// boot image) has nobody who could stop it, so no passCtl. One that fails says why,
// and lets go of its source, as with a manager.
func TestACopyWithoutAManagerSaysWhyItFailed(t *testing.T) {
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard})
	trace.SetDefault(tl)
	dir := t.TempDir()
	f := &fakeSource{img: randImage(t, dir, 2<<20)}
	small := e2eReceiver(t, filepath.Join(dir, "out.img"), 1<<20, "job1", "tok-direct-0123456789")
	for n, c := range []struct{ to, why string }{{closedPort(t), "giving up after 1 attempts"}, {small, "no destination disk is large enough"}} {
		_, err := runPass(tl.With("job1", 0), f.pass(), c.to, "job1", "tok-direct-0123456789", false, nil, (&agentFlags{blockKB: 256, workers: 2}).sendOptions(nil), 0, nil)
		if err == nil || !strings.Contains(err.Error(), c.why) || strings.Contains(err.Error(), "in the console") {
			t.Errorf("not %q, or it speaks of a console that is not there: %v", c.why, err)
		}
		if held, done := atomic.LoadInt32(&f.held), atomic.LoadInt32(&f.cleanups); held != 0 || int(done) != n+1 {
			t.Errorf("the source is held: %d, was let go of %d times", held, done)
		}
	}
}

// TestAbortReleasesTheSource: stopped while the snapshot is being made,
// stopped during the transfer, and a read that hangs: each time the source
// is released exactly once and the pass ends as stopped.
func TestAbortReleasesTheSource(t *testing.T) {
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard})
	trace.SetDefault(tl)
	dir := t.TempDir()
	img := randImage(t, dir, 8<<20)
	const tok = "tok-abort-0123456789"
	addr := e2eReceiver(t, filepath.Join(dir, "out.img"), 8<<20, "job1", tok)
	a := agentFlags{blockKB: 256, workers: 2, limitMbps: 8}

	// 1. During the transfer.
	f := &fakeSource{img: img}
	ctl := newPassCtl("job1", 1)
	o := a.sendOptions(func(p transfer.Progress) {
		if p.TotalDone > 1<<20 {
			ctl.abort()
		}
	})
	_, err := runPassCtl(tl.With("job1", 1), f.pass(), addr, "job1", tok, false, nil, o, 5, nil, ctl)
	if err != errStopped {
		t.Fatalf("pass stopped during the transfer: %v", err)
	}
	if atomic.LoadInt32(&f.held) != 0 || atomic.LoadInt32(&f.cleanups) != 1 {
		t.Fatalf("source not released once: held %d cleanups %d", f.held, f.cleanups)
	}

	// 2. While the snapshot / freeze is being made.
	f2 := &fakeSource{img: img, openGate: make(chan struct{})}
	ctl2 := newPassCtl("job1", 2)
	done := make(chan error, 1)
	go func() {
		_, err := runPassCtl(tl.With("job1", 2), f2.pass(), addr, "job1", tok, false, nil, a.sendOptions(nil), 5, nil, ctl2)
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	ctl2.abort()
	close(f2.openGate) // the snapshot is ready only now
	if err := <-done; err != errStopped {
		t.Fatalf("pass stopped during open: %v", err)
	}
	if atomic.LoadInt32(&f2.held) != 0 || atomic.LoadInt32(&f2.cleanups) != 1 {
		t.Fatalf("source opened after the stop was not released: held %d cleanups %d", f2.held, f2.cleanups)
	}
}

// fakeMgr answers the node API like a manager and records the reports.
type fakeMgr struct {
	mu      sync.Mutex
	reports []manager.Report
	answer  string // to each of them, set before the first; "": it is taken, and nothing else
}

func newFakeMgr(t *testing.T) (*fakeMgr, *mgrClient) {
	t.Helper()
	fm := &fakeMgr{}
	cert, fp, _ := proto.SelfSigned()
	ln := e2eListen(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/node/report", func(w http.ResponseWriter, r *http.Request) {
		var rep manager.Report
		json.NewDecoder(r.Body).Decode(&rep)
		fm.mu.Lock()
		fm.reports = append(fm.reports, rep)
		fm.mu.Unlock()
		io.WriteString(w, firstNonEmpty(fm.answer, `{"ok":true}`))
	})
	srv := &http.Server{Handler: mux, TLSConfig: proto.ServerTLS(cert)}
	go srv.Serve(tls.NewListener(ln, srv.TLSConfig))
	t.Cleanup(func() { srv.Close() })
	c := newMgrClient("https://"+ln.Addr().String()+"#sha256="+fp, "enroll-secret-for-test")
	c.id, c.secret = "n1", "s1"
	c.accepted.Store(true)
	return fm, c
}

func (fm *fakeMgr) wait(t *testing.T, cond func(manager.Report) bool) manager.Report {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		fm.mu.Lock()
		for _, r := range fm.reports {
			if cond(r) {
				fm.mu.Unlock()
				return r
			}
		}
		fm.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("expected report not sent")
	return manager.Report{}
}

// TestAbortedPassThatHangsIsReleased: a read hangs and never sees the closed
// connection. After abortGrace the agent releases the source itself, says
// so to the manager and accepts the next pass.
func TestAbortedPassThatHangsIsReleased(t *testing.T) {
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard})
	trace.SetDefault(tl)
	old := abortGrace
	abortGrace = 300 * time.Millisecond
	defer func() { abortGrace = old }()
	dir := t.TempDir()
	img := randImage(t, dir, 4<<20)
	const tok = "tok-hang-0123456789"
	addr := e2eReceiver(t, filepath.Join(dir, "out.img"), 4<<20, "job2", tok)
	fm, c := newFakeMgr(t)
	f := &fakeSource{img: img, hang: make(chan struct{})}
	st := &agentBusy{}
	ctl := newPassCtl("job2", 7)
	st.running, st.ctl = true, ctl
	a := agentFlags{blockKB: 256, workers: 1}
	go func() {
		defer close(ctl.done)
		runPassCtl(tl.With("job2", 7), f.pass(), addr, "job2", tok, false, nil, a.sendOptions(nil), 0, nil, ctl)
	}()
	for i := 0; i < 1000 && atomic.LoadInt32(&f.stuck) == 0; i++ {
		time.Sleep(10 * time.Millisecond) // until the reader is stuck past 1 MiB
	}
	abortPass(c, st, manager.Command{Cmd: "abort", Job: "job2", Pass: 7})
	rep := fm.wait(t, func(r manager.Report) bool { return r.Done && r.Stopped })
	if rep.Pass != 7 || !strings.Contains(rep.Error, "released") {
		t.Fatalf("report: %+v", rep)
	}
	if atomic.LoadInt32(&f.held) != 0 || atomic.LoadInt32(&f.cleanups) != 1 {
		t.Fatalf("source not released: held %d cleanups %d", f.held, f.cleanups)
	}
	st.mu.Lock()
	busy := st.running
	st.mu.Unlock()
	if busy {
		t.Fatal("the agent stays busy after the release: the next copy would be refused")
	}
	// Nothing runs: a stop is confirmed at once.
	abortPass(c, st, manager.Command{Cmd: "abort", Job: "job2", Pass: 8})
	fm.wait(t, func(r manager.Report) bool { return r.Pass == 8 && r.Done && r.Stopped })
	// Refused during the adaptation.
	ctl3 := newPassCtl("job2", 9)
	ctl3.markFinalizing()
	st.mu.Lock()
	st.running, st.ctl = true, ctl3
	st.mu.Unlock()
	abortPass(c, st, manager.Command{Cmd: "abort", Job: "job2", Pass: 9})
	if r := fm.wait(t, func(r manager.Report) bool { return r.StopRefused != "" }); r.Done || r.Pass != 9 {
		t.Fatalf("refusal: %+v", r)
	}
}

// TestHypervCheckpointRemovedWhenStopped: the Hyper-V reader (PowerShell
// answers from a replay, as in TestHypervPassEndToEnd) is stopped in the
// middle of the copy: exactly its checkpoint is removed and merged.
func TestHypervCheckpointRemovedWhenStopped(t *testing.T) {
	dir := t.TempDir()
	zf, err := os.Open("../../internal/vhdx/testdata/dyn1m.vhdx.gz")
	if err != nil {
		t.Fatal(err)
	}
	zr, _ := gzip.NewReader(zf)
	vhdxBytes, _ := io.ReadAll(zr)
	zf.Close()
	disk := filepath.Join(dir, "erp-hv.vhdx")
	os.WriteFile(disk, vhdxBytes, 0o600)
	const id, cp = "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a", "aaaaaaaa-0000-0000-0000-000000000001"
	avhdx := filepath.Join(dir, "erp-hv_AAAA.avhdx")
	drv := func(path, parent string) map[string]interface{} {
		return map[string]interface{}{"ct": "SCSI", "cn": 0, "cl": 0, "path": path, "parent": parent, "disknum": nil, "size": e2eRawSize, "lss": 512, "exists": true}
	}
	replay := map[string]interface{}{
		"list": map[string]interface{}{"host": "HV01", "vms": []interface{}{map[string]interface{}{"id": id, "name": "erp-hv", "state": "Running", "generation": 2}}},
		"inventory": map[string]interface{}{"id": id, "name": "erp-hv", "state": "Running", "generation": 2, "cpus": 2, "memory": int64(4 << 30),
			"checkpoint_type": "Production", "disks": []interface{}{drv(disk, "")},
			"firmware": map[string]interface{}{"secure_boot": "Off", "boot": []interface{}{map[string]interface{}{"type": "Drive", "ct": "SCSI", "cn": 0, "cl": 0}}},
			"nics":     map[string]interface{}{"name": "Network Adapter", "mac": "00155D000001", "switch": "LAN"}},
		"checkpoint":        map[string]interface{}{"checkpoint_id": cp, "checkpoint_type": "Production", "drives": []interface{}{drv(avhdx, disk)}},
		"remove-checkpoint": map[string]interface{}{"removed": true},
		"status": []interface{}{
			map[string]interface{}{"state": "Running", "status": "Merging disks", "drives": []interface{}{drv(avhdx, disk)}, "checkpoints": []interface{}{map[string]interface{}{"id": cp}}},
			map[string]interface{}{"state": "Running", "status": "Operating normally", "drives": []interface{}{drv(disk, "")}},
		},
	}
	rf := filepath.Join(dir, "replay.json")
	b, _ := json.Marshal(replay)
	os.WriteFile(rf, b, 0o600)
	runner, err := hyperv.ReplayRunner(rf)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls []string
	tl := trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: io.Discard})
	trace.SetDefault(tl)
	c := hyperv.New(hyperv.Config{Runner: hyperv.RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		mu.Lock()
		calls = append(calls, op)
		mu.Unlock()
		return runner.Run(ctx, op, script)
	}), Trace: tl, PollEvery: time.Millisecond})
	src := hypervSourceWith(c, "erp-hv")
	const tok = "tok-hv-stop-0123456789"
	addr := e2eReceiver(t, filepath.Join(dir, "out.img"), e2eRawSize, "job1", tok)
	a := agentFlags{blockKB: 64, workers: 1, limitMbps: 4, noComp: true}
	ctl := newPassCtl("job1", 1)
	o := a.sendOptions(func(p transfer.Progress) {
		if p.TotalDone > 0 {
			ctl.abort()
		}
	})
	go func() { time.Sleep(3 * time.Second); ctl.abort() }() // in case no progress came yet
	if _, err := runPassCtl(tl.With("job1", 1), src, addr, "job1", tok, false, nil, o, 3, nil, ctl); err != errStopped {
		t.Fatalf("stopped Hyper-V pass: %v", err)
	}
	mu.Lock()
	ops := strings.Join(calls, " ")
	mu.Unlock()
	if !strings.Contains(ops, "checkpoint remove-checkpoint status") {
		t.Fatalf("checkpoint not removed after the stop: %s", ops)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "out.img"))
	if bytes.Equal(got, e2eRaw()) {
		t.Fatal("the copy finished before the stop took effect: test too fast")
	}
}

// TestStopDuringACopyOverRealSockets: a managed source and destination VM
// (in-process, real TLS sockets through the manager's relay) copy a disk; the
// operator stops the copy half-way. The job is usable again at once, nothing
// is retried, the blocks already copied stay, and the next copy sends only
// the rest and ends byte-identical.
func TestStopDuringACopyOverRealSockets(t *testing.T) {
	r := newRehearsal(t)
	r.startNodes(t)
	r.setupJob(t, 12) // 12 Mbit/s: the 12 MiB disk takes about 8 s
	r.api(t, "POST", "/api/jobs/"+r.jobID+"/sync", nil)
	r.waitFor(t, "the copy to be under way", 20*time.Second, func() bool {
		p, _ := r.job(t)["progress"].(map[string]interface{})
		d, _ := p["total_done"].(float64)
		return d >= 2<<20
	})
	r.api(t, "POST", "/api/jobs/"+r.jobID+"/stop", nil)
	stopAsked := time.Now()
	r.waitFor(t, "the stop to be confirmed", 25*time.Second, func() bool {
		j := r.job(t)
		return j["state"] == "ready" && j["stopping"] == nil
	})
	if took := time.Since(stopAsked); took > 15*time.Second {
		t.Errorf("the source took %s to confirm", took)
	}
	j := r.job(t)
	ps := passesOf(j)
	p1 := ps[len(ps)-1]
	if p1["stopped"] != true || p1["ok"] == true || j["retry_at"] != nil {
		t.Fatalf("stopped pass: %v retry %v", p1, j["retry_at"])
	}
	confirmed := false
	for _, e := range r.m.Trace().Recent(5000) {
		if e.Step == "pass.stop" && e.Ph == trace.PhOK && e.F["confirmed"] == true {
			confirmed = true
		}
	}
	if !confirmed {
		t.Error("the trail does not show the source's confirmation")
	}
	got, _ := os.ReadFile(r.dstImg)
	want, _ := os.ReadFile(r.srcImg)
	if bytes.Equal(got, want) {
		t.Fatal("the copy finished before the stop: test too fast")
	}
	// Next copy: only the rest.
	r.api(t, "POST", "/api/jobs/"+r.jobID+"/sync", nil)
	r.waitFor(t, "the next copy", 60*time.Second, func() bool { return r.job(t)["state"] == "synced" })
	ps = passesOf(r.job(t))
	p2 := ps[len(ps)-1]
	changed, _ := p2["changed"].(float64)
	if changed <= 0 || changed > float64(e2eSize-(1<<20)) {
		t.Fatalf("the next copy sent %.0f of %d bytes: the blocks of the stopped copy were not kept", changed, e2eSize)
	}
	got, _ = os.ReadFile(r.dstImg)
	if !bytes.Equal(got, want) {
		t.Fatal("the destination differs from the source after the next copy")
	}
	t.Logf("stopped copy, then the next one sent %.1f of %.1f MiB", changed/(1<<20), float64(e2eSize)/(1<<20))
}
