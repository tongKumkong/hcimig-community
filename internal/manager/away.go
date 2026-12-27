package manager

// A PC goes to sleep or is switched off while it is copied: at the end of the
// working day, with a lid that is closed, on an empty battery. The agent asks
// Windows to stay awake for the copy (cmd/hcimig, awake.go), and a person has
// their way all the same. That is no failure and no fault of the network:
// such a copy waits for its PC, however long that takes and without spending
// a try on a machine that is not there, and goes on when it reports in again.
// Its program may then still be at the same copy and take it up by itself
// (resumeLost); otherwise a new one starts.
//
// A cutover, the copy a person asked for right before one and the copies of an
// application group that cuts over do not wait like that: nobody expects the
// cutover the next morning, with somebody at the PC again.

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// retryWhyAway: the PC that is copied does not report in.
const retryWhyAway = "away"

const awayWaits = "waits: the PC may be asleep or switched off"

// awayInLine: the same for a copy that waits its turn (queueTick).
const awayInLine = awayWaits + placeKept + whenBack

var awayWait = &retryWait{
	why: retryWhyAway, step: "source.away", waits: awayWaits,
	backoff: func(bool) []time.Duration { return []time.Duration{awayLook} },
	over:    "the PC is back",
}

const (
	// awayGrace: a PC that is back has this long to say itself that it goes
	// on with the copy it was at.
	awayGrace = 30 * time.Second
	// awayLook: Job.RetryAt while the PC is away; nothing starts at that time.
	awayLook = time.Hour
	// fellMost: a machine that went down so often in a row in the middle of its
	// copy is copied again only when a person says so. fellSoon, fellFar: it does
	// not count when the copy had run for that long and got that much further.
	fellMost = 3
	fellSoon = 30 * time.Minute
	fellFar  = 1 << 30
)

// PCFell counts the copies in a row in whose middle a machine went down.
type PCFell struct {
	N    int   `json:"n"`
	Pass int   `json:"pass"` // the last of them
	At   int64 `json:"at"`   // how far the furthest of them was, in bytes
}

// aPC: n is the agent inside a Windows that is no server.
func aPC(n *Node) bool {
	return agentInside(n) && n.Machine.Platform == "windows" && !strings.Contains(n.Machine.OS, "Server")
}

// keepsAwake: a copy of the PC with node id begins, or goes on, by itself as soon as it
// can: it waits its turn or for something else, is tried again later, or its new VM is made
// first. By then the PC would be asleep, so its agent is told with every answer
// (cmd/hcimig/awake.go).
func (m *Manager) keepsAwake(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if !aPC(n) {
		return false
	}
	j := m.Jobs[n.JobID]
	if j == nil || j.SourceNode != id || j.Paused {
		return false
	}
	return copyStands(j) && m.bothReport(j) || j.RetryAt != nil && !j.notThrough() || (j.State == "new" || j.State == "provisioned") && waveStarted(j, m.manualDest(j))
}

// pcAway: an ordinary copy of j has to wait for its PC. m.mu held.
func (m *Manager) pcAway(j *Job, final bool) bool {
	src := m.Nodes[j.SourceNode]
	return !final && !j.ThenCutover && aPC(src) && !src.online() && !m.groupKeepsCopies(j)
}

// pcBack: the PC a copy waits for reports in again. Sets when the copy
// starts. m.mu held.
func (m *Manager) pcBack(j *Job) bool {
	src, start := m.Nodes[j.SourceNode], m.now().Add(awayGrace)
	if src == nil || !src.online() {
		if j.RetryAt.Before(start) {
			at := m.now().Add(awayLook)
			j.RetryAt = &at
		}
		return false
	}
	if j.RetryAt.After(start) {
		if m.fellAgain(j) {
			return false
		}
		j.RetryAt = &start
		m.jt(j).Event(trace.Info, "source.away", "the PC reports in again: the copy goes on", nil)
		m.save()
	}
	return true
}

// fellAgain: the next copy of j is about to start by itself, and its machine went down
// in the middle of the last ones: a person looks at it first. Until 2026-12-27 only a PC
// was looked at like that. A server with such a disk or driver was brought down by its
// copy again and again, all night, minutes after each time it was back. One that a person
// restarts, or an update, does not count (fell): a Windows too closes its calls then,
// seconds before its network goes. m.mu held.
func (m *Manager) fellAgain(j *Job) bool {
	src := m.Nodes[j.SourceNode]
	if !agentInside(src) || src.shut || !src.fell || !m.wentDown(j, src) {
		return false
	}
	n := j.PCFell.N
	j.PCFell, j.FailedStep = nil, "pass.done"
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = 0, 0, nil, false, ""
	j.QueuedAt, j.QueuedBehind, j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey, j.AheadOfLine = nil, "", "", 0, 0, "", false
	j.NextSync = time.Time{} // nor by its schedule, which goes on with the next copy
	j.Detail = fmt.Sprintf("the machine was restarted %d times in a row in the middle of its copy. The copy may be what brings it down, so it is not started again by itself. Look for disk and driver errors in its system log, then start the copy again: what was copied is kept", n)
	m.logEvent(j, j.Detail, trace.Event{Level: trace.Warn, Step: "pass.retry", Msg: j.Detail, F: trace.F{"restarts": n}})
	m.cutoverNeedsTry(j)
	m.save()
	return true
}

// startedSince: the machine of this agent was started after t, by its own word.
func (n *Node) startedSince(t time.Time) bool { return n.Booted != nil && n.Booted.After(t) }

// wentDown: the machine of j's copy, which reports in again, did not sleep: it was
// started anew since that copy began, and not for the first time. The load of a
// copy can bring one with a bad disk or driver down, and it would do so at each
// try. (Windows' fast shut-down does not count: up_windows.go.) m.mu held.
func (m *Manager) wentDown(j *Job, src *Node) bool {
	if len(j.Passes) == 0 || !src.startedSince(j.Passes[len(j.Passes)-1].Start) {
		return false
	}
	f, p := j.PCFell, &j.Passes[len(j.Passes)-1]
	if f != nil && f.Pass == j.PassNo {
		return f.N >= fellMost // counted
	}
	if f == nil || f.Pass != j.PassNo-1 || p.Compared > f.At+fellFar && p.Seconds > fellSoon.Seconds() {
		f = &PCFell{}
	}
	if f.N, f.Pass = f.N+1, j.PassNo; p.Compared > f.At {
		f.At = p.Compared
	}
	j.PCFell = f
	return f.N >= fellMost
}

// silentText: what a running copy ends with whose source does not report any
// more. m.mu held.
func (m *Manager) silentText(j *Job) string {
	if m.pcAway(j, j.State == "cutover") {
		return "the PC stopped reporting during the copy: it may be asleep or switched off (what was copied is kept)"
	}
	if src := m.Nodes[j.SourceNode]; src != nil && src.VMRef != "" {
		return "the reader of this VM stopped reporting during the copy (what was copied is kept)"
	}
	return "the source stopped reporting during the copy: check that it is on and that hcimig still runs on it (what was copied is kept)"
}
