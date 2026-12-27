package manager

// One moment for the final copy of a running machine: a Linux one, and the volumes
// of a Windows one that are read without a shadow copy (shadowlive.go).
//
// Its own agent reads it while its programs write. The end of a final copy
// reads again what was written meanwhile, until the copy shows the disks as
// they were at one moment (transfer/settle.go). For that the kernel has to
// record the writes, and the programs must not write faster than it can be
// read. Without it a file system or a database on the new VM can be damaged and
// not say so (measured, 2026-12-24), so no cutover is made on such a copy
// unless a person chose that:
//
//   - the copies of a machine whose writes are not recorded say so
//     (Report.Moment). Its cutover is refused before it starts, with the ways
//     to go on: its writes paused for the final copy, or a person's word to go
//     on as it is (accept-live yes: who and when are kept);
//   - a final copy that did not come to one moment ends before anything is
//     adapted or switched (transfer.MixedError) and the source goes on. The
//     next one may do better by itself, so it is not refused; the pause and
//     the word are offered with it;
//   - a record that failed under way (transfer.RecordLostError) is nobody's
//     business: the final copy is made again by itself (recordWait).
//
// An agent from before 2026-12-24 says nothing of this and knows no such
// refusal: nothing changes for it.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/platform"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// Command.Moment.
const (
	MomentOne = "one"
	MomentAny = "any"
)

// SourceMoment is what the agent of a running Linux machine says, at the end
// of a copy, of how a final copy comes to one moment.
type SourceMoment struct {
	// Unrecorded: the disks whose writes the kernel does not record for it,
	// each as "sda (why)". None: all are.
	Unrecorded []string `json:"unrecorded,omitempty"`
	// PauseMax: the agent ends a pause of the machine's writes after so many
	// minutes, whatever still reads (0: an older agent, which does not say).
	PauseMax int `json:"pause_max,omitempty"`
}

// MomentNote is Job.OneMoment: a final copy of this machine would not show one
// moment, or the last one did not.
type MomentNote struct {
	// Disks: SourceMoment.Unrecorded, known from a copy before the cutover.
	// Empty: the final copy of At ended without one moment.
	Disks []string `json:"disks,omitempty"`
	// Of: the volumes ("D:") of a Windows machine that this was about.
	Of []string `json:"of,omitempty"`
	// Off: because that is switched off for this kind of machine (oldRecord).
	Off  bool      `json:"off,omitempty"`
	Why  string    `json:"why"`
	At   time.Time `json:"at"`
	Pass int       `json:"pass"`
	// Paused: that final copy had the machine's writes paused, and something
	// wrote all the same.
	Paused bool `json:"paused,omitempty"`
	// A person's word to cut over all the same. After a final copy that ended
	// without one moment it is for the next one: Used, once that has ended well.
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
	AcceptedBy string     `json:"accepted_by,omitempty"`
	Used       bool       `json:"used,omitempty"`
	// PauseMax: SourceMoment.PauseMax. PauseAt: a person's word to have the
	// writes paused although that looks too short (pauseNeeds), for one final
	// copy. It is no word for a copy of different moments, nor the other way.
	PauseMax int        `json:"pause_max,omitempty"`
	PauseAt  *time.Time `json:"pause_at,omitempty"`
	PauseBy  string     `json:"pause_by,omitempty"`
}

// liveLinux: a Linux machine that its own agent reads while it runs.
func liveLinux(src *Node) bool { return pauseHoldMachine(src) }

// momentSaid takes a copy's word on the record of the machine's writes.
// m.mu held.
func (m *Manager) momentSaid(j *Job, s *SourceMoment) {
	if s != nil && !j.final {
		m.noteMoment(j, s)
	}
}

// noteMoment: that is how it is with the record from now on. m.mu held.
func (m *Manager) noteMoment(j *Job, s *SourceMoment) {
	old := j.OneMoment
	if len(s.Unrecorded) == 0 {
		if old != nil && len(old.Disks) > 0 {
			j.OneMoment = nil
			j.logStep(trace.Info, "source.moment", trace.PhOK, "the writes to every disk of this machine are recorded now: its final copy can be of one point in time", nil)
		}
		return
	}
	var disks []string
	for i, d := range s.Unrecorded {
		if i == 64 {
			break
		}
		disks = append(disks, clipWords(d, 300))
	}
	n := &MomentNote{Disks: disks, At: time.Now().UTC(), Pass: j.PassNo, PauseMax: s.PauseMax}
	why := saidOnce(disks)
	if src := m.Nodes[j.SourceNode]; recordKind(src) == platform.LinuxOld && !m.oldRecordOn(src) {
		n.Off, why = true, platform.LinuxOldOff // one reason for all of them
	}
	n.Why = "the writes to its disks are not recorded: " + why
	same := old != nil && liveLabels(old.Disks) == liveLabels(disks)
	if old != nil && old.AcceptedAt != nil && (same || len(old.Disks) == 0) && !old.Used {
		n.AcceptedAt, n.AcceptedBy, n.Paused = old.AcceptedAt, old.AcceptedBy, old.Paused // the word stands
	}
	if same {
		n.PauseAt, n.PauseBy = old.PauseAt, old.PauseBy
	}
	if j.OneMoment = n; !same {
		j.logStep(trace.Warn, "source.moment", "", "this machine is read while it runs, and "+n.Why+". Its final copy is of one point in time only when its writes are paused for as long as that copy takes. "+momentWays, trace.F{"disks": disks})
	}
}

