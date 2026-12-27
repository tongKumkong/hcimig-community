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
// 3. Services to stop for the final copy (job param stop_services), for
// Windows and Linux machines read by their own agent: a person's choice,
// empty by default. A shadow copy does not stop anybody from writing after
// it, and a Linux system whose writes are paused still has its databases
// open: they are recovered on the new VM, and a program that keeps its
// data in memory only has it nowhere on disk. What a person can have: the
// services that hold the data are stopped on the source right before the
// final copy, so their files are closed and nobody writes to them any more.
// Everything the earlier copies could bring over is on the new VM by then:
// the outage is that of the final copy. A Linux machine whose writes are
// recorded has them stopped when little of it is left (stopsLate). If the
// cutover does not happen they are started again (srcServicesTick,
// svcback.go); after a cutover they stay stopped.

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
func freezeInstead(j *Job, src *Node) string {
	if src == nil || src.Machine == nil {
		return "the final copy reads the source as it is"
	}
	m := src.Machine
	switch {
	case m.BootImage || m.Platform == "image":
		return "nothing runs on this source that could write (it is read from the hcimig image, or it is an image file)"
	case m.Platform == "windows" && m.NoShadows:
		s := "the agent on this Windows machine makes no shadow copies (--no-snapshot): every copy reads it while it runs. The end of the final copy reads again what was written meanwhile, until everything is from one moment"
		if netShutReady(j, src) {
			s += ". When the cutover shuts it down or takes it off the network, its network is shut for everything but hcimig before that and until it is off"
		}
		return s + ". When it is left running, what it writes after that is not on the new VM"
	case m.Platform == "windows" && directoryDown(j, src):
		s := noSetWords(j) + ". " + besideDirectory(j)
		if netShutReady(j, src) {
			s += ". When the machine is to be shut down or taken off the network at the cutover, its network is shut for everything but hcimig before that and until it is off"
		}
		return s
	case netShutReady(j, src):
		return "a Windows machine is read from one shadow copy set of all its volumes, of one point in time, with the applications' writers. When the cutover shuts it down or takes it off the network, its network is shut for everything but hcimig before that and until it is off. When it is left running, what it writes after that is not on the new VM" + directoryAlso(j, src)
	case m.Platform == "windows":
		return "a Windows machine is read from one shadow copy set of all its volumes, of one point in time, with the applications' writers. The machine keeps running, and what it writes after that is not on the new VM (see \"Services to stop for the final copy\")"
	case m.Platform == "hyperv":
		return "a Hyper-V VM that runs is read from a checkpoint that its host makes, and keeps running unless it is shut down or taken off the network first"
	case m.Platform == "nutanix" || m.Platform == "scp":
		return "a VM that runs is read from a snapshot that its platform makes, and keeps running unless it is shut down or taken off the network first"
	}
	return "this kind of source has nothing hcimig can pause"
}

// directoryAlso is what freezeInstead adds for a domain controller whose
// directory service runs on behind the shut network.
func directoryAlso(j *Job, src *Node) string {
	if !directoryRunsOn(j, src) {
		return ""
	}
	return ". Its directory service is stopped when the copy has ended. " + directoryElse(j)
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
	case netShutFits(j, src, j.after()):
		return "with the source's network shut for everything but hcimig"
	case src != nil && src.Machine != nil && (src.Machine.BootImage || src.Machine.Platform == "image"):
		return "with the source not running (its disks are read from the hcimig image)"
	case len(stopServices(j)) > 0 && stopServicesSource(src) && !stopsLate(j, src):
		return "with the chosen services stopped on the source, which otherwise keeps running"
	}
	return "while the source keeps running"
}

