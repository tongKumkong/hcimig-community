package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// What hcimig puts into a job's log and into its trail stands in the log
// once, whatever is written after it. Seen on the lab (2026-12-25): "this
// source was migrated before" stood twice in a new job's log, the second time
// after the pre-check's notes: what brings the trail's warnings into the log
// looked for it in the last five lines only. A copy that failed stood there
// in two wordings.
func TestAWarningIsInTheJobsLogOnce(t *testing.T) {
	var got dest.BootOptions
	dest.Register("notes-test", func(map[string]string) (dest.Driver, error) { return recDriver{&got}, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["n"] = &Destination{Name: "n", Driver: "notes-test"}
	final := func(j *Job) {
		j.State, j.Destination, j.StartDest = "cutover", "n", true
		j.VM, j.Spec, j.Passes = &dest.VM{ID: "1", Name: j.ID}, &dest.VMSpec{Name: j.ID}, []Pass{{Final: true}}
	}
	for i, c := range []struct {
		what, words string
		do          func(j *Job)
	}{
		{"a step's warning", "migrated before", func(j *Job) {
			j.logStep(trace.Warn, "job.create", "", "this source was migrated before: web01 was cut over", nil)
		}},
		{"a line with a warning", "unreadable ranges", func(j *Job) {
			j.logf("WARNING: %d unreadable ranges on the source were replaced by zeros", 3)
		}},
		{"a warning of the trail alone", "HCI task", func(j *Job) {
			m.jt(j).Event(trace.Warn, "api.hci", "HCI task \"create VM\": failed after 39s", nil)
		}},
		{"a copy that failed", "the disk is on fire", func(j *Job) {
			j.State, j.Passes = "running", []Pass{{}}
			m.passDone(j, nil, "the disk is on fire")
		}},
		{"a copy that waits for its source", "trying again at", func(j *Job) {
			j.State, j.Passes = "running", []Pass{{}}
			m.passDone(j, nil, transfer.HeldText)
		}},
		{"a removal without an answer", "stopped reporting before it confirmed", func(j *Job) {
			n := &Node{ID: "gone-" + j.ID, Kind: "agent", Name: "gone", Removal: &Removal{State: "removing", Job: j.ID, At: time.Now().Add(-24 * time.Hour)}}
			m.Nodes[n.ID] = n
			m.checkRemovals()
		}},
		{"a role of the machine", "Exchange", func(j *Job) {
			m.setRoles(j, []inventory.Role{{Kind: inventory.RoleExchange, Evidence: "service MSExchangeIS", Stop: []string{"MSExchangeIS"}}}, "copied-disks", time.Now(), false, nil)
		}},
		{"a system that could not be adapted", notAdaptedText("bitlocker"), func(j *Job) {
			final(j)
			m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT adapted=none\n[finalize] RESULT encrypted=bitlocker"}, "")
		}},
	} {
		j := &Job{ID: fmt.Sprintf("jn%d", i), Name: "web01"}
		m.Jobs[j.ID] = j
		m.track(j)
		c.do(j)
		for n := 1; n <= 6; n++ {
			j.addLog(fmt.Sprintf("preflight: note %d", n))
		}
		m.applyJobNotes()
		n := 0
		for _, l := range j.Log {
			if strings.Contains(l, c.words) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s: %d lines of the log say it, want one:\n%s", c.what, n, strings.Join(j.Log, "\n"))
		}
	}
}
