package hyperv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

const dataBase = `D:\VMs\erp-hv\data.vhdx`

// someReach: a pass that compared the first MiB of the first disk.
var someReach = []transfer.DiskReach{{Name: "Hard disk SCSI 0:0", UpTo: 1 << 20, Kept: 1 << 20}}

// rctPartPass opens a pass, ends it part way (how: "paused" or "stopped",
// with reach) and returns its tokens.
func rctPartPass(t *testing.T, c *Client, how string, reach []transfer.DiskReach) []string {
	t.Helper()
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	var toks []string
	for _, d := range s.Disks {
		toks = append(toks, d.(transfer.ChangeTracker).ChangeToken())
	}
	s.KeepUnfinished(how, reach)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return toks
}

// rctGoOnPass opens a pass that goes on from the pass of tokens from: each
// disk is asked as transfer's go-on asks (AskChangedSince); written-only:
// the tokens of the last good copy, asked as a copy that reads only what
// was written asks (ChangedSince). It ends well.
func rctGoOnPass(t *testing.T, c *Client, from, last []string) (goOn [][]transfer.Extent, goErr []error, since [][]transfer.Extent, sinceErr []error) {
	t.Helper()
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	for i, d := range s.Disks {
		a := d.(transfer.ChangeAsker)
		e, err := a.AskChangedSince(from[i])
		goOn, goErr = append(goOn, e), append(goErr, err)
		if last != nil {
			e, err := d.(transfer.ChangeTracker).ChangedSince(last[i])
			since, sinceErr = append(since, e), append(sinceErr, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return
}

func unfinishedPoints(c *Client) (good, unfinished []RefPoint) {
	rps, _ := c.RefPoints()
	for _, p := range rps {
		if p.Unfinished != "" {
			unfinished = append(unfinished, p)
		} else {
			good = append(good, p)
		}
	}
	return
}

// A copy paused part way keeps its checkpoint as a third reference point,
// marked unfinished, beside the two of the good copies; the next copy asks
// Hyper-V from it what was written since and goes on; a copy that reads
// only what was written never goes by it; the next good copy removes it.
func TestRCTPausedCopyKeepsItsPointBesideTheGoodOnes(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, t.TempDir())
	var said bytes.Buffer
	c.cfg.Trace = trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: &said})
	t1, _, _ := rctPass(t, c, nil)
	t2, _, _ := rctPass(t, c, t1)
	if len(r.destroys) != 0 {
		t.Fatalf("destroyed %v", r.destroys)
	}
	r.write(bootBase, 4096, 512) // before the paused copy
	t3 := rctPartPass(t, c, "paused", someReach)
	if !strings.Contains(r.opList(), "rct-convert") || len(r.destroys) != 0 || len(r.rps) != 3 {
		t.Fatalf("the paused copy's checkpoint: destroyed %v, on the VM %v, ops %s", r.destroys, r.rps, r.opList())
	}
	good, un := unfinishedPoints(c)
	if len(good) != 2 || len(un) != 1 || un[0].Unfinished != "paused" || un[0].Reach["SCSI 0:0"] != 1<<20 || good[0].ID != "Microsoft:rp-1" || good[1].ID != "Microsoft:rp-2" {
		t.Fatalf("good %+v unfinished %+v", good, un)
	}
	if !strings.Contains(said.String(), "this copy was paused part way: its checkpoint is kept as reference point Microsoft:rp-3 for the next copy to go on from (last block compared: disk SCSI 0:0 at 1.0 MiB of 3.0 MiB, disk SCSI 0:1 none)") ||
		!strings.Contains(said.String(), "the reference points of the last good copies stay as they were") {
		t.Fatalf("record:\n%s", said.String())
	}
	// The host check lists it as what it is.
	ck := map[string]string{}
	for _, x := range c.SelfCheck(context.Background(), "hv01").Checks {
		ck[x.ID] = x.Detail
	}
	if d := ck["reference-points"]; !strings.Contains(d, "2 kept so that the next copy reads only what was written") ||
		!strings.Contains(d, "1 of a copy that did not finish (paused, stopped or broken off), kept so that the next copy goes on from it (not a good copy: the next good copy removes it): erp-hv (job job-a,") ||
		!strings.Contains(d, "a copy paused part way; last block compared: disk SCSI 0:0 at 1.0 MiB)") {
		t.Fatalf("host check: %s", d)
	}

	r.write(bootBase, 8192, 512) // while the copy waits
	// s.Disks lists the boot disk (SCSI 0:1) first.
	goOn, goErr, since, sinceErr := rctGoOnPass(t, c, t3, t2)
	if goErr[0] != nil || goErr[1] != nil || len(goOn[1]) != 0 || fmt.Sprint(goOn[0]) != "[{8192 512}]" {
		t.Fatalf("going on: %v %v", goOn, goErr)
	}
	// The written-only question still goes by the last good copy.
	if sinceErr[0] != nil || fmt.Sprint(since[0]) != "[{4096 512} {8192 512}]" {
		t.Fatalf("since the last good copy: %v %v", since, sinceErr)
	}
	// The good copy removed the paused one's point and the oldest good one.
	if fmt.Sprint(r.destroys) != "[Microsoft:rp-3 Microsoft:rp-1]" {
		t.Fatalf("destroyed %v", r.destroys)
	}
	good, un = unfinishedPoints(c)
	if len(good) != 2 || len(un) != 0 || good[0].ID != "Microsoft:rp-2" || good[1].ID != "Microsoft:rp-4" {
		t.Fatalf("after the good copy: good %+v unfinished %+v", good, un)
	}

	// Its point is never a base for reading only what was written.
	t5 := rctPartPass(t, c, "stopped", someReach)
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Disks[0].(transfer.ChangeTracker).ChangedSince(t5[0])
	s.NothingCopied()
	s.Close()
	if err == nil || !strings.Contains(err.Error(), "is of a copy that was stopped part way, not of a good copy") {
		t.Fatalf("written-only from an unfinished point: %v", err)
	}
}

