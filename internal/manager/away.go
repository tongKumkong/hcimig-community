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
	"strings"
	"time"

	"hcimig/internal/trace"
)

// retryWhyAway: the PC that is copied does not report in.
const retryWhyAway = "away"

const awayWaits = "waits: the PC may be asleep or switched off"

// awayInLine: the same for a copy that waits its turn (queueTick).
const awayInLine = awayWaits + "; it keeps its place in the line, and its copy starts when it is back"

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
)

// aPC: n is the agent inside a Windows that is no server.
func aPC(n *Node) bool {
	return agentInside(n) && n.Machine.Platform == "windows" && !strings.Contains(n.Machine.OS, "Server")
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
		j.RetryAt = &start
		m.jt(j).Event(trace.Info, "source.away", "the PC reports in again: the copy goes on", nil)
		m.save()
	}
	return true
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
