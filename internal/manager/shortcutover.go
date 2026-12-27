package manager

import (
	"fmt"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/nutanix"
	"hcimig/internal/platform"
)

// ShortCutover is a machine's "short cutover: yes/no, why": whether its
// source can say what was written between copies, so that the final copy
// (and with it the cutover) does not grow with the size of the disks.
type ShortCutover struct {
	Short bool   `json:"short"`
	How   string `json:"how,omitempty"` // the mechanism, in words
	Why   string `json:"why"`
	// Proven: the mechanism has run on a real system of this kind; false
	// while it is built from documentation and tests only.
	Proven bool `json:"proven"`
	// Reads: once a copy ended well, what the final copy will read
	// (CutoverForecast.Reads: written | unchanged | all).
	Reads string `json:"reads,omitempty"`
	// Record: how far the record is trusted for this machine (trust.go):
	// off | checked | trusted; RecordFrom: default | settings | job.
	Record     string `json:"record,omitempty"`
	RecordFrom string `json:"record_from,omitempty"`
	// Missed: the record was caught wrong for this machine (blocks it did
	// not report); short is then false for good.
	Missed int64 `json:"missed,omitempty"`
}

// shortCutover works out the field for a source (n may be nil) and its job
// (nil for a source without one). m.mu held.
func (m *Manager) shortCutover(n *Node, j *Job) *ShortCutover {
	var mach *inventory.Machine
	if n != nil {
		mach = n.Machine
	}
	if mach == nil {
		return nil // filled as soon as the inventory is known
	}
	s := baseTracking(mach, m.Options.NoChangeTracking)
	if s == nil {
		// The inventory says nothing of its tracking (an older stored
		// inventory, a reader that does not say): what its kind has.
		s = kindTracking(recordKind(n))
	}
	if mach.Platform == "nutanix" {
		// A Nutanix VM's tracking follows the job's setting (nutanix_pd)
		// and the protection domain the VM is in, not what the last
		// copy's inventory said.
		s = nutanixTracking(mach, nutanixPDMode(j))
		if m.encryptedOnly(n) {
			s = &ShortCutover{Why: "the disks of this cluster are read encrypted only, over HTTPS, and that way does not say what changed: every copy, the final one too, compares the whole disks. hcimig's agent inside the machine encrypts and reads only what changed"}
		}
	}
	// One source of truth (round 10): proven, record and from are the
	// trust rule's (recordTrust), the same that cutover-check shows, never
	// the reader's own word.
	var t recordTrust
	if j != nil {
		t = m.recordTrust(j)
	} else {
		t = m.recordTrustOf(recordKind(n), "", nil)
	}
	s.Record, s.RecordFrom, s.Proven = t.Mode, t.From, t.Proven
	if j == nil {
		if t.Mode == RecordChecked && s.Short {
			s.Why += ". " + checkedWords(t)
		}
		return s
	}
	switch {
	case j.RecordWrong != nil:
		// Missed (a warning in the lists) only until it is repaired.
		s.Short = false
		if j.recordMissOpen() {
			s.Missed = j.RecordWrong.Missed
		}
		s.Why = fmt.Sprintf("the change record of %s missed %d block(s) on %s: %s; short cutovers are off for this machine, every copy compares the whole disks%s", orWord(s.How, t.Kind), j.RecordWrong.Missed, j.RecordWrong.At.Format("2006-01-02"), missRepaired(!j.recordMissOpen()), writersMissWords(j.RecordWrong))
		return s
	case t.Mode == RecordOff:
		s.off()
		return s
	case t.Mode == RecordChecked && s.Short:
		s.Why += ". " + checkedWords(t)
	}
	if f := forecast(j); f != nil {
		s.Reads = f.Reads
		switch {
		case m.runsAgain(j): // f goes by the last copy, which found it off
			if s.Reads = "all"; s.Short {
				s.Why = runsAgainWords + ": the next copy compares the whole disks once while the source keeps running (a cutover started before that copy runs it first), and the cutovers after it are short again"
			}
		case f.Reads == "all" && j.trackingDead():
			s.Short = false
			s.Why = trackingDeadWords(j) + trackingResetWords(m.Nodes[j.SourceNode])
		case f.Reads == "all" && j.RecordLost != nil:
			// Not that the source has no tracking: a record was lost (the
			// lab, 2026-12-11, said "VMware changed-block tracking was not
			// available" after a reimage).
			s.Why = recordLostWords(j) + ": the next copy compares the whole disks once while the source keeps running (a cutover started before that copy runs it first), and the cutovers after it are short again"
		case f.Reads == "all" && m.attemptLeftNoRecord(j):
			s.Why = attemptNoRecordWords + ": the next copy compares the whole disks once while the source keeps running (a cutover started before that copy runs it first), and the cutovers after it are short again"
		case f.Reads == "all" && m.lastLeftNoRecord(j):
			s.Why = lastNoRecordWords + ": the next copy compares the whole disks once while the source keeps running (a cutover started before that copy runs it first), and cutovers are short again when it leaves one"
		case f.Reads == "all" && s.Short:
			s.Short = false
			s.Why = "the last copy left no record of what was written that the next one can use (" + s.How + " was not available to it; the copy's log says why): the final copy compares the whole disks. The next copy may restore it"
		case f.Reads != "all" && !s.Short:
			// The copy itself proved otherwise (an off machine).
			s.Short = true
			s.Why = "the last copy left a record the final copy can use"
		}
	}
	return s
}

