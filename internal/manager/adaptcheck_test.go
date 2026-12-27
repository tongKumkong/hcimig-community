package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

func TestStartsOf(t *testing.T) {
	for log, want := range map[string]string{
		"[finalize] RESULT starts=yes":                                                                                       "yes|",
		"[finalize] RESULT starts=ide\n[finalize] RESULT warnings=1":                                                         "ide|",
		"[finalize] RESULT starts=no|kernel 5.14 has no driver (neither VirtIO nor IDE)":                                     "no|kernel 5.14 has no driver (neither VirtIO nor IDE)",
		"[finalize] RESULT starts=unknown|its root file system /dev/vda2 could not be opened\r\n":                            "unknown|its root file system /dev/vda2 could not be opened",
		"[finalize] RESULT virtio=yes\n[finalize] finished: guest adapted, no warnings":                                      "|", // an image from before the line
		"[finalize] RESULT adapted=none\n[finalize] no Linux or Windows installation recognized":                             "unknown|no Linux or Windows system was found on the copied disks",
		"[finalize] RESULT adapted=none\n[finalize] RESULT encrypted=luks":                                                   "|",
		"[finalize] RESULT adapted=as-is":                                                                                    "|",
		"##hcimig step=x status=warn msg=RESULT_starts=no\n[finalize] RESULT starts=no|a\n[finalize] RESULT starts=yes\nend": "yes|",
	} {
		v, why := startsOf(log)
		if v+"|"+why != want {
			t.Errorf("%q: got %q %q, want %q", log, v, why, want)
		}
	}
}

// adaptJob is a machine whose adaptation ended with this log.
func (c *addrCase) adaptJob(id, log string, set func(j *Job, src *Node)) (*Job, *Node, *Node) {
	return c.jobLog(id, "agent", log, set)
}

const noDriver = "[finalize] RESULT virtio=no (the disk stays on IDE)\n[finalize] RESULT starts=no|kernel 5.14.0-1 has no driver for the new VM's disk\n[finalize] RESULT addr-probe=clear 192.0.2.10=-\n"

// A copied system that will not start holds the cutover before anything is
// switched, started or ordered of the source; what starts, what is
// encrypted and what was left as it is on purpose does not.
func TestAdaptCheckDecides(t *testing.T) {
	c := newAddrCase(t)
	shut := func(j *Job, _ *Node) { j.SourceAfter = "shutdown" }
	calls := func(os string) func(*Job, *Node) {
		return func(_ *Job, src *Node) { src.Machine.Platform, src.Machine.OS = "vmware", os }
	}
	const noSystem = "[finalize] RESULT adapted=none\n[finalize] RESULT starts=unknown|no Linux or Windows system was found on the copied disks\n"
	// A part of the adaptation that the migration switches off (key=0) looks
	// for no system of its kind.
	params := func(key, os string) func(*Job, *Node) {
		return func(j *Job, _ *Node) { j.Params, j.Spec.OS = map[string]string{key: "0"}, os }
	}
	for name, tc := range map[string]struct {
		log  string
		set  func(*Job, *Node)
		held bool
	}{
		"no driver":                     {noDriver, nil, true},
		"no driver, shutdown":           {noDriver, shut, true},
		"root not opened":               {"[finalize] RESULT starts=unknown|its root file system /dev/vda2 could not be opened\n", nil, true},
		"nothing found, old image":      {"[finalize] RESULT adapted=none\n", nil, true},
		"nothing found":                 {noSystem, calls("Other (64-bit)"), true},
		"named when it was set up":      {noSystem, calls("FreeBSD 14 or later versions (64-bit)"), false},
		"starts on IDE":                 {"[finalize] RESULT starts=ide\n", nil, false},
		"starts":                        {"[finalize] RESULT virtio=yes\n[finalize] RESULT starts=yes\n", nil, false},
		"old image, adapted":            {"[finalize] RESULT virtio=yes\n", nil, false},
		"encrypted":                     {"[finalize] RESULT adapted=none\n[finalize] RESULT encrypted=bitlocker\n", nil, false},
		"left as it is":                 {"[finalize] RESULT adapted=as-is\n", func(j *Job, _ *Node) { j.Params = map[string]string{"adapt": "off"} }, false},
		"Windows left out":              {noSystem, params("fix_windows", "Microsoft Windows Server 2019 (64-bit)"), false},
		"Windows left out, not named":   {noSystem, params("fix_windows", ""), false},
		"Windows left out, Hyper-V":     {noSystem, params("fix_windows", "Hyper-V generation 2 VM"), false},
		"Linux left out, old image":     {"[finalize] RESULT adapted=none\n", params("fix_linux", "Rocky Linux 9.6 (Blue Onyx)"), false},
		"Linux left out of a Windows":   {noSystem, params("fix_linux", "Microsoft Windows Server 2019 (64-bit)"), true},
		"Windows left out of a Linux":   {noSystem, params("fix_windows", "Rocky Linux 9.6 (Blue Onyx)"), true},
		"Linux left out, no driver":     {noDriver, params("fix_linux", ""), true},
		"nobody starts it, source kept": {noDriver, func(j *Job, _ *Node) { j.StartDest = false }, false},
	} {
		id := "a" + strings.NewReplacer(" ", "", ",", "").Replace(name)
		j, src, _ := c.adaptJob(id, tc.log, tc.set)
		c.m.mu.Lock()
		h := j.SourceHold
		if held := h != nil && h.Why == "adapt"; held != tc.held {
			t.Errorf("%s: held=%v, want %v (state %s, %s)", name, held, tc.held, j.State, j.Detail)
		}
		if tc.held {
			if j.State != "failed" || j.FailedStep != "finalize.starts" || len(c.calls) != 0 || told(src, "shutdown") != nil {
				t.Errorf("%s: state %s step %s, platform %v, source told: %v", name, j.State, j.FailedStep, c.calls, told(src, "shutdown") != nil)
			}
			if !strings.Contains(j.Detail, "Nothing was done to the source") || !strings.Contains(j.Detail, "cut over again") {
				t.Errorf("%s: the state does not say what to do: %s", name, j.Detail)
			}
			if strings.Contains(j.Detail, "copy is good") { // the reason can be that it has to be made again
				t.Errorf("%s: the copy is praised: %s", name, j.Detail)
			}
		} else if h != nil {
			t.Errorf("%s: held for %s", name, h.Why)
		} else if n := logCount(j, "would not start from this copy: "); n != 0 && name != "nobody starts it, source kept" || n != 1 && name == "nobody starts it, source kept" {
			t.Errorf("%s: said %d times: %s", name, n, strings.Join(j.Log, "\n"))
		}
		c.m.mu.Unlock()
	}
}

