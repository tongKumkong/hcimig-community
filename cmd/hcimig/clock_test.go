package main

import (
	"net/http"
	"testing"
	"time"

	"hcimig/internal/manager"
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
