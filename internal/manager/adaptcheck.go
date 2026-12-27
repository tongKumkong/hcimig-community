package manager

// A cutover whose copied system will not start on the new VM, or of which
// that cannot be told (2026-12-24).
//
// The adaptation ends with one line that says whether the new VM finds its
// disk with what the copied system starts from (finalize.sh, block starts:
// "RESULT starts=yes|ide|no|unknown", with the reason). Until this file a
// "no" was a line in the log: the cutover went on, the source was shut
// down, and the new VM stopped in its boot loader or its kernel. The
// manager now reads the line before anything is switched. For "no" and
// "unknown" the cutover stops there and waits for a person
// (Job.SourceHold, Why "adapt"), like one whose source's address answers:
// the new VM is not switched to its own disk and not started, and nothing
// is done to the source. The person cuts over again when the reason is
// cured (on the source, or on the new VM: a newer CPU model), starts the
// new VM all the same (a system hcimig does not know may well start), or
// gives the cutover up.
//
// What was decided already is not asked again: a system the migration
// leaves as it is (adapt=off, or a physical machine as the destination) or
// does not look for (notLookedFor), one on an encrypted volume, whose recovery
// screen is expected, and one that hcimig is known not to adapt by its name
// (FreeBSD and the like): the check before starting and the cutover's
// dialog have said that.
//
// The same wait for a system that starts, and sees only some of its disks: the
// adaptation found no VirtIO driver in it, so the new VM gets IDE disks, and there
// are more of them than IDE shows (unseenOnIDE; on the lab, 2026-12-25, a machine
// with five disks went through with a warning, its source off).

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// startsOf reads the adaptation's verdict: "yes", "ide", "no", "unknown",
// and why. A boot image from before the line says only that it adapted
// nothing: that is "unknown". "" when nothing is said.
func startsOf(log string) (verdict, why string) {
	for _, l := range strings.Split(log, "\n") {
		if i := strings.Index(l, "RESULT starts="); i >= 0 {
			verdict, why = strings.TrimSpace(l[i+len("RESULT starts="):]), ""
			if k := strings.IndexByte(verdict, '|'); k >= 0 {
				verdict, why = verdict[:k], strings.TrimSpace(verdict[k+1:])
			}
		}
	}
	if verdict == "" && notAdapted(log) == "unknown" {
		return "unknown", "no Linux or Windows system was found on the copied disks"
	}
	return verdict, why
}

// neededOf: the disks that the new VM got new and empty although its system needs them
// ("RESULT needed=" and a JSON list; hcimig new-disks --needed).
func neededOf(log string) (l []inventory.DiskNeed) {
	for _, s := range strings.Split(log, "\n") {
		if i := strings.Index(s, "RESULT needed="); i >= 0 {
			json.Unmarshal([]byte(s[i+len("RESULT needed="):]), &l)
		}
	}
	return l
}

// heldBeforeSwitch: the cutover of j waits for a person before its new VM
// was switched to its own disk and before anything was ordered of the
// source (an address that answered, a system that may not start).
func heldBeforeSwitch(j *Job) bool {
	return j.SourceHold != nil && (j.SourceHold.Why == "address" || j.SourceHold.Why == "adapt")
}

// notLookedFor: no system was found because this migration switches off the part
// of the adaptation that looks for its kind (fix_linux=0, fix_windows=0).
// Where nobody named the source's system, either switch may be meant for it.
func notLookedFor(j *Job) bool {
	if j.NotAdapted != "unknown" {
		return false
	}
	linux, windows := j.Params["fix_linux"] == "0", j.Params["fix_windows"] == "0"
	switch {
	case specWindows(j):
		return windows
	case j.Spec != nil && inventory.SystemNamed(j.Spec.OS):
		return linux
	}
	return linux || windows
}

// unseenOnIDE: how many disks of j's new VM its system would not see after p's
// adaptation. What is sure when a machine is set up is refused there. m.mu held.
func (m *Manager) unseenOnIDE(j *Job, p *Pass) int {
	if j.Spec == nil || p.Virtio && j.Params["virtio"] != "off" {
		return 0
	}
	if lim := m.ideDisks(j); lim > 0 && len(j.Spec.DiskMB) > lim {
		return len(j.Spec.DiskMB) - lim
	}
	return 0
}

