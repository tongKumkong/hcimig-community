package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// A refusal of the manager names times by its own clock ("until 21:07 UTC"),
// and answers carry RFC 3339 values: ctl prints both by this computer's
// clock, like every other time it shows. A person in Bangkok read a refusal
// and the end of an install command seven hours off.
func TestCtlPrintsTimesOfThisComputer(t *testing.T) {
	if _, here := inZone(t, 7); !here {
		return
	}
	old := time.Local
	defer func() { time.Local = old }()
	time.Local = time.FixedZone("ICT", 7*3600)
	c := &ctl{}
	err := c.httpError("POST", "/api/jobs/j1/cutover", 409, []byte(`{"error":"not now: the copy ends at about 03:15 UTC"}`))
	if s := err.Error(); !strings.Contains(s, "10:15") || strings.Contains(s, "03:15") {
		t.Errorf("a refusal: %q", s)
	}
	for v, want := range map[interface{}]string{"2026-12-25T21:07:09.5Z": "2026-12-26 04:07", "off": "off", nil: "-"} {
		if got := localWhen(v); got != want {
			t.Errorf("localWhen(%v) = %q, want %q", v, got, want)
		}
	}
	if s := groupCutLine(map[string]interface{}{"cutover_plan": "2026-12-25T15:00:00Z"}); s != "planned for 2026-12-25 22:00" {
		t.Errorf("a planned group: %q", s)
	}
}

// A name that is not there is answered with some that are, not with every
// machine of the site.
func TestFirstNames(t *testing.T) {
	var l []string
	for i := 1; i <= 300; i++ {
		l = append(l, fmt.Sprintf("vm%03d", i))
	}
	if s := firstNames(l); !strings.HasPrefix(s, "vm001, vm002, ") || !strings.HasSuffix(s, "vm012 and 288 more") {
		t.Errorf("%s", s)
	}
	if a, b := firstNames(nil), firstNames([]string{"web02", "web01"}); a != "none" || b != "web01, web02" {
		t.Errorf("%q, %q", a, b)
	}
}

// An order for the new VM that has to wait is no "started": ctl says that the VM comes, and what
// it waits for.
func TestAnOrderedVMThatIsNotThereYet(t *testing.T) {
	if _, here := inZone(t, 7); !here {
		return
	}
	old := time.Local
	defer func() { time.Local = old }()
	time.Local = time.FixedZone("ICT", 7*3600)
	if s := vmOrdered(map[string]interface{}{"ok": true, "creating": true}); s != "the new VM is being created" {
		t.Errorf("%q", s)
	}
	s := vmOrdered(map[string]interface{}{"creating": true, "detail": "waits until HCI has finished the new VM it was asked for at 03:15 UTC (id 4711, its task is at 40 %)"})
	if !strings.HasPrefix(s, "the new VM is ordered and not there yet: waits until HCI has finished ") || !strings.Contains(s, "10:15") || strings.Contains(s, "03:15") {
		t.Errorf("%q", s)
	}
}