// addrIDE is a platform whose IDE shows a system three disks.
type addrIDE struct{ addrDriver }

func (addrIDE) IDEDisks() int { return 3 }

// A system without a VirtIO driver starts on IDE. With more disks than IDE shows it
// would work without some of them, and the cutover waits for a person: on the lab
// (2026-12-25) the new VM of a machine with five disks was started, its source off.
func TestASystemThatWouldMissDisksWaits(t *testing.T) {
	c := newAddrCase(t)
	c.drv = addrIDE{c.drv.(addrDriver)}
	disks := func(n int) func(*Job, *Node) {
		return func(j *Job, _ *Node) { j.Spec.DiskMB = make([]int64, n) }
	}
	const ide, virtio = "[finalize] RESULT virtio=no (the disk stays on IDE)\n[finalize] RESULT starts=ide\n", "[finalize] RESULT virtio=yes\n[finalize] RESULT starts=yes\n"
	for name, tc := range map[string]struct {
		log  string
		n    int
		held bool
	}{
		"five": {ide, 5, true}, "three": {ide, 3, false}, "five, VirtIO": {virtio, 5, false}, "five, encrypted": {"[finalize] RESULT adapted=none\n[finalize] RESULT encrypted=bitlocker\n", 5, false},
	} {
		j, _, _ := c.adaptJob("d"+strings.NewReplacer(" ", "", ",", "").Replace(name), tc.log, disks(tc.n))
		c.m.mu.Lock()
		h := j.SourceHold
		if held := h != nil && h.Why == "adapt"; held != tc.held {
			t.Errorf("%s: held %v (%s: %s)", name, held, j.State, j.Detail)
		} else if held && (h.Starts != "disks" || len(c.calls) != 0 || !strings.Contains(j.Detail, "would see only 3 of its 5 disks")) {
			t.Errorf("%s: %+v, platform %v, %s", name, *h, c.calls, j.Detail)
		}
		c.m.mu.Unlock()
		if !tc.held {
			continue
		}
		// A person knows better.
		if err := c.m.Action(j.ID, "boot", ""); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the switch", func() bool { c.m.mu.Lock(); defer c.m.mu.Unlock(); return len(c.calls) > 0 })
		c.m.mu.Lock()
		if !strings.Contains(j.StartedAnyway, "does not see all its disks") {
			t.Errorf("the record does not say whose word it was: %q", j.StartedAnyway)
		}
		c.m.mu.Unlock()
	}
}