// finalHeld is finalCopyHold with what is known of the source now: one that is
// off, and is not shut down for this cutover, does not keep running. m.mu held.
func (m *Manager) finalHeld(j *Job) string {
	src := m.Nodes[j.SourceNode]
	if !shutdownFirst(j, src) && !disconnectFirst(j, src) && m.srcKnownOff(j) {
		return "with the source off"
	}
	return finalCopyHold(j, src)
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
	msg := "\"pause writes on the source for the final copy\" was set for this machine and is not set any more"
	if said != "" { // the command line and a batch ask for it by default
		msg = "writes on this source are not paused for the final copy"
	}
	j.logStep(trace.Info, "job.option", trace.PhOK, msg+": hcimig cannot pause the writes of this kind of source. Instead: "+freezeInstead(j, src), trace.F{"freeze": false, "platform": src.Machine.Platform})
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
	LeftOut []string `json:"left_out,omitempty"` // writers kept out of the set on purpose (Oracle's)
	Why     string   `json:"why,omitempty"`
	// Live: volumes read while Windows ran, WITHOUT a shadow copy, each
	// "D: (why)" (an agent from 2026-12-11 on; older ones send none).
	Live []string `json:"live,omitempty"`
	// Later: the volumes among Live ("D:") that are read so only because
	// Windows dropped their shadow copy during a long copy again and again.
	// The final copy reads what was written since from a shadow copy.
	Later []string `json:"later,omitempty"`
	// Settles: the volumes among Live ("D:") that the end of a final copy brings
	// to one moment. At a final copy: those it did that for, or tried to
	// (transfer.Moment).
	Settles []string `json:"settles,omitempty"`
	// ByRecord: the volumes read while Windows ran because this copy was ordered
	// so (Command.ReadLive). None of them is among Live.
	ByRecord []string `json:"by_record,omitempty"`
}

// liveBut: the volumes read live, without those of but ("D:").
func (n *ShadowNote) liveBut(but []string) []string {
	var out []string
	for _, v := range n.Live {
		in := false
		for _, l := range but {
			in = in || liveIs(v, l)
		}
		if !in {
			out = append(out, v)
		}
	}
	return out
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
		s = "one shadow copy set of " + vols + ", of one point in time, with the applications' writers"
		if len(n.Failed) > 0 {
			s += fmt.Sprintf("; %d writer(s) took part, %d did not do their part: %s", len(n.Writers), len(n.Failed), strings.Join(n.Failed, "; "))
		} else {
			s += fmt.Sprintf(" (%d took part)", len(n.Writers))
		}
	case "set":
		s = "one shadow copy set of " + vols + ", of one point in time, without the applications' writers (as after a power cut)"
	case "volumes":
		if len(n.Volumes) > 1 {
			s = "a shadow copy per volume, one after the other and seconds apart, without the applications' writers: " + vols
		} else {
			s = "a plain shadow copy without the applications' writers (as after a power cut)"
		}
	default:
		return ""
	}
	if len(n.Apart) > 0 {
		s += "; not in the set, with a shadow copy of another time: " + strings.Join(n.Apart, ", ")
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
func (m *Manager) shadowSaid(j *Job, r *Report) {
	n := r.Shadow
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
	clean.Volumes, clean.Apart, clean.Writers, clean.Failed, clean.Live = lim(n.Volumes, 64), lim(n.Apart, 64), lim(n.Writers, 64), limN(n.Failed, 64, 400), limN(n.Live, 64, 450)
	clean.Later, clean.LeftOut, clean.Settles = lim(n.Later, 64), lim(n.LeftOut, 64), lim(n.Settles, 64)
	if len(n.ByRecord) > 0 && !j.final {
		m.liveCan(j, clean)
		return // the copy says so since it was ordered (passLive); what the last one from shadow copies said of the volumes stands
	}
	j.Shadow = clean
	if len(j.Passes) > 0 {
		j.Passes[len(j.Passes)-1].Shadow = clean.Mode
	}
	if !j.final {
		m.liveSaid(j, clean)
		return
	}
	if r.Error != "" {
		return // it is not used
	}
	m.finalLiveSaid(j, clean, r.Result)
	// The volumes read live have a warning of their own; this one is about
	// those read from shadow copies.
	rest := *clean
	rest.Live = nil
	if !shadowWeak(&rest) || len(rest.Volumes)+len(rest.Apart) == 0 {
		return
	}
	names, stopped := stopServices(j), ""
	if clean.Mode != "volumes" {
		names = withoutDirectory(names) // it ran: Windows makes no set while it is stopped
	}
	if len(names) > 0 {
		stopped = " The services chosen for this machine (" + strings.Join(names, ", ") + ") were stopped before it, so what they keep was closed."
	}
	j.logStep(trace.Warn, "source.vss", "", "the final copy of this Windows machine was read from "+shadowWords(&rest)+"."+stopped+
		" An application that was running and is not among the writers that took part finds its data on the new VM as after a power cut. With volumes of different times, data kept on several volumes may not fit together. "+
		"Check such applications on the new VM before people work on it", trace.F{"mode": clean.Mode, "failed": clean.Failed, "apart": clean.Apart})
}

func clipWords(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}

// ---------------------------------------------------------------------------
// Services to stop for the final copy

// A service's own name, as "sc query" shows it after SERVICE_NAME: MSSQLSERVER,
// MSSQL$PAYROLL, "Zabbix Agent"; or a Linux unit's or init script's:
// postgresql@14-main, tomcat.service. Nothing else is taken: the names go into a
// command on the source.
var (
	winSvcName  = regexp.MustCompile(`^[A-Za-z0-9_.$#-]([A-Za-z0-9_.$#()+@ -]{0,198}[A-Za-z0-9_.$#()+@-])?$`)
	winSvcPlain = regexp.MustCompile(`^[A-Za-z0-9_.$-]{1,80}$`) // all that an agent without KnowsServiceNames takes
	unitSvcName = regexp.MustCompile(`^[A-Za-z0-9_.:@\\][A-Za-z0-9_.:@\\-]{0,199}$`)
)

func svcName(n string) bool { return winSvcName.MatchString(n) || unitSvcName.MatchString(n) }

const svcMax = 20

// parseStopServices reads a list of service names: separated by commas,
// semicolons or lines (and blanks: namesApart).
func parseStopServices(s string) ([]string, error) {
	var out []string
	for _, n := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == '\t' || r == '\n' || r == '\r' }) {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		for _, w := range strings.Fields(n) {
			if !svcName(n) && !svcName(w) {
				return nil, errSvcName(n, "its own name, without quotes: on Windows what \"sc query\" shows after SERVICE_NAME, on Linux what systemctl shows")
			}
		}
		if !containsFold(out, n) {
			out = append(out, n)
		}
	}
	if len(out) > svcMax {
		return nil, fmt.Errorf("stop_services: at most %d services", svcMax)
	}
	return out, nil
}

