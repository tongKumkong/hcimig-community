package transfer

import (
	"fmt"

	"hcimig/internal/trace"
)

// firstOf: as many of these offsets as are kept.
func firstOf(at []int64) []int64 {
	if len(at) > missedAtMost {
		return at[:missedAtMost]
	}
	return at
}

// zerosAt: how many of these blocks (offsets) were sent as zeros.
func (sd *sendDisk) zerosAt(at []int64) (n int) {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	for _, off := range at {
		if sd.zeros.has(off / sd.bs) {
			n++
		}
	}
	return n
}

// judgeZeros: the disk was compared whole, and the record of a source that can
// leave out blocks that read as zeros (ZerosHinter) left some out. If those are
// all, the record is not called wrong: nothing that holds anything was missed,
// and the zeros were sent. If not, it is, for the machine's other disks too.
func (s *sender) judgeZeros(sd *sendDisk) {
	st := &sd.stats // no worker has a block any more
	switch {
	case sd.undecided && sd.missedData:
		s.unchanged.Store(false)
		s.distrust.Store(true)
	case sd.zerosOut && !sd.missedData && st.RecordMissed > 0:
		n, at := st.RecordMissed, st.MissedAt
		st.UnnamedZeros, st.RecordMissed, st.MissedZeros, st.MissedAt = n, 0, 0, nil
		sd.span.Event(trace.Info, fmt.Sprintf("disk %d: %d block(s) differed outside what the source's record reported, and all of them read as zeros on the source: sent; the record is not called wrong for them", sd.idx, n),
			trace.F{"disk": sd.idx, "unnamed_zeros": n, "at_bytes": at})
	}
	sd.judge()
}
