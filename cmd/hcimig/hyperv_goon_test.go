package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/hyperv"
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
		"inventory": map[string]interface{}{"id": id, "name": "erp-hv", "state": "Running", "generation": 2, "cpus": 2, "memory": 4 << 30, "version": "9.0",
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
		"rct-changes": map[string]interface{}{"offsets": []string{}, "lengths": []string{}, "processed": "999999999999", "calls": 1},
		"rct-destroy": map[string]interface{}{"destroyed": true, "missing": false},
		// Hyper-V still has the paused copy's point when the next copy asks.
		"rct-list": map[string]interface{}{"asked": true, "rps": []interface{}{map[string]interface{}{"id": "Microsoft:rp-paused", "name": "hcimig-job-hv-goon-20261211T100000Z", "vm": id, "vm_name": "erp-hv"}}},
		"status":   map[string]interface{}{"state": "Running", "status": "Operating normally", "drives": []interface{}{drv(disk, "")}},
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
	limit := regexp.MustCompile(`\$in\.LimitId = '([^']*)'`)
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

	// Which ends keep the point: a pause or a person's stop; not a failure,
	// not the space watch, not a source released while it still read.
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
	if p := partEnd(failed, ctl, true, job); p != nil {
		t.Fatalf("the space watch's end kept a point: %+v", p)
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