// adaptCheck reads that verdict at the end of the final copy p and reports
// whether the cutover stops here to wait for a person. m.mu held.
func (m *Manager) adaptCheck(j *Job, p *Pass) (held bool) {
	v, why := startsOf(p.Finalize)
	if l := neededOf(p.Finalize); len(l) > 0 && v != "no" {
		m.emptyFound(j, l)
		v, why = "empty", notEmptyText(l)
	}
	if n := m.unseenOnIDE(j, p); n > 0 && v != "no" && v != "unknown" {
		all := len(j.Spec.DiskMB)
		v, why = "disks", fmt.Sprintf("no VirtIO disk driver was found in what the system starts from, so the new VM's disks would be IDE disks, and its system would see only %d of its %d disks", all-n, all)
	}
	src, rcv := m.Nodes[j.SourceNode], m.Nodes[j.Receiver]
	switch {
	case v == "empty": // the system's own settings say it, whatever it runs on
	case v != "no" && v != "unknown" && v != "disks" || j.NotAdapted != "" && j.NotAdapted != "unknown" || notLookedFor(j):
		return false
	case rcv != nil && rcv.Hardware != nil && rcv.Hardware.Physical:
		return false // the verdict is about a VM's disks
	case v != "no" && src != nil && notAdaptableOS(src.Machine) != "":
		return false
	}
	what := "the new VM would not start from this copy: "
	switch v {
	case "unknown":
		what = "it is not known whether the new VM starts from this copy: "
	case "disks":
		what = "the new VM would not see all its disks with this copy: "
	case "empty":
		what = "the new VM would lack what its system needs: "
	}
	what += orText(why, "the adaptation gave no reason (see its log)")
	f := trace.F{"starts": v, "why": why}
	if j.after() == "keep" && (!j.StartDest || m.starterFor(j) == nil) {
		// Nothing is done to the source, and a person starts the VM.
		j.logStep(trace.Warn, "finalize.starts", trace.PhOK, what, f)
		return false
	}
	h := &SourceHold{At: m.now().UTC(), Why: "adapt", After: j.after(), Starts: v, Reason: why, Final: finalFrom(j)}
	chosen := cardSettings(j.NewAddrs)
	h.Chosen, j.SourceHold = &chosen, h
	j.State = "failed"
	srcNow := srcHeldText(j, "Nothing was done to the source")
	j.Detail = what + ". The new VM was not started. " + srcNow + ". Fix the reason and cut over again, or start the new VM anyway"
	j.logStep(trace.Warn, "finalize.starts", trace.PhFail, what+". The cutover waits here for a person: the new VM is not started. "+srcNow+". Fix the reason and cut over again; or start the new VM anyway; or give this cutover up", f)
	j.addLog(j.Detail)
	j.failStep("finalize.starts")
	m.save()
	return true
}

// adaptHoldAction is a person's word on such a cutover: it goes on from its
// final copy. The look at the source's address, which comes next, can still
// hold it. m.mu held; released during the platform calls.
func (m *Manager) adaptHoldAction(j *Job, arg string) error {
	h := j.SourceHold
	if arg != "" {
		return fmt.Errorf("this cutover waits because %s: start the new VM anyway (no argument), or cut over again, not %q", startsPlain(h), arg)
	}
	if j.VM == nil || len(j.Passes) == 0 {
		return errors.New("this machine has no new VM and no final copy to go on from")
	}
	p := &j.Passes[len(j.Passes)-1]
	if !p.Final || !p.OK || !p.Finalized {
		return errors.New("the last copy of this machine is not a finished final copy: cut over again")
	}
	if ok, err := m.releaseAfterRun(j, true); !ok {
		m.save()
		return err
	}
	waited := time.Since(h.At)
	j.logStep(trace.Warn, "finalize.starts", trace.PhOK, "a person let the cutover go on although "+startsPlain(h), trace.F{"starts": h.Starts})
	j.StartedAnyway = startedUnfit + startsPlain(h)
	p.Held += waited.Seconds()
	j.SourceHold = nil
	j.State, j.Detail, j.FailedStep = "cutover", toOwnDisk, ""
	src := m.Nodes[j.SourceNode]
	if m.addrCheck(j, p, src) {
		return nil // it waits again, for its address now, and says so
	}
	m.cutoverRest(j, p, src, waited)
	m.save()
	if j.State == "failed" {
		return errors.New(j.Detail)
	}
	return nil
}

// startedUnfit begins Job.StartedAnyway for such a cutover that a person let
// go on.
const startedUnfit = "adapt:"

// startsPlain says why such a cutover waits, inside a sentence.
func startsPlain(h *SourceHold) string {
	s := "the copied system does not start on the new VM"
	switch h.Starts {
	case "unknown":
		s = "it is not known whether the copied system starts on the new VM"
	case "disks":
		s = "the copied system does not see all its disks on the new VM"
	case "empty":
		s = "the copied system needs what was on a disk that is new and empty now"
	}
	if h.Reason != "" {
		s += " (" + h.Reason + ")"
	}
	return s
}
