package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/hyperv"
	"hcimig/internal/manager"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

const hvReplayID = "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a"

// hvReplay is a running VM with one disk and change tracking, answered from
// a replay; the test changes an answer in it, and may look at each call.
type hvReplay struct {
	dir, disk string
	answers   map[string]interface{}
	said      *lockedBuf
	tl        *trace.Logger
	before    func(op, script string) error // nil: nothing
	volume    func(dir string) (hyperv.Volume, error)
	size      func(path string) (int64, error)
	mu        sync.Mutex
	calls     []string
}

func (h *hvReplay) drive(path, parent string) map[string]interface{} {
	return map[string]interface{}{"ct": "SCSI", "cn": 0, "cl": 0, "path": path, "parent": parent, "disknum": nil, "size": e2eRawSize, "lss": 512, "exists": true}
}

func (h *hvReplay) checkpoint(cp string) map[string]interface{} {
	return map[string]interface{}{"checkpoint_id": cp, "checkpoint_type": "Recovery", "consistency": "application", "drives": []interface{}{h.drive(filepath.Join(h.dir, "erp-hv_"+cp[len(cp)-4:]+".avhdx"), h.disk)}}
}

func newHvReplay(t *testing.T) *hvReplay {
	t.Helper()
	dir, err := os.MkdirTemp("", "hv-replay-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; os.RemoveAll(dir) != nil && i < 500; i++ { // what goes on after a copy may still write there
			time.Sleep(10 * time.Millisecond)
		}
	})
	h := &hvReplay{dir: dir, said: &lockedBuf{}}
	zf, err := os.Open("../../internal/vhdx/testdata/dyn1m.vhdx.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer zf.Close()
	zr, _ := gzip.NewReader(zf)
	b, _ := io.ReadAll(zr)
	h.disk = filepath.Join(h.dir, "erp-hv.vhdx")
	os.WriteFile(h.disk, b, 0o600)
	h.answers = map[string]interface{}{
		"inventory": map[string]interface{}{"id": hvReplayID, "name": "erp-hv", "state": "Running", "generation": 2, "cpus": 2, "memory": int64(4 << 30), "version": "9.0",
			"checkpoint_type": "Production", "disks": []interface{}{h.drive(h.disk, "")},
			"firmware": map[string]interface{}{"secure_boot": "Off", "boot": []interface{}{map[string]interface{}{"type": "Drive", "ct": "SCSI", "cn": 0, "cl": 0}}},
			"nics":     map[string]interface{}{"name": "Network Adapter", "mac": "00155D000001", "switch": "LAN"}},
		"list":           map[string]interface{}{"host": "HV01", "vms": []interface{}{map[string]interface{}{"id": hvReplayID, "name": "erp-hv", "state": "Running", "generation": 2}}},
		"rct-checkpoint": h.checkpoint("aaaaaaaa-0000-0000-0000-000000000001"),
		"rct-convert":    map[string]interface{}{"ref_point": "Microsoft:rp-1", "ids": []string{"rct-1"}, "drive_ids": []string{`Microsoft:` + hvReplayID + `\CTRL\0\0\L`}},
		"rct-match":      map[string]interface{}{"disks": []interface{}{map[string]interface{}{"path": h.disk, "rct": "rct-1", "matched": 1, "by": "drive"}}},
		"rct-changes":    map[string]interface{}{"disks": []interface{}{map[string]interface{}{"offsets": []string{}, "lengths": []string{}, "processed": "999999999999", "calls": 1}}},
		"rct-destroy":    map[string]interface{}{"destroyed": true, "missing": false},
		"rct-list":       map[string]interface{}{"asked": true, "rps": []interface{}{map[string]interface{}{"id": "Microsoft:rp-1", "name": "hcimig-j-20261211T100000Z", "vm": hvReplayID, "vm_name": "erp-hv"}}},
		"status":         map[string]interface{}{"state": "Running", "status": "Operating normally", "drives": []interface{}{h.drive(h.disk, "")}},
	}
	h.tl = trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: h.said})
	trace.SetDefault(h.tl)
	return h
}

