package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// Q6, the lab, release 144 (vmware-2, pass 13): one copy said "45.4 MiB
// ... written" (the reader: the areas the platform named) and then
// "340.0 MiB were written" (the pass: the whole blocks holding them). One
// line now names both, each for what it is; and where of some blocks only
// the written places were read, that is what it says was read.
func TestNamedAndWhatWasReadForItAreSaidAsSuch(t *testing.T) {
	d := transfer.DiskStats{Disk: 0, Size: 60 << 30, Blocks: 60 << 10, Written: 340, Named: 45<<20 + 400<<10, NotRead: 60<<10 - 340 - 256, Sampled: 256}
	pass := func() *Pass {
		m, j, _ := roundsRig(t, 0)
		m.mu.Lock()
		defer m.mu.Unlock()
		j.State = "syncing"
		j.Passes = append(j.Passes, Pass{Start: time.Now()})
		m.passDone(j, &transfer.SendResult{Disks: []transfer.DiskStats{d}}, "")
		p := j.Passes[len(j.Passes)-1]
		if p.readForWritten()+p.Checked+p.NotRead != d.Size {
			t.Errorf("%d read of what was written, %d checked and %d not read are not the disk", p.readForWritten(), p.Checked, p.NotRead)
		}
		return &p
	}
	if l := passLine(pass()); !strings.Contains(l, "the source's record named 45.4 MiB written since the last copy (340.0 MiB read for it); only that") || strings.Contains(l, "340.0 MiB were written") {
		t.Fatalf("pass line: %s", l)
	}
	d.WrittenRead = 52 << 20
	if l := passLine(pass()); !strings.Contains(l, "45.4 MiB written since the last copy (52.0 MiB read for it)") {
		t.Fatalf("small places: %s", l)
	}
	// A reader that does not say what was named: the old words.
	d.Named, d.WrittenRead = 0, 0
	if l := passLine(pass()); !strings.Contains(l, "340.0 MiB were written on the source since the last copy") {
		t.Fatalf("without the named figure: %s", l)
	}
}
