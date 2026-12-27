package manager

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// toolsDriver is recDriver plus the platform's answer about its tools.
type toolsDriver struct {
	recDriver
	answer func() (bool, error)
}

func (d toolsDriver) ToolsRunning(*dest.VM) (bool, error) { return d.answer() }

// After a cutover that scheduled the tools, the job says what the platform
// answers: not reported yet, then installed (seen at). No deadline turns
// the wait into a failure (J): after the waiting time the job says once
// what to look at and keeps waiting. Nothing is asked when the tools were
// not scheduled or the VM was not started; a platform with no such call
// says "not known".
func TestToolsWatchAfterCutover(t *testing.T) {
	var got dest.BootOptions
	running, askErr := false, error(nil)
	var ans sync.Mutex // the manager asks without its lock
	dest.Register("tools-test", func(map[string]string) (dest.Driver, error) {
		return toolsDriver{recDriver{&got}, func() (bool, error) { ans.Lock(); defer ans.Unlock(); return running, askErr }}, nil
	})
	dest.Register("tools-test-plain", func(map[string]string) (dest.Driver, error) { return recDriver{&got}, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["t"] = &Destination{Name: "t", Driver: "tools-test"}
	m.Dests["p"] = &Destination{Name: "p", Driver: "tools-test-plain"}
	cut := func(id, destName, log string, start bool) *Job {
		j := &Job{ID: id, Name: id, Destination: destName, State: "cutover", StartDest: start,
			VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id}, Passes: []Pass{{Final: true}}}
		m.Jobs[id] = j
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: log}, "")
		if j.State != "done" {
			t.Fatalf("%s: state %q (%s)", id, j.State, j.Detail)
		}
		return j
	}
	const scheduled = "[finalize] RESULT virtio=yes\n[finalize] RESULT tools=scheduled"
	if j := cut("none", "t", "[finalize] RESULT virtio=yes", true); j.Tools != "" {
		t.Fatalf("tools not scheduled: %q", j.Tools)
	}
	if j := cut("off", "t", scheduled, false); j.Tools != "" {
		t.Fatalf("VM not started: %q", j.Tools)
	}
	if j := cut("plain", "p", scheduled, true); j.Tools != "not-known" || !strings.Contains(j.Detail, "Open the VM's console") {
		t.Fatalf("a platform that cannot be asked: %q", j.Tools)
	}
	// An image from before the RESULT line says it in a sentence.
	if j := cut("old", "t", "[finalize] guest tools: the platform's tools will be installed by themselves at the first start of this system", true); j.Tools != "waiting" {
		t.Fatalf("older image: %q", j.Tools)
	}
	delete(m.Jobs, "old")

	j := cut("ok", "t", scheduled, true)
	if j.Tools != "waiting" || j.ToolsSince == nil || !strings.Contains(j.Detail, "guest tools: not reported yet") {
		t.Fatalf("after cutover: %q %q", j.Tools, j.Detail)
	}
	m.toolsAnswer(j, false, nil)
	m.toolsAnswer(j, false, errors.New("HCI is busy"))
	if j.Tools != "waiting" {
		t.Fatalf("still within the waiting time: %q", j.Tools)
	}
	m.toolsAnswer(j, true, nil)
	if j.Tools != "running" || j.ToolsSeen == nil || !strings.Contains(j.Detail, "; guest tools: installed, seen at ") || strings.Contains(j.Detail, "not reported") || !regexp.MustCompile(`seen at \d{4}-\d\d-\d\d \d\d:\d\d UTC`).MatchString(j.Detail) ||
		!strings.Contains(strings.Join(j.Log, "\n"), "the new VM started its system") {
		t.Fatalf("answered: %q %q", j.Tools, j.Detail)
	}
	m.toolsAnswer(j, false, nil) // a later answer changes nothing
	if j.Tools != "running" {
		t.Fatalf("after the answer: %q", j.Tools)
	}

	late := time.Now().Add(-toolsWait - time.Minute)
	j = cut("slow", "t", scheduled, true)
	j.ToolsSince = &late
	m.toolsAnswer(j, false, nil)
	m.toolsAnswer(j, false, errors.New("sign-in lost"))
	if j.Tools != "waiting" || !strings.Contains(j.Detail, "not reported yet, and no report from the new VM either. Open the VM's console") ||
		strings.Count(strings.Join(j.Log, "\n"), "Open the VM's console") != 1 {
		t.Fatalf("a slow system: %q %q %v", j.Tools, j.Detail, j.Log)
	}
	m.toolsAnswer(j, true, nil) // days later: it flips
	if j.Tools != "running" {
		t.Fatalf("late answer: %q", j.Tools)
	}
	j = cut("gone", "t", scheduled, true)
	m.toolsAnswer(j, false, errors.New("VM 1 not found"))
	if j.Tools != "vm-gone" {
		t.Fatalf("deleted VM: %q", j.Tools)
	}
	// As the HCI driver says it (HCI: "VM (<id>) does not exist."), with
	// the reason in the machine's record.
	j = cut("binned", "t", scheduled, true)
	m.toolsAnswer(j, false, fmt.Errorf("%w (HCI: VM (7) does not exist.; it was deleted there or is in HCI's Recycle Bin)", dest.ErrVMGone))
	if j.Tools != "vm-gone" || !strings.Contains(j.Detail, "the new VM is no longer on the platform") || !strings.Contains(strings.Join(j.Log, "\n"), "Recycle Bin") {
		t.Fatalf("a VM in the bin: %q %q %v", j.Tools, j.Detail, j.Log)
	}
	// The questions get rarer, and then come once a day (latelook.go).
	if toolsGap(time.Minute) != toolsEvery || toolsGap(3*time.Hour) != 10*time.Minute || toolsGap(3*24*time.Hour) != 30*time.Minute {
		t.Fatal("toolsGap")
	}
	old := time.Now().Add(-toolsStopAfter - time.Hour)
	j = cut("old", "t", scheduled, true)
	j.ToolsSince, j.toolsAsked = &old, time.Now().Add(-lateEvery+time.Minute)
	m.toolsTick()
	if j.toolsAsking || m.lateDue(j, time.Now()) || !m.lateDue(j, time.Now().Add(2*time.Minute)) {
		t.Fatal("after toolsStopAfter it is asked about once a day")
	}
	delete(m.Jobs, "old")

	// The scheduler's round asks by itself, without holding the lock.
	j = cut("tick", "t", scheduled, true)
	j.toolsAsked = time.Time{}
	ans.Lock()
	running = true
	ans.Unlock()
	m.toolsTick()
	m.mu.Unlock()
	for i := 0; i < 200 && func() bool { m.mu.Lock(); defer m.mu.Unlock(); return j.Tools == "waiting" }(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	m.mu.Lock()
	if j.Tools != "running" {
		t.Fatalf("scheduler round: %q", j.Tools)
	}
}

// Vista and Server 2008 need one restart after the tools; nobody else is
// asked for one.
func TestToolsNeedRestart(t *testing.T) {
	for name, want := range map[string]bool{"Windows Server (R) 2008 Standard": true, "Windows Vista Business": true,
		"Windows Server 2008 R2 Standard": false, "Windows Server 2012 R2 Standard": false, "Windows 7 Professional": false, "SUSE Linux Enterprise Server 12": false, "": false} {
		if toolsNeedRestart(name) != want {
			t.Errorf("%q: %v", name, !want)
		}
	}
}