// saidOnce: a reason that holds for several disks is not repeated, "sda, sdb (why)".
func saidOnce(disks []string) string {
	var out []string
	last := ""
	for _, d := range disks {
		_, why, _ := strings.Cut(d, " ")
		if n := len(out) - 1; why != "" && why == last {
			out[n] = strings.TrimSuffix(out[n], " "+why) + ", " + d
		} else {
			out = append(out, d)
		}
		last = why
	}
	return strings.Join(out, "; ")
}

// momentWays: what a person can do.
const momentWays = "Have its writes paused for the final copy (this machine's setting \"Pause writes during the final copy\"), or migrate it powered off from the boot image; or, when its programs are stopped before, say that you want to go on as it is (accept-live yes)"

// noteMixed keeps why a final copy ended without one moment. m.mu held.
func (m *Manager) noteMixed(j *Job, errText string) {
	why := transfer.MixedWhy(errText)
	if transfer.IsRecordLostText(errText) {
		why = "the kernel's record of its writes failed in every try"
	}
	if why == "" {
		return
	}
	j.OneMoment = &MomentNote{Why: why, At: time.Now().UTC(), Pass: j.PassNo, Paused: j.Freeze}
	if j.Shadow != nil {
		j.OneMoment.Of = j.Shadow.Settles
	}
	j.failStep("source.moment")
}

// momentApplies: what Job.OneMoment says matters for this machine as it is set
// up now: it is read while it runs, and its writes are not paused for that, or
// that did not help. m.mu held.
func (m *Manager) momentApplies(j *Job) bool {
	src := m.Nodes[j.SourceNode]
	return j.OneMoment.stands(j) && (liveLinux(src) || src != nil && byWindowsAgent(src.Machine))
}

func (n *MomentNote) stands(j *Job) bool { return n != nil && !n.Used && (!j.Freeze || n.Paused) }

// momentHold: why a cutover of j is not started ("" = nothing in the way): its
// final copy cannot come to one moment, which is known before it begins. m.mu
// held.
func (m *Manager) momentHold(j *Job) string {
	if needs := m.pauseNeeds(j); needs > 0 && j.Freeze && j.OneMoment.PauseAt == nil {
		return pauseShortWhy(needs, j.OneMoment.PauseMax)
	}
	if !m.momentApplies(j) || len(j.OneMoment.Disks) == 0 || j.OneMoment.AcceptedAt != nil {
		return ""
	}
	return momentWhy(j.OneMoment)
}

// pauseNeeds: how long a pause of j's writes would have to last at least, in
// seconds, when its agent ends one before that (0: it does not, or nothing says
// so). Where the writes are not recorded a pause lasts for as long as the final
// copy reads whole disks, and the agent ends it after its limit whatever still
// reads: until then nothing on the machine can write, and the copy is thrown
// away. The shortest copy after the first (which sends everything) counts: one
// that gave way to the machine's programs takes longer than a final one, for
// which they stand still. m.mu held.
func (m *Manager) pauseNeeds(j *Job) float64 {
	n := j.OneMoment
	if n == nil || len(n.Disks) == 0 || n.PauseMax <= 0 || !liveLinux(m.Nodes[j.SourceNode]) {
		return 0
	}
	first, took := true, 0.0
	for i := range j.Passes {
		p := &j.Passes[i]
		if !p.OK || p.Final {
			continue
		}
		if !first && !p.Unchanged && (took == 0 || p.Seconds < took) {
			took = p.Seconds
		}
		first = false
	}
	if took <= float64(n.PauseMax)*60 {
		return 0
	}
	return took
}

