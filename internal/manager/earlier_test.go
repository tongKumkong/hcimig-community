package manager

import (
	"testing"
	"time"
)

// F2: the order of a pass says when and how the pass before it ended
// unfinished, so that the reader can say what became of it.
func TestOrderSaysTheUnfinishedPassBefore(t *testing.T) {
	start := time.Date(2026, 12, 11, 7, 50, 0, 0, time.UTC)
	for _, c := range []struct {
		p   Pass
		how string
	}{
		{Pass{Start: start, Seconds: 222, Compared: 1 << 30, Stopped: true, Paused: true}, "paused"},
		{Pass{Start: start, Seconds: 222, Compared: 1 << 30, Stopped: true}, "stopped"},
		{Pass{Start: start, Seconds: 222, Compared: 1 << 30}, "broke off"},
		{Pass{Start: start, Seconds: 222, Compared: 1 << 30, OK: true}, ""},
		{Pass{Start: start, Seconds: 222, Stopped: true}, ""},
	} {
		e := earlierPass(&Job{Passes: []Pass{c.p}})
		switch {
		case c.how == "" && e != nil:
			t.Errorf("%+v: %+v", c.p, e)
		case c.how != "" && (e == nil || e.How != c.how || !e.At.Equal(start.Add(222*time.Second))):
			t.Errorf("%+v: %+v, want %s", c.p, e, c.how)
		}
	}
}
