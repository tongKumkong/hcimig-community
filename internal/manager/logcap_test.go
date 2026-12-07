package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// Over the cap with running jobs only: the noisy job loses its oldest
// segments first and the quiet one keeps its whole trail; when only current
// files are left, one warning says so.
func TestLogCapNoisyJobFirst(t *testing.T) {
	old := logSegmentSize
	logSegmentSize = 4 << 10
	defer func() { logSegmentSize = old }()
	s, err := newLogStore(t.TempDir(), 40<<10)
	if err != nil {
		t.Fatal(err)
	}
	s.isLive = func(string) bool { return true }
	var warned []string
	s.warn = func(msg string, _ trace.F) { warned = append(warned, msg) }
	pad := strings.Repeat("p", 200)
	for i := 0; i < 40; i++ {
		s.append(&trace.Event{T: time.Now(), Seq: uint64(i + 1), Level: trace.Info, Job: "quiet", Msg: fmt.Sprintf("quiet %d %s", i, pad)})
	}
	for i := 0; i < 400; i++ {
		s.append(&trace.Event{T: time.Now(), Seq: uint64(i + 1), Level: trace.Info, Job: "noisy", Msg: fmt.Sprintf("noisy %d %s", i, pad)})
	}
	s.closeAll()
	s.enforce()
	if evs := readEvents(t, s.jobPath("quiet")); len(evs) != 40 {
		t.Fatalf("the quiet job lost lines: %d of 40", len(evs))
	}
	if evs := readEvents(t, s.jobPath("noisy")); len(evs) == 400 {
		t.Fatal("the noisy job was not trimmed")
	}
	if len(warned) != 0 {
		t.Fatalf("under the cap after trimming, no warning: %v", warned)
	}
	// A cap smaller than the current files: one warning an hour.
	s.cap = 1 << 10
	s.enforce()
	s.enforce()
	if len(warned) != 1 || !strings.Contains(warned[0], "HCIMIG_LOG_CAP_MB") {
		t.Fatalf("warnings: %v", warned)
	}
}
