package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// What holds a source for its final copy, said truly for every kind of
// source; and, for a Windows machine read by its own agent, the two things
// that make its final copy fit together: one shadow copy set of all its
// volumes, and services stopped before it.
//
// 1. "Pause writes for the final copy" (Job.Freeze) exists for two kinds of
// source only: a Linux machine with the agent on its own system (its file
// systems are frozen) and a VMware VM (a quiesced snapshot through VMware
// Tools). Until 2026-12-10 the setting was kept as it came for every
// other source: the command line and a batch send it by default, a Windows
// agent and the readers of Hyper-V, Nutanix and SCP ignore it, and the
// record, the cutover dialog and the migration report then said that the
// writes had been paused. They had not. Now the setting is false wherever
// it does nothing (freezeFix), and what such a source gets instead is said.
//
// 2. A Windows agent reads every volume from one shadow copy set, taken at
// one moment with the applications' writers (internal/source/shadowset.go).
// The agent says with each copy how that went (Report.Shadow); the record
// keeps it for the last copy (Job.Shadow), and a final copy that was read
// from volumes seconds apart is a warning.
//
// 3. Services to stop before the final copy (job param stop_services): a
// person's choice, empty by default. A shadow copy does not stop anybody
// from writing after it, and Windows has no way to hold every write as a
// Linux system has. What a person can have: the services that hold the
// data are stopped on the source right before the final copy's shadow copy
// set, so their files are closed and nobody writes to them any more. If
// the cutover does not happen they are started again (srcServicesTick, by
// the rule of srcBackOnTick); after a cutover they stay stopped.

// freezeApplies: can hcimig pause this source's writes for its final copy?
func freezeApplies(src *Node) bool {
	if src == nil || src.Machine == nil {
		return false
	}
	switch src.Machine.Platform {
	case "linux":
		return !src.Machine.BootImage // the agent on the system itself
	case "vmware":
		return true // a quiesced snapshot, through VMware Tools
	}
	return false
}

// freezeIdle: the source is of a kind hcimig knows it cannot pause. A
// machine that has not said what it is keeps the setting as it came.
func freezeIdle(src *Node) bool {
	return src != nil && src.Machine != nil && src.Machine.Platform != "" && !freezeApplies(src)
}

// freezeInstead says what a source that cannot be paused gets for its
// final copy.
func freezeInstead(src *Node) string {
	if src == nil || src.Machine == nil {
		return "the final copy reads the source as it is"
	}
	m := src.Machine
	switch {
	case m.BootImage || m.Platform == "image":
		return "nothing runs on this source that could write (it is read from the hcimig image, or it is an image file)"
	case m.Platform == "windows":
		return "a Windows machine is read from one shadow copy set of all its volumes, taken at one moment with the applications' writers; the machine keeps running, and what it writes after that moment is not on the new VM (see \"Services to stop before the final copy\")"
	case m.Platform == "hyperv":
		return "a Hyper-V VM is read from a checkpoint its host takes; the VM keeps running unless it is shut down or disconnected first"
	case m.Platform == "nutanix" || m.Platform == "scp":
		return "the VM is read from a snapshot its platform takes of the disks as they are at that moment; the VM keeps running unless it is shut down or disconnected first"
	}
	return "this kind of source has nothing hcimig can pause"
}

// finalCopyHold says how the source is held while its final copy runs, as
// words that follow a duration ("about 3 min with the source paused"). Only
// a source hcimig can pause is said to be paused: a Windows machine keeps
// running (the lab, 2026-12-11, said "paused" of one).
func finalCopyHold(j *Job, src *Node) string {
	switch {
	case shutdownFirst(j, src):
		return "with the source shut down"
	case disconnectFirst(j, src):
		return "with the source off the network"
	case j.Freeze && freezeApplies(src):
		return "with the source paused"
	case src != nil && src.Machine != nil && (src.Machine.BootImage || src.Machine.Platform == "image"):
		return "with the source not running (its disks are read from the hcimig image)"
	case len(stopServices(j)) > 0 && stopServicesSource(src):
		return "with the chosen services stopped on the source, which otherwise keeps running"
	}
	return "while the source keeps running"
}

// freezeFix makes Job.Freeze false where it does nothing, and says so once
// in the job's record. said: who asked ("" at a load or a copy: an older
// record is put right). m.mu held. True when it changed the job.
func (m *Manager) freezeFix(j *Job, src *Node, said string) bool {
	if !j.Freeze || !freezeIdle(src) {
		return false
	}
	j.Freeze = false
	m.freezeSay(j, src, said)
	return true
}

