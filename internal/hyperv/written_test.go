package hyperv

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// What was written to the disks of a machine is one question to Hyper-V, and not
// one for each disk and one more for the reference points: every PowerShell takes
// its time to start, and a final copy asks with its source off.
func TestWhatWasWrittenIsAskedOnceForAllDisks(t *testing.T) {
	const boot, data = "[{4096 512}]", "[{8192 1024}]"
	for _, tc := range []struct {
		name string
		set  func(r *rctFake)
		fail func(n int) error // of question n
		want [2]string         // what is read of the two disks, or why all is
		asks int
	}{
		{name: "both answered", want: [2]string{boot, data}, asks: 1},
		{name: "one disk cannot be answered for", set: func(r *rctFake) { r.failPath = bootBase },
			want: [2]string{"GetVirtualDiskChanges failed with code 32775", data}, asks: 1},
		{name: "the question fails", fail: func(n int) error {
			if n == 1 {
				return errors.New("the RPC server is unavailable")
			}
			return nil
		}, want: [2]string{boot, data}, asks: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRCTFake(t, "Running")
			c := rctClient(r, "")
			last, _, _ := rctPass(t, c, nil)
			r.write(bootBase, 4096, 512)
			r.write(dataBase, 8192, 1024)
			if tc.set != nil {
				tc.set(r)
			}
			asks, lists := 0, 0
			c.cfg.Runner = RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
				switch op {
				case "rct-list":
					lists++
				case "rct-changes":
					if asks++; tc.fail != nil && tc.fail(asks) != nil {
						return nil, tc.fail(asks)
					}
				}
				return r.Run(ctx, op, script)
			})
			_, ext, errs := rctPass(t, c, last)
			for i, want := range tc.want {
				got := fmt.Sprint(ext[i])
				if errs[i] != nil {
					got = errs[i].Error()
				}
				if !strings.Contains(got, want) {
					t.Errorf("disk %d: %s, want %s", i, got, want)
				}
			}
			if asks != tc.asks || lists != 0 {
				t.Fatalf("%d questions and %d lists of reference points, want %d and none", asks, lists, tc.asks)
			}
		})
	}
}

// A Hyper-V that says nothing at all is not asked for each disk again: each would
// wait for as long.
func TestASilentHyperVIsAskedOnce(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	last, _, _ := rctPass(t, c, nil)
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	asks := 0
	c.cfg.Runner = RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		asks++
		<-ctx.Done()
		return nil, ctx.Err()
	})
	c.cfg.CallTimeout = 20 * time.Millisecond
	for i, d := range s.Disks {
		if _, err := d.(transfer.ChangeTracker).ChangedSince(last[i]); !errors.Is(err, errNoAnswer) {
			t.Errorf("disk %d: %v", i, err)
		}
	}
	if asks != 1 {
		t.Fatalf("asked %d times", asks)
	}
	c.cfg.Runner, c.cfg.CallTimeout = r, time.Minute
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// A script goes to PowerShell in its command line: a machine with many disks is
// asked about in parts that fit into one.
func TestTheQuestionAboutManyDisksFitsACommandLine(t *testing.T) {
	const windowsHas = 32767
	r := newRCTFake(t, "Running")
	asks := 0
	c := New(Config{Runner: RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		if asks++; len(EncodeCommand(script)) > windowsHas-300 {
			t.Errorf("a command line of %d characters", len(EncodeCommand(script)))
		}
		// Hyper-V answers for a reference point that somebody destroyed too.
		if there := strings.Index(script, "$have -notcontains $point"); there < 0 || there > strings.Index(script, "InvokeMethod(") {
			t.Error("a disk is asked about without a look whether its reference point is there")
		}
		return r.Run(ctx, op, script)
	})})
	s := &Session{c: c, vm: vmID, job: "job-a"}
	since := map[string]rctEntry{}
	for i := 0; i < 20; i++ {
		d := &Disk{s: s, slot: fmt.Sprintf("SCSI 0:%d", i), info: inventory.Disk{Size: 64 << 40}}
		d.file = `C:\ClusterStorage\Volume1\` + strings.Repeat("a", 225) + fmt.Sprintf(`\%02d.vhdx`, i)
		s.disks = append(s.disks, d)
		since[d.slot] = rctEntry{RefPoint: fmt.Sprintf("Microsoft:7C5D9F20-3D3C-4C6B-9E0D-0000000000%02d", i), Disks: map[string]rctDisk{
			d.slot: {RCT: fmt.Sprintf("rctX:7c5d9f20:3d3c:4c6b:9e0d00000000%02d:0000000000000001", i)}}}
	}
	got, err := s.written(since)
	if err != nil || len(got) != 20 || asks != 3 {
		t.Fatalf("%d answers to %d questions: %v", len(got), asks, err)
	}
	for slot, e := range since {
		if got[slot].from != e.RefPoint {
			t.Errorf("%s has the answer for %q", slot, got[slot].from)
		}
	}
}