// off: its record is switched off.
func (s *ShortCutover) off() {
	s.Short = false
	s.Why = "the source's record of what changed is switched off for this kind of source (Settings) or this machine: every copy compares the whole disks"
}

// checkedWords: why a record is checked (the trust rule's "checked"): it has
// not been proven, or a person chose it.
func checkedWords(t recordTrust) string {
	why := "Not yet proven on real systems, so it is checked"
	if t.Proven {
		why = "It is checked, as chosen"
	}
	return why + ": each copy also compares a random sample outside what it reports, and before the cutover hcimig compares the whole disk while the machine keeps running"
}

// nutanixPDMode: the job's setting nutanix_pd (auto when it has none: also
// a job set up before the setting existed; and for a source without a job).
func nutanixPDMode(j *Job) string {
	if j != nil {
		if v := j.Params["nutanix_pd"]; v != "" {
			return v
		}
	}
	return "auto"
}

// nutanixTracking: a Nutanix VM's short cutover for the setting mode and
// the protection domain its inventory says it is in already.
func nutanixTracking(mach *inventory.Machine, mode string) *ShortCutover {
	pd := mach.ProtectionDomain
	switch {
	case mode == "off":
		return &ShortCutover{Short: false,
			Why: "tracking changes through a protection domain is switched off for this machine, and Prism Element reports changed regions only between protection-domain snapshots: every copy, the final one too, reads the whole disk and sends only the blocks that differ"}
	case pd != nil && mode != "existing":
		return &ShortCutover{Short: false,
			Why: fmt.Sprintf("the VM is already in protection domain %q, and with the setting \"auto\" hcimig does not add snapshots to a domain it did not make: every copy compares the whole disk. Choose \"existing\" in its settings to track changes with hcimig's own local snapshots in that domain", pd.Name)}
	case pd != nil && !pd.Usable:
		return &ShortCutover{Short: false,
			Why: fmt.Sprintf("the VM is in protection domain %q, which hcimig does not use (%s): every copy compares the whole disk", pd.Name, pd.Why)}
	case pd != nil:
		return &ShortCutover{Short: true, How: nutanix.PDTrackingHow,
			Why: nutanix.ExistingPDWords(pd.Name, pd.VMs) + "; the final copy reads only the regions Prism says changed since hcimig's snapshot of the copy before. When that cannot be done for a copy, it compares the whole disk and its log says why"}
	}
	return &ShortCutover{Short: true, How: nutanix.PDTrackingHow,
		Why: "each copy reads a snapshot of a protection domain hcimig adds on the cluster for this VM alone (removed when the migration ends); the final copy reads only the regions Prism says changed since the snapshot of the copy before. When that cannot be done for a copy (a call refused, the VM put into another domain), it compares the whole disk and its log says why"}
}

// kindTracking: what a kind of source has when its inventory does not say.
func kindTracking(kind string) *ShortCutover {
	switch kind {
	case "vmware":
		return &ShortCutover{Short: true, How: "VMware changed-block tracking",
			Why: "VMware records what is written between copies (turned on by the first copy when it is off): the final copy reads only that; a VM that is off is checked in 256 places per disk"}
	case "hyperv":
		return &ShortCutover{Short: true, How: "Hyper-V resilient change tracking",
			Why: "Hyper-V records what is written between copies: the final copy reads only that"}
	case "nutanix":
		return nutanixTracking(&inventory.Machine{Platform: "nutanix"}, "auto")
	case "scp":
		return &ShortCutover{Short: true, How: "Sangfor changed-block tracking",
			Why: "the platform records what the VM writes between copies (switched on by the first copy when it is off): the final copy reads only that"}
	}
	return &ShortCutover{Short: false, Why: "this kind of source keeps no record of what was written between copies: the final copy compares the whole disks"}
}

