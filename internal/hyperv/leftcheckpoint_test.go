package hyperv

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/compat"
)

// leftAt puts a checkpoint on the VM and, with a job, on this host's record,
// whose reader last showed a sign of life ago.
func leftAt(t *testing.T, c *Client, r *rctFake, name, job string, ago time.Duration) string {
	t.Helper()
	cp := made(name, "Recovery", time.Hour)
	cp["id"] = fmt.Sprintf("dddddddd-0000-0000-0000-%012d", len(r.fakeHV.checkpoints)+len(r.fakeHV.removed)+1)
	r.fakeHV.checkpoints = append(r.fakeHV.checkpoints, cp)
	id := cp["id"].(string)
	if job == "" {
		return id
	}
	a := askedCheckpoint{VM: vmID, VMName: "erp-hv", Job: job, Name: name, Asked: time.Now().Add(-time.Hour), ID: id}
	if !strings.HasPrefix(name, CheckpointPrefix) {
		a.Name = jobPrefix(job) + "20261224T010203Z" // not named yet
	}
	if err := c.askedSave(a); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-ago)
	if err := os.Chtimes(filepath.Join(c.cfg.LedgerDir, a.file()), at, at); err != nil {
		t.Fatal(err)
	}
	return id
}

func leftCheck(c *Client) (ck compat.Check) {
	for _, x := range c.SelfCheck(context.Background(), "hv01").Checks {
		if x.ID == "left-checkpoints" {
			ck = x
		}
	}
	return ck
}

// The reader was ended by force and there is no next copy: its checkpoint
// stayed, grew, and the host check had no word of it; the messages sent the
// person to Hyper-V Manager, which has no Delete for a recovery checkpoint.
// The check lists what no copy holds, with the line that removes it, and the
// operator's clean-up removes what is hcimig's and nothing else.
func TestLeftCheckpointsListedAndRemoved(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, t.TempDir())
	t.Cleanup(func() { c.endLater(vmID) }) // the merges it asked for: a later test sets their times
	if ck := leftCheck(c); ck.ID != "" {
		t.Fatalf("a line although nothing is left: %+v", ck)
	}
	left := leftAt(t, c, r, "hcimig-job-a-20261224T010203Z", "job-a", time.Hour)
	unnamed := leftAt(t, c, r, "erp-hv - Backup", "job-b", time.Hour)
	leftAt(t, c, r, "hcimig-job-c-20261224T010203Z", "job-c", time.Second)                             // a copy that runs
	elsewhere := leftAt(t, c, r, "hcimig-job-d-20261224T010203Z", "", 0)                               // of another node's reader
	leftAt(t, c, r, "hcimig-job-e-20261224T010203Z", "", 0)                                            // the same, and it copies now
	leftAt(t, c, r, "nightly", "", 0)                                                                  // a backup product's
	r.fakeHV.checkpoints = append(r.fakeHV.checkpoints, made("hcimig-by-hand", "Standard", time.Hour)) // a person's
	ck := leftCheck(c)
	if ck.Status != compat.Warn || strings.Contains(ck.Detail, "job-c") || strings.Contains(ck.Detail, "nightly") || strings.Contains(ck.Detail, "by-hand") {
		t.Fatalf("%+v", ck)
	}
	for _, w := range []string{`"hcimig-job-a-20261224T010203Z" on VM erp-hv, made `, "take 12.0 GiB", `"erp-hv - Backup" on VM erp-hv`, "job-d", "job-e", "they grow with everything the VM writes"} {
		if !strings.Contains(ck.Detail, w) {
			t.Fatalf("no %q in %s", w, ck.Detail)
		}
	}
	if !strings.Contains(ck.Fix, "--remove-left-over") || !strings.Contains(ck.Fix, "Get-VMSnapshot -VMName 'erp-hv' -Name 'hcimig-job-a-20261224T010203Z' | Remove-VMSnapshot") {
		t.Fatal(ck.Fix)
	}
	names := func(gone []LeftCheckpointGone, removed bool) string {
		var n []string
		for _, g := range gone {
			if g.Removed == removed {
				n = append(n, g.Name)
			}
		}
		return strings.Join(n, " ")
	}
	// An older manager does not say which jobs copy: what another node's
	// reader may still read from stays.
	gone, err := c.DropLeftCheckpoints(context.Background(), DropLeft{})
	if err != nil || names(gone, true) != "hcimig-job-a-20261224T010203Z erp-hv - Backup" || !strings.Contains(gone[2].Why, "on another host") {
		t.Fatalf("%v %+v", err, gone)
	}
	if got := strings.Join(r.fakeHV.removed, " "); got != left+" "+unnamed {
		t.Fatalf("removed %s", got)
	}
	gone, err = c.DropLeftCheckpoints(context.Background(), DropLeft{Copying: []string{"job-c", "job-e"}, Told: true})
	if err != nil || names(gone, true) != "hcimig-job-d-20261224T010203Z" || names(gone, false) != "hcimig-job-e-20261224T010203Z" || r.fakeHV.removed[2] != elsewhere {
		t.Fatalf("%v %+v", err, gone)
	}
	if n := len(r.fakeHV.checkpoints); n != 4 || records(t, c.cfg.LedgerDir) != 1 {
		t.Fatalf("%d checkpoints, %d records", n, records(t, c.cfg.LedgerDir))
	}
	// hcimig leaves the host: no reader runs any more.
	gone, err = c.DropLeftCheckpoints(context.Background(), DropLeft{Ended: true})
	if err != nil || names(gone, true) != "hcimig-job-c-20261224T010203Z" || records(t, c.cfg.LedgerDir) != 0 {
		t.Fatalf("%v %+v", err, gone)
	}
}

// Only probably hcimig's: listed with the line, never removed.
func TestCheckpointThatMayBeHcimigsIsListedByTheHostCheck(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, t.TempDir())
	a := askedCheckpoint{VM: vmID, VMName: "erp-hv", Job: "job-a", Name: "hcimig-job-a-20261224T010203Z", Asked: time.Now().Add(-61 * time.Minute)}
	if err := c.askedSave(a); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(c.cfg.LedgerDir, a.file()), old, old)
	leftAt(t, c, r, "erp-hv - Backup", "", 0)
	ck := leftCheck(c)
	if !strings.HasPrefix(ck.Detail, "probably hcimig's") || !strings.Contains(ck.Fix, "no backup of the VM is running") || !strings.Contains(ck.Fix, "-Name 'erp-hv - Backup' | Remove-VMSnapshot") {
		t.Fatalf("%+v", ck)
	}
	for _, o := range []DropLeft{{Told: true}, {Ended: true}} {
		gone, err := c.DropLeftCheckpoints(context.Background(), o)
		if err != nil || len(gone) != 1 || gone[0].Removed || len(r.fakeHV.removed) != 0 || records(t, c.cfg.LedgerDir) != 1 {
			t.Fatalf("%v %+v, removed %v", err, gone, r.fakeHV.removed)
		}
	}
}