func pauseShortWhy(needs float64, max int) string {
	return fmt.Sprintf("this machine's writes are to be paused for its final copy, and as they are not recorded, for as long as that copy reads. Its copies so far took %s or longer, and its agent ends a pause after %d minutes, whatever still reads: the pause would end before the copy, and the final copy would not be used. "+
		"If its programs can stand still for so long, install its agent again with --freeze-max %d and make one more copy; or migrate it powered off from the boot image; or say that the pause is to be tried anyway (accept-live pause)", durWords(needs, nil), max, int(needs*1.5/600)*10)
}

// acceptPause is accept-live pause. m.mu held.
func (m *Manager) acceptPause(j *Job) error {
	if m.pauseNeeds(j) == 0 {
		return errors.New("nothing says that a pause of this machine's writes would end before its final copy does: there is nothing to confirm")
	}
	now := time.Now().UTC()
	j.OneMoment.PauseAt, j.OneMoment.PauseBy = &now, ""
	j.logStep(trace.Warn, "source.moment-accepted", trace.PhOK, fmt.Sprintf("a person chose to have this machine's writes paused for its final copy although no copy of it was through within the %d minutes after which its agent ends a pause", j.OneMoment.PauseMax), nil)
	m.save()
	return nil
}

func momentWhy(n *MomentNote) string {
	if len(n.Disks) == 0 {
		return "the final copy of " + n.At.UTC().Format("2006-01-02 15:04 MST") + " is not of one point in time: " + n.Why
	}
	return "this machine is read while it runs, and " + n.Why + ". Parts of its final copy would be older than others, which can damage a file system or a database without any sign of it. " + momentWays
}

// momentAsked is what the order for a final copy says of its moment. m.mu
// held.
func momentAsked(j *Job) string {
	if _, word, _ := liveWord(j); word != nil && len(needMoment(j)) == 0 {
		return MomentAny
	}
	return MomentOne
}

// acceptMoment is accept-live for this: yes, or not. ok: there is something that
// a word can be given for. m.mu held.
func (m *Manager) acceptMoment(j *Job, yes bool) (ok bool) {
	n := j.OneMoment
	if n != nil && !yes {
		n.PauseAt, n.PauseBy = nil, ""
	}
	switch {
	case n == nil:
		return false
	case yes:
		now := time.Now().UTC()
		n.AcceptedAt, n.AcceptedBy = &now, ""
		j.logStep(trace.Warn, "source.moment-accepted", trace.PhOK, "a person chose to cut over this machine although its final copy may not be of one point in time ("+n.Why+"). Unless everything that writes on it was stopped before, check its file systems and databases on the new VM", nil)
	case n.AcceptedAt != nil:
		n.AcceptedAt, n.AcceptedBy = nil, ""
		j.logStep(trace.Info, "source.moment-accepted", trace.PhSkip, "the choice to cut over although the final copy may not be of one point in time was taken back", nil)
	}
	return true
}

// momentHoldView is cutover-check's moment_hold. Holds: a cutover is refused
// as the machine is set up. Tried: a final copy ended on it (else it is known
// beforehand). With the pause chosen it is sent only when that looks too short.
type momentHoldView struct {
	Holds      bool       `json:"holds"`
	Tried      bool       `json:"tried,omitempty"`
	Paused     bool       `json:"paused,omitempty"` // that copy had the writes paused already
	Why        string     `json:"why"`
	At         time.Time  `json:"at"`
	Accepted   bool       `json:"accepted"`
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
	AcceptedBy string     `json:"accepted_by,omitempty"`
	// PauseNeeds: pauseNeeds, whether the pause is chosen or not, with the
	// agent's limit in minutes; PauseAccepted: a person wants it all the same.
	PauseNeeds    float64 `json:"pause_needs_s,omitempty"`
	PauseMax      int     `json:"pause_max,omitempty"`
	PauseAccepted bool    `json:"pause_accepted,omitempty"`
}

func (m *Manager) momentHoldOf(j *Job) *momentHoldView {
	needs := m.pauseNeeds(j)
	if !m.momentApplies(j) && !(j.Freeze && needs > 0) {
		return nil
	}
	n := j.OneMoment
	v := &momentHoldView{Holds: m.momentHold(j) != "", Tried: len(n.Disks) == 0, Paused: n.Paused, Why: n.Why, At: n.At, Accepted: n.AcceptedAt != nil, AcceptedAt: n.AcceptedAt, AcceptedBy: n.AcceptedBy}
	if needs > 0 {
		v.PauseNeeds, v.PauseMax, v.PauseAccepted = needs, n.PauseMax, n.PauseAt != nil
	}
	return v
}

