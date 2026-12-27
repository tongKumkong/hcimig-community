package source

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// What Windows holds of its registry in memory is written to the disk right
// before the set of a final copy is made: after the writers prepared, and again
// before each new try.
func TestRegistryIsWrittenRightBeforeTheSet(t *testing.T) {
	ok := []VSSWriter{{Name: "SqlServerWriter", State: 5}}
	f := &fakeVSS{t: t, plans: []fakeSession{{doErr: errors.New("0x80042306")}, {before: ok, after: ok}, {}}}
	open := flushedBefore(f.opener, func() { f.calls = append(f.calls, "registry") })
	for i := 0; i < 3; i++ {
		tryShadowSet(open, []shadowVol{{name: "C", label: "C:"}}, i < 2, true, false, &stepTimes{})
	}
	n := 0
	for i, c := range f.calls {
		if strings.HasSuffix(c, ":do") {
			if n++; i == 0 || f.calls[i-1] != "registry" {
				t.Errorf("the set of call %d is made without the registry written before it: %v", i, f.calls)
			}
		}
	}
	if n != 3 {
		t.Errorf("%d sets made, want 3: %v", n, f.calls)
	}
	none := flushedBefore(func(bool) (vssSession, error) { return nil, errors.New("no service") }, func() { t.Error("written without a session") })
	if _, err := none(true); err == nil {
		t.Error("a session that did not open")
	}
}

func TestFlushHives(t *testing.T) {
	names := []string{`\REGISTRY\USER\.DEFAULT`, `\REGISTRY\A\{0a1b}`, `\Registry\Machine\Software`, `\REGISTRY\MACHINE\SAM`, `\REGISTRY\WC\Silo1user_sid`, `\REGISTRY\MACHINE\SYSTEM`, `\REGISTRY\USER\S-1-5-21-1-2-3-1001_Classes`}
	var mu sync.Mutex
	var order []string
	line, warn := flushHives(names, func(n string) error {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, n)
		return nil
	}, time.Minute, hivesBeforeSet)
	if warn || !strings.HasPrefix(line, "registry written to the disk before the shadow copies: 4 part(s) in ") {
		t.Errorf("all written: %v %q", warn, line)
	}
	// The local accounts are left alone: Windows writes them by itself at once,
	// and would want them opened for writing.
	if len(order) != 4 || strings.Contains(strings.Join(order, " "), "SAM") {
		t.Errorf("written: %v", order)
	}
	if got := hivesFirst(names); got[0] != `\REGISTRY\MACHINE\SYSTEM` || got[1] != `\Registry\Machine\Software` || len(got) != len(names) {
		t.Errorf("order: %v", got)
	}
	line, warn = flushHives(names, func(n string) error {
		if strings.HasSuffix(n, "SYSTEM") {
			return errors.New("Access is denied.")
		}
		return nil
	}, time.Minute, hivesBeforeSet)
	if !warn || !strings.Contains(line, "3 of 4 part(s) in ") || !strings.Contains(line, "not SYSTEM (Access is denied.): ") {
		t.Errorf("one refused: %v %q", warn, line)
	}
	// One that does not answer holds nobody: the rest is written, and the time
	// for all of them together is kept.
	stuck := make(chan struct{})
	defer close(stuck)
	t0 := time.Now()
	line, warn = flushHives(names, func(n string) error {
		if strings.HasSuffix(n, "SYSTEM") {
			<-stuck
		}
		return nil
	}, 100*time.Millisecond, hivesBeforeSet)
	if took := time.Since(t0); !warn || !strings.Contains(line, "3 of 4 part(s)") || !strings.Contains(line, "not SYSTEM (no answer in time)") || took > 5*time.Second {
		t.Errorf("one stuck: %v %q after %s", warn, line, took)
	}
	many := []string{}
	for i := 0; i < 400; i++ {
		many = append(many, `\REGISTRY\USER\S-1-5-21-`+strings.Repeat("9", i%7+1))
	}
	if line, warn = flushHives(many, func(string) error { return errors.New("no") }, time.Minute, hivesBeforeSet); !warn || len(line) > 500 {
		t.Errorf("many: %v, %d characters", warn, len(line))
	}
	if line, warn = flushHives(nil, nil, time.Minute, hivesBeforeEnd); !warn || !strings.Contains(line, "could not be written") {
		t.Errorf("none named: %v %q", warn, line)
	}
}
