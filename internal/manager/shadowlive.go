package manager

// Volumes of a Windows machine read WITHOUT a shadow copy.
//
// A Windows agent reads every NTFS/ReFS volume from a shadow copy. When
// none can be made or opened for a volume (the Volume Shadow Copy service
// is off or refuses, the volume has no room for one, a volume of several
// pieces cannot be laid onto its disks), the agent reads it while Windows
// runs and says so (ShadowNote.Live). Until 2026-12-11 that was only a
// WARNING line of the agent: the copy's summary still said "a shadow copy
// per volume", and a cutover went on.
//
// Now:
//   - the record and the report say which volumes, and why;
//   - when the last regular copy read a volume that way, a cutover is
//     refused with the reason (as for a domain controller, roles.go),
//     unless a person accepts it (accept-live yes: who and when are kept),
//     or the machine is copied powered off from the boot image (its disks
//     are then read with Windows not running). hcimig cannot shut an agent
//     source down before its final copy: the agent reads it from inside;
//   - a final copy does not read a volume that way when the copy before it
//     had a shadow copy of it (Command.NeedShadow): nothing is half way at
//     that point, so it ends before it reads, the services stopped for it are
//     started again, and the cutover says that it did not happen and why. Only
//     a backup making its own shadow copy is in the way: the cutover waits
//     (held.go). Until 2026-12-24 the cutover went on with a warning, as it
//     still does with an agent from before then; the check after the cutover
//     then says "needs a look".
//
// An agent that sends no such list (older than 2026-12-11): nothing changes.
//
// A volume whose shadow copies Windows drops again and again, because its
// storage area does not last through a copy of days, is read live until such
// a copy got through (source/shadowloss.go) and holds no cutover: the final
// copy is short and reads what was written since from a shadow copy
// (ShadowNote.Later).

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// ShadowLive is Job.ShadowLive.
type ShadowLive struct {
	// Volumes: as the agent said them, "D: (why)".
	Volumes []string  `json:"volumes"`
	At      time.Time `json:"at"`   // when the copy said it
	Pass    int       `json:"pass"` // which copy
	// A person's word to cut over as it is.
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
	AcceptedBy string     `json:"accepted_by,omitempty"`
}

// liveWords: the volumes read live, for the record and the report.
func liveWords(live []string) string {
	return "read while Windows was running, without a shadow copy: " + strings.Join(live, "; ") + ". What was being written at that time may not fit together"
}

// liveLabels: the volumes' names alone ("D:"), to tell whether two copies
// read the same volumes live.
func liveLabels(live []string) string {
	var l []string
	for _, v := range live {
		if i := strings.Index(v, " ("); i > 0 {
			v = v[:i]
		}
		l = append(l, v)
	}
	return strings.Join(l, ", ")
}

// needShadow: the volumes a final copy must have a shadow copy of: those the
// copy before it had one of, and those whose turn is the final copy (Later).
func needShadow(j *Job) []string {
	n := j.Shadow
	if n == nil {
		return nil
	}
	return append(append(append([]string(nil), n.Volumes...), n.Apart...), n.Later...)
}

// liveSaid takes a copy's word on the volumes it read live. m.mu held.
func (m *Manager) liveSaid(j *Job, n *ShadowNote) {
	if j.final {
		if len(n.Live) > 0 {
			j.logStep(trace.Warn, "source.vss", "", "the final copy of this Windows machine was "+liveWords(n.Live)+
				" on the new VM. The cutover goes on; its check afterwards asks for a look: check the applications that keep data on "+liveLabels(n.Live)+" before the new VM takes over their work",
				trace.F{"live": n.Live, "final": true})
		}
		return
	}
	old, live := j.ShadowLive, n.holding()
	if len(live) == 0 {
		if old != nil {
			how := "this copy read every volume from a shadow copy"
			if len(n.Later) > 0 {
				how = "every volume can be read from a shadow copy again, and the final copy does so"
			}
			j.logStep(trace.Info, "source.vss", trace.PhOK, how+": a cutover is no longer held on the volumes the copy of "+old.At.UTC().Format(time.RFC3339)+" read without one", trace.F{"live": n.Live})
			j.ShadowLive = nil
		}
		return
	}
	now := time.Now().UTC()
	l := &ShadowLive{Volumes: live, At: now, Pass: j.PassNo}
	if old != nil && old.AcceptedAt != nil && liveLabels(old.Volumes) == liveLabels(live) {
		l.AcceptedAt, l.AcceptedBy = old.AcceptedAt, old.AcceptedBy // the same volumes: the word stands
	}
	j.ShadowLive = l
	if old == nil || liveLabels(old.Volumes) != liveLabels(live) {
		msg := "this copy of the Windows machine was " + liveWords(live) + ". "
		if l.AcceptedAt != nil {
			msg += "A person chose to cut over as it is"
		} else {
			msg += "A cutover is refused while the last copy reads a volume this way: " + liveWays()
		}
		j.logStep(trace.Warn, "source.vss", "", msg, trace.F{"live": live})
	}
}

// liveWays: what a person can do.
func liveWays() string {
	return "find why in the copy's record (the WARNING line of the volume: is the Volume Shadow Copy service running, is there free space on the volume? A volume that is neither NTFS nor ReFS, such as FAT32, is always read this way: stop what writes to it before the final copy) and make another copy that reads it from a shadow copy; " +
		"or shut the machine down and migrate it powered off from the boot image (its disks are then read with Windows not running: hcimig cannot shut a source with the agent down before its final copy, because the agent reads it from inside); " +
		"or confirm that you want to go on as it is (accept-live yes)"
}

