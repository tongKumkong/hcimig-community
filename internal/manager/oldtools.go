package manager

// The OLD platform's guest tools in a migrated system (VMware Tools,
// open-vm-tools, ...): what the guest adaptation found and did (finalize.sh,
// block oldtools), and what the new system says from its first start.
//
// The adaptation says one line per product:
//
//	[finalize] RESULT oldtools=<state>|<product>|<version>|<why>
//	[finalize] RESULT oldtools=none
//
// with the states scheduled (Windows: uninstalled at the first start, by
// the vendor's own uninstaller, as the last part of the one-time script),
// removed (Linux: by the system's own package manager, during the
// adaptation), kept (stays on purpose: nothing to do), manual (hcimig does
// not uninstall it: a person does), failed and off (found; the removal is
// switched off). A scheduled uninstall reports through the job's tools
// report code (toolsreport.go), events old-start, old-ok, old-left and
// old-failed; these change the product's line in the job's old_tools and
// write to its trail, and nothing else of the job. Where no report comes
// (a new VM that cannot reach the manager is normal) the line says so
// after oldToolsWait, and where to look in the guest.
//
// Nothing here is ever done to the source: only to the copy.

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// OldTool is one product of the old platform found in the copied system
// (the API's old_tools).
type OldTool struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	// State: scheduled | removing | removed | kept | manual | failed | off
	// | not-reported.
	State string `json:"state"`
	Why   string `json:"why,omitempty"`
	// At: when the state last changed.
	At *time.Time `json:"at,omitempty"`
	// FirstStart: the uninstall runs in the new system at its first start
	// (only such a line is changed by a report from there).
	FirstStart bool `json:"first_start,omitempty"`
	// From the first start's report: the vendor uninstaller's own status,
	// how long it took, whether the cached installer was changed first
	// ("edited") or used as it was ("plain"), whether Windows wants a
	// restart to complete the removal (hcimig never restarts it), and
	// whether an address was no longer on its card afterwards.
	Exit       *int   `json:"exit,omitempty"`
	Seconds    *int   `json:"seconds,omitempty"`
	Method     string `json:"method,omitempty"`
	Restart    bool   `json:"restart,omitempty"`
	NetChanged bool   `json:"net_changed,omitempty"`
	// PS: the version of the PowerShell the uninstall ran under, as the
	// new system said it (digits and dots only). For the record of which
	// versions the script has really run on.
	PS string `json:"ps,omitempty"`
}

const (
	oldToolsMax = 8 // products kept for one job
	// Where the uninstall writes its own account in the guest.
	oldToolsLog    = `%SystemRoot%\Temp\hcimig-oldtools.log`
	oldToolsMsiLog = `%SystemRoot%\hcimig-oldtools\msiexec-uninstall.log`
	oldToolsSeg    = "; old platform tools: "
)

// oldToolsWait: how long after the new VM's start a scheduled uninstall may
// stay without a report before its line says "not reported".
var oldToolsWait = 30 * time.Minute

var oldToolStates = map[string]bool{"scheduled": true, "removed": true, "kept": true, "manual": true, "failed": true, "off": true}

// finalizeLines returns the adaptation's own lines of its record, without
// their "[finalize] " mark. A line that does not start with the mark is
// not one of them.
func finalizeLines(log string) []string {
	var out []string
	for _, l := range strings.Split(log, "\n") {
		l = strings.TrimRight(l, "\r")
		if strings.HasPrefix(l, "[finalize] ") {
			out = append(out, l[len("[finalize] "):])
		}
	}
	return out
}

// reporterPlaced: the adaptation says it placed, in the new system, what
// reports to the manager with the job's report code (the tools install's
// reporter, or the first-start script's "up"). finalize.sh,
// tools_report_place.
func reporterPlaced(log string) bool {
	for _, l := range finalizeLines(log) {
		if strings.HasPrefix(l, "guest tools: the install reports to the manager (") ||
			strings.HasPrefix(l, "first start: the new system reports to the manager (") {
			return true
		}
	}
	return false
}