// freezeSay is the line of freezeFix.
func (m *Manager) freezeSay(j *Job, src *Node, said string) {
	msg := "\"pause writes on the source for the final copy\" was set for this machine"
	if said != "" {
		msg = "\"pause writes on the source for the final copy\" came with this machine's set-up (the command line and a batch send it by default)"
	}
	j.logStep(trace.Info, "job.option", trace.PhOK, msg+" and is not set: hcimig cannot pause the writes of this kind of source. Instead: "+freezeInstead(src), trace.F{"freeze": false, "platform": src.Machine.Platform})
}

// freezeFixAll puts right what older records hold, after a load (the start
// of a copy does the same for its job). m.mu held.
func (m *Manager) freezeFixAll() {
	for _, j := range m.Jobs {
		if j.Freeze && j.State != "done" {
			m.freezeFix(j, m.Nodes[j.SourceNode], "")
		}
	}
}

// ---------------------------------------------------------------------------
// The shadow copy set of a Windows agent's copy

// ShadowNote is what a Windows agent says of the shadow copies a copy was
// read from (the same content as source.ShadowNote).
type ShadowNote struct {
	Mode    string   `json:"mode"` // writers | set | volumes
	Volumes []string `json:"volumes,omitempty"`
	Apart   []string `json:"apart,omitempty"`
	Writers []string `json:"writers,omitempty"`
	Failed  []string `json:"failed,omitempty"`
	Why     string   `json:"why,omitempty"`
	// Live: volumes read while Windows ran, WITHOUT a shadow copy, each
	// "D: (why)" (an agent from 2026-12-11 on; older ones send none).
	Live []string `json:"live,omitempty"`
}

// shadowWords is one sentence on how the volumes were read, for the record
// and the report.
func shadowWords(n *ShadowNote) string {
	if n == nil {
		return ""
	}
	live := ""
	if len(n.Live) > 0 {
		live = liveWords(n.Live)
		if len(n.Volumes) == 0 && len(n.Apart) == 0 {
			return live // not one volume had a shadow copy
		}
	}
	vols := fmt.Sprintf("%d volume(s)", len(n.Volumes))
	if len(n.Volumes) > 0 && len(n.Volumes) <= 8 {
		vols += " (" + strings.Join(n.Volumes, ", ") + ")"
	}
	s := ""
	switch n.Mode {
	case "writers":
		s = "one shadow copy set of " + vols + ", taken at one moment with the applications' writers"
		if len(n.Failed) > 0 {
			s += fmt.Sprintf("; %d writer(s) took part, %d did NOT do their part: %s", len(n.Writers), len(n.Failed), strings.Join(n.Failed, "; "))
		} else {
			s += fmt.Sprintf(" (%d took part)", len(n.Writers))
		}
	case "set":
		s = "one shadow copy set of " + vols + ", taken at one moment WITHOUT the applications' writers (as after a power cut at that moment)"
	case "volumes":
		if len(n.Volumes) > 1 {
			s = "a shadow copy per volume, one after the other, without the applications' writers: " + vols + " from moments seconds apart"
		} else {
			s = "a plain shadow copy without the applications' writers (as after a power cut at that moment)"
		}
	default:
		return ""
	}
	if len(n.Apart) > 0 {
		s += "; not in the set, with a shadow copy from a moment of their own: " + strings.Join(n.Apart, ", ")
	}
	if live != "" {
		s += "; " + live
	}
	return s
}

// shadowWeak: the copy does not hold the volumes from one moment with every
// writer's data closed.
func shadowWeak(n *ShadowNote) bool {
	return n != nil && (n.Mode != "writers" || len(n.Failed) > 0 || len(n.Apart) > 0 || len(n.Live) > 0)
}

