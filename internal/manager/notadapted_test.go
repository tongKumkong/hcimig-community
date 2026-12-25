package manager

import (
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// A cutover whose adaptation could change nothing (the system is on an
// encrypted volume, or no system was recognized) ends with the copy
// complete, but the job says so: in a field the console and the report
// read, in the timeline and in the log.
func TestCutoverThatAdaptedNothingSaysSo(t *testing.T) {
	for log, want := range map[string]string{
		"[finalize] RESULT virtio=yes\n[finalize] finished: guest adapted, no warnings":                                   "",
		"[finalize] RESULT adapted=none\n[finalize] RESULT encrypted=bitlocker":                                           "bitlocker",
		"[finalize] RESULT adapted=none\n[finalize] RESULT encrypted=bitlocker,luks":                                      "bitlocker,luks",
		"[finalize] RESULT adapted=none\n[finalize] no Linux or Windows installation recognized":                          "unknown",
		"[finalize] the system is on an encrypted volume; data copied, nothing adapted\n[finalize] RESULT encrypted=luks": "luks", // an image older than the adapted line
		"[finalize] no Linux or Windows installation recognized on the destination disks; data copied, nothing adapted":   "unknown",
	} {
		if got := notAdapted(log); got != want {
			t.Errorf("notAdapted(%q) = %q, want %q", log, got, want)
		}
	}
	var got dest.BootOptions
	dest.Register("na-test", func(map[string]string) (dest.Driver, error) { return recDriver{&got}, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["n"] = &Destination{Name: "n", Driver: "na-test"}
	cut := func(id, log string) *Job {
		j := &Job{ID: id, Name: id, Destination: "n", State: "cutover", StartDest: true,
			VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id}, Passes: []Pass{{Final: true}}}
		m.Jobs[id] = j
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: log}, "")
		if j.State != "done" {
			t.Fatalf("%s: state %q (%s)", id, j.State, j.Detail)
		}
		return j
	}
	j := cut("enc", "[finalize] RESULT adapted=none\n[finalize] RESULT encrypted=bitlocker")
	if j.NotAdapted != "bitlocker" {
		t.Fatalf("field: %q", j.NotAdapted)
	}
	if l := strings.Join(j.Log, "\n"); !strings.Contains(l, "not adapted: the system is on an encrypted volume (BitLocker)") {
		t.Fatalf("log: %s", l)
	}
	if got.Virtio {
		t.Fatal("a system that was not adapted must stay on IDE")
	}
	// The report names it first among what is left to do.
	rs := m.reportData("enc")
	if len(rs) != 1 || rs[0].NotAdapted != "bitlocker" {
		t.Fatalf("report data: %+v", rs)
	}
	todo := rs[0].todo(reportWords["en"])
	if len(todo) == 0 || !strings.HasPrefix(todo[0], "Not adapted: the system is on an encrypted volume") {
		t.Fatalf("report to-do: %q", todo)
	}
	if j = cut("ok", "[finalize] RESULT virtio=yes"); j.NotAdapted != "" || strings.Contains(strings.Join(j.Log, "\n"), "not adapted: ") {
		t.Fatalf("an adapted system: %q %v", j.NotAdapted, j.Log)
	}
	// A repeated cutover that adapts the system clears the mark.
	j = cut("enc", "[finalize] RESULT virtio=yes")
	if j.NotAdapted != "" {
		t.Fatalf("after a second cutover: %q", j.NotAdapted)
	}
}
