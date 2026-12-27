package manager

// What a copy of hcimig left on its source VM (Job.SourceLeft).
//
// A copy through a platform reads a snapshot or a checkpoint of the source VM
// and removes it at its end. When the platform refuses that (another task
// holds the VM, a datastore is full, the platform does not answer), it stays,
// and grows on a production machine until somebody notices: it was a line in
// the reader's log only. Now the report of the copy names what stayed, and:
//
//   - the next copy removes it when it opens the source, as before;
//   - between copies and after the last one the reader is told to try again
//     (CmdTidySource), soon at first and then less often. The order names
//     exactly what the copy reported: carried out twice, it finds nothing the
//     second time;
//   - the machine's page shows it with what is to be cleaned up; a
//     notification tells it once, when trying again did not help;
//   - all of it ends by itself when the reader finds it gone, also when a
//     person removed it on the platform.
//
// A platform that does not say whether it removed a snapshot, but shows the VM
// without it, is believed, and nobody is told. The reader looks once more later
// (Job.LeftAgain): a snapshot was seen coming back, and after the last copy no
// other one would find it.
//
// What a final copy made is mostly still being removed when the copy is over: the
// new VM needs nothing of it and is not kept waiting (Command.FreeLater). Until the
// reader says that it is through, that is looked for in the same way, should the
// reader not get to it.

