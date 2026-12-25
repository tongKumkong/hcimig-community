package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// The lab, release 148: a held cutover was given up while its source, shut
// down for it, had been started by hand. The record said "is started again
// by its reader" and the machine's line "was told ... (the record says
// whether it did)", although the reader answered two seconds later that
// the source was running already and nothing was started. The answer now
// reaches the record and the line, for each way a cutover that did not
// happen puts its source back.
func TestGivenUpSourceTakesTheReadersAnswer(t *testing.T) {
	answer := func(m *Manager, j *Job, ph string, f trace.F, err string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		e := &trace.Event{Step: "power.source-on", Role: "source", Ph: ph, T: time.Now(), Pass: j.PassNo, F: f, Err: err}
		if !m.backSourceEvent(j, e) {
			t.Fatalf("%s: the answer was not taken", j.ID)
		}
		// Said once: a second answer changes nothing.
		if m.backSourceEvent(j, e) {
			t.Fatalf("%s: taken twice", j.ID)
		}
	}
	look := func(m *Manager, j *Job) (string, string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		return j.Detail, strings.Join(j.Log, "\n")
	}
	cases := []struct {
		name, after string
		set         func(j *Job)
		ph          string
		f           trace.F
		err         string
		want        string
	}{
		{"running", "shutdown", func(j *Job) { j.SrcOffFirst, j.SrcOffFinal = true, "off" }, trace.PhOK, trace.F{"was_running": true}, "",
			"The source VM was running already, not started by hcimig: nothing was started"},
		// Nothing had said that it was off: nobody started it, as far as anyone knows.
		{"never off", "shutdown", nil, trace.PhOK, trace.F{"was_running": true}, "", "The source VM runs: there was nothing to start"},
		{"started", "shutdown", nil, trace.PhOK, nil, "", "The source VM was started again at "},
		{"failed", "shutdown", nil, trace.PhFail, nil, "no such VM", stillOff + ": it could not be started again (no such VM). Start it on its own platform"},
		{"connected", "disconnect", func(j *Job) {
			j.SrcNetOffFirst, j.SrcOffFinal, j.SrcNetCards = true, "net-off", []NetCard{{ID: "4000", Name: "Network adapter 1"}}
		}, trace.PhOK, trace.F{"already_connected": true}, "", "The source's network cards were connected already, not by hcimig: nothing was changed"},
	}
	for _, k := range cases {
		c := newGiveUpCase(t)
		m := c.m
		j, _, _ := c.held(k.name, k.after, k.set)
		j = c.stop(k.name)
		d, log := look(m, j)
		if !strings.Contains(log, "asked to") || strings.Contains(log, "is started again through its platform.") || !strings.Contains(d, goBackAsked) {
			t.Fatalf("%s: before the answer: %q\n%s", k.name, d, log)
		}
		answer(m, j, k.ph, k.f, k.err)
		d, log = look(m, j)
		if !strings.Contains(d, k.want) || strings.Contains(d, "through its platform"+goBackAsked) || !strings.Contains(log, "the cutover was given up: "+k.want) {
			t.Fatalf("%s: after the answer: %q\n%s", k.name, d, log)
		}
	}

	// A cutover that did not happen after its source was shut down before
	// the final copy (put back on the manager's tick).
	c := newGiveUpCase(t)
	m := c.m
	m.mu.Lock()
	src := &Node{ID: "src-a", Name: "a", Kind: "agent", LastSeen: time.Now(), wake: make(chan struct{}, 1), VMRef: "vm-a", Machine: &inventory.Machine{Platform: "vmware"}}
	m.Nodes[src.ID] = src
	j := &Job{ID: "a", Name: "a", Destination: "g", State: "failed", FailedStep: "address.look", StartDest: true, KeepAgent: true, SourceAfter: "shutdown", SourceNode: src.ID, PassNo: 1,
		VM: &dest.VM{ID: "1", Name: "a"}, Passes: []Pass{{Final: true, OK: true}}}
	m.Jobs["a"] = j
	m.cutoverBegins(j)
	j.SrcOffFirst, j.SrcOffFinal = true, "off"
	j.Detail = "the cutover was stopped before anything was switched: " + srcUntouched(j, "the source keeps running") + ". What was copied is kept"
	m.srcBackOnTick()
	m.mu.Unlock()
	answer(m, j, trace.PhOK, trace.F{"was_running": true}, "")
	d, log := look(m, j)
	if !strings.Contains(d, "anything was switched: the source VM was running already, not started by hcimig: nothing was started") || strings.Contains(d, "the log says whether") ||
		!strings.Contains(log, "the cutover did not happen: The source VM was running already") {
		t.Fatalf("did not happen: %q\n%s", d, log)
	}
}
