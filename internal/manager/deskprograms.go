package manager

// Programs that ran on the source at the desktop of somebody who was signed in, looked
// for after the cutover.
//
// The program of a control room or the one at a scale starts when a person signs in, or
// by a click, and a cutover is a restart. The new VM is up and answers, and was called
// checked; that the program was not there was seen when its values were missed. The
// source's agent names such programs (internal/source/deskwork.go), and the new system is
// asked for each by its name (newlook.go). Until they run there the machine's page says
// that somebody has to sign in; when they do, the finding goes by itself.

import (
	"strings"
	"time"

	"hcimig/internal/trace"
)

// rowDesk: the programs that ran at somebody's desktop run on the new VM.
const rowDesk = "desk"

// DeskPrograms is Job.Desk.
type DeskPrograms struct {
	// Programs: as the source's agent knew them when the cutover started. Runs: those of
	// them that were seen running in the new system. People: how many were signed in there
	// when it spoke last, at SaidAt.
	Programs []string   `json:"programs"`
	Runs     []string   `json:"runs,omitempty"`
	People   int        `json:"people,omitempty"`
	SaidAt   *time.Time `json:"said_at,omitempty"`
}

// deskSaidIn: what the new system says of them (cmd/hcimig-report, look).
type deskSaidIn struct {
	People int      `json:"people"`
	Runs   []string `json:"runs"`
}

// deskBefore: those of the source, when its cutover starts; nil: none.
func deskBefore(src *Node) *DeskPrograms {
	var d DeskPrograms
	for _, h := range src.Machine.ByHand {
		if h.Desk != "" {
			d.Programs = append(d.Programs, h.Desk)
		}
	}
	if d.Programs == nil {
		return nil
	}
	return &d
}

// missing: those that were not seen running in the new system.
func (d *DeskPrograms) missing() (out []string) {
	for _, p := range d.Programs {
		if !contains(d.Runs, p) {
			out = append(out, p)
		}
	}
	return out
}

// deskRowBegin starts the row when the new VM was started. m.mu held.
func (m *Manager) deskRowBegin(j *Job) {
	if d := j.Desk; d != nil {
		j.Desk = &DeskPrograms{Programs: d.Programs}
		m.deskJudge(j)
	}
}

// deskSaid takes the new system's word on them, and returns when it is to say it again;
// 0: it need not. m.mu held.
func (m *Manager) deskSaid(j *Job, in *deskSaidIn, now time.Time) time.Duration {
	d, age := j.Desk, now.Sub(j.newFrom())
	if d == nil {
		return 0
	}
	if in == nil { // it is asked with the answer to this word; one from an older boot image does not know the question
		if d.SaidAt == nil && age < openWait {
			return openAgain
		}
		return 0
	}
	at := now.UTC()
	d.People, d.SaidAt = in.People, &at
	for _, p := range d.missing() { // one that was seen, and was closed again, was started: nobody is asked for it again
		for _, r := range in.Runs {
			if strings.EqualFold(p, r) {
				d.Runs = append(d.Runs, p)
				break
			}
		}
	}
	m.deskJudge(j)
	switch {
	case len(d.missing()) == 0:
		if r := j.Check.row(rowAnswers); r != nil && r.State == rowLook {
			m.looksAnew(j) // a port of one of them did not answer
		}
		return 0
	case age < answerAt[len(answerAt)-1]:
		return openAgain
	}
	return openAgainLate // also after a weekend: the first sign-in can be on Monday
}

// deskJudge says in the check's row what is known of them. m.mu held.
func (m *Manager) deskJudge(j *Job) {
	d := j.Desk
	missing := d.missing()
	state, text := rowLook, "not seen running on the new VM yet: "+strings.Join(missing, ", ")
	const ran = ". On the old machine this ran at the desktop of somebody who was signed in"
	switch {
	case len(missing) == 0:
		state, text = rowChecked, "running on the new VM: "+strings.Join(d.Programs, ", ")
	case d.SaidAt == nil:
		state = rowUnknown
		text = strings.Join(missing, ", ") + ": this ran at the desktop of somebody who was signed in to the old machine, so on the new VM it starts only after a sign-in there. hcimig has no word yet whether it runs"
	case j.after() == "keep" && m.srcServes(j):
		state = rowUnknown
		text += ". The old machine was left running and may still do this work. When it is off, sign in on the new VM's console: this starts only after a sign-in"
	case d.People > 0:
		text += ran + ". Somebody was signed in here too: start it there"
	default:
		text += ran + ", and here nobody was yet. Sign in on the new VM's console, and start it if it does not start by itself"
	}
	m.wayRow(j, rowDesk, state, text, false, trace.F{"programs": strings.Join(d.Programs, ", "), "runs": strings.Join(d.Runs, ", "), "people": d.People})
}

// deskWanted: the programs that the new system is asked for with the answer to its word;
// nil: none. m.mu held.
func (m *Manager) deskWanted(j *Job) []string {
	if j == nil || j.Desk == nil || len(j.Desk.missing()) == 0 {
		return nil
	}
	return j.Desk.Programs
}

// deskWhy: why nothing answers on these ports: their programs wait for somebody at the
// desktop. "" when it is not that, or not known. m.mu held.
func (j *Job) deskWhy(ports []AnswerPort) string {
	d := j.Desk
	if d == nil || d.SaidAt == nil {
		return ""
	}
	var l []string
	for _, p := range ports {
		waits := false
		for _, n := range d.missing() {
			waits = waits || strings.EqualFold(n, p.By)
		}
		if !waits {
			return ""
		}
		if !contains(l, p.By) {
			l = append(l, p.By)
		}
	}
	return "Not seen running there yet: " + strings.Join(l, ", ")
}