// namesApart: a blank can be a part of a Windows service's name. It parts two names on
// a Linux, for an agent that takes no such name, and where one of the words is a
// service known on this source and the whole is not. (Of what is left the agent looks
// whether it is one or two.)
func namesApart(src *Node, names []string) []string {
	known := StopServiceCandidates(src)
	var out []string
	for _, n := range names {
		words, one := strings.Fields(n), takesNames(src)
		for _, w := range words {
			one = one && !containsFold(known, w)
		}
		if one || containsFold(known, n) {
			words = []string{n}
		}
		for _, w := range words {
			if !containsFold(out, w) {
				out = append(out, w)
			}
		}
	}
	return out
}

// takesNames: the agent of this Windows takes every name of winSvcName.
func takesNames(src *Node) bool {
	return src != nil && src.Machine != nil && src.Machine.Platform == "windows" && contains(src.Knows, KnowsServiceNames)
}

// stopServices: the services a person chose to have stopped on the source
// before the final copy.
func stopServices(j *Job) []string {
	out, _ := parseStopServices(j.Params["stop_services"])
	return out
}

// stopServicesSource: can services be stopped on this source? A Windows or
// Linux machine with the hcimig agent on its own system; a Linux agent from
// before 2026-12-24 stops nothing.
func stopServicesSource(src *Node) bool {
	if src == nil || src.Machine == nil || src.Machine.BootImage {
		return false
	}
	return src.Machine.Platform == "windows" || src.Machine.Platform == "linux" && contains(src.Knows, KnowsServices)
}

