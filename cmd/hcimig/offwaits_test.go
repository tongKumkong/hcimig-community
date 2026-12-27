package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/hyperv"
	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/transfer"
)

// While a VM on Hyper-V is off for its cutover, everybody waits for each question to its host,
// a PowerShell of a second or two. What can be asked before the shutdown is asked before it, so
// a disk that somebody added to the VM costs no outage either, and what the shutdown said is not
// asked again.
func TestHypervIsAskedLittleWhileTheSourceIsOff(t *testing.T) {
	h := newHvReplay(t)
	const job, tok = "job-hv-off", "tok-hv-off-0123456789"
	off := false
	h.answers["shutdown"] = map[string]interface{}{"state": "Off"}
	c := hyperv.New(hyperv.Config{Runner: hyperv.RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.calls = append(h.calls, op)
		off = off || op == "shutdown"
		said, _ := h.answers[op].(map[string]interface{})
		if off && said["state"] != nil {
			now := map[string]interface{}{}
			for k, v := range said {
				now[k] = v
			}
			now["state"] = "Off"
			said = now
		}
		return json.Marshal(said)
	}), Trace: h.tl, PollEvery: time.Millisecond, LedgerDir: filepath.Join(h.dir, "refpoints")})
	src := hypervSourceWith(c, "erp-hv")
	addr := e2eReceiverThat(t, filepath.Join(t.TempDir(), "out.img"), e2eRawSize, job, tok, func(*inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
		return "adapted", nil
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) }))
	defer srv.Close()
	mc := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), id: "n1", secret: "s1"}
	cmd := manager.Command{Job: job, Pass: 1, Token: tok, Targets: []string{addr}, Options: map[string]string{}}
	res, err := managedPass(mc, &agentFlags{blockKB: 1024, workers: 1}, src, cmd, newPassCtl(job, 1))
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.calls = nil
	h.mu.Unlock()
	cmd.Pass, cmd.Final, cmd.ShutdownFirst, cmd.ExpectNames = 2, true, true, true
	cmd.Expect = append(res.Sent[:1:1], transfer.DiskRef{Name: "Hard disk SCSI 0:1", Size: 1 << 30})
	if _, err := managedPass(mc, &agentFlags{blockKB: 1024, workers: 1}, src, cmd, newPassCtl(job, 2)); err == nil || !strings.Contains(err.Error(), transfer.DiskSetChanged) || off {
		t.Fatalf("with another set of disks: %v, the source is off: %v", err, off)
	}
	cmd.Expect = res.Sent
	if _, err := managedPass(mc, &agentFlags{blockKB: 1024, workers: 1}, src, cmd, newPassCtl(job, 2)); err != nil {
		t.Fatal(err)
	}
	if _, after, _ := strings.Cut(h.ops(), "shutdown "); !strings.HasPrefix(after, "inventory rct-checkpoint ") {
		t.Errorf("asked from the shutdown to the first read: %s", after)
	}
}
