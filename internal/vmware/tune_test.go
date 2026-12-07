package vmware

import (
	"testing"
	"time"
)

// The number of read requests in flight follows what the server delivers.
// A step up is a trial: kept (and followed by the next) when reading got at
// least 5% faster, taken back otherwise, and then nothing is tried for a
// while. The level that worked is remembered for the next pass.
func TestReadStreamsTuneThemselves(t *testing.T) {
	now := time.Unix(1000, 0)
	var tn *raTune
	// window feeds one window: MB/s read, and how busy the requests were
	// (1.0 = all of them the whole time).
	window := func(mbPerS float64, busy float64) (bool, int64) {
		ahead := tn.get()
		tn.done(0, 0, now) // opens the window
		now = now.Add(raWindow)
		b := int64(mbPerS * 1e6 * raWindow.Seconds())
		took := time.Duration(busy * float64(raWindow) * float64(ahead+1))
		ch, a, _ := tn.done(b, took, now)
		return ch, a
	}

	tn = &raTune{key: "disk-a"}
	if tn.get() != raAheadMin {
		t.Fatalf("starts at %d, want %d", tn.get(), raAheadMin)
	}
	// Reading is the slow part: a first step is tried.
	if ch, a := window(36, 0.95); !ch || a != 5 {
		t.Fatalf("first saturated window: %v %d, want a trial at 5", ch, a)
	}
	// It paid off (54 against 36): kept, and the next step is tried.
	if ch, a := window(54, 0.95); !ch || a != 7 {
		t.Fatalf("the step paid off: %v %d, want 7", ch, a)
	}
	// That one bought nothing: back to 5.
	if ch, a := window(55, 0.95); !ch || a != 5 {
		t.Fatalf("the step bought nothing: %v %d, want back to 5", ch, a)
	}
	// Then it sits still, whatever the wobble (the first version of this
	// stepped up and down every few seconds on the lab).
	for i, r := range []float64{50, 58, 52, 60, 47, 55} {
		if ch, a := window(r, 0.95); ch || a != 5 {
			t.Fatalf("holding, window %d at %.0f MB/s: %v %d, want unchanged 5", i, r, ch, a)
		}
	}
	// After the pause another trial; it pays off twice in a row.
	if ch, a := window(54, 0.95); !ch || a != 7 {
		t.Fatalf("after the pause: %v %d, want a trial at 7", ch, a)
	}
	if ch, a := window(70, 0.95); !ch || a != 9 {
		t.Fatalf("paid off: %v %d, want 9", ch, a)
	}
	if ch, a := window(88, 0.95); !ch || a != 11 {
		t.Fatalf("paid off again: %v %d, want 11", ch, a)
	}
	// The copy asks for little (the destination or the network is the slow
	// side): the requests sit idle and nothing changes, trial or not.
	if ch, a := window(5, 0.2); ch || a != 11 {
		t.Fatalf("not saturated: %v %d, want unchanged 11", ch, a)
	}
	// The trial at 11 bought nothing: back to 9, which is remembered.
	if ch, a := window(89, 0.95); !ch || a != 9 {
		t.Fatalf("no gain at 11: %v %d, want back to 9", ch, a)
	}
	// The next pass of the same disk starts where this one ended up.
	next := &raTune{key: "disk-a"}
	if got := next.get(); got != 9 {
		t.Fatalf("the next pass starts at %d, want the remembered 9", got)
	}
	// Another disk starts at the bottom.
	if got := (&raTune{key: "disk-b"}).get(); got != raAheadMin {
		t.Fatalf("another disk starts at %d, want %d", got, raAheadMin)
	}
	// Reading collapses while holding (the server is busy with something
	// else): one step down.
	if ch, a := window(30, 0.95); !ch || a != 7 {
		t.Fatalf("much slower while holding: %v %d, want 7", ch, a)
	}
	// It never goes past the top.
	tn = &raTune{key: "disk-c"}
	rate := 10.0
	for i := 0; i < 20; i++ {
		rate *= 1.3
		window(rate, 1.0)
	}
	if tn.get() != raAheadMax {
		t.Fatalf("after many good steps: %d, want the maximum %d", tn.get(), raAheadMax)
	}
}
