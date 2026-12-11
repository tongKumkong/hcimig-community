package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// F8, the lab, release 145: a cutover held by its before-start hook, with
// the source shut down before its final copy, was released; the look at
// the release said off, but no line said so, and the report took "the
// source did not change after the final copy" as checked from the line
// written before the hold. Now the release writes the look's line, and
// the report goes by a look made after the hold.
func TestHookHoldReleaseSaysTheLook(t *testing.T) {
	c := newGiveUpCase(t)
	m := c.m
	j, src, _ := c.held("rel", "shutdown", func(j *Job) { j.SrcOffFirst, j.SrcOffFinal = true, "off" })
	m.mu.Lock()
	src.Knows = []string{KnowsSourceLook}
	j.logStep(trace.Warn, "hook.before-start", trace.PhFail, "the cutover hook before the new VM is started did not agree (HTTP 503)", nil)
	m.mu.Unlock()
	stop := fakeLookReader(m, src, func() *SourceLook { return &SourceLook{On: false, State: "poweredOff"} })
	defer stop()
	time.Sleep(20 * time.Millisecond) // the release's look is later than the hold's line
	if err := m.Action("rel", "boot", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	state, l := j.State, strings.Join(j.Log, "\n")
	m.mu.Unlock()
	if state != "done" || !strings.Contains(l, "the source is off: its platform said so at") {
		t.Fatalf("released: %q\n%s", state, l)
	}
	m.Flush()
	m.mu.Lock()
	r := m.reportData("rel")[0]
	m.mu.Unlock()
	m.reportTrails([]*reportMachine{r})
	if row := sourceRow(r); row.K != rsOK || row.Ev != reportWords["en"]["p.src.off"] {
		t.Fatalf("source row after a release that looked: %+v", row)
	}

	// No look after the hold on record (a record of a release from before,
	// or a look that could not be made): not said as checked.
	var kept []reportStep
	for _, s := range r.Steps {
		if s.Step == "power.source-off" && s.Released {
			continue
		}
		kept = append(kept, s)
	}
	r.Steps = kept
	if row := sourceRow(r); row.K == rsOK || row.Ev != reportWords["en"]["p.src.offheld"] {
		t.Fatalf("source row without a look after the hold: %+v", row)
	}
}

func sourceRow(r *reportMachine) reportRow {
	for _, g := range (reportCtx{w: reportWords["en"], z: time.UTC}).checks(r) {
		for _, row := range g.Rows {
			if row.Key == "source" {
				return row
			}
		}
	}
	return reportRow{}
}