// A newer pause replaces the older one's point; the good ones stay. A
// pause before a whole block was compared, and a copy that was refused, keep
// nothing to go on from.
func TestRCTOnlyTheNewestPausedCopyIsKept(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	rctPass(t, c, nil)
	t2 := rctPartPass(t, c, "paused", someReach)
	rctPartPass(t, c, "paused", someReach)
	if fmt.Sprint(r.destroys) != "[Microsoft:rp-2]" {
		t.Fatalf("destroyed %v", r.destroys)
	}
	good, un := unfinishedPoints(c)
	if len(good) != 1 || good[0].ID != "Microsoft:rp-1" || len(un) != 1 || un[0].ID != "Microsoft:rp-3" {
		t.Fatalf("good %+v unfinished %+v", good, un)
	}
	_, errs, _, _ := rctGoOnPass(t, c, t2, nil)
	if errs[0] == nil || !strings.Contains(errs[0].Error(), "no reference point is on record for the copy that stopped") {
		t.Fatalf("going on from the replaced one: %v", errs)
	}

	// Paused before a whole block: nothing kept, the checkpoint removed.
	r2 := newRCTFake(t, "Running")
	c2 := rctClient(r2, "")
	rctPass(t, c2, nil)
	tn := rctPartPass(t, c2, "paused", nil)
	if strings.Count(r2.opList(), "rct-convert") != 1 || strings.Count(r2.opList(), "remove-checkpoint") != 1 {
		t.Fatalf("ops %s removed %v", r2.opList(), r2.removed)
	}
	// A copy that failed: NothingCopied, as before.
	s, err := c2.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	var tf []string
	for _, d := range s.Disks {
		tf = append(tf, d.(transfer.ChangeTracker).ChangeToken())
	}
	s.KeepUnfinished("paused", someReach)
	s.NothingCopied() // the last word: it failed
	s.Close()
	if strings.Count(r2.opList(), "rct-convert") != 1 || strings.Count(r2.opList(), "remove-checkpoint") != 2 {
		t.Fatalf("a failed copy kept its checkpoint: ops %s", r2.opList())
	}
	for _, from := range [][]string{tn, tf} {
		_, errs, _, _ := rctGoOnPass(t, c2, from, nil)
		if errs[0] == nil || errs[1] == nil || !strings.Contains(errs[0].Error(), "a copy that was refused, whose VM could not be read, or that ended before it had compared a whole block, keeps none") {
			t.Fatalf("going on: %v", errs)
		}
	}
}