// finalMoment is the moment the final copy came to (nil: none was looked for,
// or an older agent).
func finalMoment(j *Job) *transfer.Moment {
	if n := len(j.Passes); n > 0 && j.Passes[n-1].Final {
		return j.Passes[n-1].Moment
	}
	return nil
}

// momentPassed keeps what a copy that ended well came to. m.mu held.
func (m *Manager) momentPassed(j *Job, p *Pass, res *transfer.SendResult) {
	if res == nil || !p.Final {
		return
	}
	p.Moment = res.Moment
	if n := j.OneMoment; n != nil && len(n.Disks) == 0 && res.Moment != nil {
		if n.Used = true; !res.Moment.Mixed() {
			j.OneMoment = nil
		}
	}
	if mm := res.Moment; mm == nil {
		return
	} else if mm.Mixed() {
		j.logStep(trace.Warn, "source.moment", "", "the final copy is not of one point in time ("+mixedSpan(mm)+": "+mm.Why+"). The cutover goes on, as a person chose; its check afterwards asks for a look: check the file systems and databases on the new VM before it takes over the work", trace.F{"moment": mm})
	} else if laterThanRest(mm) {
		j.logStep(trace.Warn, "source.moment", "", "the final copy shows "+mm.Of+" as of "+clockAt(mm.At)+", without a shadow copy, and the other volumes as of their shadow copies, made before that. An application that keeps data on both may find that it does not fit together: check it on the new VM before people work on it", trace.F{"moment": mm})
	}
}

// laterThanRest: some volumes were brought to one moment at the end of the final
// copy and had been written to until then; the others are of its beginning.
func laterThanRest(m *transfer.Moment) bool { return m.Exact && m.Of != "" && m.Again > 0 }

func mixedSpan(m *transfer.Moment) string {
	of := m.Of
	if of == "" {
		of = "it"
	}
	return "parts of " + of + " are up to " + durWords(float64(m.SpanMS)/1000, nil) + " later than others"
}

// rowMoment: the check's row for a final copy without one moment; rowUnwritten:
// for one whose moment came before the end of what stopped services had left in
// the source's memory (transfer.Moment.Unwritten).
const (
	rowMoment    = "moment"
	rowUnwritten = "unwritten"
)

// momentRowBegin puts these rows into the check after the cutover. m.mu held.
func (m *Manager) momentRowBegin(j *Job, now time.Time) {
	mm := finalMoment(j)
	if mm == nil {
		return
	}
	if mm.Unwritten {
		j.Check.set(rowUnwritten, rowLook, "the last files of the stopped services may be incomplete on the new VM: the source still had parts of them in its memory when the final copy ended. Check them", now)
	}
	if mm.Mixed() {
		j.Check.set(rowMoment, rowLook, "the final copy is not of one point in time ("+mixedSpan(mm)+": "+mm.Why+"). Check its file systems and databases on the new VM", now)
	}
}

// momentOf reads the outcome out of the agent's step source.moment.
func momentOf(e *trace.Event) *transfer.Moment {
	raw, err := json.Marshal(e.F["moment"])
	if err != nil {
		return nil
	}
	var mm transfer.Moment
	if json.Unmarshal(raw, &mm) != nil || mm.At.IsZero() {
		return nil
	}
	return &mm
}

// comesLate: the step says that the final copy's moment is not its own but
// comes at the end of the copy.
func comesLate(e *trace.Event) bool {
	late, _ := e.F["late_moment"].(bool)
	return late
}

// retryWhyRecord: the source's record of its writes failed during a final
// copy.
const retryWhyRecord = "record"

const recordWaits = "waits: the source's record of writes is started anew"

var recordWait = &retryWait{
	why: retryWhyRecord, step: "source.moment", waits: recordWaits, backoff: func(bool) []time.Duration {
		return []time.Duration{10 * time.Second, time.Minute}
	},
	still:   "the source's record of writes failed again",
	again:   "have its writes paused for the final copy, then cut over again",
	over:    "the final copy is of one point in time",
	unheard: "the record of writes starts anew",
}

var errNothingToAccept = errors.New("the last copy of this machine read every volume from a shadow copy, or its writes are recorded: there is nothing to confirm")

// groupMomentLate notes that the moment of a member's final copy comes at the
// end of that copy: the tier behind it waits for it for as long as the copy
// runs. m.mu held.
func (m *Manager) groupMomentLate(j *Job) {
	g := m.AppGroups[j.AppGroup]
	if g == nil || !g.Cut.active() {
		return
	}
	if mem := g.Cut.Members[j.ID]; mem != nil && mem.FinalAsked != nil && mem.Moment == nil {
		mem.MomentAtEnd = true
	}
}
