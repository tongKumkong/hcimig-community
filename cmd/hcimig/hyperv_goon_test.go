package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/hyperv"
	"hcimig/internal/spaceguard"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// lockedBuf is a bytes.Buffer for the record of several goroutines.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestHypervPausedCopyGoesOn: a Hyper-V VM read with resilient change
// tracking (PowerShell answers from a replay, as in TestHypervPassEndToEnd)
// is paused by the manager part way. Its checkpoint is kept as a reference
// point marked unfinished instead of being removed; the next copy asks
// Hyper-V what was written since that point (and since no other), goes on
// from what the paused copy compared, ends with the new VM equal to the
// source, and its good end removes the unfinished point.
func TestHypervPausedCopyGoesOn(t *testing.T) {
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
	const id = "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a"
	const cp1, cp2 = "aaaaaaaa-0000-0000-0000-000000000001", "aaaaaaaa-0000-0000-0000-000000000002"
	drv := func(path, parent string) map[string]interface{} {
		return map[string]interface{}{"ct": "SCSI", "cn": 0, "cl": 0, "path": path, "parent": parent, "disknum": nil, "size": e2eRawSize, "lss": 512, "exists": true}
	}
	cpAnswer := func(cp string) map[string]interface{} {
		return map[string]interface{}{"checkpoint_id": cp, "checkpoint_type": "Recovery", "consistency": "application", "drives": []interface{}{drv(filepath.Join(dir, "erp-hv_"+cp[len(cp)-4:]+".avhdx"), disk)}}
	}
	match := func(rct string) map[string]interface{} {
		return map[string]interface{}{"disks": []interface{}{map[string]interface{}{"path": disk, "rct": rct, "matched": 1, "by": "drive"}}}
	}
	replay := map[string]interface{}{
		"inventory": map[string]interface{}{"id": id, "name": "erp-hv", "state": "Running", "generation": 2, "cpus": 2, "memory": int64(4 << 30), "version": "9.0",
			"checkpoint_type": "Production", "disks": []interface{}{drv(disk, "")},
			"firmware": map[string]interface{}{"secure_boot": "Off", "boot": []interface{}{map[string]interface{}{"type": "Drive", "ct": "SCSI", "cn": 0, "cl": 0}}},
			"nics":     map[string]interface{}{"name": "Network Adapter", "mac": "00155D000001", "switch": "LAN"}},
		"list":           map[string]interface{}{"host": "HV01", "vms": []interface{}{map[string]interface{}{"id": id, "name": "erp-hv", "state": "Running", "generation": 2}}},
		"rct-checkpoint": []interface{}{cpAnswer(cp1), cpAnswer(cp2)},
		"rct-convert": []interface{}{
			map[string]interface{}{"ref_point": "Microsoft:rp-paused", "ids": []string{"rct-paused"}, "drive_ids": []string{`Microsoft:` + id + `\CTRL\0\0\L`}},
			map[string]interface{}{"ref_point": "Microsoft:rp-good", "ids": []string{"rct-good"}, "drive_ids": []string{`Microsoft:` + id + `\CTRL\0\0\L`}},
		},
		"rct-match":   []interface{}{match("rct-paused"), match("rct-good")},
		"rct-changes": map[string]interface{}{"disks": []interface{}{map[string]interface{}{"offsets": []string{}, "lengths": []string{}, "processed": "999999999999", "calls": 1}}},
		"rct-destroy": map[string]interface{}{"destroyed": true, "missing": false},
		"status":      map[string]interface{}{"state": "Running", "status": "Operating normally", "drives": []interface{}{drv(disk, "")}},
	}
	rf := filepath.Join(dir, "replay.json")
	b, _ := json.Marshal(replay)
	os.WriteFile(rf, b, 0o600)
	runner, err := hyperv.ReplayRunner(rf)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls, asked []string
	limit := regexp.MustCompile(`\$disks \+= Get-Written '[^']*' '[^']*' '([^']*)'`)
	said := &lockedBuf{}
	tl := trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: said})
	trace.SetDefault(tl)
	c := hyperv.New(hyperv.Config{Runner: hyperv.RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		mu.Lock()
		calls = append(calls, op)
		if op == "rct-changes" {
			asked = append(asked, limit.FindStringSubmatch(script)[1])
		}
		mu.Unlock()
		return runner.Run(ctx, op, script)
	}), Trace: tl, PollEvery: time.Millisecond})
	ops := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(calls, " ")
	}
	src := hypervSourceWith(c, "erp-hv")
	const job, tok = "job-hv-goon", "tok-hv-goon-0123456789"
	out := filepath.Join(dir, "out.img")
	addr := e2eReceiver(t, out, e2eRawSize, job, tok)

	// The manager pauses the first copy part way.
	a := agentFlags{blockKB: 64, workers: 1, limitMbps: 4, noComp: true}
	ctl := newPassCtl(job, 1)
	o := a.sendOptions(func(p transfer.Progress) {
		if p.TotalDone > 2<<20 {
			ctl.abortWhy(true)
		}
	})
	go func() { time.Sleep(5 * time.Second); ctl.abortWhy(true) }()
	if _, err := runPassCtl(tl.With(job, 1), src, addr, job, tok, false, nil, o, 3, nil, ctl); err == nil {
		t.Fatal("the paused copy ended well: test too fast")
	}
	if strings.Contains(ops(), "remove-checkpoint") || !strings.Contains(ops(), "rct-convert") {
		t.Fatalf("the paused copy's checkpoint was not kept: %s", ops())
	}
	rps, _ := c.RefPoints()
	if len(rps) != 1 || rps[0].Unfinished != "paused" || rps[0].ID != "Microsoft:rp-paused" || rps[0].Reach["SCSI 0:0"] <= 0 {
		t.Fatalf("on record after the pause: %+v", rps)
	}
	if !strings.Contains(said.String(), "this copy was paused part way: its checkpoint is kept as reference point Microsoft:rp-paused for the next copy to go on from") {
		t.Fatalf("record:\n%s", said.String())
	}

	// Which ends keep the point: a pause, a person's stop, a lost connection,
	// the space watch; not another failure, not a source released while it
	// still read.
	stoppedCtl := newPassCtl(job, 1)
	stoppedCtl.abort()
	failed := errors.New("read failed")
	if p := partEnd(failed, ctl, false, job); p == nil || p.how != "paused" || len(p.reach) != 1 {
		t.Fatalf("paused: %+v", p)
	}
	if p := partEnd(failed, stoppedCtl, false, job); p == nil || p.how != "stopped" {
		t.Fatalf("stopped: %+v", p)
	}
	if p := partEnd(failed, newPassCtl(job, 1), false, job); p != nil {
		t.Fatalf("a failure kept a point: %+v", p)
	}
	if p := partEnd(failed, newPassCtl(job, 1), true, job); p == nil || p.how != "broken off" || len(p.reach) != 1 {
		t.Fatalf("ended by the space watch: %+v", p)
	}
	if p := partEnd(linkLostError{failed}, newPassCtl(job, 1), false, job); p == nil || p.how != "broken off" {
		t.Fatalf("connection lost: %+v", p)
	}
	if p := partEnd(nil, ctl, false, job); p != nil {
		t.Fatalf("a good end: %+v", p)
	}
	if p := partEnd(failed, ctl, false, "no-such-job"); p != nil {
		t.Fatalf("nothing compared: %+v", p)
	}
	detached := newPassCtl(job, 1)
	detached.abortWhy(true)
	detached.forceRelease()
	if p := partEnd(failed, detached, false, job); p != nil {
		t.Fatalf("released while reading: %+v", p)
	}

	// The next copy goes on.
	a2 := agentFlags{blockKB: 64, workers: 1, noComp: true}
	if _, err := runPassCtl(tl.With(job, 2), src, addr, job, tok, false, nil, a2.sendOptions(nil), 3, nil, newPassCtl(job, 2)); err != nil {
		t.Fatalf("the next copy: %v\n%s", err, said.String())
	}
	mu.Lock()
	gotAsked := strings.Join(asked, " ")
	mu.Unlock()
	if gotAsked != "rct-paused" {
		t.Fatalf("Hyper-V was asked from %q, want only the paused copy's point", gotAsked)
	}
	if !strings.Contains(said.String(), "this copy goes on from there") || !strings.Contains(said.String(), "the source's record of writes names what was written since") {
		t.Fatalf("no line says the copy goes on:\n%s", said.String())
	}
	got, _ := os.ReadFile(out)
	if !bytes.Equal(got, e2eRaw()) {
		t.Fatal("the new VM's disk differs from the source after going on")
	}
	rps, _ = c.RefPoints()
	if len(rps) != 1 || rps[0].Unfinished != "" || rps[0].ID != "Microsoft:rp-good" {
		t.Fatalf("on record after the good copy: %+v", rps)
	}
	if !strings.Contains(said.String(), "reference point Microsoft:rp-paused removed") {
		t.Fatalf("the unfinished point was not removed:\n%s", said.String())
	}
}

