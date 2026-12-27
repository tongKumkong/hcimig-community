package manager

// A platform that gives no answer at all.
//
// An SCP was like that for hours (the lab, 2026-12-26): its machine and its port answered, its
// web server did not. A cutover would find it out at its last step, when the new VM is to be
// switched to its own disk, with the source off already. The source would go on after some
// minutes, and every other machine planned for the same night would have the same.
//
// So the platform is asked for the state of the new VM before anything is done to a source:
// when somebody opens the question whether to cut over, when a cutover is ordered, shortly
// before the time of a planned one, and while the copies before the final one run. That
// changes nothing. Where no answer comes the platform is held, as one is that takes orders and
// does not begin them (notbegun.go): cutovers to it wait, hcimig goes on asking, and they start
// by themselves when it answers.
//
// The same is true where the platform answers, and hcimig cannot give it an order: nobody
// signed in to it since the manager was started again, it refuses the sign-in (a new
// password), or it shows another certificate than the one that is trusted. That needs a
// person (platLocked).

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/dest"
)

// Vars for tests.
var (
	platFresh   = 2 * time.Minute  // an answer as old as this still counts
	platSoon    = 3 * time.Second  // as a rule it is there by then. After that a cutover waits for it
	platAhead   = 90 * time.Second // so long before the time of a planned cutover it is asked
	silentAgain = 15 * time.Second // the first question after one without an answer: it may have been one dropped line
	platAsked   = true             // tests of other things do without it
)

// platAnswer: what is known of a platform's answers. Not kept over a restart.
type platAnswer struct {
	asked  time.Time     // a question is under way since then (zero: none is)
	over   chan struct{} // closed when it is over
	good   time.Time     // when the last answer came
	locked time.Time     // it was found out then that a person has to do something first (platLocked)
}

// platLook asks the platform of j's new VM, unless it answered a moment ago, is being asked,
// or is held already and is asked for that. Nobody is asked where a person operates it. m.mu
// held.
func (m *Manager) platLook(j *Job) {
	to := m.ordersTo(j)
	a := m.platAnswers[to]
	held := func() bool { h := m.OrdersStuck[to]; return h != nil && h.Job != "" }
	if !platAsked || j.VM == nil || held() || a != nil && (!a.asked.IsZero() || time.Since(a.good) < platFresh || time.Since(a.locked) < platFresh && m.platLocked(j) != "") {
		return
	}
	if p, _ := m.powerOf(j); p == nil {
		return
	}
	a = m.platOf(to)
	since, over := time.Now(), make(chan struct{})
	a.asked, a.over = since, over
	go func(id string, vm dest.VM) {
		err := m.platAsk(j, vm)
		m.mu.Lock()
		defer m.mu.Unlock()
		a.asked = time.Time{}
		close(over)
		var other *errCertChanged
		switch {
		case errors.As(err, &other), signInRefused(err):
			a.locked = time.Now()
		case !errors.Is(err, dest.ErrNoAnswer):
			a.good, a.locked = time.Now(), time.Time{} // whatever it said
		case m.Jobs[id] == j && !held():
			m.ordersHold(to, j, since, true, false)
			m.save()
		}
	}(j.ID, *j.VM)
}

// powerOf: who can be asked for the state of j's new VM, and the connection that is used for
// it (nil: the destination has none). m.mu held.
func (m *Manager) powerOf(j *Job) (dest.PowerReporter, *Connection) {
	drv, err := m.driverFor(j)
	if err != nil {
		return nil, nil
	}
	p, _ := drv.(dest.PowerReporter)
	return p, m.connOf(j)
}

// connOf: the connection of j's destination, or nil. m.mu held.
func (m *Manager) connOf(j *Job) *Connection {
	if d := m.Dests[j.Destination]; d != nil {
		return m.Conns[d.Params["connection"]]
	}
	return nil
}

