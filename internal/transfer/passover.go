package transfer

// Which copies may write to the new VM.
//
// A machine can wake up in the middle of a copy that is long over: it was set
// back to a snapshot that holds its memory, a copy of it was started from one,
// or it stood still for hours. What reads it goes on where it was: it finds
// its connection gone, connects again with the token that it still has and
// says that it is at its copy N. Until 2026-12-25 the new VM took that session,
// and the older state of the machine was written over what a later copy had
// brought (the lab, release 184: 75 MiB, and the migration still counted as
// copied).
//
// So the number of the copy counts. The new VM knows up to which one all are
// over, and refuses the sessions of those. It knows that
//
//   - from the manager (SetOver), whose word counts more than its own: a
//     number is used again when the source had refused the order that had it,
//     and a new VM that was restarted has no knowledge of its own;
//   - from the sessions: with a copy the ones before it are over, and so is
//     one whose sender has read the answer to its last word (Msg "bye").
//
// A sender that says no number is an older one, and taken as before.

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

const notOrderedText = "a copy that this manager did not order was refused"

// NotOrdered is why a session of copy number pass is refused, by the new VM and
// by the manager's relay (0: it did not say its number).
func NotOrdered(pass int) error {
	is := "no copy of this machine is under way"
	if pass > 0 {
		is = fmt.Sprintf("copy %d of this machine is not under way", pass)
	}
	return errors.New(notOrderedText + ": " + is + ". Nothing of it was written to the new VM. The machine that sent it was set back to a snapshot with its memory, is a copy of the source that was made while it ran, or stood still for long")
}

// IsNotOrdered reports whether s is (or carries) such a refusal.
func IsNotOrdered(s string) bool { return strings.Contains(s, notOrderedText) }

// overStep: how the steps of a session end whose copy is over.
const overStep = "this copy is over: its connection was closed"

// ForJob tells the receiver which migration it serves. What is known of the
// copies of another one says nothing.
func (r *Receiver) ForJob(job string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.overJob != job {
		r.overJob, r.over = job, 0
	}
}

// SetOver is the manager's word: every copy of job up to number n is over. A
// session of one of them that still runs is ended. A manager that names one
// less than this side knows of has not heard yet how the last one ended.
func (r *Receiver) SetOver(job string, n int) {
	r.mu.Lock()
	if r.overJob != job || n != r.over-1 {
		r.overJob, r.over = job, n
	}
	r.mu.Unlock()
	r.endOver()
}

// begins: the sender of copy number pass is here, so the ones before it are
// over. Why it is refused: it is over itself.
func (r *Receiver) begins(pass int) error {
	if pass <= 0 {
		return nil
	}
	r.mu.Lock()
	over := pass <= r.over
	if !over {
		r.over = pass - 1
	}
	r.mu.Unlock()
	if over {
		return NotOrdered(pass)
	}
	r.endOver()
	return nil
}

// ended: the sender of copy number pass has read the answer to its last word.
func (r *Receiver) ended(pass int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if pass > r.over {
		r.over = pass
	}
}

// endOver closes the connection of the session that runs when its copy is over.
// Not while the guest is adapted (as endDead).
func (r *Receiver) endOver() {
	r.mu.Lock()
	c := r.on
	if c == nil || r.onPass <= 0 || r.onPass > r.over || r.status.Phase == "finalizing" {
		r.mu.Unlock()
		return
	}
	r.on = nil
	r.mu.Unlock()
	r.markDropped(c, overStep)
	c.Close()
}

// refuse answers a session that is not taken. An older sender tries again
// twenty times: only its first try is a warning.
func (r *Receiver) refuse(c *proto.Conn, tl *trace.Logger, pass int, why error) error {
	r.mu.Lock()
	level := trace.Warn
	if r.refused == pass {
		level = trace.Debug
	}
	r.refused = pass
	r.mu.Unlock()
	if tl != nil {
		tl.With(tl.Job(), pass).Event(level, "connect", why.Error(), trace.F{"peer": c.RemoteAddr().String()})
	}
	c.WriteJSON(Msg{Op: "error", Error: why.Error()})
	c.DrainPeer(refusedWait)
	return why
}

// refusedWait: how long the sender has to read why it is refused.
var refusedWait = 10 * time.Second

// answered waits for the sender to say that it has read the answer to its last
// word, or to close the connection (an older one). It closes first: closing
// here, with a ping of its still unread, can cost it the answer
// (proto.Conn.DrainPeer).
func (r *Receiver) answered(c *proto.Conn, pass int) {
	t := time.AfterFunc(donePeerWait, func() { c.Close() })
	defer t.Stop()
	var bye Msg
	if c.ReadJSON(&bye) == nil && bye.Op == "bye" {
		r.ended(pass)
	}
}
