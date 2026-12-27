package manager

// What the system of a new VM says of itself after its first start: which ports it has
// open to other machines, who is connected to them, and which drives it has.
//
// An open port that the manager can reach says little. A service on UDP answers nobody
// (servesudp.go), and between the new VM and those who used the old machine there may be
// a route or a firewall that the manager does not see (users.go). So the program that
// brings the new system's first report stays (cmd/hcimig-report, look), where the
// source's agent knew something to compare with, or the new system's clock is wrong
// (newclock.go), or one of its ports stays silent (publicnet.go), or its Windows is not
// activated (activation.go), or a service of the source does not run there
// (ownservices.go), or one of its drives is missing (newdrives.go), or another machine there has its name (samename.go): for minutes, for
// the first day at work, or until a program that ran at somebody's desktop runs again
// (deskprograms.go). It is placed by the
// adaptation, reports with the same code, is told with each answer when to say it again,
// and is removed when nothing more is wanted.

import (
	"fmt"
	"time"
)

// NewLook is Job.NewLook: what is known of that program.
type NewLook struct {
	// Placed: the adaptation put it into the new system (an older boot image does not,
	// and none is for a Windows before 7). Told: nothing more is wanted from it.
	Placed bool `json:"placed,omitempty"`
	Told   bool `json:"told,omitempty"`
	// FirstAt, SaidAt: when it was heard first and last, since the new VM was started.
	FirstAt *time.Time `json:"first_at,omitempty"`
	SaidAt  *time.Time `json:"said_at,omitempty"`
	// Name: the computer name that the new system has (samename.go).
	Name string `json:"name,omitempty"`
	// Firewall: what a Windows says of the ports that stay silent (publicnet.go).
	Firewall *NewFirewall `json:"firewall,omitempty"`
}

const (
	// openAgain: how often the new system says it again while one of the source's ports
	// is missing (what changes there it says at once), its clock is wrong, or a service does
	// not run yet. openAgainLate:
	// after the time in which a service comes up by itself, or a time service sets the
	// clock, and while its users are waited for.
	openAgain     = time.Minute
	openAgainLate = 5 * time.Minute
)

// lookBefore keeps, when a cutover starts, what the source serves and that others used
// it. Of a source that is not at work now, because an earlier try took it off, what is
// known from then stands. m.mu held.
func (m *Manager) lookBefore(j *Job) {
	src := m.Nodes[j.SourceNode]
	mode, _ := m.answerMode(j)
	if mode != "off" && j.NewLook != nil && !m.srcServes(j) {
		return
	}
	j.NewDrives = m.drivesBefore(j, src)
	if mode == "off" || !agentInside(src) { // its clock alone: it says that by itself
		j.ServesUDP, j.Users, j.Calls, j.Desk, j.NewLook = nil, nil, nil, nil, &NewLook{}
		return
	}
	defer m.pairsLately()()
	j.ServesUDP, j.Users, j.Calls, j.Desk, j.NewLook = servesBefore(j, src, m.takers(src)), nil, nil, deskBefore(src), &NewLook{}
	if src.UsedBy > 0 && !m.servedByOthers(src) {
		j.Users = &UsersBack{}
	}
	if src.CallsOut > 0 || src.UsedBy > 0 { // (one that calls nobody may call its own old address)
		j.Calls = &UsersBack{Moves: m.movesWork(src)}
		go m.talksFor(src.ID, j.ID)
	}
}

// lookBegin: the new VM was started. m.mu held.
func (m *Manager) lookBegin(j *Job, now time.Time) {
	for _, b := range []*UsersBack{j.Users, j.Calls} {
		if b != nil {
			*b = UsersBack{Moves: b.Moves}
		}
	}
	if b := j.AnswerBefore; b != nil {
		for i := range b.Open {
			b.Open[i].At = ""
		}
	}
	if l := j.NewLook; l != nil {
		*l = NewLook{Placed: l.Placed && j.ToolsKey != nil}
	}
	j.NewClock, j.Activation = nil, nil
	if n := j.NewServices; n != nil {
		*n = NewServices{Placed: n.Placed}
	}
	if n := j.NewDrives; n != nil {
		n.Now, n.SaidAt, j.Check.WaitsDrives = nil, nil, ""
	}
	m.servesRowBegin(j, now)
	m.webRowBegin(j, now)
	m.deskRowBegin(j)
}

// lookOpen: the new system may still say something: the code with which it reports is
// kept for it.
func (j *Job) lookOpen() bool { return j.NewLook != nil && j.NewLook.Placed && !j.NewLook.Told }

// newFrom: from when the time counts that a service has to come up, and its users to come
// back: the start of the new VM, or the first word of its system when somebody started it
// later on the platform.
func (j *Job) newFrom() time.Time {
	from := j.looksSince()
	if l := j.NewLook; l != nil && l.FirstAt != nil && l.FirstAt.After(from) {
		from = *l.FirstAt
	}
	return from
}

// lookSaid takes a word of that program, and returns after how long it is to say that
// again (0: no more), and whether it is to say who is connected.
func (m *Manager) lookSaid(id string, in *toolsReportIn, now time.Time) (again time.Duration, talks bool) {
	m.mu.Lock()
	j := m.Jobs[id]
	if j == nil || j.NewLook == nil {
		m.mu.Unlock()
		return 0, false
	}
	c, l := j.Check, j.NewLook
	if c == nil || j.State != "done" { // the start was ordered, and the cutover is not at its end
		m.mu.Unlock()
		return openAgain, false
	}
	at := now.UTC()
	if l.SaidAt = &at; l.FirstAt == nil {
		l.FirstAt = &at
	}
	again = m.servesSaid(j, in.Open, now) // before the word that the system is up, which makes a machine checked
	m.clockSaid(j, in.clock, now)
	m.newSvcSaid(j, in.Services, now)
	for _, a := range []time.Duration{m.clockAgain(j, now), m.drivesSaid(j, in.Drives, now), m.newSvcAgain(j, now), m.deskSaid(j, in.Desk, now), m.fireSaid(j, in, now), m.activationSaid(j, in.Activation, now), m.nameSaid(j, in.Name, now)} {
		if a > 0 && (again == 0 || a < again) {
			again = a
		}
	}
	m.checkUp(j, fmt.Sprintf("the new system itself reported to the manager at %s (its first-start script)", at.Format(checkTime)))
	m.heard(j)
	if c.Closed && j.servesOpen() { // it came up when nobody waited any more
		m.checkReopen(j)
	}
	since, from, others := c.Since, j.newFrom(), j.Users != nil || j.Calls != nil
	m.save()
	m.mu.Unlock()
	if others {
		if wait := m.talksSaid(id, in, since, from, now); wait > 0 {
			if talks = true; again == 0 || wait < again {
				again = wait
			}
		}
	}
	if again == 0 {
		m.mu.Lock()
		if j := m.Jobs[id]; j != nil && j.NewLook == l {
			l.Told = true
			j.endToolsKey()
			m.save()
		}
		m.mu.Unlock()
	}
	return again, talks
}
