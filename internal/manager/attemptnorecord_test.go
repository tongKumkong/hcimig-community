package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// R1, the lab, release 144 (hcimig-t-linux-21): a group's final copy
// (adapted) was given up, and a single cutover three seconds later went
// straight to the final copy, which compared 24 GiB with the Linux
// source's writes paused for 1 min 46 s ("no earlier good copy onto this
// new VM is on record"). A final copy leaves the new VM no record: the
// cutover now compares everything first, with the source running, for an
// agent source as for one read through its platform, and the forecast
// says so before.
func TestCutoverAfterAttemptComparesFirst(t *testing.T) {
	for _, plat := range []string{"linux", "windows", "vmware"} {
		attemptComparesFirst(t, plat)
	}
	// A source whose record is switched off compares everything in every
	// copy: no compare first, it would only read it twice.
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("off", "esx01")
	j.State = "failed"
	j.Params = map[string]string{"change_record": "off"}
	j.Passes = []Pass{{Start: time.Now().Add(-time.Hour), Seconds: 900, OK: true}, {OK: true, Final: true, GivenUp: true}}
	if need, _ := m.compareFirst(j); need {
		t.Fatal("record off: no compare first")
	}
}

func attemptComparesFirst(t *testing.T, plat string) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("a-"+plat, "esx01")
	if plat != "vmware" {
		m.Nodes[j.SourceNode].Machine = &inventory.Machine{Platform: plat, Hostname: j.ID}
	}
	j.State = "failed"
	now := time.Now()
	j.Passes = []Pass{
		{Start: now.Add(-3 * time.Hour), Seconds: 900, OK: true, Compared: 24 << 30},
		{Start: now.Add(-time.Hour), Seconds: 40, OK: true, NotRead: 23 << 30, Written: 1 << 30},
		{Start: now.Add(-2 * time.Minute), Seconds: 100, Final: true},
	}
	// The final copy ended well with the record of the last good copy on
	// the new VM: it leaves none.
	j.Memo = &transfer.PassMemo{Seal: "s", BlockSize: 1 << 20, Tokens: []string{"t"}, Sizes: []int64{24 << 30}, Changes: []string{"c"}}
	j.final, j.State = true, "cutover"
	m.passDone(j, &transfer.SendResult{FinalizeOK: true}, "the destination disk is full")
	if j.Memo == nil || j.FinalLeftNoRecord {
		t.Fatalf("%s: a final copy that failed keeps the record: %v %v", plat, j.Memo, j.FinalLeftNoRecord)
	}
	j.Passes[2].OK = true
	j.final, j.State = true, "cutover"
	m.passDone(j, &transfer.SendResult{FinalizeOK: true}, "")
	j.final, j.State = false, "failed" // given up with its group
	j.Passes[2].GivenUp = true
	if j.Memo != nil || !j.FinalLeftNoRecord {
		t.Fatalf("%s: after the final copy: memo %v flag %v", plat, j.Memo, j.FinalLeftNoRecord)
	}
	f := m.forecastFor(j)
	if f == nil || !f.CompareFirst || !strings.Contains(f.Why, attemptNoRecordWords+": hcimig compares the whole disk first") {
		t.Fatalf("%s: forecast %+v", plat, f)
	}
	if c := m.cutoverCheckOf(j); len(c.Steps) != 2 || c.Steps[0] != "compare" {
		t.Fatalf("%s: steps %v", plat, c.Steps)
	}
	if err := m.startCutover(j); err != nil {
		t.Fatalf("%s: %v", plat, err)
	}
	last := j.Passes[len(j.Passes)-1]
	if last.Final || !j.ThenCutover || !strings.Contains(logOf(j), attemptNoRecordWords+": hcimig compares the whole disk first") {
		t.Fatalf("%s: final %v then %v log %v", plat, last.Final, j.ThenCutover, j.Log)
	}
}
