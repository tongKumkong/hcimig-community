package platform

import (
	"fmt"
	"time"
)

// StoodLong: from a stop as long as this on, its reader also says when the VM does least
// (Stood.Busy).
const StoodLong = time.Second

// Stood is how long a running VM stood still for a copy, in milliseconds (0: not known): its
// platform stops it for a moment when the copy's snapshot is made, and again when that is
// removed and what was written since is merged into its disks. Of several stops in a row it
// is the longest.
type Stood struct {
	Made int64 `json:"made_ms,omitempty"`
	Gone int64 `json:"gone_ms,omitempty"`
	// Busy: how much the VM did in each hour of the last day, by the hour in UTC: numbers to
	// compare with each other; -1: not known.
	Busy []int `json:"busy,omitempty"`
}

// Longest is the longer of the two.
func (s Stood) Longest() time.Duration {
	ms := s.Made
	if s.Gone > ms {
		ms = s.Gone
	}
	return time.Duration(ms) * time.Millisecond
}

// String is for the record; "" when nothing is known.
func (s Stood) String() string {
	const said, made, gone = "the VM stood still for ", "when the snapshot of this copy was made", "when the snapshot of this copy was removed"
	switch {
	case s.Made > 0 && s.Gone > 0:
		return said + stoodFor(s.Made) + " " + made + ", and for " + stoodFor(s.Gone) + " when it was removed"
	case s.Made > 0:
		return said + stoodFor(s.Made) + " " + made
	case s.Gone > 0:
		return said + stoodFor(s.Gone) + " " + gone
	}
	return ""
}

func stoodFor(ms int64) string {
	if ms < 100 {
		return "less than 0.1 s"
	}
	return fmt.Sprintf("%.1f s", float64(ms)/1000)
}
