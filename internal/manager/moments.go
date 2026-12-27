package manager

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// The moments of a final copy, on the source's word.
//
// A final copy reads the source as it was at one moment: when its writes
// were paused (a Linux agent freezes its file systems), when its shadow copy
// or its snapshot was made. On a Linux agent the writes go on again when
// the new VM has every disk stored, or, with the pause kept
// (pausehold.go), when the source is off the network. From then until the
// source is off, what is written to it is on no copy (the owner's lab,
// 2026-12-11: 119 confirmed requests to a database in about a minute).
//
// A Linux agent finds the moment at the end of the copy: it reads again what
// was written meanwhile until all disks are as they were at one moment, and a
// pause that was asked for lasts only as long as the last of that
// (onemoment.go). Its opening of the source says that (late_moment).
//
// The manager takes these moments from the source's own steps as they
// arrive (source.freeze, source.vss, source.snapshot, source.open,
// source.moment, ended well; source.thaw), and keeps them on the job:
//   - WritesPaused, while the writes are paused: the job's line and its
//     group's page say "writes on the source paused since <time>";
//   - FinalMoment and FinalLetGo, for the record and the report, and for a
//     group whose next tier's final copies wait for this tier's moments
//     (appgroupcut.go);
//   - RanOn, when the source went off (or was left running): how long it
//     ran on after its final copy, said plainly in the record and the
//     report, a warning where a database was found on it.

// RanOn: a source ran on after its final copy.
type RanOn struct {
	// From: the end of the final copy's hold on the source (its writes went
	// on again) or, where nothing was paused, the moment of its view.
	From time.Time `json:"from"`
	// To: when it went off ("shut down" or "disconnect"); zero for a source
	// that is left running ("keep").
	To      time.Time `json:"to,omitempty"`
	Seconds float64   `json:"seconds"`
	// Said: nothing saw it off. To is the last that is known of it, its last
	// answer or the time at which it said that it begins to shut down. It ends
	// its services one after the other then, so it served on for longer.
	Said bool   `json:"end_said,omitempty"`
	How  string `json:"how"` // shutdown | disconnect | keep
	// Kept: its writes stayed paused until it was off the network: it did
	// not run on (From, To: the pause). Net: not its writes were paused, its
	// network was shut for everything but hcimig (netshut.go).
	Kept bool `json:"pause_kept,omitempty"`
	Net  bool `json:"net_shut,omitempty"`
	// Open: with Net: not while Windows went down (netEnds).
	Open bool `json:"net_open_at_end,omitempty"`
	// DB: the databases and directories that were running on it at the
	// final copy ("" = none), as ranOnRoles names them. Until release 142
	// the first database found, whatever its state.
	DB string `json:"database,omitempty"`
	// Advice: what keeps that from happening for this kind of source
	// (ranOnAdvice): "pause_hold" (a Linux agent), "services" (a Windows
	// agent), "shutdown" (read through its platform); "" none known.
	Advice string `json:"advice,omitempty"`
}

// ranOnRoles names the roles of j's machine whose work is lost when the
// source runs on after its final copy: databases, Exchange, shared folders and
// a domain controller's directory, only those running at the final copy (not
// "stopped" when the roles were read, and not stopped for the final copy
// with all their services). m.mu held.
func ranOnRoles(j *Job, src *Node) string {
	roles := rolesOf(j)
	if len(roles) == 0 && src != nil && src.Machine != nil {
		roles = src.Machine.Roles
	}
	stopped := map[string]bool{}
	for _, s := range append(append([]string(nil), j.SrcSvcStopped...), j.SvcLeftStopped...) {
		stopped[strings.ToUpper(s)] = true
	}
	var names []string
	for _, r := range roles {
		switch r.Kind {
		case inventory.RoleDC, inventory.RoleSQL, inventory.RoleExchange, inventory.RolePostgres, inventory.RoleMySQL, inventory.RoleOracle, inventory.RoleMongo, inventory.RoleDatabase,
			inventory.RoleRedis, inventory.RoleSAP, inventory.RoleDFSR, inventory.RoleMirror, inventory.RoleEtcd, inventory.RoleDHCP, inventory.RoleCA, inventory.RoleWINS, inventory.RoleLDS, inventory.RoleFiles, inventory.RoleVMHost:
		default:
			continue
		}
		if r.State == inventory.RoleStopped {
			continue
		}
		if len(r.Stop) > 0 {
			all := true
			for _, s := range r.Stop {
				if !stopped[strings.ToUpper(s)] {
					all = false
				}
			}
			if all {
				continue
			}
		}
		if r.Kind == inventory.RoleDC {
			names = append(names, "Active Directory (domain controller)")
			continue
		}
		names = append(names, inventory.RoleLabel(r))
	}
	return strings.Join(names, ", ")
}