// platAsk asks for the state of vm, j's new VM, and notes on the connection what comes of it:
// a refused sign-in, or another certificate. One that a certificate authority renewed is
// taken, and the platform is asked again. Without m.mu.
func (m *Manager) platAsk(j *Job, vm dest.VM) error {
	for try := 1; ; try++ {
		m.mu.Lock()
		p, c := m.powerOf(j)
		m.mu.Unlock()
		if p == nil {
			return nil // signed out meanwhile: platLocked says so
		}
		_, err := p.Power(&vm)
		if c == nil {
			return err
		}
		if err != nil && strings.Contains(err.Error(), "certificate") {
			if again, cerr := m.certCheck(c); cerr != nil {
				return cerr
			} else if again && try == 1 {
				continue
			}
		}
		m.mu.Lock()
		if m.Conns[c.Name] == c && c.password != "" && (signInRefused(err) || err == nil && c.Refused != nil) {
			m.signInNote(c, err)
		}
		m.mu.Unlock()
		return err
	}
}

// platLocked: hcimig cannot give the platform of j's new VM an order before a person has done
// something on its connection's card. "" when it can. m.mu held.
func (m *Manager) platLocked(j *Job) string {
	c := m.connOf(j)
	switch {
	case c == nil:
		return ""
	case c.needsSignIn():
		return fmt.Sprintf("hcimig has no sign-in that %s takes: sign in again on that connection's card", c.Name)
	case c.CertChanged != nil && m.platAnswers[m.ordersTo(j)] != nil && !m.platAnswers[m.ordersTo(j)].locked.IsZero():
		return fmt.Sprintf("%s shows another certificate than the one that is trusted: an admin looks at it on that connection's card", c.Name)
	}
	return ""
}

// platOf: what is known of that platform's answers, to be changed. m.mu held.
func (m *Manager) platOf(to string) *platAnswer {
	a := m.platAnswers[to]
	if a == nil {
		if m.platAnswers == nil {
			m.platAnswers = map[string]*platAnswer{}
		}
		a = &platAnswer{}
		m.platAnswers[to] = a
	}
	return a
}

// platSaid: that platform answered, or carried out an order. m.mu held.
func (m *Manager) platSaid(to string) { m.platOf(to).good = time.Now() }

// platAnswered: the platform of j's new VM answered a moment ago, or there is nobody to ask. If
// not, it is being asked now, and ordersWait says so where that takes long. m.mu held.
func (m *Manager) platAnswered(j *Job) bool {
	m.platLook(j)
	a := m.platAnswers[m.ordersTo(j)]
	return a == nil || a.asked.IsZero()
}

// platLookDue asks it for a cutover that is on its way: while the copies before the final one
// run, and shortly before the time of a planned one. m.mu held.
func (m *Manager) platLookDue(j *Job, now time.Time) {
	if j.State == "done" || j.State == "cutover" {
		return
	}
	at := m.plannedAt(j)
	if j.ThenCutover || at != nil && !at.IsZero() && at.Sub(now) < platAhead && now.Sub(*at) < cutoverPlanGrace {
		m.platLook(j)
	}
}

// platFirst asks it for a cutover that is about to be ordered, and waits a moment: the order
// then knows of a platform that gives no answer. Without m.mu.
func (m *Manager) platFirst(id string) {
	m.mu.Lock()
	var over chan struct{}
	if j := m.Jobs[id]; j != nil && !m.platAnswered(j) {
		over = m.platAnswers[m.ordersTo(j)].over
	}
	m.mu.Unlock()
	if over == nil {
		return
	}
	t := time.NewTimer(platSoon + 50*time.Millisecond)
	defer t.Stop()
	select {
	case <-over:
	case <-t.C:
	}
}

// platSilent: what a cutover to the platform waits for that gave no answer since then.
func platSilent(name string, since time.Time) string {
	return fmt.Sprintf("%s has not answered since %s. hcimig asks it every %d minutes", name, clockAt(since), int(ordersAgain/time.Minute))
}