// shadowSaid takes a Windows agent's word on a copy's shadow copies. The
// agent has written its own lines into the record; the manager keeps the
// note for the copy and says, for a final copy that is weaker than a set
// with every writer, what a person may want to do. m.mu held.
func (m *Manager) shadowSaid(j *Job, n *ShadowNote) {
	if n == nil {
		return
	}
	clean := &ShadowNote{Mode: n.Mode, Why: clipWords(n.Why, 600)}
	if clean.Mode != "writers" && clean.Mode != "set" && clean.Mode != "volumes" {
		return // a word this manager does not know
	}
	limN := func(in []string, max, each int) []string {
		var out []string
		for i, s := range in {
			if i == max {
				break
			}
			out = append(out, clipWords(s, each))
		}
		return out
	}
	lim := func(in []string, max int) []string { return limN(in, max, 200) }
	// A failed writer's words are longer since release 143 (a writer that
	// failed at the first try and is not in the second set says what that
	// means for its application).
	clean.Volumes, clean.Apart, clean.Writers, clean.Failed, clean.Live = lim(n.Volumes, 64), lim(n.Apart, 64), lim(n.Writers, 64), limN(n.Failed, 64, 400), lim(n.Live, 64)
	j.Shadow = clean
	if len(j.Passes) > 0 {
		j.Passes[len(j.Passes)-1].Shadow = clean.Mode
	}
	m.liveSaid(j, clean)
	// The volumes read live have a warning of their own (liveSaid); this
	// one is about those read from shadow copies.
	rest := *clean
	rest.Live = nil
	if !j.final || !shadowWeak(&rest) || len(rest.Volumes)+len(rest.Apart) == 0 {
		return
	}
	stopped := ""
	if len(stopServices(j)) > 0 {
		stopped = " The services chosen for this machine (" + strings.Join(stopServices(j), ", ") + ") were stopped before it, so what they keep was closed."
	}
	j.logStep(trace.Warn, "source.vss", "", "the FINAL copy of this Windows machine was read from "+shadowWords(&rest)+"."+stopped+
		" An application that was running and is not among the writers that took part finds its data on the new VM as after a power cut; with volumes from different moments, data kept on several volumes may not fit together. "+
		"Check such applications on the new VM before it takes over", trace.F{"mode": clean.Mode, "failed": clean.Failed, "apart": clean.Apart})
}

func clipWords(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}

// ---------------------------------------------------------------------------
// Services to stop before the final copy

// A service's own name, as "sc query" shows it after SERVICE_NAME (not the
// name the Services window displays): MSSQLSERVER, MSSQL$PAYROLL, W3SVC.
// Nothing else is taken: the names go into a command on the source.
var svcName = regexp.MustCompile(`^[A-Za-z0-9_.$-]{1,80}$`)

const svcMax = 20

// parseStopServices reads a list of service names: separated by commas,
// semicolons or blanks.
func parseStopServices(s string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, n := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r' }) {
		if !svcName.MatchString(n) {
			return nil, fmt.Errorf("stop_services: %q is not a service's name: give the name \"sc query\" shows after SERVICE_NAME (letters, digits, _ . $ -), such as MSSQLSERVER or MSSQL$PAYROLL, not the name the Services window displays", clipWords(n, 40))
		}
		if k := strings.ToLower(n); !seen[k] {
			seen[k] = true
			out = append(out, n)
		}
	}
	if len(out) > svcMax {
		return nil, fmt.Errorf("stop_services: at most %d services", svcMax)
	}
	return out, nil
}

// stopServices: the services a person chose to have stopped on the source
// before the final copy.
func stopServices(j *Job) []string {
	out, _ := parseStopServices(j.Params["stop_services"])
	return out
}

// stopServicesSource: can services be stopped on this source? A Windows
// machine with the hcimig agent on its own system.
func stopServicesSource(src *Node) bool {
	return src != nil && src.Machine != nil && src.Machine.Platform == "windows" && !src.Machine.BootImage
}

// StopServiceCandidates: the services of this source that a person is
// offered for "Services to stop before the final copy". The one entry
// point for whatever finds out what runs on a source (the detection of SQL
// Server, Exchange and other roles fills inventory.Machine.StopCandidates;
// nothing is ever stopped because it was found: a person chooses).
func StopServiceCandidates(src *Node) []string {
	if !stopServicesSource(src) {
		return nil
	}
	names := src.Machine.StopCandidates
	if len(names) == 0 {
		// The roles found on the machine name their services, in the
		// order to stop them (inventory.StopSuggestions).
		names = inventory.StopSuggestions(src.Machine.Roles)
	}
	var out []string
	for _, n := range names {
		if svcName.MatchString(n) {
			out = append(out, n)
		}
	}
	return out
}

