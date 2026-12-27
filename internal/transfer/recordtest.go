package transfer

import (
	"fmt"
	"time"

	"hcimig/internal/trace"
)

// How many blocks test the source's record of what was written.
//
// A copy that goes by it compares 256 blocks of each disk outside what it names, and
// more where the record is not proven (SendOptions.Sample). An ESXi 6.5 gave them at
// 30 MB a second (the lab, 2026-12-27): 8 of the 42 s of a final copy, with the machine
// off. The copy before it had just compared as many. What is left to test are the
// writes since then, so such a final copy compares what it can read in testFor.

// RecordTest is what a copy says of its test of the record, for the next one.
type RecordTest struct {
	Ended  int64 `json:"ended"`  // Unix seconds, by the clock of the program that reads the source
	Blocks int64 `json:"blocks"` // compared, on all disks
	MS     int64 `json:"ms"`     // how long that took, added up over the disks
}

var testFor = 2 * time.Second // for all disks together

const (
	testLeast = 16        // of each disk, however slow it is
	testCount = time.Hour // so long an earlier test counts
)

// testOf is what this pass can say of its test: nothing (nil) when a disk was not
// copied by what the source named as written.
func (s *sender) testOf(disks []*sendDisk) *RecordTest {
	t := &RecordTest{Ended: time.Now().Unix()}
	for _, sd := range disks {
		if s.unchanged.Load() || !sd.haveDelta || !sd.haveNamed {
			return nil
		}
		t.Blocks += sd.stats.Sampled
		t.MS += sd.testing.Milliseconds()
	}
	return t
}

// testsPerDisk is how many blocks this pass compares on each disk that it copies by the
// record (named: what that says of each), to test it.
func (s *sender) testsPerDisk(last *PassMemo, named []*[]Extent) int {
	all, disks := unchangedCheck+s.o.Sample, int64(0)
	for _, l := range named {
		if l != nil {
			disks++
		}
	}
	if !s.o.Final || !s.o.Off || s.unchanged.Load() || disks == 0 || last == nil || last.Test == nil || last.Test.MS <= 0 {
		return all
	}
	t := last.Test
	since := time.Since(time.Unix(t.Ended, 0))
	n := int(t.Blocks * testFor.Milliseconds() / t.MS / disks)
	if since < 0 || since >= testCount || n >= all {
		return all
	}
	if n < testLeast {
		n = testLeast
	}
	s.o.Trace.Event(trace.Info, "source.changed-areas", fmt.Sprintf("the copy before this one tested the source's record in full and ended %s ago: with the machine off, this one tests it with %d blocks of each disk instead of %d",
		since.Round(time.Second), n, all), trace.F{"check_blocks": n, "usual": all})
	return n
}
