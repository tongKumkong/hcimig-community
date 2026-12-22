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
// The manager takes these moments from the source's own steps as they
// arrive (source.freeze, source.vss, source.snapshot, source.open, ended
// well; source.thaw), and keeps them on the job:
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
	How     string    `json:"how"` // shutdown | disconnect | keep
	// Kept: its writes stayed paused until it was off the network: it did
	// not run on (From, To: the pause).
	Kept bool `json:"pause_kept,omitempty"`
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
// source runs on after its final copy: databases, Exchange and a domain
// controller's directory, only those running at the final copy (not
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
		case inventory.RoleDC, inventory.RoleSQL, inventory.RoleExchange, inventory.RolePostgres, inventory.RoleMySQL, inventory.RoleOracle, inventory.RoleMongo:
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
	"pause_hold": "Keeping the writes paused until the source is off the network (setting pause_hold) prevents this",
	"services":   "hcimig cannot pause the writes of a Windows machine read by its agent: stop the applications' services before the final copy (this machine's setting \"Services to stop before the final copy\"), or shut the machine down and migrate it powered off from the boot image",
	"shutdown":   "hcimig cannot pause the writes of a source read through its platform: have the source shut down (or taken off the network) BEFORE the final copy",
}

// momentSteps: the source's steps that end when the final copy's view of
// it is taken.
var momentSteps = map[string]string{
	"source.freeze":   "writes paused",
	"source.vss":      "shadow copy made",
	"source.snapshot": "snapshot made",
	"source.open":     "source opened",
}

// sourceMoment takes the source's word on its final copy's moments;
// reports whether the job changed. m.mu held.
func (m *Manager) sourceMoment(j *Job, e *trace.Event) bool {
	if e.Role != "source" || e.Pass != j.PassNo || e.Pass == 0 {
		return false
	}
	at := e.When().UTC()
	switch {
	case e.Step == "source.thaw" && e.Ph != trace.PhStart:
		changed := false
		if j.WritesPaused != nil {
			j.WritesPaused = nil
			if strings.HasPrefix(j.Detail, "final pass running; ") {
				j.Detail = "final pass running"
			}
			changed = true
		}
		if j.final && j.FinalMoment != nil && j.FinalLetGo == nil {
			j.FinalLetGo = &at
			changed = true
		}
		return changed
	case e.Ph == trace.PhOK && momentSteps[e.Step] != "" && j.final:
		if j.FinalMoment != nil {
			return false
		}
		j.FinalMoment = &at
		if e.Step == "source.freeze" {
			j.WritesPaused = &at
			if j.State == "cutover" && strings.HasPrefix(j.Detail, "final pass running") {
				j.Detail = "final pass running; " + pausedSinceText(at)
			}
		}
		m.groupMoment(j, at, momentSteps[e.Step])
		return true
	}
	return false
}

// pausedSinceText: what the job and its group say while the source's writes
// are paused.
func pausedSinceText(at time.Time) string {
	return "writes on the source paused since " + clockAt(at)
}

// finalMomentsReset: a new pass starts (startPass). m.mu held. The
// copy's LinkTrouble stays: a new pass is not progress (linktrouble.go).
func finalMomentsReset(j *Job, final bool) {
	j.WritesPaused = nil
	if final {
		j.FinalMoment, j.FinalLetGo, j.RanOn = nil, nil, nil
	}
}

// recordRanOn records, when the source went off (offAt) or was left
// running (offAt zero, "keep"), how long it ran on after its final copy.
// held: its writes stayed paused until then. m.mu held.
func (m *Manager) recordRanOn(j *Job, offAt time.Time, held bool) {
	if j.RanOn != nil || j.FinalMoment == nil || j.SrcOffFirst || j.SrcNetOffFirst || j.OffBeforeFinal != "" {
		return
	}
	src := m.Nodes[j.SourceNode]
	if src != nil && src.Machine != nil && src.Machine.BootImage {
		return // only the hcimig image runs there: its own system is off and writes nothing
	}
	how := j.after()
	r := &RanOn{How: how, DB: ranOnRoles(j, src), Advice: ranOnAdvice(src)}
	if held {
		// Off the network with its pause: nothing reports the end of it.
		j.WritesPaused = nil
		r.Kept, r.From, r.To = true, *j.FinalMoment, offAt
		r.Seconds = offAt.Sub(r.From).Seconds()
		j.RanOn = r
		j.logStep(trace.Info, "source.ran-on", trace.PhOK, fmt.Sprintf("the source did not run on after its final copy: its writes stayed paused from %s until it was %s at %s (%s)",
			clockAt(r.From), offWord(how), clockAt(offAt), durWords(r.Seconds, nil)), trace.F{"from": r.From, "to": offAt, "paused_s": int64(r.Seconds), "how": how})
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
	j.RanOn = r
	text := fmt.Sprintf("the source went on running for %s after its final copy (from %s to %s, when it was %s); what was written to it in that time is not on the new VM",
		durWords(r.Seconds, nil), clockAt(r.From), clockAt(offAt), offWord(how))
	if r.DB != "" {
		lvl = trace.Warn
		text += fmt.Sprintf(". Running on it at the final copy: %s; what it confirmed to its clients in that time is lost", r.DB)
		if a := ranOnAdviceWords[r.Advice]; a != "" {
			text += ". " + a
		}
	}
	j.logStep(lvl, "source.ran-on", trace.PhOK, text, trace.F{"from": r.From, "to": offAt, "ran_on_s": int64(r.Seconds), "how": how, "database": r.DB})
}

func offWord(how string) string {
	if how == "disconnect" {
		return "off the network"
	}
	return "shut down"
}