// setStopServices is the setting "stop_services" of a machine (jobsettings.go):
// a list of names, or one string of them; empty: none. It returns the
// param's new value. m.mu held.
func (m *Manager) setStopServices(j *Job, raw json.RawMessage) (string, error) {
	var one string
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		if err := json.Unmarshal(raw, &one); err != nil {
			return "", errors.New(`stop_services: a list of service names, e.g. ["MSSQLSERVER", "SQLSERVERAGENT"], or [] for none`)
		}
	} else {
		one = strings.Join(many, ",")
	}
	names, err := parseStopServices(one)
	if err != nil {
		return "", err
	}
	if len(names) > 0 && !stopServicesSource(m.Nodes[j.SourceNode]) {
		return "", errors.New("stop_services: only for a Windows machine with the hcimig agent on its own system (a VM read through its platform is shut down or disconnected before the final copy instead: source_after)")
	}
	return strings.Join(names, ","), nil
}

// stopServicesCheck asks the source whether the chosen names are services
// there; its answer comes into the job's record. m.mu held.
func (m *Manager) stopServicesCheck(j *Job) {
	names := stopServices(j)
	src := m.Nodes[j.SourceNode]
	if len(names) == 0 || src == nil || !src.online() {
		return
	}
	m.enqueue(src, Command{Cmd: "check-services", Job: j.ID, Pass: j.PassNo, Services: names})
}

// stopServicesOrder puts the chosen services on the order of a final copy.
// m.mu held.
func (m *Manager) stopServicesOrder(j *Job, src *Node, c *Command) {
	names := stopServices(j)
	if len(names) == 0 {
		return
	}
	if !stopServicesSource(src) {
		j.logStep(trace.Warn, "source.services", "", "services were chosen to be stopped before the final copy ("+strings.Join(names, ", ")+") and this source is not a Windows machine with the hcimig agent on its own system: nothing is stopped", nil)
		return
	}
	c.StopServices = names
	j.SrcServices = names
	j.srcSvcWarned, j.srcSvcSilent, j.SrcSvcHeard = false, false, false
	// Stopping takes its time (a database writes out what it holds): not a
	// dead copy while that may still be going on (passwatch.go).
	if until := time.Now().Add(srcShutAllow); until.After(j.srcShutUntil) {
		j.srcShutUntil = until
	}
	j.logStep(trace.Info, "source.services", "", "the source is told to stop these services before the final copy, as chosen for this machine: "+strings.Join(names, ", ")+
		" (with the services that depend on them). If one cannot be stopped the final copy is not made and what was stopped is started again; if the cutover does not happen they are started again; after the cutover they stay stopped", trace.F{"services": names})
}

// servicesSaid takes the source's word, before its final copy reads
// anything, on what it stopped. m.mu held.
func (m *Manager) servicesSaid(j *Job, r *ServicesReport) {
	var names []string
	for i, n := range r.Stopped {
		if i == 200 {
			break
		}
		if svcName.MatchString(n) {
			names = append(names, n)
		}
	}
	j.SrcSvcStopped, j.SrcSvcHeard = names, true
	j.srcShutUntil, j.progAt = time.Time{}, time.Now() // the copy's own silence counts from here
	if j.State == "cutover" {
		j.Detail = "final pass running (the chosen services are stopped on the source)"
	}
}

// servicesNotHeard: a final copy ended well and the source never said what
// it stopped (an agent from before the setting, which does not know the
// order). Said once, as a warning: nobody should believe that the
// services were stopped. The services stay on the job, so that an order to
// start them still goes out if the cutover does not happen (the word may
// only have been lost). m.mu held.
func (m *Manager) servicesNotHeard(j *Job) {
	if len(j.SrcServices) == 0 || j.SrcSvcHeard || j.srcSvcSilent {
		return
	}
	j.srcSvcSilent = true
	ver := ""
	if src := m.Nodes[j.SourceNode]; src != nil && src.Version != "" {
		ver = " (its hcimig is " + src.Version + ")"
	}
	j.logStep(trace.Warn, "source.services", "", "THE CHOSEN SERVICES WERE NOT STOPPED, as far as hcimig knows: the source ended its final copy without saying that it stopped "+strings.Join(j.SrcServices, ", ")+
		ver+". An agent from before this setting does not know the order. What these services wrote during and after the final copy may not be on the new VM: update hcimig on the source and cut over again, or check the applications on the new VM before it takes over", trace.F{"services": j.SrcServices})
}

// svcLeftOnSource: the services that stay stopped on the old machine after
// the cutover. None once hcimig shut the source down: stopping a service
// does not change how it starts, so they start with the old machine should
// it ever be started again, and nothing stays "stopped" there. (The copy
// on the new VM starts them by itself for the same reason: neither the
// agent nor the adaptation changes a service's start type.) m.mu held.
func svcLeftOnSource(j *Job) []string {
	if r := j.RanOn; r != nil && r.How == "shutdown" && !r.To.IsZero() {
		return nil
	}
	return j.SvcLeftStopped
}

