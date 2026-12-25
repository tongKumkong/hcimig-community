package source

import (
	"errors"
	"testing"
	"time"
)

// slowDisk answers one read after takes; every look at the clock costs a
// microsecond, and the way back out of a call that waited costs back.
type slowDisk struct {
	now, takes, back time.Duration
	begun, end       time.Duration
	looks, waited    int
	fails            error
}

func (d *slowDisk) clock() time.Duration { d.now += time.Microsecond; return d.now }
func (d *slowDisk) begin() error {
	d.begun, d.end = d.now, d.now+d.takes
	return nil
}
func (d *slowDisk) finished() bool { d.looks++; return d.now >= d.end }
func (d *slowDisk) result() error {
	if d.now < d.end {
		d.waited++
		d.now = d.end
	}
	d.now += d.back
	return d.fails
}

// The copy's workers have every CPU of the program: whoever comes back from a
// call waits 5 ms for one. The disk took less than one.
func TestASmallReadIsTimedWithoutTheWaitForACPU(t *testing.T) {
	for _, takes := range []time.Duration{40 * time.Microsecond, 700 * time.Microsecond, 7 * time.Millisecond} {
		d := &slowDisk{now: time.Hour, takes: takes, back: 5 * time.Millisecond}
		took, err := timeRead(d.clock, d.begin, d.finished, d.result)
		if err != nil || took < takes || took > takes+10*time.Microsecond {
			t.Errorf("a read of %v is said to have taken %v, %v", takes, took, err)
		}
		if d.waited != 0 {
			t.Errorf("a read of %v: the thread let go of its CPU", takes)
		}
	}
}

// A disk with a long queue: the thread does not keep its CPU busy meanwhile.
func TestALongReadIsWaitedFor(t *testing.T) {
	d := &slowDisk{now: time.Hour, takes: 40 * time.Millisecond, back: time.Millisecond}
	took, err := timeRead(d.clock, d.begin, d.finished, d.result)
	if err != nil || took < d.takes || took > d.takes+2*time.Millisecond {
		t.Errorf("a read of %v is said to have taken %v, %v", d.takes, took, err)
	}
	if most := int(lookFor/time.Microsecond) + 1; d.waited != 1 || d.looks > most {
		t.Errorf("waited %d times after %d looks (at most %d)", d.waited, d.looks, most)
	}
}

func TestASmallReadThatFails(t *testing.T) {
	no := errors.New("not ready")
	d := &slowDisk{fails: no, takes: time.Millisecond}
	if _, err := timeRead(d.clock, d.begin, d.finished, d.result); err != no {
		t.Errorf("a read that failed in the end: %v", err)
	}
	d = &slowDisk{}
	if _, err := timeRead(d.clock, func() error { return no }, d.finished, d.result); err != no || d.looks+d.waited != 0 {
		t.Errorf("a read that did not begin: %v, %d looks, %d waits", err, d.looks, d.waited)
	}
}

func TestTicksOfACounterAsTime(t *testing.T) {
	const year = 365 * 24 * 3600
	for _, c := range []struct {
		ticks, perSecond int64
		want             time.Duration
	}{
		{0, 10_000_000, 0},
		{12_345, 10_000_000, 1_234_500 * time.Nanosecond},
		{3 * year * 10_000_000, 10_000_000, 3 * year * time.Second},
		{year*2_800_000_000 + 1_400_000_000, 2_800_000_000, year*time.Second + 500*time.Millisecond}, // a counter that is the CPU's own
	} {
		if got := ticksTime(c.ticks, c.perSecond); got != c.want {
			t.Errorf("%d ticks at %d a second: %v, want %v", c.ticks, c.perSecond, got, c.want)
		}
	}
}