// source is the reader's source of a copy, with the answers as they are now.
func (h *hvReplay) source(t *testing.T) (*passSource, *hyperv.Client) {
	t.Helper()
	rf := filepath.Join(h.dir, "replay.json")
	b, _ := json.Marshal(h.answers)
	os.WriteFile(rf, b, 0o600)
	runner, err := hyperv.ReplayRunner(rf)
	if err != nil {
		t.Fatal(err)
	}
	c := hyperv.New(hyperv.Config{Runner: hyperv.RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		h.mu.Lock()
		h.calls = append(h.calls, op)
		h.mu.Unlock()
		if h.before != nil {
			if err := h.before(op, script); err != nil {
				return nil, err
			}
		}
		return runner.Run(ctx, op, script)
	}), Trace: h.tl, PollEvery: time.Millisecond, MergeTimeout: 20 * time.Millisecond, LedgerDir: filepath.Join(h.dir, "refpoints"),
		VolumeSpace: h.volume, FileSize: h.size})
	return hypervSourceWith(c, "erp-hv"), c
}

// One of two adapters cannot be disconnected before the final copy. The other
// was connected again: the copy reads the VM as it is. It could not be: the
// manager hears of it, to have it connected later, and no copy is taken.
func TestHypervAdapterThatCannotBeDisconnected(t *testing.T) {
	h := newHvReplay(t)
	lan := map[string]interface{}{"id": `Microsoft:` + hvReplayID + `\A1B2`, "name": "LAN", "switch": "vSwitch-LAN", "mac": "00155D000001", "vlan": ""}
	h.answers["disconnect"] = map[string]interface{}{"was": []interface{}{}, "noted": false, "failed": "DMZ (00155D000002): refused"}
	src, _ := h.source(t)
	if cards, ok, err := disconnectFirst(h.tl, src); len(cards) != 0 || ok || err != nil || !strings.Contains(h.said.String(), "DMZ (00155D000002): refused. Every adapter is as it was before): the copy reads it as it is") {
		t.Errorf("%v %v %v\n%s", cards, ok, err, h.said.String())
	}
	h.answers["disconnect"] = map[string]interface{}{"was": []interface{}{lan}, "noted": true, "failed": "DMZ (00155D000002): refused; LAN (00155D000001) could not be connected"}
	src, _ = h.source(t)
	if cards, ok, err := disconnectFirst(h.tl, src); !ok || err == nil || len(cards) != 1 || cards[0] != (manager.NetCard{ID: lan["id"].(string), Name: "LAN", Net: "vSwitch-LAN"}) {
		t.Errorf("%+v %v %v", cards, ok, err)
	}
}

func (h *hvReplay) ops() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.calls, " ")
}

// A good copy whose change tracking ids are lost (no id fits a disk, the
// conversion failed) said in its result that Hyper-V can name what is written
// after it. The manager promised a short cutover on that word, shut the
// source down, and the final copy compared every disk. A copy whose ids are
// only not matched yet keeps its word: the next copy matches them.
func TestHypervRecordIsEmptiedWhenItsIDsAreLost(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(h *hvReplay)
		kept bool
	}{
		{"on record", func(h *hvReplay) {}, true},
		{"no id fits", func(h *hvReplay) {
			h.answers["rct-match"] = map[string]interface{}{"disks": []interface{}{map[string]interface{}{"path": h.disk, "rct": "", "matched": 0}}}
		}, false},
		{"not converted", func(h *hvReplay) {
			h.answers["rct-convert"] = map[string]interface{}{"missing": true}
			h.answers["remove-checkpoint"] = map[string]interface{}{"removed": true, "missing": false}
		}, false},
		{"not merged yet", func(h *hvReplay) {
			h.answers["status"] = map[string]interface{}{"state": "Running", "status": "Merging disks", "ops": []string{"2", "32772"},
				"drives": []interface{}{h.drive(filepath.Join(h.dir, "erp-hv_0001.avhdx"), h.disk)}}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHvReplay(t)
			tc.set(h)
			src, _ := h.source(t)
			job, tok := "job-hv-lost-"+strings.ReplaceAll(tc.name, " ", "-"), "tok-hv-lost-0123456789"
			defer passMemos.Delete(job)
			addr := e2eReceiver(t, filepath.Join(h.dir, "out.img"), e2eRawSize, job, tok)
			a := agentFlags{blockKB: 1024, workers: 1, noComp: true}
			res, err := runPassCtl(h.tl.With(job, 1), src, addr, job, tok, false, nil, a.sendOptions(nil), 0, nil, newPassCtl(job, 1))
			if err != nil {
				t.Fatalf("%v\n%s", err, h.said.String())
			}
			v, _ := passMemos.Load(job)
			own, _ := v.(*transfer.PassMemo)
			if own == nil || res.Memo == nil || len(res.Memo.Changes) != 1 || res.Memo.Seal == "" {
				t.Fatalf("records: %+v %+v", res.Memo, own)
			}
			if (res.Memo.Changes[0] != "") != tc.kept || own.Changes[0] != res.Memo.Changes[0] {
				t.Fatalf("the report says %q, this process keeps %q; kept wanted: %v\n%s", res.Memo.Changes[0], own.Changes[0], tc.kept, h.said.String())
			}
			if said := strings.Contains(h.said.String(), "the platform cannot be asked what is written after this copy"); said == tc.kept {
				t.Fatalf("said %v:\n%s", said, h.said.String())
			}
		})
	}
}