// oldToolsResult is what the adaptation said of the old platform's tools:
// "" (nothing: an image older than this, or a system that was not
// adapted), "none", or its lines "state|product|version|why", cleaned, one
// per line.
func oldToolsResult(log string) string {
	const key = "RESULT oldtools="
	var out []string
	none := false
	for _, l := range finalizeLines(log) {
		if !strings.HasPrefix(l, key) {
			continue
		}
		v := l[len(key):]
		if v == "none" {
			none = true
			continue
		}
		f := strings.SplitN(v, "|", 4)
		for len(f) < 4 {
			f = append(f, "")
		}
		name := clean(f[1], 80, false)
		if !oldToolStates[f[0]] || name == "" || len(out) >= oldToolsMax {
			continue
		}
		out = append(out, strings.Join([]string{f[0], name, clean(f[2], 60, false), clean(strings.ReplaceAll(f[3], "|", " "), 400, false)}, "|"))
	}
	if len(out) > 0 {
		return strings.Join(out, "\n")
	}
	if none {
		return "none"
	}
	return ""
}

// oldToolsOf makes the job's list from a pass's result.
func oldToolsOf(res string, now time.Time) []OldTool {
	if res == "" || res == "none" {
		return nil
	}
	var out []OldTool
	for _, l := range strings.Split(res, "\n") {
		f := strings.SplitN(l, "|", 4)
		if len(f) < 4 || !oldToolStates[f[0]] {
			continue
		}
		t := now
		out = append(out, OldTool{State: f[0], Name: f[1], Version: f[2], Why: f[3], At: &t, FirstStart: f[0] == "scheduled"})
	}
	return out
}

func (o *OldTool) label() string {
	if o.Version != "" {
		return o.Name + " " + o.Version
	}
	return o.Name
}

// oldToolsNeed: this line is work for a person (the to-do of the report).
func (o *OldTool) need() bool {
	return o.State == "failed" || o.State == "manual" || o.State == "not-reported" || o.NetChanged
}