func liveWhy(l *ShadowLive) string {
	return "the last copy of this machine (" + l.At.UTC().Format("2006-01-02 15:04 MST") + ") " + liveWords(l.Volumes) + ", and the final copy may read them the same way. " + strings.ToUpper(liveWays()[:1]) + liveWays()[1:]
}

// liveApplies: a hold on volumes read live means something for this
// machine as it is now (not when it is read powered off). m.mu held.
func (m *Manager) liveApplies(j *Job) bool {
	if j.ShadowLive == nil {
		return false
	}
	src := m.Nodes[j.SourceNode]
	return !(src != nil && src.Machine != nil && (src.Machine.BootImage || src.Machine.Platform == "image"))
}

// liveHold: why a cutover of j cannot start because its last copy read
// volumes live ("" = nothing in the way). m.mu held.
func (m *Manager) liveHold(j *Job) string {
	if !m.liveApplies(j) || j.ShadowLive.AcceptedAt != nil {
		return ""
	}
	return liveWhy(j.ShadowLive)
}

// cutoverHold: why a cutover of j cannot start as it is set up ("" =
// nothing in the way): a domain controller whose source runs on (roles.go),
// volumes read without a shadow copy, disks that no copy has (staybehind.go),
// a running Linux machine whose writes are not recorded (onemoment.go).
// m.mu held.
func (m *Manager) cutoverHold(j *Job) string {
	if why := m.dcHold(j); why != "" {
		return why
	}
	if why := m.liveHold(j); why != "" {
		return why
	}
	if why := m.stayHold(j); why != "" {
		return why
	}
	return m.momentHold(j)
}

// acceptLive is the job action accept-live: "yes" to cut over although
// the last copy read volumes live, or although a final copy of a running Linux
// machine may not show one moment, "pause" to have its writes paused although
// that looks too short (onemoment.go), "no" (or "off") to take that back. Who
// said it is added by the route (noteCutoverBy). m.mu held.
func (m *Manager) acceptLive(j *Job, arg string) error {
	if j.State == "cutover" || j.State == "done" {
		return errors.New("the cutover has started or is over")
	}
	if arg == "off" {
		arg = "no"
	}
	if arg == "pause" {
		return m.acceptPause(j)
	}
	if j.ShadowLive == nil && (arg == "yes" || arg == "no") && m.acceptMoment(j, arg == "yes") {
		m.save()
		return nil
	}
	switch arg {
	case "yes":
		if j.ShadowLive == nil {
			return errNothingToAccept
		}
		now := time.Now().UTC()
		j.ShadowLive.AcceptedAt, j.ShadowLive.AcceptedBy = &now, ""
		j.logStep(trace.Warn, "source.vss-accepted", trace.PhOK, "a person chose to cut over this machine although its last copy read "+liveLabels(j.ShadowLive.Volumes)+" while Windows was running, without a shadow copy. The applications that keep data there are to be checked on the new VM", trace.F{"live": j.ShadowLive.Volumes})
	case "no":
		if j.ShadowLive != nil && j.ShadowLive.AcceptedAt != nil {
			j.ShadowLive.AcceptedAt, j.ShadowLive.AcceptedBy = nil, ""
			j.logStep(trace.Info, "source.vss-accepted", trace.PhSkip, "the choice to cut over with volumes read without a shadow copy was taken back", nil)
		}
	default:
		return errors.New("arg: \"yes\" (go on with the volumes read without a shadow copy) or \"no\"")
	}
	m.save()
	return nil
}

// liveHoldView is cutover-check's live_hold: the last copy read volumes
// without a shadow copy. Holds: a cutover is refused as it is. Why: what
// is refused and the ways to go on.
type liveHoldView struct {
	Holds      bool       `json:"holds"`
	Why        string     `json:"why"`
	Volumes    []string   `json:"volumes"`
	At         time.Time  `json:"at"`
	Accepted   bool       `json:"accepted"`
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
	AcceptedBy string     `json:"accepted_by,omitempty"`
}

// liveHoldOf: cutover-check's live_hold (nil: nothing to say). m.mu held.
func (m *Manager) liveHoldOf(j *Job) *liveHoldView {
	if !m.liveApplies(j) {
		return nil
	}
	l := j.ShadowLive
	return &liveHoldView{Holds: l.AcceptedAt == nil, Why: liveWhy(l), Volumes: l.Volumes, At: l.At, Accepted: l.AcceptedAt != nil, AcceptedAt: l.AcceptedAt, AcceptedBy: l.AcceptedBy}
}

// rowLive: the check's row for a final copy that read volumes live.
const rowLive = "live"

// finalLive: the volumes the final copy read live (nil: none, or not
// known: the final copy sent no word of its shadow copies).
func finalLive(j *Job) []string {
	n := len(j.Passes)
	if n == 0 || !j.Passes[n-1].Final || j.Passes[n-1].Shadow == "" || j.Shadow == nil {
		return nil
	}
	return j.Shadow.Live
}

// liveRowBegin puts the row into the check after the cutover. m.mu held.
func (m *Manager) liveRowBegin(j *Job, now time.Time) {
	if live := finalLive(j); len(live) > 0 {
		j.Check.set(rowLive, rowLook, fmt.Sprintf("the final copy was read while Windows was running, without a shadow copy: %s. What was being written at that time may not fit together. Check the applications that keep data on %s", strings.Join(live, "; "), liveLabels(live)), now)
	}
}
