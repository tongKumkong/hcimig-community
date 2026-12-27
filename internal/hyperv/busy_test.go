package hyperv

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
	"hcimig/internal/vhdx"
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
		{"merging", []string{"2", "32772", "Ok", "MergingDisks"}, nil, "Hyper-V is merging the files of a removed checkpoint"},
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
			r.fail["rct-checkpoint"] = tc.err
			c := rctClient(r, t.TempDir())
			c.cfg.Runner = RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
				if op == "rct-checkpoint" { // it began after the look at the VM
					r.fakeHV.busy = tc.busy
				}
				return r.Run(ctx, op, script)
			})
			_, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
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

// backupEnds: a backup product has removed its checkpoint, and Hyper-V merges
// the files of it for so many looks.
func (r *rctFake) backupEnds(t *testing.T, looks int) {
	t.Helper()
	f := r.fakeHV
	f.mergePolls = looks
	for _, k := range [][2]string{{"checkpoint", "Checkpoint-VM -SnapshotName 'nightly'"}, {"remove-checkpoint", "[string]$_.Id -eq 'aaaaaaaa-0000-0000-0000-000000000001'"}} {
		if _, err := f.Run(context.Background(), k[0], prelude+k[1]); err != nil {
			t.Fatal(err)
		}
	}
	f.mergePolls, f.removed = 2, nil
}

// A copy begins while Hyper-V merges the files of a removed checkpoint: a
// backup's that has just ended, or hcimig's own after a long copy. Until
// 2026-12-25 it took its checkpoint at once. Hyper-V gave it, but went on with
// the merge, and the disk files could not be read (the lab, 2026-12-25:
// "unreplayed log entries"): the copy failed and waited for a person. Now it
// waits for the merge first, and reads the files the disks have then.
func TestCopyWaitsForAMergeBeforeItsCheckpoint(t *testing.T) {
	for _, tc := range []struct{ name, state, version, op string }{
		{"with change tracking", "Running", "9.0", "rct-checkpoint"},
		{"without", "Running", "5.0", "checkpoint"},
		{"off, read without a checkpoint", "Off", "5.0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRCTFake(t, tc.state)
			r.fakeHV.vm["version"] = tc.version
			r.backupEnds(t, 3)
			c, o := rctClient(r, t.TempDir()), &opener{}
			c.cfg.OpenDisk = o.open
			waits := ""
			s, err := c.Open(context.Background(), vmID, Options{Job: "job-a", Waits: func(what string) { waits += what + "; " }})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if !strings.HasPrefix(waits, "Hyper-V to merge the files of a removed checkpoint; ") || strings.Contains(waits, "to take the checkpoint; ") != (tc.op != "") || !strings.HasSuffix(waits, "; ; ") {
				t.Errorf("said it waits for %q", waits)
			}
			sort.Strings(o.opened)
			if got := fmt.Sprint(o.opened); got != `[D:\VMs\erp-hv\data-boot.vhdx D:\VMs\erp-hv\data.vhdx]` {
				t.Errorf("read from %s", got)
			}
			// Four looks until the merge is over, then the VM anew, and only then
			// a checkpoint.
			want := strings.TrimSpace("inventory status status status status inventory " + tc.op)
			if ops := r.opList(); ops != want {
				t.Errorf("asked Hyper-V: %s; wanted %s", ops, want)
			}
		})
	}
}

// Every look is a PowerShell, which costs the host seconds of work while it merges:
// the next one waits four times as long as the last one took.
func TestAHostThatMergesIsNotAskedWithoutAPause(t *testing.T) {
	r := newRCTFake(t, "Running")
	r.backupEnds(t, 3)
	c := rctClient(r, "")
	const takes = 5 * time.Millisecond
	c.cfg.PollEvery = takes
	var ended time.Time
	c.cfg.Runner = RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		if op != "status" {
			ended = time.Time{}
			return r.Run(ctx, op, script)
		}
		if gone := time.Since(ended); !ended.IsZero() && gone < 4*takes {
			t.Errorf("asked again %s after an answer that took %s", gone, takes)
		}
		time.Sleep(takes)
		defer func() { ended = time.Now() }()
		return r.Run(ctx, op, script)
	})
	v, err := c.info(context.Background(), c.tl(), vmID)
	if err == nil {
		_, err = c.afterMerge(context.Background(), c.tl(), v, Options{})
	}
	if err != nil || strings.Count(r.opList(), "status") != 4 {
		t.Fatalf("%v; asked %s", err, r.opList())
	}
}

// A merge that goes on for longer is left to the manager: it tries again by
// itself, and a wait there holds no copy's place. No checkpoint was taken.
func TestALongMergeIsLeftToTheManager(t *testing.T) {
	defer func(d time.Duration) { mergeFirst = d }(mergeFirst)
	for _, tc := range []struct {
		name  string
		first time.Duration
		stop  bool
		fail  error // Hyper-V does not say how far it is
		held  bool
		want  string
	}{
		{"too long", 20 * time.Millisecond, false, nil, true, "Hyper-V is merging the files of a removed checkpoint (waited for 0s). No checkpoint was taken and nothing was read"},
		{"no answer", 20 * time.Millisecond, false, errors.New("WMI does not answer"), false, "WMI does not answer"},
		{"a person stops the copy", time.Minute, true, nil, false, "the copy was stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mergeFirst = tc.first
			r := newRCTFake(t, "Running")
			r.backupEnds(t, 1<<30)
			r.fail["status"] = tc.fail
			c := rctClient(r, t.TempDir())
			var waits []string
			looks := 0
			_, err := c.Open(context.Background(), vmID, Options{Job: "job-a", Waits: func(what string) { waits = append(waits, what) },
				Stopped: func() bool { looks++; return tc.stop && looks > 2 }})
			if err == nil || transfer.IsHeld(err.Error()) != tc.held || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v", err)
			}
			if ops := r.opList(); strings.Contains(ops, "checkpoint") {
				t.Fatalf("asked Hyper-V: %s", ops)
			}
			if fmt.Sprint(waits) != "[Hyper-V to merge the files of a removed checkpoint]" {
				t.Fatalf("said it waits for %q", waits)
			}
		})
	}
}

// The merge began after the look, or the copy's own checkpoint made Hyper-V
// begin again with one that had failed: the files cannot be read meanwhile.
// That is no failure of the copy either, also when the merge has ended by the
// time Hyper-V is asked. A file that stays as it is while Hyper-V merges nothing
// is one.
func TestFilesInAMergeAreNoFailureOfTheCopy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		merges bool // seen when Hyper-V is asked
		times  int  // the file cannot be read so many times
		held   bool
	}{
		{"it goes on", true, 1 << 30, true},
		{"it has just ended", false, 1, true},
		{"nothing merges", false, 1 << 30, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRCTFake(t, "Running")
			r.fakeHV.onOp = func(op string) {
				if op == "checkpoint" && tc.merges {
					r.fakeHV.busy = []string{"2", "32772"}
				}
			}
			c, tries := rctClient(r, t.TempDir()), 0
			good := c.cfg.OpenDisk
			c.cfg.OpenDisk = func(p string) (VirtualDisk, error) {
				if tries++; tries <= tc.times {
					return nil, fmt.Errorf("vhdx: parent of x: %w", vhdx.ErrLogNotEmpty)
				}
				return good(p)
			}
			_, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
			if err == nil || !strings.Contains(err.Error(), "unreplayed log entries") || transfer.IsHeld(err.Error()) != tc.held {
				t.Fatalf("%v", err)
			}
		})
	}
}
