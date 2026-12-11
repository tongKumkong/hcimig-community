package main

import (
	"os"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

func disksNamed(names ...string) (*inventory.Machine, []transfer.SourceDisk) {
	m := &inventory.Machine{Hostname: "vm"}
	var sd []transfer.SourceDisk
	for i, n := range names {
		d := inventory.Disk{Index: i, Name: n, Size: int64(i+1) << 30}
		m.Disks = append(m.Disks, d)
		sd = append(sd, &transfer.FileDisk{DiskInfo: d})
	}
	return m, sd
}

// A job that copies only some disks gets exactly those, in the source's
// order, whatever the case of the names; a job that names none gets all.
func TestPickForJobKeepsTheChosenDisks(t *testing.T) {
	m, sd := disksNamed("Hard disk 1", "Hard disk 2", "Hard disk 3")
	undone := 0
	undo := func() error { undone++; return nil }
	pm, pd, err := pickForJob(m, sd, []string{"hard disk 3", "Hard disk 1"}, undo)
	if err != nil || len(pd) != 2 || len(pm.Disks) != 2 || pd[0].Info().Name != "Hard disk 1" || pd[1].Info().Name != "Hard disk 3" || pm.Disks[1].Name != "Hard disk 3" || undone != 0 {
		t.Fatalf("chosen disks: %v %+v undone=%d", err, pm, undone)
	}
	if len(m.Disks) != 3 {
		t.Fatal("the machine as read must not be changed")
	}
	// The disk left out is named, so the copy can say it (the lab,
	// 2026-12-10: Hard disk 3, added later, was ignored without a word).
	if len(pm.NotCopied) != 1 || pm.NotCopied[0].Name != "Hard disk 2" || len(m.NotCopied) != 0 {
		t.Fatalf("not copied: %+v", pm.NotCopied)
	}
	pm, pd, err = pickForJob(m, sd, nil, undo)
	if err != nil || len(pd) != 3 || pm != m {
		t.Fatalf("no choice means every disk: %v %d", err, len(pd))
	}
}

// A chosen disk that the source no longer has stops the copy with a reason
// that names it, and what opening the source made is taken back. Before, a
// partial match copied fewer disks without a word and no match copied all.
func TestPickForJobRefusesAMissingDisk(t *testing.T) {
	m, sd := disksNamed("Hard disk 1", "Hard disk 3")
	undone := 0
	_, pd, err := pickForJob(m, sd, []string{"Hard disk 1", "Hard disk 2"}, func() error { undone++; return nil })
	if err == nil || pd != nil || undone != 1 {
		t.Fatalf("a missing disk must stop the copy and undo the snapshot: %v undone=%d", err, undone)
	}
	for _, w := range []string{`no longer has "Hard disk 2"`, `it has: "Hard disk 1", "Hard disk 3"`} {
		if !strings.Contains(err.Error(), w) {
			t.Fatalf("the reason must say %q: %v", w, err)
		}
	}
	if _, _, err := pickForJob(m, sd, []string{"Hard disk 9"}, nil); err == nil {
		t.Fatal("no match at all must not turn into a copy of every disk")
	}
}

// Every reader that opens a platform source applies the job's choice. The
// VMware reader did not (the console offers "Disks to copy" for it too).
func TestEveryReaderAppliesTheChoiceOfDisks(t *testing.T) {
	for _, f := range []string{"sources.go", "hyperv.go", "nutanix.go", "scpsrc.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(b), "pickForJob(s.Machine, s.Disks, disks,"); n != 1 {
			t.Errorf("%s: the reader's open must pass the job's disks through pickForJob once, found %d", f, n)
		}
	}
}
