package main

import (
	"strings"
	"testing"
)

// R4a, the lab, release 144: a copy the manager paused ended "pass stopped
// by the operator" on the source. A pause says so; a person's stop as
// before.
func TestStopEndLineSaysPause(t *testing.T) {
	p := newPassCtl("j", 1)
	p.abortWhy(true)
	if l := stopEndLine(p); !strings.Contains(l, "paused by the manager") || strings.Contains(l, "operator") {
		t.Fatalf("a pause: %q", l)
	}
	s := newPassCtl("j", 2)
	s.abortWhy(false)
	if l := stopEndLine(s); l != "pass stopped by the operator; the source was released" {
		t.Fatalf("a stop: %q", l)
	}
}
