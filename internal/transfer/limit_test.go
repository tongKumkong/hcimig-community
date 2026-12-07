package transfer

import "testing"

// The stage that took most of the sender's time is named as the limit; too
// little time measured, or nothing standing out, gives no verdict.
func TestProgressLimit(t *testing.T) {
	for _, c := range []struct {
		p    Progress
		want string
	}{
		{Progress{ReadMS: 90000, WaitMS: 3000, PackMS: 4000, SendMS: 3000}, "read"},
		{Progress{ReadMS: 1000, WaitMS: 30000, PackMS: 1000, SendMS: 1000}, "wait"},
		{Progress{ReadMS: 1000, WaitMS: 1000, PackMS: 20000, SendMS: 1000}, "pack"},
		{Progress{ReadMS: 1000, WaitMS: 2000, PackMS: 1000, SendMS: 16000}, "send"},
		{Progress{ReadMS: 100, WaitMS: 100, PackMS: 100, SendMS: 100}, ""},
		{Progress{ReadMS: 5000, WaitMS: 5000, PackMS: 5000, SendMS: 5000}, ""},
		{Progress{}, ""},
	} {
		if got := c.p.Limit(); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.p, got, c.want)
		}
	}
}

// The compression effort is tried in the direction the time shares point
// to and stays only where more data gets through; what does not help is
// taken back and left alone for a while.
func TestCompressionEffortTunesItself(t *testing.T) {
	s := &sender{o: SendOptions{Compress: true}, level: 1}
	sd := &sendDisk{}
	sec := int64(1e9)
	step := func(read, wait, pack, send, sentMiB int64) int {
		sd.tRead += read * sec
		sd.tWait += wait * sec
		sd.tPack += pack * sec
		sd.tSend += send * sec
		sd.stats.SentBytes += sentMiB << 20
		return s.tune(sd)
	}
	if got := step(2, 0, 4, 24, 400); got != 6 {
		t.Fatalf("sending is slow: effort %d, want 6 (on trial)", got)
	}
	if got := step(2, 0, 10, 18, 480); got != 6 || s.tuneTrial {
		t.Fatalf("more data got through at 6: effort %d (trial %v), want 6 kept", got, s.tuneTrial)
	}
	if got := step(2, 0, 10, 18, 480); got != 9 {
		t.Fatalf("sending is still slow: effort %d, want 9 (on trial)", got)
	}
	if got := step(2, 0, 26, 2, 300); got != 6 {
		t.Fatalf("less data got through at 9: effort %d, want 6 again", got)
	}
	// It is left alone for a while, however slow sending looks.
	for k := 0; k < tuneHoldMin; k++ {
		if got := step(2, 0, 10, 18, 480); got != 6 {
			t.Fatalf("at rest after a failed trial (judgement %d): effort %d, want 6", k, got)
		}
	}
	if got := step(2, 0, 10, 18, 480); got != 9 {
		t.Fatalf("after the rest: effort %d, want 9 (on trial again)", got)
	}
	if got := step(2, 0, 26, 2, 300); got != 6 || s.tuneHold != 2*tuneHoldMin {
		t.Fatalf("second failure in a row: effort %d, rest %d; want 6 and %d", got, s.tuneHold, 2*tuneHoldMin)
	}
	s.tuneHold = 0
	// Too little sent or too little work: no judgement, the measurement goes on.
	if got := step(0, 0, 1, 2, 500); got != 6 {
		t.Fatalf("too little work measured: effort %d, want 6", got)
	}
	if got := step(40, 1, 12, 9, 100); got != 6 {
		t.Fatalf("reading the source is slow: effort must stay, got %d", got)
	}
	// The processor is the slow part: down on trial, kept when it helps.
	if got := step(1, 0, 20, 8, 300); got != 1 {
		t.Fatalf("processor slow: effort %d, want 1 (on trial)", got)
	}
	if got := step(1, 0, 6, 22, 400); got != 1 || s.tuneTrial {
		t.Fatalf("more data got through at 1: effort %d, want 1 kept", got)
	}
	// A new disk starts its counters at zero: no jump from that.
	sd2 := &sendDisk{}
	if got := s.tune(sd2); got != 1 {
		t.Fatalf("new disk: effort %d, want 1", got)
	}
	// Switched off by the caller: never tuned.
	f := &sender{o: SendOptions{Compress: true, FixedCompression: true}, level: 1}
	fd := &sendDisk{tSend: 100 * sec}
	fd.stats.SentBytes = 1 << 30
	if got := f.tune(fd); got != 1 {
		t.Fatalf("fixed: effort %d, want 1", got)
	}
}
