package manager

import (
	"testing"
	"time"

	"hcimig/internal/compat"
)

// A check that ended "cannot be used" only because the server did not answer
// in time is repeated by itself, a few times with growing pauses, so that a
// link that was down for a while (the lab's power loss) does not leave a red
// state that only a person can clear. A check that failed for what the
// server said (wrong password, missing privilege) is not repeated.
func TestCheckWithoutAnAnswerIsRepeatedByItself(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	c := &Connection{Name: "vc", Kind: "vsphere"}
	silent := &compat.Report{Verdict: compat.Blocked, Checks: []compat.Check{{ID: "api", Status: compat.Fail, Detail: "no answer within 45s"}}}
	said := &compat.Report{Verdict: compat.Blocked, Checks: []compat.Check{{ID: "login", Status: compat.Fail, Detail: "the password was refused"}}}
	good := &compat.Report{Verdict: compat.Ready, Checks: []compat.Check{{ID: "api", Status: compat.OK}}}
	if noAnswer(said) || noAnswer(good) || noAnswer(nil) || !noAnswer(silent) {
		t.Fatal("only a blocked check without an answer counts")
	}
	for i, want := range recheckAfter {
		before := time.Now()
		m.planRecheck(c, silent)
		if c.recheckAt == nil || c.recheckAt.Sub(before) < want-time.Second || c.recheckAt.Sub(before) > want+time.Second {
			t.Fatalf("repeat %d: planned at %v, want in %s", i+1, c.recheckAt, want)
		}
	}
	m.planRecheck(c, silent)
	if c.recheckAt != nil {
		t.Fatalf("after %d repeats a person decides, but another was planned", len(recheckAfter))
	}
	// An answer, good or bad, ends it and starts the count over.
	c.rechecks = 2
	m.planRecheck(c, said)
	if c.recheckAt != nil || c.rechecks != 0 {
		t.Fatalf("a check the server answered was planned again: %+v", c)
	}
	m.planRecheck(c, silent)
	m.planRecheck(c, good)
	if c.recheckAt != nil || c.rechecks != 0 {
		t.Fatalf("a good check left a repeat planned: %+v", c)
	}
	// The tick starts what is due and not what is not.
	m.Conns["vc"] = c
	later := time.Now().Add(time.Hour)
	c.recheckAt = &later
	m.recheckTick()
	if c.recheckAt == nil {
		t.Fatal("a repeat that is not due was started")
	}
}