// A person lets it go on: the new VM is switched and started, the record
// says whose word it was. An address that answers still holds it after that.
func TestAdaptHoldGoesOn(t *testing.T) {
	c := newAddrCase(t)
	j, _, _ := c.adaptJob("on", noDriver, nil)
	if err := c.m.Action("on", "boot", "look"); err == nil || !strings.Contains(err.Error(), "does not start on the new VM") {
		t.Errorf("look: %v", err)
	}
	if err := c.m.Action("on", "source-off", ""); err == nil || !strings.Contains(err.Error(), "may not start") {
		t.Errorf("source-off: %v", err)
	}
	if err := c.m.Action("on", "boot", ""); err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.calls, " ") != "switch start" || j.State != "done" || j.SourceHold != nil || j.Check == nil || j.Check.State != checkLook || j.Check.row(rowAddr) != nil {
		t.Errorf("went on: %v, state %s, %+v", c.calls, j.State, j.Check)
	}
	if r := j.Check.row(rowUp); r == nil || r.State != rowLook || !strings.Contains(r.Text, "although the copied system does not start on the new VM (kernel 5.14.0-1") {
		t.Errorf("the check after the cutover: %+v", r)
	}
	// (Its source was left on, on another network: the tools' word alone is not enough, unseen.go.)
	c.m.mu.Lock()
	c.m.checkUp(j, "its tools answer")
	if j.Check.State != checkPending || j.Check.Why != unseenWait {
		t.Errorf("up, and not heard yet: %+v", j.Check)
	}
	c.m.toolsReportIn(j, &toolsReportIn{Event: "start"}, time.Now())
	c.m.mu.Unlock()
	if j.Check.State != checkOK {
		t.Errorf("it came up all the same: %+v", j.Check)
	}
	if l := c.log(j); !strings.Contains(l, "a person let the cutover go on although the copied system does not start on the new VM (kernel 5.14.0-1") {
		t.Errorf("the record does not say whose word it was: %s", l)
	}
	// The printed report has it in its line of events.
	if f := trailFacts([]trace.Event{{Step: "finalize.starts", Ph: trace.PhFail, Msg: "the new VM would not start from this copy"}}, 0, time.Time{}); len(f) != 1 || reportWords["en"]["s."+f[0].Step] == "" || reportWords["th"]["s."+f[0].Step] == "" {
		t.Errorf("the report's events: %+v", f)
	}

	j, _, _ = c.adaptJob("addr", strings.Replace(noDriver, "clear 192.0.2.10=-", "answered 192.0.2.10#0="+otherMAC+"@eth0", 1), nil)
	if j.SourceHold == nil || j.SourceHold.Why != "adapt" {
		t.Fatalf("the system comes first: %+v", j.SourceHold)
	}
	if err := c.m.Action("addr", "boot", ""); err != nil {
		t.Fatal(err)
	}
	if j.SourceHold == nil || j.SourceHold.Why != "address" || len(c.calls) != 0 {
		t.Errorf("an address that answers holds it next: %+v, %v", j.SourceHold, c.calls)
	}
}

// Cutting over again ends the wait: the next final copy is judged anew.
func TestAdaptHoldEndsWithTheNextCopy(t *testing.T) {
	c := newAddrCase(t)
	j, src, _ := c.adaptJob("again", noDriver, nil)
	src.Machine.Disks = []inventory.Disk{{Name: "sda", Size: 1 << 30}}
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	if !heldBeforeSwitch(j) || c.m.switchedBeforeHold(j) || heldForSource(j) || !cutoverHeld(j) {
		t.Fatal("a hold for the system comes before the switch and is not for the source")
	}
	if got := c.m.reportOf(j); got.Hold != "adapt" || reportWords["en"][got.holdNeed()] == "" || reportWords["th"][got.holdNeed()] == "" {
		t.Errorf("the report: hold %q, words %q", got.Hold, got.holdNeed())
	}
	if w := causeText("failed:finalize.starts"); !strings.Contains(w, "waits for a person") {
		t.Errorf("cause: %s", w)
	}
	j.Passes = append(j.Passes, Pass{Final: true, Start: time.Now()})
	j.State, j.SourceHold = "cutover", nil
	c.m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes\n[finalize] RESULT starts=yes\n"}, "")
	if j.State != "done" {
		t.Errorf("after a good copy: %s %s", j.State, j.Detail)
	}
}