import (
	"errors"
	"fmt"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// CmdTidySource orders a reader to take away what a copy left on its source
// VM (Command.Left); KnowsTidySource is how a reader says that it does it.
const (
	CmdTidySource   = "tidy-source"
	KnowsTidySource = "tidy-source"
)

// leftWaits: how long after a try the next one follows; the last one goes on.
var leftWaits = []time.Duration{5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 6 * time.Hour}

const (
	// leftTold: after so many tries that did not help a person is told (about
	// two hours after the copy).
	leftTold = 4
	// tidyTakes: merging a big snapshot takes hours; an order that was not
	// answered for longer is given again.
	tidyTakes = 3 * time.Hour
)

// LeftWord is a reader's word on what of hcimig's stays on its source VM: with
// the end of a copy (only when something does), or as the answer to
// CmdTidySource (Asked; nothing named: nothing is left).
type LeftWord struct {
	Left  []inventory.Left `json:"left,omitempty"`
	Why   string           `json:"why,omitempty"`
	Asked bool             `json:"asked,omitempty"`
	// Again: gone as far as the platform shows, without its word on it: to be
	// looked for once more.
	Again []inventory.Left `json:"again,omitempty"`
	// Going: Again is still being removed, and the copy is over. Over: that has
	// ended; what stays all the same is in Left.
	Going bool `json:"going,omitempty"`
	Over  bool `json:"over,omitempty"`
}

// LeftAgain is that as the job keeps it.
type LeftAgain struct {
	Left  []inventory.Left `json:"left"`
	Looks int              `json:"looks,omitempty"` // looked for so often
	Next  time.Time        `json:"next"`
	Going bool             `json:"going,omitempty"` // LeftWord.Going
	asked time.Time        // an order is out since
}

// leftAgain: how long after the copy, and then after the first look, the source is
// looked at. leftAgainEnds: not any more when no reader could do it for so long.
var leftAgain = []time.Duration{5 * time.Minute, 30 * time.Minute}

const leftAgainEnds = 24 * time.Hour

// SourceLeft is that as the job keeps it.
type SourceLeft struct {
	Left  []inventory.Left `json:"left"`
	Names string           `json:"names"` // them in one line
	Why   string           `json:"why,omitempty"`
	Since time.Time        `json:"since"`
	Tries int              `json:"tries,omitempty"` // tried again so often
	Next  time.Time        `json:"next"`            // and again then
	asked time.Time        // an order is out since
}

// sourceLeftSaid takes a reader's word in. m.mu held.
func (m *Manager) sourceLeftSaid(j *Job, w *LeftWord) {
	l, now := j.SourceLeft, m.now()
	if a := j.LeftAgain; w.Over && a != nil && a.Going {
		j.LeftAgain = nil
		m.save()
	}
	if a := j.LeftAgain; a != nil && l == nil && w.Asked && !a.asked.IsZero() {
		a.asked, a.Going = time.Time{}, false
		if a.Looks++; len(w.Left) > 0 {
			// It came back and stays: from here on as what a copy left.
			j.LeftAgain, w = nil, &LeftWord{Left: w.Left, Why: w.Why}
		} else if a.Looks < len(leftAgain) {
			a.Next = now.Add(leftAgain[a.Looks]).UTC()
		} else {
			j.LeftAgain = nil
		}
		m.save()
	}
	if len(w.Again) > 0 {
		j.LeftAgain = &LeftAgain{Left: w.Again, Going: w.Going, Next: now.Add(leftAgain[0]).UTC()}
		m.save()
	}
	if len(w.Left) == 0 {
		if l != nil && w.Asked {
			m.sourceLeftGone(j, "its reader found nothing of it any more, or removed it")
		}
		return
	}
	if l == nil {
		if w.Asked {
			return // a person said meanwhile that it is gone
		}
		l = &SourceLeft{Since: now.UTC()}
		j.SourceLeft = l
	}
	first := l.Names == ""
	if w.Asked {
		l.Tries++
		l.Left = w.Left
	} else {
		l.Left = moreLeft(l.Left, w.Left)
	}
	wait := leftWaits[len(leftWaits)-1]
	if l.Tries < len(leftWaits) {
		wait = leftWaits[l.Tries]
	}
	l.Names, l.Why = inventory.LeftNames(l.Left), clip(trace.Redact(w.Why), 500)
	l.asked, l.Next = time.Time{}, now.Add(wait).UTC()
	switch {
	case first:
		j.logStep(trace.Warn, "source.left", trace.PhFail, "the platform did not let go of what this copy made on the source VM: "+l.Names+" stays there and grows until it is removed ("+l.Why+"). hcimig tries again by itself, and with the next copy", trace.F{"left": l.Names})
	case l.Tries == leftTold:
		j.logStep(trace.Warn, "source.left", trace.PhFail, fmt.Sprintf("%s is still on the source VM after %d more tries (%s). hcimig goes on trying; or remove it on the platform yourself", l.Names, l.Tries, l.Why), trace.F{"left": l.Names})
		m.notify("problem", "source.left", j, "hcimig could not remove "+l.Names+" from the source VM, and it grows there ("+l.Why+"). It goes on trying; or remove it on the platform yourself")
	}
	m.save()
}

// removing: j's last copy is over, and its reader still removes what the copy made
// on the source.
func (j *Job) removing() bool { return j.LeftAgain != nil && j.LeftAgain.Going }

// moreLeft: old, and what of more is not in it.
func moreLeft(old, more []inventory.Left) []inventory.Left {
	out := append([]inventory.Left(nil), old...)
	for _, l := range more {
		known := false
		for _, o := range old {
			known = known || o == l
		}
		if !known {
			out = append(out, l)
		}
	}
	return out
}

// sourceLeftGone: nothing is left on j's source any more. m.mu held.
func (m *Manager) sourceLeftGone(j *Job, how string) {
	l := j.SourceLeft
	j.SourceLeft = nil
	j.logStep(trace.Info, "source.left", trace.PhOK, fmt.Sprintf("%s is no longer on the source VM (%s), %s after the copy that left it", l.Names, how, m.now().Sub(l.Since).Round(time.Minute)), nil)
	m.save()
}

// tidySource orders j's reader to take away what is left on its source; why
// not now, if it is not. m.mu held.
func (m *Manager) tidySource(j *Job) error {
	if l := j.SourceLeft; l != nil {
		return m.tidyOrder(j, l.Left, &l.asked)
	}
	return errors.New("nothing of hcimig is known to be left on this source")
}

// tidyOrder orders j's reader to look for left on its source and to take it away.
// asked: since when that order is out. m.mu held.
func (m *Manager) tidyOrder(j *Job, left []inventory.Left, asked *time.Time) error {
	src, names := m.Nodes[j.SourceNode], inventory.LeftNames(left)
	switch {
	case passRunning(j) || j.busy != "":
		return errors.New("a copy or another step runs on this machine: a copy removes what is left by itself when it opens the source")
	case src == nil || !src.online():
		return errors.New("the reader of this source is not reporting in: remove " + names + " on the platform yourself, then say here that it is gone")
	case !contains(src.Knows, KnowsTidySource):
		return errors.New("the reader of this source is older than this order: update it, or remove " + names + " on the platform yourself")
	case !asked.IsZero() && m.now().Sub(*asked) < tidyTakes:
		return nil // on its way
	}
	*asked = m.now()
	m.enqueue(src, Command{Cmd: CmdTidySource, Job: j.ID, Pass: j.PassNo, Left: left})
	return nil
}

// srcLeftTick has it tried again when its time has come. m.mu held.
func (m *Manager) srcLeftTick() {
	for _, j := range m.Jobs {
		if l := j.SourceLeft; l != nil {
			if !m.now().Before(l.Next) {
				m.tidySource(j)
			}
		} else if a := j.LeftAgain; a != nil && m.now().Sub(a.Next) > leftAgainEnds {
			j.LeftAgain = nil
			m.save()
		} else if a != nil && !m.now().Before(a.Next) {
			m.tidyOrder(j, a.Left, &a.asked)
		}
	}
}
