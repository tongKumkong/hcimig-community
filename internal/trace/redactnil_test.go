package trace

import (
	"testing"
	"time"
)

// The lab, release 144 (lane hyperv, 2026-12-11): a reader asked whether a
// powered-off source runs put its "running since", a *time.Time that was
// never set, into a trace line; the line's String call on the nil pointer
// ended the reader (exit status 2), at every look of a source that is off.
func TestNilPointerInAFieldDoesNotEndTheProgram(t *testing.T) {
	var since *time.Time
	var m map[string]string
	now := time.Date(2026, 12, 11, 12, 43, 18, 0, time.UTC)
	out := RedactFields(F{"since": since, "map": m, "set": &now, "state": "Off"})
	if out["since"] != nil {
		t.Fatalf("a nil *time.Time became %#v", out["since"])
	}
	if s, _ := out["set"].(string); s == "" {
		t.Fatalf("a set *time.Time is not written: %#v", out["set"])
	}
	if out["state"] != "Off" {
		t.Fatalf("state: %#v", out["state"])
	}
}
