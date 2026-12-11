package manager

import (
	"strings"
	"testing"
	"time"
)

// D4b, the lab, release 146: one moment on one report page as "since about
// 17:04:45" (the page's zone) and, quoted from the verdict's row of the
// check, "since about 10:04:45" with no zone. The verdict's words go into
// the record: their times say UTC, and every view shows them in its zone.
func TestTheVerdictsTimesCarryTheirZone(t *testing.T) {
	since := time.Date(2026, 12, 11, 10, 4, 45, 0, time.UTC)
	r := &reportMachine{Done: true, FinalOK: true, RanOutside: &SrcStarted{Since: &since, Seen: since.Add(time.Minute)}}
	res, why := reportVerdict(r)
	if res != resLook || !strings.Contains(why, "10:04:45 UTC") {
		t.Fatalf("verdict %q: %q", res, why)
	}
	bkk := time.FixedZone("", 7*3600)
	if got := (reportCtx{w: reportWords["en"], z: bkk}).fromRecord(why); !strings.Contains(got, "17:04:45") || strings.Contains(got, "10:04:45") {
		t.Errorf("quoted into the report: %q", got)
	}
}
