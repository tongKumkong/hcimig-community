package manager

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// A copy that cannot reach the new VM, on the reader's own word (the lab,
// release 141: the data port of one machine of a group was blocked during
// the group's copies before the cutover; for 4 min 14 s the group's page
// said only "copies-before: 0 of 3 ready", while the reader's warnings
// "connection to …:7443 lost or refused; retrying (attempt 1..6 of 20)"
// reached only the machine's trail. The group reacted only when the copy
// had given up, after the reader's twenty attempts, about 15 minutes).
//
// The reader says each attempt that does not get through (its step
// "connect", a warning). The manager keeps the first and the latest of them
// on the job (LinkTrouble) until the copy moves data again (dataSeen), the
// reader says it connected, or the pass ends well or is stopped; a new pass
// is not that (release 142: each automatic try cleared it):
//   - the group's page names the machine at once: "its copy cannot reach
//     the new VM, retrying since <time>, attempt N of M" (groupCutNotes);
//   - a group in its copies before the cutover is held for a person when
//     such a member has made no progress for the group's "hold after" time,
//     counted from the cutover's order (or from its last data moved, or
//     from a person's "try again"), without waiting for the copy to give up;
//   - while its warnings are fresh, the manager leaves the retry to the
//     reader (readerRetrying, passDeadCause): one owner of the retry.

// LinkTrouble: the running copy's reader cannot reach the new VM.
type LinkTrouble struct {
	Since   time.Time `json:"since"`
	Last    time.Time `json:"last"`
	Attempt int       `json:"attempt,omitempty"`
	Of      int       `json:"of,omitempty"` // 0: the reader did not say
	Target  string    `json:"target,omitempty"`
	Error   string    `json:"error,omitempty"`
	// Pass: the pass of the latest warning; WaitS: the pause the reader
	// said it takes before its next attempt (0: it did not say).
	Pass  int `json:"pass,omitempty"`
	WaitS int `json:"wait_s,omitempty"`
	// Long: nothing got through for lineLong. The tries go on; by now somebody is told (lineOut).
	Long bool `json:"long,omitempty"`
}

// lineLong: a line that is down for longer is told of, once. The tries of a copy are over later than
// that where each of them first waits for an answer that does not come (20 minutes a try). A cutover
// that waits for that copy stands still with its source, or will be late: lineLongCut.
const (
	lineLong    = time.Hour
	lineLongCut = 10 * time.Minute
)

// lineOut: the copy of j is tried again and again, by its reader or by this manager, and nothing has
// got through for long, or in all of its tries. m.mu held.
func (j *Job) lineOut() bool {
	t := j.LinkTrouble
	return j.notThrough() || t != nil && t.Long && (passRunning(j) || j.triesOn() && j.RetryWhy == "")
}

// lineDownWords: what is said of a running copy whose reader does not get through.
func lineDownWords(j *Job) string {
	t := j.LinkTrouble
	return fmt.Sprintf("the source has not reached %s, where its data goes, since %s; it tries again by itself (%s)", orText(t.Target, "the new VM"), clockAt(t.Since), attemptText(t))
}

// linkWaitDefault: the pause assumed between a reader's attempts when it
// does not say (its longest).
var linkWaitDefault = time.Minute

// linkAttemptAllow: what an attempt itself may take (a connection that
// times out, a handshake), on top of the pause before it.
var linkAttemptAllow = time.Minute

// readerRetrying: the running pass's reader said that it tries to reach
// the new VM again, and its latest word is fresh: younger than twice the
// pause it announced plus what an attempt takes (3 minutes when it did not
// say). The manager then leaves the retry to it (passDeadCause). Bounded:
// the reader gives up after its attempts (20) and ends the pass itself, and
// a reader that falls silent stops being fresh. m.mu held.
func (m *Manager) readerRetrying(j *Job, now time.Time) bool {
	t := j.LinkTrouble
	if t == nil || t.Pass != j.PassNo || t.Last.IsZero() {
		return false
	}
	wait := linkWaitDefault
	if t.WaitS > 0 {
		wait = time.Duration(t.WaitS) * time.Second
	}
	return now.Sub(t.Last) < 2*wait+linkAttemptAllow
}

// attemptText: "attempt N of M at <time>".
func attemptText(t *LinkTrouble) string {
	s := "its latest attempt"
	switch {
	case t.Attempt > 0 && t.Of > 0:
		s = fmt.Sprintf("attempt %d of %d", t.Attempt, t.Of)
	case t.Attempt > 0:
		s = fmt.Sprintf("attempt %d", t.Attempt)
	}
	return s + " at " + clockAt(t.Last)
}

// retryingIn: "retrying in 1m0s" in an older reader's warning.
var retryingIn = regexp.MustCompile(`retrying in ([0-9][0-9a-z.]*)`)

