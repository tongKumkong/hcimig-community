package spaceguard

import (
	"strings"
	"testing"
	"time"
)

const gib = int64(1) << 30

func TestFloor(t *testing.T) {
	for _, c := range []struct {
		cfg  Config
		cap  int64
		want int64
	}{
		{Config{}, 2000 * gib, 100 * gib},                      // 5 % of 2000 GiB
		{Config{}, 100 * gib, 10 * gib},                        // the fixed amount wins on a small store
		{Config{}, 20 * gib, 5 * gib},                          // never more than a quarter of a tiny store
		{Config{SharePct: 10}, 2000 * gib, 200 * gib},          // a person's share
		{Config{AmountGiB: 500}, 2000 * gib, 500 * gib},        // a person's amount
		{Config{AmountGiB: 335}, 931 * gib, 335 * gib},         // kept as set, also above a quarter (lab r139)
		{Config{AmountGiB: 50}, 40 * gib, 50 * gib},            // whatever the size of the store
		{Config{SharePct: 1, AmountGiB: 1}, 50 * gib, 1 * gib}, // the smallest floor
		{Config{SharePct: 99}, 100 * gib, 50 * gib},            // capped
		{Config{}, 0, 10 * gib},
	} {
		if got := c.cfg.Floor(c.cap); got != c.want {
			t.Errorf("Floor(%+v, %d GiB) = %d GiB, want %d", c.cfg, c.cap/gib, got/gib, c.want/gib)
		}
	}
	if r := (Config{}).Rule(); r != "5 % of it, at least 10 GiB" {
		t.Errorf("rule: %q", r)
	}
}

func TestCheckBefore(t *testing.T) {
	stores := []Store{{Name: "ds-big", Capacity: 2000 * gib, Free: 400 * gib}, {Name: "ds-full", Capacity: 1000 * gib, Free: 30 * gib}}
	e := CheckBefore(Config{}, "web01", stores)
	if e == nil || e.Store.Name != "ds-full" || e.When != Before || e.Floor != 50*gib {
		t.Fatalf("the full store must be refused: %+v", e)
	}
	msg := e.Error()
	for _, want := range []string{`datastore "ds-full"`, "30.0 GiB free of 1000.0 GiB", "keeps 50.0 GiB free", "5 % of it, at least 10 GiB", `No snapshot of "web01" was taken`, "tried again by itself"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the refusal must say %q:\n%s", want, msg)
		}
	}
	if !IsShort(msg) || IsStopped(msg) {
		t.Errorf("a refusal before the snapshot is short, not stopped: %s", msg)
	}
	// Enough room everywhere.
	if e := CheckBefore(Config{}, "web01", stores[:1]); e != nil {
		t.Fatalf("enough room: %v", e)
	}
	// What the VM is expected to write is part of the floor before the snapshot.
	e = CheckBefore(Config{Need: 350 * gib}, "web01", stores[:1])
	if e == nil || e.Floor != 450*gib || !strings.Contains(e.Error(), "plus 350.0 GiB this VM is expected to write") {
		t.Fatalf("expected growth belongs to the floor: %+v", e)
	}
	// A store the platform gave no numbers for is not judged.
	if e := CheckBefore(Config{}, "web01", []Store{{Name: "x"}}); e != nil {
		t.Fatalf("no numbers, no verdict: %v", e)
	}
	// The final copy of a cutover: other advice.
	e = CheckBefore(Config{}, "web01", stores)
	e.Final = true
	if m := e.Error(); !strings.Contains(m, "The cutover did not happen") || strings.Contains(m, "tried again by itself") {
		t.Errorf("a final copy is not retried by itself: %s", m)
	}
}

func TestGuardFloor(t *testing.T) {
	g := NewGuard(Config{}, "db01")
	t0 := time.Unix(1700000000, 0)
	s := Store{Name: "ds1", Capacity: 1000 * gib, Free: 80 * gib}
	if stop, next := g.Look(t0, []Store{s}, 0, 0); stop != nil || next != Interval {
		t.Fatalf("room: %v %s", stop, next)
	}
	s.Free = 49 * gib
	stop, _ := g.Look(t0.Add(2*time.Minute), []Store{s}, 0, 0)
	if stop == nil || stop.When != During || stop.Floor != 50*gib {
		t.Fatalf("under the floor ends the copy: %+v", stop)
	}
	msg := stop.Error()
	if !IsShort(msg) || !IsStopped(msg) || !strings.Contains(msg, "What was copied is kept") || !strings.Contains(msg, `snapshot of "db01" was held`) {
		t.Errorf("text: %s", msg)
	}
	if sum := g.Summary(); !strings.Contains(sum, "2 time(s)") || !strings.Contains(sum, `"ds1"`) {
		t.Errorf("summary: %s", sum)
	}
}