// stopsLate: the services chosen on j run on while its final copy reads, and
// are stopped when little of it is left: the agent knows how, and this
// machine's writes are recorded. m.mu held.
func stopsLate(j *Job, src *Node) bool {
	return liveLinux(src) && contains(src.Knows, KnowsLateStop) && (j.OneMoment == nil || len(j.OneMoment.Disks) == 0)
}

// stopServicesFit: these services can be stopped on this source, as far as
// can be said before it is asked.
func stopServicesFit(src *Node, names []string) error {
	if len(names) == 0 {
		return nil
	}
	if !stopServicesSource(src) {
		return errStopServices(src)
	}
	rule, how := winSvcName, "the name \"sc query\" shows after SERVICE_NAME, such as MSSQLSERVER or MSSQL$PAYROLL"
	if src.Machine.Platform == "linux" {
		rule, how = unitSvcName, "the name systemctl shows, such as postgresql@14-main"
	}
	for _, n := range names {
		if !rule.MatchString(n) {
			return errSvcName(n, how)
		}
		if rule == winSvcName && !winSvcPlain.MatchString(n) && !takesNames(src) {
			return fmt.Errorf("stop_services: the hcimig agent on this machine is too old for a service with the name %q: update it first (hcimig updates an installed agent by itself)", clipWords(n, 40))
		}
	}
	return nil
}

func errSvcName(n, how string) error {
	return fmt.Errorf("stop_services: %q is not a service's name: give %s", clipWords(n, 40), how)
}

// errStopServices: why nothing can be stopped on this source.
func errStopServices(src *Node) error {
	if src != nil && src.Machine != nil && src.Machine.Platform == "linux" && !src.Machine.BootImage {
		return errors.New("stop_services: the hcimig agent on this machine is older than this setting for Linux: update it first (hcimig updates an installed agent by itself)")
	}
	return errors.New("stop_services: only for a machine with the hcimig agent on its own system (a VM read through its platform is shut down or disconnected before the final copy instead: source_after)")
}

// StopServiceCandidates: the services of this source that a person is
// offered for "Services to stop for the final copy". The one entry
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
		if stopServicesFit(src, []string{n}) == nil {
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
			return "", errors.New(`stop_services: a list of service names, e.g. ["MSSQLSERVER", "SQLSERVERAGENT"] or ["postgresql"], or [] for none`)
		}
	} else {
		one = strings.Join(many, ",")
	}
	names, err := parseStopServices(one)
	if err != nil {
		return "", err
	}
	names = namesApart(m.Nodes[j.SourceNode], names)
	if err := stopServicesFit(m.Nodes[j.SourceNode], names); err != nil {
		return "", err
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
	j.SrcSvcAgain, j.srcSvcTold, j.SrcSvcStay, j.svcLookID = "", false, "", "" // this copy reads what they wrote since the one before
	names := stopServices(j)
	if len(names) == 0 {
		return
	}
	if !stopServicesSource(src) {
		j.logStep(trace.Warn, "source.services", "", "services were chosen to be stopped before the final copy ("+strings.Join(names, ", ")+") and nothing is stopped: "+strings.TrimPrefix(errStopServices(src).Error(), "stop_services: "), nil)
		return
	}
	c.StopServices, c.ServicesAlone = names, int(servicesAlone/time.Second)
	j.SrcServices = names
	j.srcSvcWarned, j.srcSvcSilent, j.SrcSvcHeard, j.srcSvcAsked = false, false, false, svcOrder{}
	if len(j.SrcSvcStopped) == 0 {
		j.SvcDownAt = nil // else they may still be, since an earlier try
	}
	when := "before the final copy"
	if stopsLate(j, src) {
		when = "when little of the final copy is left to read"
	}
	if directoryRunsOn(j, src) {
		when += " (" + inventory.DirectoryService + ": once that copy has ended, when the network could be shut for it)"
	}
	if !contains(src.Knows, KnowsLateStop) {
		j.servicesStopping() // at once (one that stops them late says when it begins)
	}
	j.logStep(trace.Info, "source.services", "", "the source is told to stop these services "+when+", as chosen for this machine: "+strings.Join(names, ", ")+
		" (with the services that depend on them). If one cannot be stopped the final copy is not made and what was stopped is started again; if the cutover does not happen they are started again; after the cutover they stay stopped", trace.F{"services": names})
}

