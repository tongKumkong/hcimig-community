package manager

import (
	"strings"
	"testing"
	"time"
)

// Q7, the lab, release 144: with the compare first (the new VM had lost
// its record), the forecast said "the cutover itself then takes about" the
// compare's time + 60 s, while the record promised a short final copy:
// after the compare, the final copy reads only what the source's tracking
// names. Its time is that of a short copy.
func TestForecastAfterCompareFirstIsTheShortCopy(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("g11", "esx01")
	j.State = "synced"
	now := time.Now()
	j.Passes = []Pass{
		{Start: now.Add(-3 * time.Hour), Seconds: 900, OK: true, Compared: 60 << 30},                 // first copy
		{Start: now.Add(-2 * time.Hour), Seconds: 50, OK: true, NotRead: 59 << 30, Written: 1 << 30}, // a short one
		{Start: now.Add(-time.Hour), Seconds: 845, OK: true, Compared: 60 << 30},                     // compared everything
	}
	j.RecordLost = &RecordLost{At: now.Add(-30 * time.Minute), Reimage: true}
	f := m.forecastFor(j)
	if f == nil || !f.CompareFirst {
		t.Fatalf("forecast: %+v", f)
	}
	if f.Seconds != 110 || !strings.Contains(f.Why, "the cutover itself then takes about 2 min: its final copy reads only what is written during the compare") {
		t.Fatalf("the cutover after the compare: %.0f s, %q", f.Seconds, f.Why)
	}
	// A source whose tracking is switched off: the final copy compares
	// everything, and the forecast says the compare's time.
	j.Params = map[string]string{"change_record": "off"}
	if f := m.forecastFor(j); f != nil && f.CompareFirst && f.Seconds == 110 {
		t.Fatalf("without tracking the final copy is not short: %+v", f)
	}
}
