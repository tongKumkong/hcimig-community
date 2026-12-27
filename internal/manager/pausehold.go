package manager

import (
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// The pause held until the source is off the network (owner, 2026-12-10:
// "for linux show freezes disk + shutdown as an option").
//
// An agent on a Linux system can pause every write for the final copy
// (Job.Freeze). Until now the pause ended when the new VM had every disk
// stored, and the source was shut down, or taken off the network, only
// after the adaptation and the switch of the new VM to its own disk: for a
// minute or more the source ran on, on the network, and what reached it
// then is on no copy.
//
// With the job's setting pause_hold=on, and "shut down" or "disconnect"
// chosen for the source, the agent keeps the pause after the copy
// (Command.HoldPause, Report.Paused, Job.SrcPaused). At the manager's
// order it takes its network cards down while the writes are still paused,
// releases them only then, and goes on as always: it removes itself and
// shuts the machine down, or switches its networking off for good. So no
// write that the source confirmed to anyone over the network after the
// final copy is missing on the new VM: while the pause lasts nothing can be
// written, and when it ends no answer leaves the machine any more. A
// request that arrived during the pause and waited is written on the
// source at the release, unanswered: its sender has no confirmation. What
// the machine writes by itself between the release and its shutdown is not
// on the new VM either, as with every shutdown.
//
// The price is that programs on the source wait for the whole of that time
// (the adaptation, the switch, a hand-over to SCP), and that hcimig removes
// itself where it cannot report any more: the manager records that it was
// to (UninstallResult.State "after-off"), not that it did.
//
// A source must never stay paused for a cutover that does not happen. The
// manager says "release-source" as soon as the job is not in its cutover
// any more (srcPauseTick). The agent does not rely on that: it lets the
// writes go on by itself when it has not reached the manager for two
// minutes, when no order came for fifteen, when another copy is ordered,
// and when it is stopped; and the guard process of every pause ends it at
// its time limit, and when the agent dies.
//
// Off by default: the option holds a production system for longer than the
// copy, and it is new. It is PRESELECTED where the copy would otherwise
// lose confirmed work (owner's lab, 2026-12-11: a group cutover with it off
// lost 119 confirmed requests to its database, the source running on for
// about a minute after its final copy; with it on none of 5,904): a Linux
// source with the agent on its own system, its writes paused for the final
// copy, "shut down" or "disconnect" chosen, and a database found on it or
// the machine in an application group (pauseHoldPreset). A person's own
// choice, on or off, always wins (pause_hold=on|off, with who and when in
// Job.PauseHoldBy, PauseHoldAt); an explicit value is never changed by the
// preselection.

// pausedHow is added to the order a paused source gets.
const pausedHow = ": its network cards go down first, while its writes are still paused as they were for the final copy, and the pause is released only then: no write that the source confirmed to anyone over the network after the final copy is missing on the new VM, except what a program keeps only in memory (what was waiting to be written is written on the source then, unanswered)"

// holdPause: does the final copy of j keep the source's writes paused until
// the source is taken off the network?
func holdPause(j *Job, src *Node) bool {
	if !pauseHoldFits(j, src, j.after()) {
		return false
	}
	switch j.Params["pause_hold"] {
	case "on":
		return true
	case "off":
		return false
	}
	return pauseHoldPreset(j, src) != ""
}

// pauseHoldFits: the pause can be kept until the source is off the network
// for j with after chosen for its source.
func pauseHoldFits(j *Job, src *Node, after string) bool {
	if !j.Freeze {
		return false
	}
	if after != "shutdown" && after != "disconnect" {
		return false // a source that stays in use is not kept waiting
	}
	return pauseHoldMachine(src)
}

// pauseHoldMachine: the agent on the machine itself, on Linux. A reader of
// a VM pauses nothing there, and a machine started from the hcimig image
// runs nothing.
func pauseHoldMachine(src *Node) bool {
	return src != nil && src.Machine != nil && src.Machine.Platform == "linux" && !src.Machine.BootImage
}

// pauseHoldPreset: why the pause is kept until the source is off the
// network for j when no person chose ("": it is not). The rest of what it
// needs (pauseHoldFits) is not asked here.
func pauseHoldPreset(j *Job, src *Node) string {
	if db := dbRoleOf(j, src); db != "" {
		return db + " was found on it"
	}
	if j.AppGroup != "" {
		return "it is in application group " + j.AppGroup
	}
	return ""
}

// dbRoleOf names the first database found on j's machine, or its mirrored disks: what is
// written after the final copy is on the other machine ("": none).
func dbRoleOf(j *Job, src *Node) string {
	roles := rolesOf(j)
	if len(roles) == 0 && src != nil && src.Machine != nil {
		roles = src.Machine.Roles
	}
	for _, r := range roles {
		switch r.Kind {
		case inventory.RolePostgres, inventory.RoleMySQL, inventory.RoleOracle, inventory.RoleMongo, inventory.RoleDatabase, inventory.RoleSQL, inventory.RoleEtcd, inventory.RoleMirror:
			return inventory.RoleLabel(r)
		}
	}
	return ""
}

// PauseHoldView is a job's pause_hold as the API shows it.
type PauseHoldView struct {
	// Fits: it can be kept for this machine (a Linux agent on its own
	// system, writes paused, "shut down" or "disconnect" chosen).
	Fits bool `json:"fits"`
	// On: it will be kept at the cutover.
	On bool `json:"on"`
	// Chosen: "on" | "off" when a person chose (By, At: who and when, ""
	// for a value set before that was recorded), "" when not.
	Chosen string     `json:"chosen"`
	By     string     `json:"by,omitempty"`
	At     *time.Time `json:"at,omitempty"`
	// Preset: why hcimig preselects it for this machine ("" = it does not);
	// said whatever is chosen for the source, so that a dialog can apply
	// it when "shut down" or "disconnect" is picked there.
	Preset string `json:"preset,omitempty"`
	// Machine: the machine is one where it can be kept at all (a Linux
	// agent on its own system), whatever is chosen now.
	Machine bool `json:"machine"`
}

// pauseHoldView: m.mu held.
func pauseHoldViewOf(j *Job, src *Node) *PauseHoldView {
	v := &PauseHoldView{Fits: pauseHoldFits(j, src, j.after()), On: holdPause(j, src), Chosen: j.Params["pause_hold"], By: j.PauseHoldBy, At: j.PauseHoldAt,
		Machine: pauseHoldMachine(src)}
	if v.Machine {
		v.Preset = pauseHoldPreset(j, src)
	}
	return v
}

// pauseHoldLine: what the start of a cutover records about the choice. ""
// where the pause cannot be kept.
func pauseHoldLine(j *Job, src *Node) (string, bool) {
	if !pauseHoldFits(j, src, j.after()) {
		return "", false
	}
	who := "a person"
	if j.PauseHoldBy != "" {
		who = j.PauseHoldBy
	}
	if j.PauseHoldAt != nil {
		who += " on " + j.PauseHoldAt.UTC().Format("2006-01-02 15:04Z")
	}
	switch j.Params["pause_hold"] {
	case "on":
		return "the source's writes stay paused after the final copy until it is off the network: chosen by " + who, true
	case "off":
		return "the source's writes are not kept paused until it is off the network: turned off by " + who + ". It runs on between the end of its final copy and going off, and what reaches it then is not on the new VM", false
	}
	if why := pauseHoldPreset(j, src); why != "" {
		return "the source's writes stay paused after the final copy until it is off the network: preselected by hcimig because " + why + " (to turn it off: this machine's setting \"Keep writes paused until the source is off the network\")", true
	}
	return "", false
}

// sourcePaused takes the source's word, with the end of its final copy,
// that its writes are still paused. m.mu held.
func (m *Manager) sourcePaused(j *Job) {
	if j.SrcPaused {
		return
	}
	j.SrcPaused = true
	j.logStep(trace.Info, "source.freeze", trace.PhOK, "the source's writes stay paused, as chosen, until it is off the network: nothing is written on it between the final copy and that. "+
		"It lets them go on by itself if this manager is not reached for 2 minutes or no order comes for 15", nil)
	m.save()
}

// takePaused is asked when the source gets its order at the end of the
// cutover: is the source still paused for it? The answer is taken once. A
// pause that was asked for and is not there is said. m.mu held.
func (m *Manager) takePaused(j *Job, src *Node, off bool) bool {
	held, asked := j.SrcPaused, j.pauseAsked
	j.SrcPaused, j.pauseAsked = false, false
	if held && !off {
		// Cannot be chosen so (holdPause); the source is not left waiting.
		if src != nil {
			m.enqueue(src, Command{Cmd: "release-source", Job: j.ID, Pass: j.PassNo})
		}
		return false
	}
	if asked && !held && off && src != nil {
		j.logStep(trace.Warn, "source.freeze", trace.PhSkip, "the pause of the source's writes was not kept until now, although that was chosen: it ended before this order. "+
			"What reached the source since then is not on the new VM. The agent on it says when and why in the lines above; one older than this option does not know it and ends the pause when the new VM has every disk stored (update it)", trace.F{"source": src.Name})
	}
	return held
}

// srcPauseTick lets the writes go on, on sources that were kept paused for
// a cutover that is over without having taken them off the network. m.mu
// held.
func (m *Manager) srcPauseTick() {
	m.netShutTick()
	for _, j := range m.Jobs {
		if !j.SrcPaused || j.State == "cutover" {
			continue
		}
		j.SrcPaused = false
		if src := m.Nodes[j.SourceNode]; src != nil {
			m.enqueue(src, Command{Cmd: "release-source", Job: j.ID, Pass: j.PassNo})
			j.logStep(trace.Info, "source.thaw", trace.PhStart, "the cutover did not take the source off the network: the source, whose writes were still paused for that, is told to let them go on "+
				"(it does so by itself when it does not reach this manager for 2 minutes)", trace.F{"source": src.Name})
		}
		m.save()
	}
}