// Another product's recovery checkpoint is on the VM when the final copy of a
// cutover is ordered, or Hyper-V merges the files of one that has just gone: the
// source is left on, and the manager waits.
func TestHypervCutoverWaitsForAnotherProgram(t *testing.T) {
	for name, more := range map[string]map[string]interface{}{
		"a backup": {"checkpoints": []interface{}{map[string]interface{}{"id": "bbbbbbbb-0000-0000-0000-000000000001", "name": "nightly", "type": "Recovery", "created": time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339Nano)}}},
		"a merge":  {"ops": []string{"2", "32772"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHvReplay(t)
			h.answers["shutdown"] = map[string]interface{}{"state": "Off"}
			st := map[string]interface{}{"state": "Running", "status": "Operating normally", "drives": []interface{}{h.drive(h.disk, "")}}
			for k, v := range more {
				st[k] = v
			}
			h.answers["status"] = st
			src, _ := h.source(t)
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer lis.Close()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) }))
			defer srv.Close()
			mc := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), id: "n1", secret: "s1"}
			_, err = managedPass(mc, &agentFlags{}, src, manager.Command{Job: "j-hv-held", Pass: 2, Token: "t", Targets: []string{lis.Addr().String()}, Options: map[string]string{}, Final: true, ShutdownFirst: true}, newPassCtl("j-hv-held", 2))
			if err == nil || !transfer.IsHeld(err.Error()) || strings.Contains(h.ops(), "shutdown") || strings.Contains(h.ops(), "checkpoint") {
				t.Fatalf("%v; %s", err, h.ops())
			}
		})
	}
}

// Hyper-V merges the files of a removed checkpoint when a copy is to begin: the
// machine's line says what it waits for, no checkpoint is taken meanwhile, and a
// person's stop ends the waiting.
func TestHypervCopyWaitsForAMerge(t *testing.T) {
	defer func(l, a time.Duration) { openingLong, openingAgain = l, a }(openingLong, openingAgain)
	openingLong, openingAgain = time.Millisecond, time.Millisecond
	h := newHvReplay(t)
	h.answers["inventory"].(map[string]interface{})["ops"] = []string{"2", "32772"}
	h.answers["status"] = map[string]interface{}{"state": "Running", "status": "Merging disks", "ops": []string{"2", "32772"}, "drives": []interface{}{h.drive(h.disk, "")}}
	src, _ := h.source(t)
	const job = "job-hv-merge"
	said, ctl := "", newPassCtl(job, 1)
	a := agentFlags{blockKB: 1024, workers: 1, noComp: true}
	o := a.sendOptions(func(p transfer.Progress) {
		if p.Opening != "" && said == "" {
			said = p.Opening
			ctl.abort()
		}
	})
	_, err := runPassCtl(h.tl.With(job, 1), src, "127.0.0.1:1", job, "t", false, nil, o, 0, nil, ctl)
	if err != errStopped || !strings.HasPrefix(said, "waiting for Hyper-V to merge the files of a removed checkpoint (") || strings.Contains(h.ops(), "checkpoint") {
		t.Fatalf("%v; said %q; %s", err, said, h.ops())
	}
}