// Every doubt: no disk of the VM goes on (one error, said for each disk),
// and the copy compares from the first block.
func TestRCTGoingOnFallsBackForTheWholeVM(t *testing.T) {
	cases := []struct {
		name string
		set  func(r *rctFake, c *Client, dir string)
		want string
	}{
		{"one disk's question fails", func(r *rctFake, c *Client, dir string) { r.failPath = bootBase }, "GetVirtualDiskChanges failed with code 32775"},
		{"reference point gone", func(r *rctFake, c *Client, dir string) { r.rps = map[string]int{} }, "is no longer on this host"},
		{"size changed", func(r *rctFake, c *Client, dir string) {
			l, _ := c.ledgerLoad(vmID, "job-a")
			for i := range l.Entries {
				d := l.Entries[i].Disks["SCSI 0:1"]
				d.Size++
				l.Entries[i].Disks["SCSI 0:1"] = d
			}
			c.ledgerSave(l, ledgerName(vmID, "job-a"))
		}, "disk SCSI 0:1 was 2097153 bytes when the copy stopped and is 2097152 bytes now"},
		{"file changed", func(r *rctFake, c *Client, dir string) {
			l, _ := c.ledgerLoad(vmID, "job-a")
			for i := range l.Entries {
				d := l.Entries[i].Disks["SCSI 0:1"]
				d.Path = `E:\moved\data-boot.vhdx`
				d.Base = d.Path
				l.Entries[i].Disks["SCSI 0:1"] = d
			}
			c.ledgerSave(l, ledgerName(vmID, "job-a"))
		}, `was read from E:\moved\data-boot.vhdx when the copy stopped`},
		{"record damaged", func(r *rctFake, c *Client, dir string) {
			os.WriteFile(filepath.Join(dir, ledgerName(vmID, "job-a")), []byte("{not json"), 0o600)
		}, "this host's record of reference points cannot be read"},
		{"record lost", func(r *rctFake, c *Client, dir string) {
			os.Remove(filepath.Join(dir, ledgerName(vmID, "job-a")))
		}, "no reference point is on record for the copy that stopped"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRCTFake(t, "Running")
			dir := t.TempDir()
			c := rctClient(r, dir)
			rctPass(t, c, nil)
			from := rctPartPass(t, c, "paused", someReach)
			r.write(bootBase, 0, 512)
			tc.set(r, c, dir)
			_, errs, _, _ := rctGoOnPass(t, c, from, nil)
			for i, err := range errs {
				if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "so no disk of this VM goes on from that copy") {
					t.Fatalf("disk %d: %v, want %q", i, err, tc.want)
				}
			}
		})
	}
}

// Without Hyper-V's change tracking ids for every disk the point would be
// of no use: it is removed at once and only the good ones stay.
func TestRCTPausedCopyWithoutIDsKeepsNothing(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	var said bytes.Buffer
	c.cfg.Trace = trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: &said})
	rctPass(t, c, nil)
	r.badIDs = true
	from := rctPartPass(t, c, "stopped", someReach)
	if fmt.Sprint(r.destroys) != "[Microsoft:rp-2]" || len(r.rps) != 1 {
		t.Fatalf("destroyed %v, on the VM %v", r.destroys, r.rps)
	}
	if good, un := unfinishedPoints(c); len(good) != 1 || len(un) != 0 {
		t.Fatalf("good %+v unfinished %+v", good, un)
	}
	if !strings.Contains(said.String(), "so the next copy could not go on from it: it is removed now, and the next copy compares from the first block") {
		t.Fatalf("record:\n%s", said.String())
	}
	r.badIDs = false
	if _, errs, _, _ := rctGoOnPass(t, c, from, nil); errs[0] == nil {
		t.Fatal("went on from a point that was removed")
	}
}

// Nothing of hcimig stays on the host: a cutover (the job's points), a
// detach and the removal of hcimig take the unfinished point too, and a
// reader whose drop was asked for while it paused keeps nothing.
func TestRCTUnfinishedPointGoesWithTheOthers(t *testing.T) {
	for _, how := range []string{"job", "all", "detach", "drop while closing"} {
		t.Run(how, func(t *testing.T) {
			r := newRCTFake(t, "Running")
			dir := t.TempDir()
			c := rctClient(r, dir)
			rctPass(t, c, nil)
			if how == "drop while closing" {
				c.RequestDrop(vmID)
			}
			rctPartPass(t, c, "paused", someReach)
			switch how {
			case "job":
				if left := c.DropJob(context.Background(), vmID, "job-a"); left != 0 {
					t.Fatalf("left %d", left)
				}
			case "all":
				if left := c.DropAll(context.Background()); left != 0 {
					t.Fatalf("left %d", left)
				}
			case "detach", "drop while closing":
				c.RequestDrop(vmID)
				if left := c.DropPending(context.Background(), 0); left != 0 {
					t.Fatalf("left %d", left)
				}
			}
			if len(r.rps) != 0 || len(r.checkpoints) != 0 {
				t.Fatalf("left on the VM: reference points %v, checkpoints %v", r.rps, r.checkpoints)
			}
			if rp, _ := c.RefPoints(); len(rp) != 0 {
				t.Fatalf("on record %+v", rp)
			}
		})
	}
}