// linkTroubleEvent takes the reader's word on its connection to the new
// VM; reports whether the job changed. m.mu held.
func (m *Manager) linkTroubleEvent(j *Job, e *trace.Event) bool {
	if e.Role != "source" || e.Step != "connect" || e.Pass == 0 || e.Pass != j.PassNo || (j.State != "syncing" && j.State != "cutover") {
		return false
	}
	at := e.When().UTC()
	if trace.LevelRank(e.Level) < 2 {
		// "connected to …", "reconnected to …": it gets through again.
		if e.Ph == trace.PhOK || strings.HasPrefix(e.Msg, "reconnected") {
			if j.LinkTrouble != nil {
				j.LinkTrouble = nil
				return true
			}
		}
		return false
	}
	t := j.LinkTrouble
	if t == nil {
		t = &LinkTrouble{Since: at}
		j.LinkTrouble = t
	}
	t.Last = at
	t.Attempt, t.Of = fieldInt(e.F, "attempt"), fieldInt(e.F, "of")
	t.Target, _ = e.F["target"].(string)
	t.Error, _ = e.F["error"].(string)
	t.Pass, t.WaitS = e.Pass, fieldInt(e.F, "wait_s")
	if t.WaitS == 0 {
		if mm := retryingIn.FindStringSubmatch(e.Msg); mm != nil {
			if d, err := time.ParseDuration(mm[1]); err == nil && d > 0 {
				t.WaitS = int((d + time.Second - 1) / time.Second)
			}
		}
	}
	if t.Error == "" {
		t.Error = e.Err
	}
	m.groupPoke(j)
	return true
}

func fieldInt(f map[string]interface{}, k string) int {
	switch v := f[k].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	}
	return 0
}

// linkTroubleText: what a group's page says of a member whose copy cannot
// reach its new VM.
func (m *Manager) linkTroubleText(j *Job, final bool) string {
	t := j.LinkTrouble
	s := "its copy before the cutover cannot reach the new VM, retrying since " + m.shownClock(t.Since)
	if final {
		s = "its final copy cannot reach the new VM, retrying since " + m.shownClock(t.Since)
	}
	switch {
	case t.Attempt > 0 && t.Of > 0:
		s += fmt.Sprintf(", attempt %d of %d", t.Attempt, t.Of)
	case t.Attempt > 0:
		s += fmt.Sprintf(", attempt %d", t.Attempt)
	}
	if t.Error != "" {
		s += " (" + truncRunes(t.Error, 160) + ")"
	}
	return s
}

// copyStuck: a member's copy before the cutover is running and cannot reach
// its new VM. m.mu held.
func copyStuck(j *Job) bool {
	return j.State == "syncing" && j.LinkTrouble != nil
}

// heldForCopy: the group is held for a member's copy before the cutover.
func heldForCopy(h *GroupHold) bool {
	return h != nil && (h.Why == "copy-stuck" || h.Why == "copy-failed")
}

// stuckFrom: since when a member's copy before the cutover has made no
// progress, as the group's hold counts it: the cutover's order, the start
// of the first pass of the copy asked for (it may have waited in line),
// the last time it moved data, or a person's "try again", whichever is
// last. A pass that starts again (the manager's automatic try, a pass
// taken up again) does not count: on the lab (release 142) restarting the
// clock at each of them held the group only after 4 min 53 s instead of 3.
func stuckFrom(c *GroupCut, j *Job, mem *GroupMember) time.Time {
	from := c.Asked
	if mem.CopyAsked != nil && mem.CopyAsked.After(from) {
		from = *mem.CopyAsked
		for _, p := range j.Passes {
			if !p.Start.Before(from.Add(-time.Second)) {
				if p.Start.After(from) {
					from = p.Start
				}
				break
			}
		}
	}
	if j.MovedAt != nil && j.MovedAt.After(from) {
		from = *j.MovedAt
	}
	if mem.WaitFrom != nil && mem.WaitFrom.After(from) {
		from = *mem.WaitFrom
	}
	return from
}

// groupCopyStuck names a member whose copy before the cutover cannot reach
// its new VM in the group's record (once per trouble), and holds the group
// when it has made no progress for the group's hold time. Reports whether
// the group was held. m.mu held.
func (m *Manager) groupCopyStuck(g *AppGroup, j *Job, mem *GroupMember, now time.Time) bool {
	if !copyStuck(j) {
		mem.TroubleSaid = nil
		return false
	}
	t := j.LinkTrouble
	if mem.TroubleSaid == nil || !mem.TroubleSaid.Equal(t.Since) {
		since := t.Since
		mem.TroubleSaid = &since
		m.groupLog(g, trace.Warn, trace.PhFail, j.Name+": "+m.linkTroubleText(j, false), trace.F{"job": j.ID})
	}
	from := stuckFrom(g.Cut, j, mem)
	if now.Sub(from) < holdAfter(g) {
		return false
	}
	text := fmt.Sprintf("%s; no progress for %s (this group waits %s at most)", m.linkTroubleText(j, false), durWords(now.Sub(from).Seconds(), nil), durWords(holdAfter(g).Seconds(), nil))
	m.groupHold(g, "copy-stuck", j, text, []string{"retry", "start-good", "give-up"})
	return true
}
