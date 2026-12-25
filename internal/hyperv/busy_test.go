package hyperv

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

func made(name, kind string, ago time.Duration) map[string]interface{} {
	return map[string]interface{}{"id": "cccccccc-0000-0000-0000-000000000009", "name": name, "type": kind,
		"created": time.Now().Add(-ago).UTC().Format("2006-01-02T15:04:05.0000000Z"), "drives": []interface{}{}}
}

// Before a cutover shuts the source down it is asked whether another program
// is at work on the VM. Until 2026-12-24 Hyper-V's reader had no such
// question: the source went off first, and only then its checkpoint was refused.
func TestAnotherProgramAtWorkIsSeenBeforeTheCutover(t *testing.T) {
	for _, tc := range []struct {
		name string
		busy []string
		cps  []map[string]interface{}
		want string // "": nothing in the way
	}{
		{"only running", []string{"2", "Ok"}, nil, ""},
		{"exported", []string{"2", "32773", "Ok", "ExportingVirtualMachine"}, nil, "it is being exported"},
		{"backed up", []string{"2", "Ok", "BackingUpVirtualMachine"}, nil, "it is being backed up"},
		{"a merge does not stop a checkpoint", []string{"2", "32772", "Ok", "MergingDisks"}, nil, ""},
		{"a backup's checkpoint", nil, []map[string]interface{}{made("web'01 backup", "Recovery", time.Hour)},
			`Get-VMSnapshot -VMName 'erp-hv' -Name 'web''01 backup' | Remove-VMSnapshot`},
		{"left behind long ago", nil, []map[string]interface{}{made("backup", "Recovery", 25*time.Hour)}, ""},
		{"a person's checkpoint", nil, []map[string]interface{}{made("before the update", "Standard", time.Minute)}, ""},
		{"hcimig's own", nil, []map[string]interface{}{made("hcimig-j2-20261224T010203Z", "Recovery", time.Minute)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRCTFake(t, "Running")
			r.fakeHV.busy, r.fakeHV.checkpoints = tc.busy, tc.cps
			c := rctClient(r, t.TempDir())
			err := c.WouldRefuse(context.Background(), vmID, "erp-hv")
			if (err != nil) != (tc.want != "") || err != nil && (!transfer.IsHeld(err.Error()) || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("%v; wanted %q", err, tc.want)
			}
			if ops := r.opList(); ops != "status" {
				t.Fatalf("more than a look: %s", ops)
			}
		})
	}
	// Hyper-V does not answer: opening the source says it, not this question.
	r := newRCTFake(t, "Running")
	r.fail["status"] = errors.New("no answer")
	if err := rctClient(r, t.TempDir()).WouldRefuse(context.Background(), vmID, "erp-hv"); err != nil {
		t.Fatal(err)
	}
}

// A checkpoint that Hyper-V refuses while somebody else is at work on the VM
// is no failure of the copy: the manager waits and tries again by itself.
func TestCheckpointRefusedWhileAnotherProgramIsAtWork(t *testing.T) {
	refused := errors.New("CreateSnapshot failed: the operation cannot be performed while the object is in use (32775)")
	for _, tc := range []struct {
		name string
		busy []string
		err  error
		held bool
	}{
		{"nobody", []string{"2", "Ok"}, refused, false},
		{"a backup", []string{"2", "Ok", "BackingUpVirtualMachine"}, refused, true},
		{"a merge", []string{"2", "32772"}, refused, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRCTFake(t, "Running")
			r.fail["rct-checkpoint"], r.fakeHV.busy = tc.err, tc.busy
			_, err := rctClient(r, t.TempDir()).Open(context.Background(), vmID, Options{Job: "job-a"})
			if err == nil || !strings.Contains(err.Error(), "32775") || transfer.IsHeld(err.Error()) != tc.held {
				t.Fatalf("%v", err)
			}
		})
	}
	// The call ran out of its time: what Hyper-V is doing is hcimig's own
	// checkpoint, not another program's.
	r := newRCTFake(t, "Running")
	r.fakeHV.busy = []string{"2", "32768"}
	c := New(Config{Runner: RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		if op == "rct-checkpoint" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return r.Run(ctx, op, script)
	}), OpenDisk: (&opener{}).open, Trace: trace.Default(), PollEvery: time.Millisecond, MergeTimeout: 20 * time.Millisecond, CallTimeout: 50 * time.Millisecond})
	if _, err := c.Open(context.Background(), vmID, Options{Job: "job-a"}); err == nil || transfer.IsHeld(err.Error()) || !strings.Contains(err.Error(), "did not answer within") {
		t.Fatalf("%v", err)
	}
}
