package manager

// A person's word on a machine after its cutover: "I looked at the new VM, and
// it is in order".
//
// The check after the cutover says "needs a look" and what was found. Whoever
// did what it asks for had no way to say so: fixed IP settings typed on the
// console, a service that is meant to be gone, a network that is separate on
// purpose. The machine stayed "needs a look" for good, and with hundreds of
// machines nobody could tell the ones that were looked at from the others.
//
// The word settles what is found until then. What is found later counts again.

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"hcimig/internal/trace"
)

// CheckWord is a person's word that a machine is in order after its cutover.
type CheckWord struct {
	By   string    `json:"by,omitempty"` // the account's name
	At   time.Time `json:"at"`
	Note string    `json:"note,omitempty"` // what the person looked at or did
	// Was, Why: what the check said until then (look | pending), and the reason.
	Was string `json:"was"`
	Why string `json:"why,omitempty"`
	// Rows: the check's statements that needed a look then.
	Rows []string `json:"rows,omitempty"`
	// Report: what only the migration report found (verdict.go), as it was
	// when it was first worked out after the word; ReportRead: that was done.
	Report     []string `json:"report,omitempty"`
	ReportRead bool     `json:"report_read,omitempty"`
	// Left: the word was the tick of the new VM's start alone. These statements of the
	// report needed a look beside it, and stay open.
	Left []string `json:"left,omitempty"`
}

// checkNoteMax: how long a person's note may be, in characters.
const checkNoteMax = 500

// settles: what this row of the check found was known when the person said that
// the machine is in order.
func (w *CheckWord) settles(key string) bool {
	return w != nil && contains(w.Rows, key)
}

// settlesReport: the same for a statement that only the migration report makes.
// Until the report was read once after the word, all it says was known then.
func (w *CheckWord) settlesReport(key string) bool {
	return w != nil && !contains(w.Left, key) && (!w.ReportRead || contains(w.Report, key))
}

// reportWasRead: the report's findings (their keys) at the time of the word.
func (w *CheckWord) reportWasRead(keys []string) {
	if w == nil || w.ReportRead {
		return
	}
	w.Report, w.ReportRead = keys, true
	for i, k := range w.Rows {
		if k == rowReport { // from here on a row for the report is about something new
			w.Rows = append(w.Rows[:i:i], w.Rows[i+1:]...)
			break
		}
	}
}

// checkedByPerson takes a person's word that the new VM is in order, or, with what it
// leaves open, that it was started. m.mu held.
func (m *Manager) checkedByPerson(j *Job, note string, left ...string) error {
	c := j.Check
	switch {
	case j.State != "done":
		return errors.New("only a machine that is cut over can be marked as checked; this one is " + stateWords(j.State))
	case c == nil: // cut over by a version that made no check: a person's word is all there is
	case c.State == checkOK && c.Person != nil:
		return errors.New("this machine is marked as checked already")
	case c.State == checkOK:
		return errors.New("this machine is checked: there is nothing to mark")
	}
	note = strings.Join(strings.Fields(note), " ")
	if n := utf8.RuneCountInString(note); n > checkNoteMax {
		return fmt.Errorf("the note has %d characters: at most %d", n, checkNoteMax)
	}
	now := time.Now()
	m.checkForWord(j).takeWord(note, now, left...)
	m.startedByHand(j)
	delete(m.checkOpen, j.ID)
	m.checkJudge(j, now)
	return nil
}

// takeWord puts a person's word into the check: what needed a look until then is
// settled by it, except the report's statements in left.
func (c *AfterCheck) takeWord(note string, now time.Time, left ...string) {
	w := &CheckWord{At: now.UTC(), Note: note, Was: c.State, Why: c.Why, Left: left}
	if own := checkWithoutReport(c); own.State == checkPending || c.Person != nil && c.Person.Was == checkPending {
		// That its system is up is settled with it, whatever the report found beside that.
		if w.Was = checkPending; len(left) > 0 {
			w.Why = own.Why
		}
	}
	for i := range c.Rows {
		if c.Rows[i].State == rowLook && (len(left) == 0 || c.Rows[i].Key != rowReport) {
			w.Rows = append(w.Rows, c.Rows[i].Key)
		}
	}
	if c.Person != nil { // something was found after an earlier word: that one stays in the record's log
		for _, k := range c.Person.Rows {
			if !contains(w.Rows, k) {
				w.Rows = append(w.Rows, k)
			}
		}
	}
	c.Person, c.Waits, c.WaitsUDP, c.WaitsWeb, c.WaitsDrives, c.Closed = w, "", "", "", "", true
}

// checkedByPersonBy records who gave the word, once the action went through
// (noteCutoverBy). m.mu held.
func (m *Manager) checkedByPersonBy(j *Job, who string) {
	c := j.Check
	if c == nil || c.Person == nil || c.Person.By != "" {
		return
	}
	c.Person.By = who
	msg := who + " looked at the new VM and says that it is in order"
	if len(c.Person.Left) > 0 {
		msg = who + " says that the new VM was started"
	}
	if c.Person.Note != "" {
		msg += ": " + c.Person.Note
	}
	if c.Person.Why != "" {
		msg += ". Until then: " + c.Person.Why
	}
	j.logStep(trace.Info, "check.person", trace.PhOK, msg, trace.F{"by": who, "was": c.Person.Was})
}

// personCells: the CSV's cells of a person's word.
func personCells(c *AfterCheck, ts func(time.Time) string) []string {
	if c == nil || c.Person == nil {
		return []string{"", "", ""}
	}
	return []string{c.Person.By, ts(c.Person.At), c.Person.Note}
}