// servicesStopping: the source stops services now. That takes its time (a
// database writes out what it holds): not a dead copy while it may still be
// going on (passwatch.go). m.mu held.
func (j *Job) servicesStopping() {
	if until := time.Now().Add(srcShutAllow); until.After(j.srcShutUntil) {
		j.srcShutUntil = until
	}
}

// servicesSaid takes the source's word on what it stopped for its final
// copy, given when that is done. m.mu held.
func (m *Manager) servicesSaid(j *Job, r *ServicesReport) {
	var names []string
	for i, n := range r.Stopped {
		if i == 200 {
			break
		}
		if svcName(n) {
			names = append(names, n)
		}
	}
	j.SrcSvcStopped, j.SrcSvcHeard, j.SrcSvcAgain = names, true, ""
	if len(j.SrcServices) == 0 {
		// The word that they run again came when this copy was ordered already
		// (servicesBackSaid): it has stopped them once more.
		j.SrcServices = names
	}
	j.srcShutUntil, j.progAt = time.Time{}, time.Now() // the copy's own silence counts from here
	if j.State == "cutover" {
		j.Detail = finalRunning + " (the chosen services are stopped on the source)"
		if directoryNamed(j) && !containsFold(names, inventory.DirectoryService) {
			j.Detail = finalRunning + " (stopped on the source so far: " + clipWords(strings.Join(firstList(names, []string{"none"}), ", "), 200) + ")"
		}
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
	j.logStep(trace.Warn, "source.services", "", "the chosen services were not stopped, as far as hcimig knows: the source ended its final copy without saying that it stopped "+strings.Join(j.SrcServices, ", ")+
		ver+". An agent from before this setting does not know the order. What these services wrote during and after the final copy may not be on the new VM: update hcimig on the source and cut over again, or check the applications on the new VM before it takes over", trace.F{"services": j.SrcServices})
}

// svcLeftOnSource: the services that stay stopped on the old machine after
// the cutover. None once hcimig shut the source down: stopping a service
// does not change how it starts, so they start with the old machine should
// it ever be started again, and nothing stays "stopped" there. (The copy
// on the new VM starts them by itself for the same reason: neither the
// agent nor the adaptation changes a service's start type; its first start
// starts them, finalize.sh win_back_services.) m.mu held.
func svcLeftOnSource(j *Job) []string {
	if r := j.RanOn; r != nil && r.How == "shutdown" && !r.To.IsZero() {
		return nil
	}
	return j.SvcLeftStopped
}

// startAgainCmd is what a person types on j's source to start the services.
func (m *Manager) startAgainCmd(j *Job, names []string) string {
	goos := "windows"
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil {
		goos = src.Machine.Platform
	}
	return StartServicesBy(goos, names)
}

// srcServicesTick deals with the services that were stopped on a source
// for a cutover that is over: started again when it did not happen, left
// stopped (and said, with how to start them) when it did. While that is open
// (svcUndecided) nothing is started, and a cutover that waits for its source's word
// on them asks for it. m.mu held.
func (m *Manager) srcServicesTick() {
	for _, j := range m.Jobs {
		if len(j.SrcServices) == 0 || svcUndecided(j) {
			m.servicesAskAgain(j, false)
			continue
		}
		asked, stopped := j.SrcServices, j.SrcSvcStopped
		if j.State == "done" {
			j.SvcFinalHeard = j.SvcFinalHeard || j.SrcSvcHeard // kept for the report
			j.SrcServices, j.SrcSvcStopped, j.SrcSvcHeard = nil, nil, false
			if len(stopped) > 0 {
				j.SvcLeftStopped = stopped
				old := "On the old machine they stay stopped, as chosen, so that it does not serve beside the new VM; only to go back to it: " + m.startAgainCmd(j, stopped)
				if j.after() == "shutdown" {
					old = "The old machine is shut down at the cutover: they start with it, should it ever be started again"
				}
				how := "by itself, as the old machine did"
				if n := len(j.Passes); n > 0 && strings.Contains(j.Passes[n-1].Finalize, "the first start starts the services") {
					how = "at its first start, as soon as its network is set" // finalize.sh, win_back_services
				}
				j.logStep(trace.Info, "source.services", "", "the cutover is done: the new VM starts the services that were stopped for the final copy ("+strings.Join(stopped, ", ")+
					") "+how+" (stopping them did not change how they start). "+old, trace.F{"services": stopped})
			}
			m.save()
			continue
		}
		j.lostGone() // they run from here
		src := m.Nodes[j.SourceNode]
		if src == nil || !src.online() {
			if !j.srcSvcWarned {
				j.srcSvcWarned = true
				names := firstList(stopped, asked)
				why, hand := "the source's agent is not reporting in, so hcimig cannot start them again now. It does so as soon as the agent reports in", "To do it yourself, on the source: "+m.startAgainCmd(j, names)
				if agentRemovedBy(src, j) {
					// Its record of them went with it: an hcimig that is
					// installed there again does not know them.
					why = "hcimig was told to remove itself from the source, so nobody may be left there to start them again"
					if !strings.Contains(j.Detail, hand) {
						j.Detail += ". Services may still be stopped on the source (" + strings.Join(names, ", ") + "). " + hand
					}
				}
				j.logStep(trace.Warn, "source.services", "", "services may still be stopped on the source: they were to be stopped for the final copy ("+strings.Join(names, ", ")+"), the cutover did not happen, and "+why+". "+hand, trace.F{"services": names})
				m.save()
			}
			continue // tried again when the agent is back
		}
		if !j.srcSvcAsked.due(j.ID, "start-services", m.now()) {
			continue
		}
		m.enqueue(src, Command{Cmd: "start-services", Job: j.ID, Pass: j.PassNo, Services: asked})
		if len(stopped) > 0 || !j.SrcSvcHeard { // (heard, and none: it had stopped nothing)
			j.toldToRun()
		}
		if !contains(src.Knows, KnowsServices) {
			j.SrcServices, j.SrcSvcStopped, j.SrcSvcHeard = nil, nil, false // it does not say what became of it
		} else if j.srcSvcAsked.times > 1 {
			continue // not answered yet: the same order again
		}
		lvl, what, more := trace.Info, "the cutover did not happen", ""
		if j.ThenCutover {
			what = "the final copy broke off, and an ordinary one runs before the next" // retryFromTheCopy
		}
		if n := len(j.Passes); n > 0 && j.Passes[n-1].Final && j.Passes[n-1].OK {
			// The copy itself was complete and something after it failed:
			// a person may still start the new VM from it.
			lvl, more = trace.Warn, ". The final copy itself was complete: if the new VM is started from it anyway, what the source's applications write from now on is not on the new VM. Cut over again instead"
		}
		j.logStep(lvl, "source.services", "", what+": the source is told to start again the services it stopped for the final copy (its own record of what it stopped decides which)"+more, trace.F{"source": src.Name, "asked": asked, "stopped": stopped})
		m.save()
	}
}

// servicesBackAtRemoval: a machine is removed from hcimig while services
// are stopped on its source for a cutover that did not happen. m.mu held.
func (m *Manager) servicesBackAtRemoval(j *Job) {
	if len(j.SrcServices) == 0 || j.State == "done" && !handOverOpen(j) {
		return
	}
	names := j.SrcSvcStopped
	if len(names) == 0 {
		names = j.SrcServices
	}
	if src := m.Nodes[j.SourceNode]; src != nil && src.online() {
		src.svcOrder.due(j.ID, "start-services", m.now())
		m.enqueue(src, Command{Cmd: "start-services", Job: j.ID, Pass: j.PassNo, Services: j.SrcServices})
		m.logf("machine %s was removed from hcimig while services were stopped on its source for a cutover that did not happen: the source is told to start them again (%s)", j.Name, strings.Join(names, ", "))
	} else {
		m.logf("machine %s was removed from hcimig while services were stopped on its source for a cutover that did not happen, and its agent is not reporting in: services may still be stopped on the source, start them there: %s", j.Name, m.startAgainCmd(j, names))
	}
}
