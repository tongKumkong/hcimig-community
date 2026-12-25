package manager

import (
	"strings"
	"testing"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

func TestVerifySplit(t *testing.T) {
	const bs = 1 << 20
	res := &transfer.SendResult{Disks: []transfer.DiskStats{{Size: 100 * bs, Blocks: 100, Audited: true, SentBlocks: 14, RecordMissed: 2}}}
	f := trace.F{}
	s := verifySplit(res, f)
	if !strings.Contains(s, "12.0 MiB in what the source's record reported") || !strings.Contains(s, "2.0 MiB the record had not reported") || f["repaired_not_in_record"] != int64(2*bs) {
		t.Fatalf("%q %v", s, f)
	}
	res.Disks[0].RecordMissed = 0
	if s := verifySplit(res, trace.F{}); !strings.Contains(s, "nothing was missed") {
		t.Fatalf("%q", s)
	}
	// Blocks that read as zeros and that the record left out: said, not blamed.
	res.Disks[0].UnnamedZeros = 17
	if s := verifySplit(res, trace.F{}); !strings.Contains(s, "14.0 MiB in what the source's record reported") || !strings.Contains(s, "nothing was missed; besides, the record had left out 17 block(s) that read as zeros on the source)") {
		t.Fatalf("%q", s)
	}
	res.Disks[0].UnnamedZeros = 0
	// A second disk the source keeps no record for: its repairs are said apart.
	res.Disks = append(res.Disks, transfer.DiskStats{Size: 50 * bs, Blocks: 50, SentBlocks: 3})
	f = trace.F{}
	if s := verifySplit(res, f); !strings.Contains(s, "(14.0 MiB in what the source's record reported") || !strings.Contains(s, "nothing was missed; 3.0 MiB more on 1 disk(s) the source keeps no record of writes for") ||
		strings.Contains(s, "all of it") || f["repaired_no_record"] != int64(3*bs) {
		t.Fatalf("%q %v", s, f)
	}
	res.Disks = res.Disks[:1]
	res.Disks[0].Audited = false
	if s := verifySplit(res, trace.F{}); s != "" {
		t.Fatalf("no record asked: %q", s)
	}
}