// ranOnAdvice: what keeps a source of this kind from running on with its
// work after the final copy (RanOn.Advice).
func ranOnAdvice(src *Node) string {
	if src == nil || src.Machine == nil || src.Machine.BootImage {
		return ""
	}
	switch p := src.Machine.Platform; {
	case pauseHoldMachine(src):
		return "pause_hold"
	case p == "windows":
		return "services"
	case platform.IsAgentless(p):
		return "shutdown"
	}
	return ""
}

// ranOnAdviceWords: the advice in words for the record (the report has
// its own, reportwords.go "p.src.ranon.adv.*").
var ranOnAdviceWords = map[string]string{
	"pause_hold": "This machine's setting \"Keep writes paused until the source is off the network\" prevents this",
	"services":   "hcimig cannot pause the writes of a Windows machine read by its agent: have it stop the services that hold data (this machine's setting \"Services to stop for the final copy\"), or shut the machine down and migrate it powered off from the boot image",
	"shutdown":   "hcimig cannot pause the writes of a source read through its platform: have the source shut down (or taken off the network) before the final copy",
}

// momentSteps: the source's steps that end when the final copy's view of
// it is taken.
var momentSteps = map[string]string{
	"source.freeze":   "writes paused",
	"source.vss":      "shadow copy made",
	"source.snapshot": "snapshot made",
	"source.open":     "source opened",
	"source.moment":   "read to one moment",
}

// momentHowText is a value of momentSteps for people (the value itself is
// one of the API's: moment_how).
func momentHowText(how string) string {
	return strings.Replace(how, "one moment", "one point in time", 1)
}

// sourceMoment takes the source's word on its final copy's moments;
// reports whether the job changed. m.mu held.
func (m *Manager) sourceMoment(j *Job, e *trace.Event) bool {
	if e.Role != "source" || e.Pass != j.PassNo || e.Pass == 0 {
		return false
	}
	at := e.When().UTC()
	switch {
	case e.Step == "source.turn":
		return m.groupTurnSaid(j, e.Ph)
	case e.Step == "source.services" && e.Ph == trace.PhStart && e.F["stop"] != nil && j.final:
		// (Its word that they are stopped can be faster than this.)
		if !j.SrcSvcHeard || directoryNamed(j) && !containsFold(j.SrcSvcStopped, inventory.DirectoryService) {
			j.servicesStopping() // (a domain controller's directory service comes later than the others)
		}
		if j.SvcDownAt != nil && e.F["still"] != nil {
			return false // they have been since an earlier try
		}
		j.SvcDownAt = &at
		return true
	case e.Step == "source.thaw" && e.Ph != trace.PhStart:
		changed := false
		if j.WritesPaused != nil {
			j.WritesPaused = nil
			j.finalAlone()
			changed = true
		}
		if j.final && j.FinalMoment != nil && j.FinalLetGo == nil {
			j.FinalLetGo = &at
			changed = true
		}
		return changed
	case e.Ph == trace.PhOK && momentSteps[e.Step] != "" && !j.final:
		return openSaid(j, e.DurMS)
	case e.Ph == trace.PhOK && momentSteps[e.Step] != "":
		late, _ := e.F["late"].(bool)
		switch {
		case comesLate(e):
			m.groupMomentLate(j)
			if of, _ := e.F["late_of"].(string); of == "" || j.FinalMoment != nil {
				return false
			}
			// A Windows machine: its shadow copies are of now, and only the
			// volumes without one (late_of) come later. It ran on from the first;
			// what stands behind it in a group waits for the last.
			at = madeAt(e, at)
			j.FinalMoment = &at
			return true
		case e.Step == "source.moment":
			mm := momentOf(e)
			if mm == nil {
				return false
			}
			if mm.Of != "" {
				m.groupMoment(j, mm.At.UTC(), momentSteps[e.Step])
				return true
			}
			if at = mm.At.UTC(); j.FinalMoment != nil && (j.WritesPaused != nil || j.FinalLetGo != nil && !at.After(*j.FinalLetGo)) {
				return false // within a pause, which is the moment
			}
			j.FinalLetGo = nil
		case late:
			j.FinalLetGo = nil // a try after one that broke off has a pause of its own
		case j.FinalMoment != nil:
			return false
		}
		at = madeAt(e, at)
		j.FinalMoment = &at
		if e.Step == "source.freeze" {
			j.WritesPaused = &at
			if j.State == "cutover" && strings.HasPrefix(j.Detail, finalRunning) {
				j.Detail = finalRunning + "; " + pausedSinceText(at)
			}
		}
		m.groupMoment(j, at, momentSteps[e.Step])
		return true
	}
	return false
}