// cutLink is a line to addr that can be cut and joined again.
type cutLink struct {
	t    *testing.T
	to   string
	at   string
	mu   sync.Mutex
	ln   net.Listener
	open []net.Conn
}

func (l *cutLink) join() {
	at := l.at
	if at == "" {
		at = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", at)
	if err != nil {
		l.t.Fatal(err)
	}
	l.mu.Lock()
	l.ln, l.at = ln, ln.Addr().String()
	l.mu.Unlock()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			d, err := net.Dial("tcp", l.to)
			if err != nil {
				c.Close()
				continue
			}
			l.mu.Lock()
			l.open = append(l.open, c, d)
			l.mu.Unlock()
			go func() { io.Copy(c, d); c.Close() }()
			go func() { io.Copy(d, c); d.Close() }()
		}
	}()
}

func (l *cutLink) cut() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ln.Close()
	for _, c := range l.open {
		c.Close()
	}
	l.open = nil
}

// The connection to the new VM is lost part way and stays away longer than
// the tries last. Until 2026-12-24 the copy's checkpoint was removed as after
// any failure, and the next copy compared from the first block. Now it is
// kept as a point to go on from; a try while the line is still down compares
// nothing and does not cost what the first one had compared.
func TestHypervBrokenOffCopyGoesOn(t *testing.T) {
	defer func(d time.Duration) { retryStep = d }(retryStep)
	retryStep = 5 * time.Millisecond
	h := newHvReplay(t)
	match := func(rct string) interface{} {
		return map[string]interface{}{"disks": []interface{}{map[string]interface{}{"path": h.disk, "rct": rct, "matched": 1, "by": "drive"}}}
	}
	convert := func(rp, rct string) interface{} {
		return map[string]interface{}{"ref_point": rp, "ids": []string{rct}, "drive_ids": []string{`Microsoft:` + hvReplayID + `\CTRL\0\0\L`}}
	}
	h.answers["rct-checkpoint"] = []interface{}{h.checkpoint("aaaaaaaa-0000-0000-0000-000000000001"), h.checkpoint("aaaaaaaa-0000-0000-0000-000000000002"), h.checkpoint("aaaaaaaa-0000-0000-0000-000000000003")}
	h.answers["rct-convert"] = []interface{}{convert("Microsoft:rp-1", "rct-broken"), convert("Microsoft:rp-2", "rct-good")}
	h.answers["rct-match"] = []interface{}{match("rct-broken"), match("rct-good")}
	h.answers["remove-checkpoint"] = map[string]interface{}{"removed": true, "missing": false}
	var mu sync.Mutex
	var asked []string
	limit := regexp.MustCompile(`\$disks \+= Get-Written '[^']*' '[^']*' '([^']*)'`)
	h.before = func(op, script string) error {
		if op == "rct-changes" {
			mu.Lock()
			asked = append(asked, limit.FindStringSubmatch(script)[1])
			mu.Unlock()
		}
		return nil
	}
	src, c := h.source(t)
	const job, tok = "job-hv-broken", "tok-hv-broken-0123456789"
	out := filepath.Join(h.dir, "out.img")
	line := &cutLink{t: t, to: e2eReceiver(t, out, e2eRawSize, job, tok)}
	line.join()
	defer line.cut()
	pass := func(n, mbps int, progress func(transfer.Progress)) error {
		a := agentFlags{blockKB: 64, workers: 1, noComp: true, limitMbps: mbps}
		_, err := runPassCtl(h.tl.With(job, n), src, line.at, job, tok, false, nil, a.sendOptions(progress), 1, nil, newPassCtl(job, n))
		return err
	}
	var once sync.Once
	err := pass(1, 4, func(p transfer.Progress) {
		if p.TotalDone > 2<<20 {
			once.Do(line.cut)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "giving up after") {
		t.Fatalf("the copy over the line that was cut: %v", err)
	}
	rps, _ := c.RefPoints()
	if len(rps) != 1 || rps[0].Unfinished != "broken off" || rps[0].Reach["SCSI 0:0"] <= 0 || strings.Contains(h.ops(), "remove-checkpoint") {
		t.Fatalf("on record after the line was lost: %+v; %s", rps, h.ops())
	}
	reached := rps[0].Reach["SCSI 0:0"]
	// The line is still down.
	if err := pass(2, 0, nil); err == nil {
		t.Fatal("a copy without a line ended well")
	}
	rps, _ = c.RefPoints()
	if len(rps) != 1 || rps[0].ID != "Microsoft:rp-1" || rps[0].Reach["SCSI 0:0"] != reached || strings.Count(h.ops(), "remove-checkpoint") != 1 {
		t.Fatalf("on record after a try without a line: %+v; %s", rps, h.ops())
	}
	line.join()
	if err := pass(3, 0, nil); err != nil {
		t.Fatalf("the copy after the line came back: %v\n%s", err, h.said.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 1 || asked[0] != "rct-broken" || !strings.Contains(h.said.String(), "this copy goes on from there") {
		t.Fatalf("asked from %v:\n%s", asked, h.said.String())
	}
	if got, _ := os.ReadFile(out); !bytes.Equal(got, e2eRaw()) {
		t.Fatal("the new VM's disk differs from the source after going on")
	}
	if rps, _ = c.RefPoints(); len(rps) != 1 || rps[0].Unfinished != "" {
		t.Fatalf("on record after the good copy: %+v", rps)
	}
}

// The checkpoint of a first copy grows until its volume may not hold it any more
// once it is merged into a disk file that grows on demand. The copy ends by
// itself, what it had compared stays, and the next one goes on from there. The
// merge needed nothing (the VM writes over what it has), so the next copy, whose
// checkpoint gets as large, is not ended for that again: it would be at every
// part of a large VM.
func TestHypervCopyEndsWhileItsCheckpointStillFits(t *testing.T) {
	fastLooks(t)
	h := newHvReplay(t)
	h.answers["rct-checkpoint"] = []interface{}{h.checkpoint("aaaaaaaa-0000-0000-0000-000000000001"), h.checkpoint("aaaaaaaa-0000-0000-0000-000000000002")}
	convert := func(rp, rct string) interface{} {
		return map[string]interface{}{"ref_point": rp, "ids": []string{rct}, "drive_ids": []string{`Microsoft:` + hvReplayID + `\CTRL\0\0\L`}}
	}
	h.answers["rct-convert"] = []interface{}{convert("Microsoft:rp-1", "rct-1"), convert("Microsoft:rp-2", "rct-1")}
	var looks int32
	h.volume = func(string) (hyperv.Volume, error) {
		return hyperv.Volume{Root: `D:\`, Capacity: 40 << 20, Free: 12 << 20}, nil // the floor: 10 MiB
	}
	h.size = func(path string) (int64, error) {
		if !strings.HasSuffix(path, ".avhdx") {
			return 4 << 20, nil // of a disk of 20 MiB
		}
		if atomic.AddInt32(&looks, 1) < 15 {
			return 6 << 20, nil // it still fits
		}
		return 13 << 20, nil
	}
	src, c := h.source(t)
	const job, tok = "job-hv-merge", "tok-hv-merge-0123456789"
	out := filepath.Join(h.dir, "out.img")
	addr := e2eReceiver(t, out, e2eRawSize, job, tok)
	a := agentFlags{blockKB: 64, workers: 1, noComp: true, limitMbps: 40}
	_, err := runPassCtl(h.tl.With(job, 1), src, addr, job, tok, false, nil, a.sendOptions(nil), 3, nil, newPassCtl(job, 1))
	low := asSpaceLow(err)
	if low == nil || low.When != spaceguard.Merge || !strings.Contains(err.Error(), `volume "D:\" has 12.0 MiB free of 40.0 MiB, and merging the checkpoint into the VM's disks can need up to 13.0 MiB of that, besides`) {
		t.Fatalf("the first copy: %v\n%s", err, h.said.String())
	}
	if rps, _ := c.RefPoints(); len(rps) != 1 || rps[0].Unfinished != "broken off" || rps[0].Reach["SCSI 0:0"] <= 0 {
		t.Fatalf("on record after it: %+v; %s", rps, h.ops())
	}
	if f := spaceFields(low); f["when"] != spaceguard.Merge || f["merge_can_need"] != int64(13<<20) {
		t.Fatalf("what its step holds: %+v", f)
	}
	atomic.StoreInt32(&looks, 100) // large from its first moment on
	a2 := agentFlags{blockKB: 64, workers: 1, noComp: true, limitMbps: 40}
	if _, err := runPassCtl(h.tl.With(job, 2), src, addr, job, tok, false, nil, a2.sendOptions(nil), 3, nil, newPassCtl(job, 2)); err != nil {
		t.Fatalf("the next copy: %v\n%s", err, h.said.String())
	}
	if !strings.Contains(h.said.String(), "this copy goes on from there") {
		t.Fatalf("the next copy began anew:\n%s", h.said.String())
	}
	if n, said := atomic.LoadInt32(&looks), strings.Count(h.said.String(), "source.space FAILED"); said != 1 || n < 110 {
		t.Fatalf("the watch ended a copy %d times, want the first only (%d looks at the next one's checkpoint)", said, n-100)
	}
	if got, _ := os.ReadFile(out); !bytes.Equal(got, e2eRaw()) {
		t.Fatal("the new VM's disk differs from the source")
	}
}