// What the shutdown and the way back change on the old VM besides its power is
// in the record; a person has to act only when hcimig could not change it.
func TestHypervAutomaticStartIsInTheRecord(t *testing.T) {
	for _, tc := range []struct {
		answer map[string]interface{}
		want   string
		level  string
	}{
		{map[string]interface{}{"state": "Off", "auto": ""}, "", ""},
		{map[string]interface{}{"state": "Off", "auto": "nothing"}, `this is "nothing" now, so that it does not come back beside the new VM`, trace.Info},
		{map[string]interface{}{"state": "Off", "auto": "", "auto_error": "access denied"}, `could not change that (access denied): set its automatic start action to "nothing"`, trace.Warn},
	} {
		h := newHvReplay(t)
		h.answers["shutdown"] = tc.answer
		h.answers["start"] = map[string]interface{}{"state": "Running", "auto": "start"}
		src, _ := h.source(t)
		if _, err := src.shutdown(nil); err != nil {
			t.Fatal(err)
		}
		var got []trace.Event
		for _, e := range h.tl.Recent(1000) {
			if e.Step == "power.source-off" {
				got = append(got, e)
			}
		}
		if tc.want == "" && len(got) == 0 {
			continue
		}
		if len(got) != 1 || got[0].Level != tc.level || !strings.Contains(got[0].Msg, tc.want) {
			t.Fatalf("%v: %+v", tc.answer, got)
		}
		if host := got[0].F["starts_with_host"]; (tc.level == trace.Warn) != (host != nil && host != "") {
			t.Fatalf("%v: the manager hears that %v starts it: %+v", tc.answer, host, got)
		}
		if err := src.start(); err != nil || !strings.Contains(h.said.String(), `is "always start" again`) {
			t.Fatalf("%v\n%s", err, h.said.String())
		}
	}
}

// The record of an opening (the lab, 2026-12-26): a person who stops a copy
// while it waits for Hyper-V's merge is no failure, and what is said of the
// VM's state is the state it was read in, not the one it had when its reader
// was started, which can be days ago.
func TestHypervRecordOfAnOpening(t *testing.T) {
	open := func(h *hvReplay, stopped bool) (trace.Event, error) {
		t.Helper()
		src, _ := h.source(t)
		src.stopped = func() bool { return stopped }
		_, _, done, err := src.open(h.tl.With("job-a", 1), false, nil)
		if err == nil {
			err = done()
		}
		var last trace.Event
		for _, e := range h.tl.Recent(200) {
			if e.Step == "source.snapshot" && (e.Ph == trace.PhOK || e.Ph == trace.PhFail || e.Ph == trace.PhSkip) {
				last = e
			}
		}
		return last, err
	}
	h := newHvReplay(t)
	h.answers["list"] = map[string]interface{}{"host": "HV01", "vms": []interface{}{map[string]interface{}{"id": hvReplayID, "name": "erp-hv", "state": "Off", "generation": 2}}}
	h.answers["remove-checkpoint"] = map[string]interface{}{"removed": true, "missing": false} // nothing is copied here
	e, err := open(h, false)
	if _, old := e.F["state"]; err != nil || e.Ph != trace.PhOK || old || e.F["vm_runs"] != true {
		t.Errorf("a VM that was started since: %v, %s, %v", err, e.Msg, e.F)
	}
	for _, stopped := range []bool{true, false} {
		h = newHvReplay(t)
		h.answers["inventory"].(map[string]interface{})["ops"] = []string{"2", "32772"}
		if !stopped {
			h.before = func(op, _ string) error {
				if op == "inventory" {
					return errors.New("access denied")
				}
				return nil
			}
		}
		e, err = open(h, stopped)
		if err == nil || (e.Level == trace.Error) == stopped || strings.Contains(e.Msg, "FAILED") == stopped {
			t.Errorf("stopped %v: %v, %+v", stopped, err, e)
		}
		if stopped && !strings.HasPrefix(e.Msg, "the copy was stopped before it began: Hyper-V was still merging") {
			t.Errorf("a person's stop reads: %s", e.Msg)
		}
	}
}