// madeAt: when the shadow copies were made that a step says it made some time
// before it ended at at.
func madeAt(e *trace.Event, at time.Time) time.Time {
	if ago, _ := e.F["made_s_ago"].(float64); ago > 0 && ago < 24*3600 {
		return at.Add(-time.Duration(ago * float64(time.Second)))
	}
	return at
}

// pausedSinceText: what the job and its group say while the source's writes
// are paused.
func pausedSinceText(at time.Time) string {
	return "writes on the source paused since " + clockAt(at)
}

// finalMoments: FinalMoment and FinalLetGo of one try of a final copy.
type finalMoments struct{ at, letGo *time.Time }

// finalMomentsReset: a new pass starts (startPass). m.mu held. The
// copy's LinkTrouble stays: a new pass is not progress (linktrouble.go).
func finalMomentsReset(j *Job, final bool) {
	j.WritesPaused = nil
	if final {
		// Not SrcNetShut: the next try of a cutover can find its source's
		// network shut still.
		j.FinalMoment, j.FinalLetGo, j.RanOn = nil, nil, nil
	}
}

// recordRanOn records, when the source went off (offAt) or was left
// running (offAt zero, "keep"), how long it ran on after its final copy.
// held: its writes stayed paused until then. m.mu held.
func (m *Manager) recordRanOn(j *Job, offAt time.Time, held bool) {
	if j.RanOn != nil || j.FinalMoment == nil || j.SrcOffFirst || j.SrcNetOffFirst || j.OffBeforeFinal != "" || j.CutSrc == "was-off" {
		return
	}
	src := m.Nodes[j.SourceNode]
	if src != nil && src.Machine != nil && src.Machine.BootImage {
		return // only the hcimig image runs there: its own system is off and writes nothing
	}
	how := j.after()
	r := &RanOn{How: how, DB: ranOnRoles(j, src), Advice: ranOnAdvice(src)}
	if j.SrcNetKeep && j.SrcNetShut != nil && !offAt.IsZero() {
		but := ""
		if inventory.HasRole(rolesOf(j), inventory.RoleVMHost) {
			but = ", except through the virtual machines that it runs itself"
		}
		r.Kept, r.Net, r.From, r.To = true, true, *j.SrcNetShut, offAt
		r.Seconds = offAt.Sub(r.From).Seconds()
		j.RanOn = r
		if netEnds(j) {
			r.Open = true
			j.logStep(trace.Warn, "source.ran-on", trace.PhOK, fmt.Sprintf("the source served nobody after its final copy"+but+" from %s until it began to shut down at %s (%s): its network was shut for everything but hcimig. "+
				"Windows opens it some seconds before its services and shares end: what they confirmed to a client in these seconds is not on the new VM", clockAt(r.From), clockAt(offAt), durWords(r.Seconds, nil)),
				trace.F{"from": r.From, "to": offAt, "net_shut_s": int64(r.Seconds), "how": how, "net_ends": true})
			return
		}
		j.logStep(trace.Info, "source.ran-on", trace.PhOK, fmt.Sprintf("the source served nobody after its final copy"+but+": its network was shut for everything but hcimig from %s until it was %s at %s (%s)",
			clockAt(r.From), j.offWord(how), clockAt(offAt), durWords(r.Seconds, nil)), trace.F{"from": r.From, "to": offAt, "net_shut_s": int64(r.Seconds), "how": how})
		return
	}
	if held {
		// Off the network with its pause: nothing reports the end of it.
		j.WritesPaused = nil
		r.Kept, r.From, r.To = true, *j.FinalMoment, offAt
		r.Seconds = offAt.Sub(r.From).Seconds()
		j.RanOn = r
		j.logStep(trace.Info, "source.ran-on", trace.PhOK, fmt.Sprintf("the source did not run on after its final copy: its writes stayed paused from %s until it was %s at %s (%s)",
			clockAt(r.From), j.offWord(how), clockAt(offAt), durWords(r.Seconds, nil)), trace.F{"from": r.From, "to": offAt, "paused_s": int64(r.Seconds), "how": how})
		return
	}
	r.From = *j.FinalMoment
	if j.FinalLetGo != nil {
		r.From = *j.FinalLetGo
	}
	lvl := trace.Info
	if how == "keep" {
		j.RanOn = r
		j.logStep(lvl, "source.ran-on", trace.PhOK, fmt.Sprintf("the source goes on running after its final copy (since %s), as chosen: what is written to it from then on is not on the new VM", clockAt(r.From)),
			trace.F{"from": r.From, "how": how, "database": r.DB})
		return
	}
	if offAt.Before(r.From) {
		offAt = r.From
	}
	r.To = offAt
	r.Seconds = offAt.Sub(r.From).Seconds()
	r.Said = how == "shutdown" && agentInside(src) && !(j.offWatch.useful() && j.offWatch.misses > 0)
	j.RanOn = r
	text := fmt.Sprintf("the source went on running for about %s after its final copy (from about %s to about %s, when it was %s)", durWords(r.Seconds, nil), clockAt(r.From), clockAt(notBefore(offAt)), j.offWord(how))
	if r.Said {
		text = fmt.Sprintf("the source went on running for at least %s after its final copy (from about %s until it had shut down, some time after %s)", durWords(r.Seconds, nil), clockAt(r.From), clockAt(offAt))
	}
	text += "; what was written to it in that time is not on the new VM"
	if r.DB != "" {
		lvl = trace.Warn
		text += fmt.Sprintf(". Running on it at the final copy: %s; what it confirmed to its clients in that time is lost", r.DB)
		if a := ranOnAdviceWords[r.Advice]; a != "" {
			text += ". " + a
		}
	}
	j.logStep(lvl, "source.ran-on", trace.PhOK, text, trace.F{"from": r.From, "to": offAt, "ran_on_s": int64(r.Seconds), "how": how, "database": r.DB})
}

// notBefore is t for a clock that shows seconds: never an earlier one.
func notBefore(t time.Time) time.Time { return t.Add(time.Second - time.Nanosecond) }

// ranOnUntilOff is recordRanOn for a source that said that it goes off, once
// the new VM may be started. A machine that shuts down ends its services one
// after the other after its word, and serves on meanwhile: where its address is
// looked at, it was on until the last answer, and off when the first look got
// none. m.mu held.
func (m *Manager) ranOnUntilOff(j *Job) {
	if j.srcOffAt.IsZero() || !j.srcOffOK {
		return // not said: the word that comes later, or the looks, say it (startUnsure)
	}
	off := j.srcOffAt.Add(j.srcOffIn)
	if w := j.offWatch; w.useful() && !j.srcOffHeld && !j.SrcNetKeep {
		if w.ans != nil && w.ans.At.After(off) {
			off = w.ans.At
		}
		if w.misses > 0 && w.quiet.After(off) {
			off = w.quiet
		}
	}
	m.recordRanOn(j, off.UTC(), j.srcOffHeld)
}

func (j *Job) offWord(how string) string {
	if how == "disconnect" {
		return "off the network"
	}
	return j.switchedOff()
}