func TestGuardForecast(t *testing.T) {
	g := NewGuard(Config{}, "db01")
	t0 := time.Unix(1700000000, 0)
	look := func(after time.Duration, free int64, left time.Duration) (*LowError, time.Duration) {
		return g.Look(t0.Add(after), []Store{{Name: "ds1", Capacity: 1000 * gib, Free: free}}, left, 0)
	}
	if stop, _ := look(0, 70*gib, time.Hour); stop != nil {
		t.Fatal(stop)
	}
	// 4 GiB lost in 2 minutes: 16 GiB of room, 8 minutes to the floor, the
	// copy needs an hour: it ends now.
	stop, _ := look(2*time.Minute, 66*gib, time.Hour)
	if stop == nil || stop.When != Forecast {
		t.Fatalf("a store that reaches its floor before the copy ends: %+v", stop)
	}
	if stop.In < 7*time.Minute || stop.In > 9*time.Minute || stop.PerMin < 19*gib/10 || stop.PerMin > 21*gib/10 {
		t.Fatalf("forecast numbers: in %s, %d per min", stop.In, stop.PerMin)
	}
	msg := stop.Error()
	for _, want := range []string{"losing 2.0 GiB a minute", "in about 8 min", "needs about 60 min more", StoppedText} {
		if !strings.Contains(msg, want) {
			t.Errorf("forecast text lacks %q: %s", want, msg)
		}
	}

	// The same fall, but the copy ends in 3 minutes: it may finish.
	g = NewGuard(Config{}, "db01")
	look(0, 70*gib, 3*time.Minute)
	if stop, next := look(2*time.Minute, 66*gib, 3*time.Minute); stop != nil {
		t.Fatalf("a copy that ends before the floor goes on: %+v", stop)
	} else if next > 2*time.Minute || next < MinInterval {
		t.Fatalf("near the floor the next look comes sooner: %s", next)
	}

	// A slow fall far from the floor: no stop, the usual interval.
	g = NewGuard(Config{}, "db01")
	look(0, 500*gib, 0)
	if stop, next := look(2*time.Minute, 499*gib, 0); stop != nil || next != Interval {
		t.Fatalf("far from the floor: %v %s", stop, next)
	}

	// A store that gains space has no rate.
	g = NewGuard(Config{}, "db01")
	look(0, 60*gib, 0)
	if stop, _ := look(2*time.Minute, 61*gib, 0); stop != nil {
		t.Fatalf("gaining space: %v", stop)
	}

	// Two looks too close together say nothing about a rate.
	g = NewGuard(Config{}, "db01")
	look(0, 70*gib, 0)
	if stop, _ := look(10*time.Second, 60*gib, 0); stop != nil {
		t.Fatalf("too close for a rate: %v", stop)
	}
}

func TestGuardSlowPlatform(t *testing.T) {
	g := NewGuard(Config{}, "db01")
	_, next := g.Look(time.Unix(1700000000, 0), []Store{{Name: "ds1", Capacity: 1000 * gib, Free: 900 * gib}}, 0, 12*time.Second)
	if next != 4*time.Minute {
		t.Fatalf("a platform that needs 12 s to answer is asked every 4 min: %s", next)
	}
	_, next = g.Look(time.Unix(1700000300, 0), []Store{{Name: "ds1", Capacity: 1000 * gib, Free: 900 * gib}}, 0, 2*time.Minute)
	if next != MaxInterval {
		t.Fatalf("never rarer than the longest interval: %s", next)
	}
}

func TestNote(t *testing.T) {
	if n := Note(Config{}, Store{Name: "ds1", Capacity: 1000 * gib, Free: 500 * gib}); n != "" {
		t.Fatalf("room: %q", n)
	}
	n := Note(Config{}, Store{Name: "ds1", Capacity: 1000 * gib, Free: 20 * gib})
	if !strings.Contains(n, `datastore "ds1" has 20.0 GiB free of 1000.0 GiB`) || !strings.Contains(n, "50.0 GiB") {
		t.Fatalf("note: %q", n)
	}
	n = Note(Config{}, Store{Name: `C:\ClusterStorage\Volume1`, Kind: "volume", Capacity: 1000 * gib, Free: 20 * gib})
	if !strings.Contains(n, "volume ") || strings.Contains(n, "datastore") {
		t.Fatalf("a Hyper-V volume is called a volume: %q", n)
	}
}

// A platform that takes no writes before its store is full: the floor lies
// above that mark, before a copy and while its snapshot is held.
func TestFloorAboveReadOnly(t *testing.T) {
	const tib = int64(1) << 40
	st := Store{Name: "default", Kind: "storage container", Capacity: 100 * tib, ReadOnly: 5 * tib}
	for _, tc := range []struct {
		free  int64
		short bool
	}{{11 * tib, false}, {9 * tib, true}, {4 * tib, true}} {
		st.Free = tc.free
		low := CheckBefore(Config{}, "db01", []Store{st})
		if (low != nil) != tc.short {
			t.Fatalf("%d TiB free: %v", tc.free/tib, low)
		}
		if low != nil && (low.Floor != 10*tib || !strings.Contains(low.Error(), "above the 5.0 TiB at which it takes no writes any more")) {
			t.Fatalf("floor %d: %v", low.Floor, low)
		}
		if low, _ := NewGuard(Config{}, "db01").Look(time.Now(), []Store{st}, 0, 0); (low != nil) != tc.short {
			t.Fatalf("%d TiB free while a snapshot is held: %v", tc.free/tib, low)
		}
	}
}
