package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/trace"
)

func mgrHeader(t time.Time) http.Header {
	h := http.Header{}
	h.Set(manager.NowHeader, t.UTC().Format(time.RFC3339Nano))
	return h
}

// The boot image sets its clock from the manager's, once a minute at most;
// a source only measures; a slow answer is not used.
func TestNodeClock(t *testing.T) {
	var set []time.Time
	k := newNodeClock(true)
	k.set = func(to time.Time) error { set = append(set, to); return nil }
	t0 := time.Now()
	k.sample(t0, t0.Add(10*time.Millisecond), mgrHeader(t0.Add(3*time.Hour)))
	if len(set) != 1 || set[0].Sub(time.Now().Add(3*time.Hour)) > time.Minute || set[0].Sub(time.Now().Add(3*time.Hour)) < -time.Minute {
		if !ntpInCharge() {
			t.Fatalf("stepped to %v", set)
		}
	}
	k.sample(t0, t0.Add(10*time.Millisecond), mgrHeader(t0.Add(3*time.Hour)))
	if len(set) > 1 {
		t.Fatal("stepped twice within a minute")
	}

	src := newNodeClock(false)
	src.set = func(time.Time) error { t.Fatal("a source's clock is never set"); return nil }
	if src.report() != nil {
		t.Fatal("nothing measured yet")
	}
	src.sample(t0, t0.Add(5*time.Second), mgrHeader(t0.Add(-2*time.Hour)))
	if src.report() != nil {
		t.Fatal("a slow answer is not a measurement")
	}
	t1 := time.Now()
	src.sample(t1, t1.Add(20*time.Millisecond), mgrHeader(t1.Add(-2*time.Hour)))
	off := src.report()
	if off == nil || time.Duration(*off)*time.Millisecond > -2*time.Hour+time.Minute || time.Duration(*off)*time.Millisecond < -2*time.Hour-time.Minute {
		t.Fatalf("offset %v", off)
	}
}

// The clock of a Windows VM shows its host's local time, and the first lines of the boot image
// carry that. The manager gets them after the clock was set, with the time that it shows then.
func TestLinesFromBeforeTheClockWasSet(t *testing.T) {
	if ntpInCharge() {
		t.Skip("NTP keeps the clock of this machine")
	}
	own := time.Now()
	k := newNodeClock(true)
	k.now = func() time.Time { return own }
	k.set = func(to time.Time) error { own = to; return nil }
	tl().Event(trace.Info, "boot", "a line before the clock was set", nil)
	k.sample(own, own, mgrHeader(own.Add(-7*time.Hour)))
	tl().Event(trace.Info, "boot", "a line after it", nil)
	seen := 0
	for _, e := range tl().Recent(20) {
		want := map[string]time.Duration{"a line before the clock was set": 7 * time.Hour, "a line after it": 0}
		if ago, ok := want[e.Msg]; ok {
			seen++
			if d := time.Since(e.T) - ago; d < 0 || d > time.Minute {
				t.Errorf("%s: from %v ago, want %v", e.Msg, time.Since(e.T).Round(time.Second), ago)
			}
		}
	}
	if seen != 2 {
		t.Errorf("%d of the 2 lines", seen)
	}
}

// The boot image says what the hardware clock of its VM shows, which is what the system of
// the new VM starts with; also when it has set its own clock from the manager's.
func TestHardwareClockIsReported(t *testing.T) {
	was := hwClockFile
	hwClockFile = filepath.Join(t.TempDir(), "since_epoch")
	defer func() { hwClockFile = was }()
	mgr := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	hw := mgr.Add(4 * time.Minute) // the host is four minutes ahead
	own := hw
	k := newNodeClock(true)
	k.now = func() time.Time { return own }
	k.set = func(to time.Time) error { own = to; return nil }
	if k.hardware() != nil {
		t.Fatal("nothing measured yet")
	}
	k.sample(own, own, mgrHeader(mgr))
	if k.hardware() != nil {
		t.Fatal("this machine shows no hardware clock")
	}
	os.WriteFile(hwClockFile, []byte(fmt.Sprintf("%d\n", hw.Unix())), 0o600)
	if off := k.hardware(); off == nil || *off != -4*60*1000 || !ntpInCharge() && *k.report() != 0 {
		t.Fatalf("hardware %v, own %v", off, *k.report())
	}
	src := newNodeClock(false)
	src.sample(hw, hw, mgrHeader(mgr))
	if src.hardware() != nil {
		t.Fatal("a source's hardware clock is not looked at")
	}
}