// startAgainCmd is what a person types on the source to start the services.
func startAgainCmd(names []string) string {
	var c []string
	for _, n := range names {
		c = append(c, `net start "`+n+`"`)
	}
	return strings.Join(c, " & ")
}

// srcServicesTick deals with the services that were stopped on a source
// for a cutover that is over: started again when it did not happen, left
// stopped (and said, with how to start them) when it did. While a person
// still decides about a new VM that was held back (SourceHold), and while a
// try of the final copy is pending, nothing is started. m.mu held.
func (m *Manager) srcServicesTick() {
	for _, j := range m.Jobs {
		if len(j.SrcServices) == 0 || j.State == "cutover" || j.State == "syncing" || j.RetryAt != nil || j.busy != "" || j.Stopping != nil || j.SourceHold != nil {
			continue
		}
		asked, stopped := j.SrcServices, j.SrcSvcStopped
		if j.State == "done" {
			j.SvcFinalHeard = j.SvcFinalHeard || j.SrcSvcHeard // kept for the report
			j.SrcServices, j.SrcSvcStopped, j.SrcSvcHeard = nil, nil, false
			if len(stopped) > 0 {
				j.SvcLeftStopped = stopped
				old := "On the old machine they stay stopped, as chosen, so that it does not serve beside the new VM; only to go back to it: " + startAgainCmd(stopped)
				if j.after() == "shutdown" {
					old = "The old machine is shut down at the cutover: they start with it, should it ever be started again"
				}
				j.logStep(trace.Info, "source.services", "", "the cutover is done: the new VM starts the services that were stopped before the final copy ("+strings.Join(stopped, ", ")+
					") by itself, as the old machine did (stopping them did not change how they start). "+old, trace.F{"services": stopped})
			}
			m.save()
			continue
		}
		src := m.Nodes[j.SourceNode]
		if src == nil || !src.online() {
			if !j.srcSvcWarned {
				j.srcSvcWarned = true
				names := stopped
				if len(names) == 0 {
					names = asked
				}
				j.logStep(trace.Warn, "source.services", "", "SERVICES MAY STILL BE STOPPED ON THE SOURCE: they were to be stopped before the final copy ("+strings.Join(names, ", ")+"), the cutover did not happen, and the source's agent is not reporting, so hcimig cannot start them again now. "+
					"It does as soon as the agent reports. By hand, on the source: "+startAgainCmd(names), trace.F{"services": names})
				m.save()
			}
			continue // tried again when the agent is back
		}
		j.SrcServices, j.SrcSvcStopped, j.SrcSvcHeard = nil, nil, false
		m.enqueue(src, Command{Cmd: "start-services", Job: j.ID, Pass: j.PassNo, Services: asked})
		lvl, more := trace.Info, ""
		if n := len(j.Passes); n > 0 && j.Passes[n-1].Final && j.Passes[n-1].OK {
			// The copy itself was complete and something after it failed:
			// a person may still start the new VM from it.
			lvl, more = trace.Warn, ". The final copy itself was complete: if the new VM is started from it all the same, what the source's applications write from now on is NOT on the new VM. Run the cutover again instead"
		}
		j.logStep(lvl, "source.services", "", "the cutover did not happen: the source is told to start again the services it stopped before the final copy (its own record of what it stopped decides which)"+more, trace.F{"source": src.Name, "asked": asked, "stopped": stopped})
		m.save()
	}
}

// servicesBackAtRemoval: a machine is removed from hcimig while services
// are stopped on its source for a cutover that did not happen. m.mu held.
func (m *Manager) servicesBackAtRemoval(j *Job) {
	if len(j.SrcServices) == 0 || j.State == "done" {
		return
	}
	names := j.SrcSvcStopped
	if len(names) == 0 {
		names = j.SrcServices
	}
	if src := m.Nodes[j.SourceNode]; src != nil && src.online() {
		m.enqueue(src, Command{Cmd: "start-services", Job: j.ID, Pass: j.PassNo, Services: j.SrcServices})
		m.logf("machine %s was removed from hcimig while services were stopped on its source for a cutover that did not happen: the source is told to start them again (%s)", j.Name, strings.Join(names, ", "))
	} else {
		m.logf("machine %s was removed from hcimig while services were stopped on its source for a cutover that did not happen, and its agent is not reporting: SERVICES MAY STILL BE STOPPED ON THE SOURCE, start them there: %s", j.Name, startAgainCmd(names))
	}
}