// baseTracking: what the source's reader said (inventory.Machine.Tracking),
// or what is known of its kind.
func baseTracking(mach *inventory.Machine, noCBT bool) *ShortCutover {
	if mach == nil {
		return nil
	}
	if t := mach.Tracking; t != nil {
		s := &ShortCutover{Short: t.Short, How: t.How, Why: t.Why, Proven: t.Proven}
		if mach.Platform == "vmware" && noCBT {
			s.Short = false
			s.Why = "changed-block tracking is switched off in Settings: the final copy of a running VM compares the whole disks (a VM that is off is still checked in 256 places per disk)"
		}
		return s
	}
	switch {
	case mach.BootImage:
		return &ShortCutover{Short: true, How: "the kernel's write counters of the hcimig image",
			Why: "the machine is off and started from the hcimig image: when nothing was written, the final copy checks 256 places per disk"}
	case mach.Platform == "linux" && platform.OldLinux(mach.Kernel):
		return &ShortCutover{Short: true, How: "perf events of the kernel (managed agent)",
			Why: "the agent records what the kernel writes between copies; a restart of the agent or of the machine, or a CPU switched on, makes the next copy compare the whole disks once. A CPU that is switched off ends the record until the agent starts again"}
	case mach.Platform == "linux":
		return &ShortCutover{Short: true, How: "the kernel's block trace (managed agent)",
			Why: "the agent records what the kernel writes between copies; a restart of the agent or of the machine makes the next copy compare the whole disks once"}
	case mach.Platform == "windows":
		return &ShortCutover{Short: true, How: "the disk I/O event trace of Windows (ETW, managed agent)",
			Why: "the agent records the disk writes Windows reports between copies, after a self-test at its start; a failed self-test, lost events or a restart of the agent or of the machine make the next copy compare the whole disks, and its log says why"}
	}
	return nil
}

// lastCopyEnd is when the last good copy (not a final one) ended.
func lastCopyEnd(j *Job) (time.Time, bool) {
	for i := len(j.Passes) - 1; i >= 0; i-- {
		if p := &j.Passes[i]; p.OK && !p.Final {
			return p.Start.Add(time.Duration(p.Seconds * float64(time.Second))), true
		}
	}
	return time.Time{}, false
}

// forecastFor is forecast(j) with what the source's tracking says. m.mu
// held.
func (m *Manager) forecastFor(j *Job) *CutoverForecast { return m.forecastWith(j, forecast(j)) }

func (m *Manager) forecastWith(j *Job, f *CutoverForecast) *CutoverForecast {
	if f == nil {
		return nil
	}
	if f.Reads == "unchanged" && m.runsAgain(j) {
		f.Reads, f.Seconds = "all", finalAll(j)
		setOverhead(f)
	}
	s := m.shortCutover(m.Nodes[j.SourceNode], j)
	if s != nil {
		f.Why, f.How = s.Why, s.How
	}
	if f.Seconds > 0 && j.FoundOff == nil { // (that one stays off)
		f.UpSeconds = m.upTookUsual(j.Destination).Seconds()
	}
	t := m.recordTrust(j)
	f.Record, f.RecordProven = t.Mode, t.Proven
	if need, dur := m.compareFirst(j); need {
		f.CompareFirst, f.CompareSeconds = true, dur.Seconds()
		shortAfter := f.Reads != "all"
		if m.recordComesBack(j) && f.Reads == "all" && s != nil && s.Short {
			// The new VM lost its record: the compare first, with the
			// source running, leaves one, and the final copy after it
			// reads only what the source's tracking names (the record says
			// so: "the cutovers after it are short again"). Its time is a
			// short copy's, not the last compare's (the lab, release 144:
			// "the cutover itself then takes about" the compare + 60 s).
			f.Seconds, f.OverTarget, shortAfter = finalSeconds(j, "written"), false, true
			setOverhead(f)
		}
		then := "there is no estimate yet for the cutover itself"
		switch {
		case f.Seconds > 0 && shortAfter:
			then = "the cutover itself then takes about " + roundMin(time.Duration(f.Seconds*float64(time.Second))) + ": its final copy reads only what is written during the compare"
		case f.Seconds > 0:
			then = "the cutover itself then takes about " + roundMin(time.Duration(f.Seconds*float64(time.Second)))
		case shortAfter:
			then += " (its final copy reads only what is written during the compare)"
		}
		f.Why = fmt.Sprintf(m.notTrustedWhy(j)+": hcimig compares the whole disk first, about %s, %s; %s",
			roundMin(dur), m.srcMeanwhile(j), then)
		if at, ok := m.compareStarts()[j.ID]; ok {
			f.CompareAt = &at // its cutover, or its application group's, is planned
		}
	} else if need, _ := m.catchUpAhead(j); need {
		if at, ok := m.compareStarts()[j.ID]; ok {
			f.CopyAt = &at
		}
	}
	return f
}
