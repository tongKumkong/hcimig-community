package manager

import (
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// Q6, the lab, release 144 (vmware-2, pass 13): one copy said "45.4 MiB
// ... written" (the reader: the areas the platform named) and then
// "340.0 MiB were written" (the pass: the whole blocks holding them). One
// line now names both, each for what it is.
func TestNamedAndWholeBlocksAreSaidAsSuch(t *testing.T) {
	const bs = 1 << 20
	res := &transfer.SendResult{Disks: []transfer.DiskStats{{Disk: 0, Size: 60 << 30, Blocks: 60 << 10, Written: 340, Named: 45<<20 + 400<<10, NotRead: 60<<10 - 340}}}
	p := Pass{OK: true}
	for _, d := range res.Disks {
		p.Written += d.Written * bs
		p.Named += d.Named
		p.NotRead += d.NotRead * bs
	}
	l := passLine(&p)
	if !strings.Contains(l, "the source's record named 45.4 MiB written since the last pass, in 340.0 MiB of whole blocks") || strings.Contains(l, "340.0 MiB were written") {
		t.Fatalf("pass line: %s", l)
	}
	// A reader that does not say what was named: the old words.
	p.Named = 0
	if l := passLine(&p); !strings.Contains(l, "340.0 MiB were written on the source since the last pass") {
		t.Fatalf("without the named figure: %s", l)
	}
}
