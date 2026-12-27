package source

import (
	"testing"
	"time"
)

func TestRestartWait(t *testing.T) {
	start := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	at := func(d time.Duration) time.Time { return start.Add(d) }
	for _, c := range []struct {
		name  string
		marks []time.Time
		start time.Time
		want  time.Time // zero: it waits for none
	}{
		{"no mark", nil, start, time.Time{}},
		{"one, made after the last start", []time.Time{at(50 * time.Hour)}, start, at(50 * time.Hour)},
		{"two: the earlier one", []time.Time{at(90 * time.Hour), at(50 * time.Hour)}, start, at(50 * time.Hour)},
		{"left from before the last start: that restart has been", []time.Time{at(-time.Hour)}, start, time.Time{}},
		{"an old one beside a new one", []time.Time{at(-time.Hour), at(50 * time.Hour)}, start, at(50 * time.Hour)},
		{"the time of the last start is not known", []time.Time{at(-time.Hour)}, time.Time{}, at(-time.Hour)},
	} {
		got := restartWait(c.marks, c.start)
		if c.want.IsZero() != (got == nil) || got != nil && !got.Equal(c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// In the source's inventory it is a time in UTC, whole seconds: the agent
	// sends its inventory again whenever its text differs.
	bkk := time.FixedZone("", 7*3600)
	if got := restartWait([]time.Time{at(50*time.Hour + 123456789).In(bkk)}, start); got == nil || got.Format(time.RFC3339Nano) != "2026-12-03T05:00:00Z" {
		t.Errorf("the time as it is sent: %v", got)
	}
}