// The lab, 2026-12-11: a person destroyed hcimig's reference point on the
// host by hand, Hyper-V still answered for its change tracking ids, and
// the next copy went by it. Hyper-V is now asked, once per pass, whether
// the point is still there; when it is not, every disk is compared whole,
// one line says why, and the point leaves this host's record.
func TestRCTPointRemovedByHandComparesWhole(t *testing.T) {
	for _, tc := range []struct {
		name string
		good bool // the last good copy's point is the one removed; else the copy that stopped
		want string
	}{
		{"good copy's point", true, "of the last good copy is no longer on this host (removed outside hcimig?): this copy compares the disks whole"},
		{"unfinished point", false, "of the copy that stopped is no longer on this host (removed outside hcimig?): this copy compares the disks whole"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRCTFake(t, "Running")
			c := rctClient(r, t.TempDir())
			var said bytes.Buffer
			c.cfg.Trace = trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: &said})
			t1, _, _ := rctPass(t, c, nil)
			r.write(bootBase, 4096, 512)
			var errs []error
			gone := "Microsoft:rp-1"
			if tc.good {
				r.removeByHand(gone)
				_, _, errs = rctPass(t, c, t1)
			} else {
				t2 := rctPartPass(t, c, "paused", someReach)
				gone = "Microsoft:rp-2"
				r.removeByHand(gone)
				_, errs, _, _ = rctGoOnPass(t, c, t2, nil)
			}
			for i, e := range errs {
				if e == nil || !strings.Contains(e.Error(), "reference point "+gone+" "+tc.want) {
					t.Fatalf("disk %d: %v", i, e)
				}
			}
			if n := strings.Count(said.String(), "is no longer on this host"); n != 1 || !strings.Contains(said.String(), "it is taken off this host's record of reference points") {
				t.Fatalf("said %d times; record:\n%s", n, said.String())
			}
			if r.questions != 1 {
				t.Fatalf("Hyper-V was asked %d times in one pass", r.questions)
			}
			rps, _ := c.RefPoints()
			for _, p := range rps {
				if p.ID == gone {
					t.Fatalf("still on record: %+v", rps)
				}
			}
		})
	}
	// The question itself fails: a doubt too, and nothing leaves the record.
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	t1, _, _ := rctPass(t, c, nil)
	r.fail["rct-changes"] = fmt.Errorf("Get-WmiObject : Access denied")
	_, _, errs := rctPass(t, c, t1)
	for i, e := range errs {
		if e == nil || !strings.Contains(e.Error(), "Get-WmiObject : Access denied") {
			t.Fatalf("disk %d: %v", i, e)
		}
	}
	if rp, _ := c.RefPoints(); len(rp) == 0 {
		t.Fatal("a point was taken off the record although Hyper-V could not be asked")
	}
}

// A copy that could not open the disks after its checkpoint was taken left that
// checkpoint behind as the reference point of a good copy: two of them, and the
// last good copy's was gone, so the next copy compared every disk.
func TestRCTFailedOpeningLeavesTheGoodPoints(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, t.TempDir())
	rctPass(t, c, nil)
	last, _, _ := rctPass(t, c, nil)
	r.write(bootBase, 4096, 512)
	good := c.cfg.OpenDisk
	c.cfg.OpenDisk = func(p string) (VirtualDisk, error) {
		if p == dataBase {
			return nil, errors.New("the file is in use")
		}
		return good(p)
	}
	for i := 0; i < 2; i++ {
		if _, err := c.Open(context.Background(), vmID, Options{Job: "job-a"}); err == nil {
			t.Fatal("opened")
		}
	}
	c.cfg.OpenDisk = good
	if kept, _ := unfinishedPoints(c); len(kept) != 2 || len(r.rps) != 2 || len(r.destroys) != 0 || len(r.fakeHV.checkpoints) != 0 {
		t.Errorf("on record %+v, on the VM %v, destroyed %v, checkpoints %v", kept, r.rps, r.destroys, r.fakeHV.checkpoints)
	}
	_, ext, errs := rctPass(t, c, last)
	if errs[0] != nil || errs[1] != nil || fmt.Sprint(ext[0]) != "[{4096 512}]" {
		t.Errorf("the copy after two that could not open: %v %v", ext, errs)
	}
	// A final copy gives its source back at once, not after the merge.
	r.fakeHV.mergePolls, c.cfg.MergeTimeout = 1<<30, time.Minute
	c.cfg.OpenDisk = (&opener{fail: errors.New("the file is in use")}).open
	t0 := time.Now()
	if _, err := c.Open(context.Background(), vmID, Options{Job: "job-a", Final: true}); err == nil || time.Since(t0) > 10*time.Second || len(r.fakeHV.checkpoints) != 0 {
		t.Errorf("a final copy that could not open: %v after %s, checkpoints %v", err, time.Since(t0), r.fakeHV.checkpoints)
	}
	c.endLater(vmID)
}
