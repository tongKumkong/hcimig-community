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
// The end of a final copy can bring such a volume to one moment: it reads again
// what was written there while it ran (source/livesettle.go). The agent says at
// every copy for which volumes it can (ShadowNote.Settles; since 2026-12-26).
// Those hold no cutover, and the final copy is ordered to do it (Command.
// NeedMoment). When it cannot after all, nothing is switched, and a person has
// the same ways on as with a running Linux machine (onemoment.go).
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
	"hcimig/internal/transfer"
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
func liveLabels(live []string) string { return strings.Join(labelsOf(live), ", ") }

func labelsOf(live []string) (l []string) {
	for _, v := range live {
		if i := strings.Index(v, " ("); i > 0 {
			v = v[:i]
		}
		l = append(l, v)
	}
	return l
}

// liveIs: the entry v ("D: (why)") is about the volume label ("D:").
func liveIs(v, label string) bool { return v == label || strings.HasPrefix(v, label+" (") }

func liveAmong(live []string, label string) bool {
	for _, v := range live {
		if liveIs(v, label) {
			return true
		}
	}
	return false
}

// liveIn: the volumes that p, a copy of j before the final one, read while Windows
// wrote to them. Those that the end of a final copy brings to one moment
// (ShadowNote.Settles) are among them: other copies have no such end. nil for one
// that was ordered to read everything so: passLive says it.
func liveIn(j *Job, p *Pass) []string {
	if p.Final || p.Shadow == passLive || j.Shadow == nil {
		return nil
	}
	return labelsOf(j.Shadow.Live)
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

// liveWord: the volumes that a person lets the next cutover read as it is, and
// whose word that is (at nil: there is none).
func liveWord(j *Job) (vols []string, at *time.Time, by string) {
	if n := j.OneMoment; n.stands(j) && n.AcceptedAt != nil {
		vols, at, by = append(vols, n.Of...), n.AcceptedAt, n.AcceptedBy
	}
	if l := j.ShadowLive; l != nil && l.AcceptedAt != nil {
		vols, at, by = append(vols, l.Volumes...), l.AcceptedAt, l.AcceptedBy
	}
	return vols, at, by
}

// needMoment: the volumes that the end of a final copy has to bring to one
// moment: those that the copy before it said it can, but for those that a person
// accepts as they are.
func needMoment(j *Job) (need []string) {
	if j.Shadow == nil {
		return nil
	}
	word, _, _ := liveWord(j)
	for _, v := range j.Shadow.Settles {
		if !liveAmong(word, v) {
			need = append(need, v)
		}
	}
	return need
}

// finalLiveSaid takes a final copy's word on the volumes it read live. Those that
// its end brought to one moment, or tried to, have an outcome of their own
// (momentPassed). m.mu held.
func (m *Manager) finalLiveSaid(j *Job, n *ShadowNote, res *transfer.SendResult) {
	live := n.Live
	if res != nil && res.Moment != nil {
		live = n.liveBut(n.Settles)
	}
	if len(live) > 0 {
		j.logStep(trace.Warn, "source.vss", "", "the final copy of this Windows machine was "+liveWords(live)+
			" on the new VM. The cutover goes on; its check afterwards asks for a look: check the applications that keep data on "+liveLabels(live)+" before the new VM takes over their work",
			trace.F{"live": live, "final": true})
	}
}

// liveCan takes the word of a copy that was ordered to read while Windows runs: the end
// of a final copy can make these volumes good now. The rest of what the last copy from
// shadow copies said stands. m.mu held.
func (m *Manager) liveCan(j *Job, n *ShadowNote) {
	l := j.ShadowLive
	if l == nil || l.AcceptedAt != nil {
		return
	}
	var still []string
	for _, v := range l.Volumes {
		if !contains(n.Settles, labelsOf([]string{v})[0]) {
			still = append(still, v)
		}
	}
	if len(still) == 0 {
		j.logStep(trace.Info, "source.vss", trace.PhOK, liveMadeGood(labelsOf(l.Volumes))+noLiveHold(l), trace.F{"live": n.Live})
		j.ShadowLive = nil
	} else if len(still) < len(l.Volumes) {
		c := *l
		c.Volumes = still
		j.ShadowLive = &c
	}
}

func liveMadeGood(vols []string) string {
	return "what is written to " + strings.Join(vols, ", ") + " during the final copy is read again at its end, until all of it is of one point in time"
}

func noLiveHold(l *ShadowLive) string {
	return ": a cutover is no longer held on the volumes that the copy of " + l.At.UTC().Format(time.RFC3339) + " read without a shadow copy"
}

// liveSaid takes an ordinary copy's word on the volumes it read live. m.mu held.
func (m *Manager) liveSaid(j *Job, n *ShadowNote) {
	old := j.ShadowLive
	word, at, by := liveWord(j)
	if o := j.OneMoment; o != nil && len(n.liveBut(o.Of)) == len(n.Live) {
		j.OneMoment = nil // none of its volumes is read live any more
	}
	// A volume that a person accepted stays named for as long as it is read so,
	// also when no word would be needed now: whether its end can be made good is
	// tried at each copy, and a busy disk can say no before the next cutover.
	free := append([]string(nil), n.Later...)
	for _, v := range n.Settles {
		if old == nil || old.AcceptedAt == nil || !liveAmong(old.Volumes, v) {
			free = append(free, v)
		}
	}
	live := n.liveBut(free)
	if len(live) == 0 {
		if old != nil {
			how := "this copy read every volume from a shadow copy"
			switch {
			case len(n.Settles) > 0:
				how = liveMadeGood(n.Settles)
			case len(n.Later) > 0:
				how = "every volume can be read from a shadow copy again, and the final copy does so"
			}
			j.logStep(trace.Info, "source.vss", trace.PhOK, how+noLiveHold(old), trace.F{"live": n.Live})
			j.ShadowLive = nil
		}
		return
	}
	l := &ShadowLive{Volumes: live, At: time.Now().UTC(), Pass: j.PassNo, AcceptedAt: at, AcceptedBy: by}
	for _, v := range labelsOf(live) {
		if !contains(labelsOf(word), v) {
			l.AcceptedAt, l.AcceptedBy = nil, "" // it was given for others
		}
	}
	j.ShadowLive = l
	if old == nil || liveLabels(old.Volumes) != liveLabels(live) {
		msg := "this copy of the Windows machine was " + liveWords(live) + ". "
		if l.AcceptedAt != nil {
			msg += "A person chose to cut over as it is"
		} else {
			msg += "A cutover is refused while the last copy reads a volume this way: " + liveWays(live)
		}
		j.logStep(trace.Warn, "source.vss", "", msg, trace.F{"live": live})
	}
}

// neverShadow: the entry v ("F: (why)") is about a volume that no shadow copy is made
// of, whatever a person puts right (source.liveVolumeWhy).
func neverShadow(v string) bool { return strings.Contains(v, "takes only NTFS and ReFS volumes") }

// liveKinds: the volumes' names, those of which a shadow copy can be made apart.
func liveKinds(live []string) (can, never []string) {
	for i, l := range labelsOf(live) {
		if neverShadow(live[i]) {
			never = append(never, l)
		} else {
			can = append(can, l)
		}
	}
	return can, never
}

// liveWays: what a person can do.
func liveWays(live []string) string {
	can, never := liveKinds(live)
	first := "find why in the copy's record (the WARNING line of the volume: is the Volume Shadow Copy service running, is there free space on the volume?) and make another copy that reads it from a shadow copy"
	switch stop := "stop the programs that write to " + strings.Join(never, ", "); {
	case len(can) == 0:
		first = stop + " and make another copy (no shadow copy can be made of such a volume). If that one says the same, leave them stopped until the new VM runs, and confirm as below"
	case len(never) > 0:
		first = stop + "; " + strings.Replace(first, "reads it", "reads "+strings.Join(can, ", "), 1)
	}
	return first + "; " +
		"or shut the machine down and migrate it powered off from the boot image (its disks are then read with Windows not running: hcimig cannot shut a source with the agent down before its final copy, because the agent reads it from inside); " +
		"or confirm that you want to go on as it is (accept-live yes)"
}

func liveWhy(l *ShadowLive) string {
	ways := liveWays(l.Volumes)
	return "the last copy of this machine (" + l.At.UTC().Format("2006-01-02 15:04 MST") + ") " + liveWords(l.Volumes) + ", and the final copy may read them the same way. " + strings.ToUpper(ways[:1]) + ways[1:]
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
// disks that were to be new and empty and are needed (emptydisks.go),
// a running Linux machine whose writes are not recorded (onemoment.go), a
// source whose disks no longer fit the new VM (diskset.go).
// m.mu held.
func (m *Manager) cutoverHold(j *Job) string {
	if why := m.disksMisfit(j); why != "" {
		return why
	}
	if why := m.dcHold(j); why != "" {
		return why
	}
	if why := m.liveHold(j); why != "" {
		return why
	}
	if why := m.stayHold(j); why != "" {
		return why
	}
	if why := j.emptyHold(); why != "" {
		return why
	}
	return m.momentHold(j)
}

// acceptLive is the job action accept-live: "yes" to cut over although
// the last copy read volumes live, or although a final copy of a running
// machine may not show one moment, "pause" to have its writes paused although
// that looks too short (onemoment.go), "no" (or "off") to take that back. Who
// said it is added by the route (noteCutoverBy). m.mu held.
//
// A Windows machine can have both: a volume whose end no final copy can make
// good, and one for which the last one did not. A word is about what was shown
// for it: the first is for the one that holds the cutover, the next for the other.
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
	switch arg {
	case "yes":
		if j.ShadowLive == nil || j.ShadowLive.AcceptedAt != nil && j.OneMoment != nil {
			if !m.acceptMoment(j, true) {
				return errNothingToAccept
			}
			break
		}
		now := time.Now().UTC()
		j.ShadowLive.AcceptedAt, j.ShadowLive.AcceptedBy = &now, ""
		j.logStep(trace.Warn, "source.vss-accepted", trace.PhOK, "a person chose to cut over this machine although its last copy read "+liveLabels(j.ShadowLive.Volumes)+" while Windows was running, without a shadow copy. The applications that keep data there are to be checked on the new VM", trace.F{"live": j.ShadowLive.Volumes})
	case "no":
		m.acceptMoment(j, false)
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
	NoShadow   bool       `json:"no_shadow,omitempty"` // no shadow copy can be made of any of them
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
	can, _ := liveKinds(l.Volumes)
	return &liveHoldView{Holds: l.AcceptedAt == nil, Why: liveWhy(l), Volumes: l.Volumes, NoShadow: len(can) == 0, At: l.At, Accepted: l.AcceptedAt != nil, AcceptedAt: l.AcceptedAt, AcceptedBy: l.AcceptedBy}
}

// rowLive: the check's row for a final copy that read volumes live.
const rowLive = "live"

// finalLive: the volumes the final copy read live, without those whose outcome
// its Moment is (nil: none, or not known: the final copy sent no word of its
// shadow copies).
func finalLive(j *Job) []string {
	n := len(j.Passes)
	if n == 0 || !j.Passes[n-1].Final || j.Passes[n-1].Shadow == "" || j.Shadow == nil {
		return nil
	}
	if j.Passes[n-1].Moment != nil {
		return j.Shadow.liveBut(j.Shadow.Settles)
	}
	return j.Shadow.Live
}

// liveRowBegin puts the row into the check after the cutover. m.mu held.
func (m *Manager) liveRowBegin(j *Job, now time.Time) {
	if live := finalLive(j); len(live) > 0 {
		j.Check.set(rowLive, rowLook, fmt.Sprintf("the final copy was read while Windows was running, without a shadow copy: %s. What was being written at that time may not fit together. Check the applications that keep data on %s", strings.Join(live, "; "), liveLabels(live)), now)
	}
}
