package main

import (
	"io"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// endsAlike: msg ends in want, with a speed that is at most one hundredth lower. On a busy machine some
// milliseconds go by between two lines of the test, beside the five seconds that it lets go by.
func endsAlike(msg, want string) bool {
	speed := regexp.MustCompile(`([0-9.]+) KiB/s`)
	w := speed.FindStringSubmatchIndex(want)
	if w == nil {
		return strings.HasSuffix(msg, want)
	}
	all := speed.FindAllStringSubmatchIndex(msg, -1)
	if len(all) == 0 {
		return false
	}
	g := all[len(all)-1]
	is, err1 := strconv.ParseFloat(msg[g[2]:g[3]], 64)
	should, err2 := strconv.ParseFloat(want[w[2]:w[3]], 64)
	return err1 == nil && err2 == nil && is <= should && is >= should*0.99 &&
		strings.HasSuffix(msg[:g[2]], want[:w[2]]) && msg[g[3]:] == want[w[3]:]
}

// A copy that crawls: a block of 1 MiB takes ten seconds, and there is a line every five.
// None of them says 0, and a speed is that of all the time since there was something new.
func TestTheProgressOfASlowCopyIsNotSaidToBe0(t *testing.T) {
	var last *trace.Event
	pl := &progressLog{lt: trace.New(trace.Options{Node: "files01", Role: "source", Stderr: io.Discard, Sink: func(e *trace.Event) { last = e }})}
	for i, c := range []struct {
		phase string
		mib   int64
		want  string // at the end of the line; "": no speed is known yet
		perS  int64  // the field; 0: there is none
	}{
		{"syncing", 3, "", 0},
		{"syncing", 3, "  nothing more compared for 5s", 0},
		{"syncing", 4, "  102.4 KiB/s over the last 10s", 104857},
		{"syncing", 4, "  nothing more compared for 5s", 0},
		{"syncing", 4, "  nothing more compared for 10s", 0},
		{"syncing", 7, "  204.8 KiB/s over the last 15s", 209715},
		{"syncing", 9, "  409.6 KiB/s now", 419430},
		{"syncing", 1, "", 0}, // it began again
		{"syncing", 2, "  204.8 KiB/s now", 209715},
		{"done", 6, "  614.4 KiB/s on average", 629145},
	} {
		last = nil
		pl.line(transfer.Progress{Phase: c.phase, Disks: 1, TotalDone: c.mib << 20, TotalSize: 100 << 20})
		if last == nil {
			t.Fatalf("line %d is missing", i+1)
		}
		if c.want == "" && !strings.HasSuffix(last.Msg, "on the wire)") || !endsAlike(last.Msg, c.want) {
			t.Errorf("line %d: %q, want %q at its end", i+1, last.Msg, c.want)
		}
		n, has := last.F["bytes_per_s"].(int64)
		if has != (c.perS > 0) || n < c.perS*99/100 || n > c.perS {
			t.Errorf("line %d: %v bytes a second, want %d", i+1, last.F["bytes_per_s"], c.perS)
		}
		for _, at := range []*time.Time{&pl.first, &pl.last, &pl.info, &pl.more} { // five seconds go by
			*at = at.Add(-5 * time.Second)
		}
	}
}
