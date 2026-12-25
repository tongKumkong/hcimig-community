package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/hyperv"
	"hcimig/internal/receiver"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// The raw original of internal/vhdx/testdata (same generator as there).
const e2eRawSize = 20<<20 + 64<<10

func e2eRaw() []byte {
	b := make([]byte, e2eRawSize)
	for _, r := range [][2]int64{{0, 1 << 20}, {4 << 20, 4<<20 + 512<<10}, {9 << 20, 12 << 20}, {16 << 20, e2eRawSize}} {
		for off := r[0]; off < r[1]; off += 512 {
			s := b[off : off+512]
			sec := off / 512
			for i := range s {
				s[i] = byte(sec*31) + byte(i*7) + byte(sec>>8) + 0x5a
			}
			binary.BigEndian.PutUint64(s[0:], uint64(off))
			s[8] = 0x5a
		}
	}
	return b
}

// TestHypervPassEndToEnd runs one stand-alone pass of the Hyper-V source
// without Hyper-V: PowerShell answers come from a replay file (as with
// HCIMIG_HYPERV_REPLAY), the "disk" is a VHDX made by qemu-img, and the
// receiver writes an image file that must equal the raw original. The VM is
// "running", so the checkpoint path is taken: the parent file is read and the
// checkpoint removed.
func TestHypervPassEndToEnd(t *testing.T) {
	dir := t.TempDir()
	zf, err := os.Open("../../internal/vhdx/testdata/dyn1m.vhdx.gz")
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(zf)
	if err != nil {
		t.Fatal(err)
	}
	vhdxBytes, _ := io.ReadAll(zr)
	zf.Close()
	disk := filepath.Join(dir, "erp-hv.vhdx")
	if err := os.WriteFile(disk, vhdxBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	const id, cp = "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a", "aaaaaaaa-0000-0000-0000-000000000001"
	avhdx := filepath.Join(dir, "erp-hv_AAAA.avhdx") // never opened: it does not exist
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
		"status": []interface{}{ // before the copy: is it off? Then twice for the merge
			map[string]interface{}{"state": "Running", "status": "Operating normally", "drives": []interface{}{drv(disk, "")}},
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
	var calls []string
	tl := trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: io.Discard})
	trace.SetDefault(tl)
	c := hyperv.New(hyperv.Config{Runner: hyperv.RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		calls = append(calls, op)
		return runner.Run(ctx, op, script)
	}), Trace: tl, PollEvery: time.Millisecond})
	src := hypervSourceWith(c, "erp-hv")

	// Receiver writing an image file.
	out := filepath.Join(dir, "out.img")
	tgt, err := transfer.OpenImageTarget(out, e2eRawSize)
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	srv := &receiver.Server{R: &transfer.Receiver{Disks: []transfer.TargetDisk{tgt}, Logf: logUntilTheEnd(t)}, Job: "job1", Token: "tok-e2e-0123456789", Logf: logUntilTheEnd(t), Trace: tl}
	go srv.Listen(addr)
	time.Sleep(200 * time.Millisecond)

	a := agentFlags{blockKB: 1024, workers: 2}
	res, err := runPass(tl.With("job1", 1), src, addr, "job1", "tok-e2e-0123456789", false, nil, a.sendOptions(nil), 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(out)
	if !bytes.Equal(got, e2eRaw()) {
		t.Fatal("the copied image differs from the raw original")
	}
	if len(res.Disks) != 1 || res.Disks[0].Unallocated == 0 {
		t.Fatalf("allocation hints not used: %+v", res.Disks)
	}
	if ops := strings.Join(calls, " "); ops != "list status inventory checkpoint remove-checkpoint status status" {
		t.Fatalf("PowerShell operations: %s", ops)
	}
	var steps []string
	for _, e := range tl.Recent(500) {
		if e.Ph == trace.PhOK && strings.HasPrefix(e.Step, "source.snapshot") || e.Step == "platform" {
			steps = append(steps, e.Step)
		}
	}
	// No "platform" line: the route is tested, so nothing says Untested.
	if s := strings.Join(steps, " "); strings.Contains(s, "platform") || !strings.HasPrefix(s, "source.snapshot") || !strings.Contains(s, "source.snapshot-remove") {
		t.Fatalf("trail steps: %s", s)
	}
	t.Logf("pass: %d blocks, %d unallocated skipped, %d bytes sent", res.Disks[0].Blocks, res.Disks[0].Unallocated, res.Disks[0].SentBytes)
}