// oldToolsDetail is the piece of the job's line about the old tools, or ""
// when there is nothing to wait for and nothing to do.
func oldToolsDetail(ts []OldTool) string {
	var parts []string
	for i := range ts {
		o := &ts[i]
		switch o.State {
		case "scheduled":
			parts = append(parts, o.label()+" is uninstalled at the first start")
		case "removing":
			parts = append(parts, o.label()+" is being uninstalled in the new VM")
		case "not-reported":
			parts = append(parts, o.label()+": the new VM has not said whether it was uninstalled")
		case "failed":
			parts = append(parts, o.label()+" is still installed (its uninstall failed)")
		case "manual":
			parts = append(parts, o.label()+" is still installed: uninstall it yourself")
		case "removed":
			if o.NetChanged {
				parts = append(parts, o.label()+" was uninstalled, and an IP address is missing on its card since: look at the network of the new VM")
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return oldToolsSeg + strings.Join(parts, ", ")
}

// oldToolsSet changes j's list through f and keeps the job's line in step.
// m.mu held.
func (m *Manager) oldToolsSet(j *Job, f func()) {
	before := oldToolsDetail(j.OldTools)
	f()
	after := oldToolsDetail(j.OldTools)
	if before == after {
		return
	}
	i := strings.Index(j.Detail, oldToolsSeg)
	switch {
	case i >= 0: // also as an earlier release worded it
		rest := ""
		if k := strings.Index(j.Detail[i:], "; guest tools:"); k >= 0 {
			rest = j.Detail[i+k:]
		}
		j.Detail = j.Detail[:i] + after + rest
	case before == "" && j.State == "done":
		// Before the guest tools' piece, which is cut and written again
		// as answers come (toolsReportIn).
		if i := strings.Index(j.Detail, "; guest tools:"); i >= 0 {
			j.Detail = j.Detail[:i] + after + j.Detail[i:]
		} else {
			j.Detail += after
		}
	}
}

// oldToolsNote says after the cutover what is on the new VM of the old
// platform's tools, and starts the wait for a scheduled uninstall's word.
// m.mu held.
func (m *Manager) oldToolsNote(j *Job, started bool) {
	j.OldToolsSince = nil
	if len(j.OldTools) == 0 {
		return
	}
	j.Detail += oldToolsDetail(j.OldTools)
	now := time.Now()
	for i := range j.OldTools {
		o := &j.OldTools[i]
		switch o.State {
		case "scheduled":
			if started {
				j.OldToolsSince = &now
			}
		case "manual":
			j.addLog("old platform tools: " + o.label() + " is still installed in the new VM and hcimig does not uninstall it: " + o.Why)
		case "failed":
			j.addLog("old platform tools: " + o.label() + " could not be removed: " + o.Why)
		}
	}
}

// oldToolsFromNow: the new VM starts now for the first time (toolsFromNow). m.mu held.
func (j *Job) oldToolsFromNow() {
	for i := range j.OldTools {
		if j.OldTools[i].State == "scheduled" {
			now := time.Now()
			j.OldToolsSince = &now
			return
		}
	}
}

// oldToolsTick: a scheduled uninstall that has said nothing oldToolsWait
// after the new VM's start. Once per job; a report that comes later still
// changes the line. m.mu held.
func (m *Manager) oldToolsTick() {
	now := time.Now()
	changed := false
	for _, j := range m.Jobs {
		if j.OldToolsSince == nil || j.State != "done" {
			continue
		}
		if now.Sub(*j.OldToolsSince) < oldToolsWait {
			continue
		}
		j.OldToolsSince = nil
		m.oldToolsSet(j, func() {
			for i := range j.OldTools {
				o := &j.OldTools[i]
				if o.State != "scheduled" && o.State != "removing" {
					continue
				}
				was := o.State
				t := now
				o.State, o.At = "not-reported", &t
				o.Why = fmt.Sprintf("no report came from the new VM within %d minutes of its start (normal when it cannot reach the manager). Look in the new VM: Programs and Features shows whether %s is still installed, and %s is the log of the uninstall", int(oldToolsWait.Minutes()), o.Name, oldToolsLog)
				if was == "removing" {
					o.Why = fmt.Sprintf("the new VM reported the uninstall starting and nothing since (%d minutes after its start). Look in the new VM: Programs and Features shows whether %s is still installed, and %s is the log of the uninstall", int(oldToolsWait.Minutes()), o.Name, oldToolsLog)
				}
				msg := "old platform tools: " + o.label() + ": " + o.Why
				m.jt(j).Event(trace.Info, "oldtools.not-reported", msg, trace.F{"product": o.Name, "version": o.Version, "was": was})
				j.addLog(msg)
				changed = true
			}
		})
	}
	if changed {
		m.save()
	}
}

// oldToolsIn records one report of the uninstall in the new system (events
// old-start, old-ok, old-left, old-failed of POST /api/tools-report). It
// changes the product's line in j.OldTools, the piece of the job's line
// about it, and the trail; never the job's state, its tools state or its
// tools report. in: untrusted. m.mu held.
func (m *Manager) oldToolsIn(j *Job, ev string, in *toolsReportIn, now time.Time) {
	said := clean(in.Installer, 120, false)
	var o *OldTool
	for i := range j.OldTools {
		t := &j.OldTools[i]
		// The product's name as the adaptation gave it, alone or followed
		// by one word (its version): a longer name is another product.
		if !t.FirstStart {
			continue
		}
		if rest := strings.TrimPrefix(said, t.Name+" "); said == t.Name || (rest != said && rest != "" && !strings.ContainsAny(rest, " \t")) {
			o = t
			break
		}
	}
	vm := "the new VM"
	if j.VM != nil && j.VM.Name != "" {
		vm = fmt.Sprintf("the new VM %q", j.VM.Name)
	}
	if o == nil {
		// Not a product this job's adaptation scheduled: nothing changes.
		m.jt(j).Event(trace.Debug, "oldtools.report-dropped", "old platform tools: "+vm+" sent a report about a product whose uninstall this migration did not schedule; it changes nothing",
			trace.F{"event": ev, "product": said})
		return
	}
	// The words of the report that are understood; any other is dropped.
	stage := map[string]bool{}
	for _, s := range strings.Split(clean(in.Stage, 40, false), ",") {
		switch s {
		case "edited", "plain", "restart", "net-changed", "on-vmware", "in-use", "after-restart", "already-gone", "restarted", "folder", "locked", "timeout", "msi":
			stage[s] = true
		}
	}
	var exit *int
	if in.Exit != nil && *in.Exit > -100000 && *in.Exit < 100000 {
		e := *in.Exit
		exit = &e
	}
	var secs *int
	if in.Seconds != nil && *in.Seconds >= 0 && *in.Seconds < 1000000 {
		s := *in.Seconds
		secs = &s
	}
	ps := psVersion(in.Env["ps_version"])
	done := o.State == "removed" || o.State == "kept" || o.State == "failed"
	if ev == "old-start" && (done || o.State == "removing") {
		return // a start that arrives after the end, or twice: nothing new
	}
	f := trace.F{"event": ev, "product": o.Name, "version": o.Version, "stage": clean(in.Stage, 40, false), "tls": clean(in.TLS, 40, false), "tool": clean(in.Tool, 20, false)}
	if exit != nil {
		f["exit"] = *exit
	}
	if secs != nil {
		f["seconds"] = *secs
	}
	if ps != "" {
		f["ps_version"] = ps
	}
	if t := clean(in.Text, 12<<10, true); t != "" && ev != "old-start" {
		f["output"] = t
	}
	step, lvl, msg := "oldtools.start", trace.Info, ""
	m.oldToolsSet(j, func() {
		t := now
		o.At = &t
		if ps != "" {
			o.PS = ps
		}
		switch ev {
		case "old-start":
			o.State = "removing"
			o.Why = "its uninstall is running in the new VM (the vendor's own uninstaller, without a restart)"
			msg = fmt.Sprintf("old platform tools: %s reports the uninstall of %s starting", vm, o.label())
		case "old-ok":
			step = "oldtools.removed"
			o.State, o.Exit, o.Seconds = "removed", exit, secs
			o.Restart, o.NetChanged = stage["restart"], stage["net-changed"]
			switch {
			case stage["already-gone"]:
				o.Why = "it was no longer installed when the first start looked"
			case stage["after-restart"]:
				o.Why = "Windows restarted while its uninstall ran, and it is no longer installed"
			default:
				o.Why = "uninstalled at the first start by the vendor's own uninstaller" + exitSecs(exit, secs)
				if stage["edited"] {
					o.Method = "edited"
					o.Why += "; the cached installer was changed first so that it runs off VMware (the parts that ask the VMware host taken out)"
				} else if stage["plain"] {
					o.Method = "plain"
				}
			}
			if o.Restart {
				o.Why += "; the removal is complete at the next restart of Windows (hcimig does not restart it)"
			}
			msg = fmt.Sprintf("old platform tools: %s reports %s: %s", vm, o.label(), o.Why)
			if o.NetChanged {
				lvl = trace.Warn
				o.Why += ". Look at the network of the new VM: since the uninstall an IP address is missing on its card (" + oldToolsLog + " names it)"
				msg = fmt.Sprintf("old platform tools: %s reports %s: %s", vm, o.label(), o.Why)
			}
		case "old-left":
			step = "oldtools.left"
			o.State = "kept"
			switch {
			case stage["on-vmware"]:
				o.Why = "the new system runs on VMware: its tools stay, and their services start automatically again"
			case stage["in-use"]:
				o.Why = "a disk controller or network card of the new machine works with a VMware driver: the tools stay (their uninstall would take that driver away), and their services start automatically again"
			default:
				o.Why = "left installed at the first start (" + oldToolsLog + " says why)"
			}
			msg = fmt.Sprintf("old platform tools: %s reports %s was left installed: %s", vm, o.label(), o.Why)
		case "old-failed":
			step, lvl = "oldtools.failed", trace.Warn
			o.State, o.Exit, o.Seconds = "failed", exit, secs
			switch {
			case stage["restarted"]:
				o.Why = "Windows restarted while its uninstall ran and it is still installed; the uninstall is not started a second time"
			case stage["folder"]:
				o.Why = "the folder %SystemRoot%\\hcimig-oldtools existed and was not SYSTEM's or the Administrators', so nothing was done"
			case stage["locked"]:
				o.Why = "another program held the cached installer open for two minutes, and Windows would not have used the changed file, so the uninstall was not started"
			case stage["timeout"]:
				o.Why = "its uninstall had not ended after 45 minutes and was left running (an installer is never stopped half way)"
			default:
				o.Why = "the vendor's uninstaller did not remove it" + exitSecs(exit, secs)
			}
			if stage["edited"] {
				o.Method = "edited"
			} else if stage["plain"] {
				o.Method = "plain"
			}
			o.Why += ". Its services stay disabled. Uninstall it at the new VM's console (Programs and Features); the log of the uninstall is " + oldToolsLog + " and the installer's own log " + oldToolsMsiLog
			msg = fmt.Sprintf("old platform tools: %s reports %s is still installed: %s", vm, o.label(), o.Why)
		}
	})
	m.jt(j).Event(lvl, step, msg, f)
	if ev != "old-start" {
		j.addLog(msg)
		// The last word of this product; the wait ends when none is left.
		if !j.oldToolsOpen() {
			j.OldToolsSince = nil
			j.endToolsKey()
		}
	}
	m.save()
}

// oldToolsOpen: an uninstall at the new VM's first start has not said its
// last word yet. m.mu held.
func (j *Job) oldToolsOpen() bool {
	for i := range j.OldTools {
		if s := j.OldTools[i].State; s == "scheduled" || s == "removing" {
			return true
		}
	}
	return false
}

func exitSecs(exit, secs *int) string {
	switch {
	case exit != nil && secs != nil:
		return fmt.Sprintf(" (status %d, %d s)", *exit, *secs)
	case exit != nil:
		return fmt.Sprintf(" (status %d)", *exit)
	case secs != nil:
		return fmt.Sprintf(" (%d s)", *secs)
	}
	return ""
}

// oldToolsText: the list in the report's words w ("VMware Tools 12.3.5:
// removed").
func oldToolsText(ts []OldTool, w map[string]string) string {
	if len(ts) == 0 {
		return w["ot.none"]
	}
	var out []string
	for i := range ts {
		o := &ts[i]
		k := "ot." + o.State
		if o.State == "removed" && o.Restart {
			k = "ot.removed.restart"
		}
		out = append(out, o.label()+": "+w[k])
	}
	return strings.Join(out, "; ")
}

// oldToolsCell: the report's CSV cell: "none", "" (the adaptation did not
// say) or "product version: state; ...".
func oldToolsCell(r *reportMachine) string {
	if !r.OldToolsSaid {
		return ""
	}
	if len(r.OldTools) == 0 {
		return "none"
	}
	var out []string
	for i := range r.OldTools {
		out = append(out, r.OldTools[i].label()+": "+r.OldTools[i].State)
	}
	return strings.Join(out, "; ")
}

// psVersion: a PowerShell version as a new system reported it, kept only
// when it is digits and dots ("2.0", "5.1.17763.5830"); anything else is
// dropped.
func psVersion(s string) string {
	if s == "" || len(s) > 24 {
		return ""
	}
	for _, c := range s {
		if (c < '0' || c > '9') && c != '.' {
			return ""
		}
	}
	return s
}
