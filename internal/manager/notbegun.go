package manager

// A platform that takes orders and does not begin them.
//
// An SCP did so for hours (scp.NotBegunError). A cutover finds it out when its new VM is to
// be switched to its own disk, with the source off already. It stops then, and the source
// goes on. The next one would end in the same way, after some minutes with its source off.
// So the cutovers to that platform wait from then on, before anything is done to their
// sources. The platform is given an order that changes nothing every two minutes, for the
// new VM that found it out. Once it begins that one they go on by themselves.
//
// Nothing else ends that wait: not that this machine is copied again or removed, and not a
// restart of the manager. Where nobody can be asked any more, one cutover goes first, and
// the others wait for how it ends. All at once would find the same out with every source off.
//
// A platform that gives no answer at all is held in the same way (platanswer.go). It is asked for
// the state of a new VM first, and only when it answers for an order.

import (
	"errors"
	"fmt"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// ordersAgain: between two of these orders. Var for tests.
var ordersAgain = 2 * time.Minute

// ordersHeld is a platform that does so.
type ordersHeld struct {
	Since time.Time `json:"since"`
	// Silent: it gives no answer at all.
	Silent bool `json:"silent,omitempty"`
	// Job: whose new VM takes these orders, or whose cutover goes first. "": the next one does.
	Job    string    `json:"job,omitempty"`
	Next   time.Time `json:"next"`
	asking bool
}

// ordersTo: who carries out the orders for the new VM of j. m.mu held.
func (m *Manager) ordersTo(j *Job) string {
	if d := m.Dests[j.Destination]; d != nil && d.Params["connection"] != "" {
		return d.Driver + " " + d.Params["connection"]
	}
	return j.Destination
}

// ordersDone: err is how an order for the new VM of j ended that changes the VM. m.mu held.
func (m *Manager) ordersDone(j *Job, err error) {
	to := m.ordersTo(j)
	h, silent := m.OrdersStuck[to], errors.Is(err, dest.ErrNoAnswer)
	if err == nil {
		m.platSaid(to)
	}
	switch {
	case err == nil && h != nil:
		m.ordersOver(to, j)
	case !silent && !errors.As(err, new(*dest.NotBegunError)):
	case h != nil:
		h.Job, h.Next, h.Silent = j.ID, time.Now().Add(ordersAgain), silent
	default:
		m.ordersHold(to, j, time.Now(), silent, true)
	}
}

// ordersHold: from now on the cutovers to that platform wait. It was found out with the new VM
// of j: atSwitch, when it was to get its own disk, or before anything was done
// (platanswer.go). m.mu held.
func (m *Manager) ordersHold(to string, j *Job, since time.Time, silent, atSwitch bool) {
	if m.OrdersStuck == nil {
		m.OrdersStuck = map[string]*ordersHeld{}
	}
	h := &ordersHeld{Since: since, Job: j.ID, Next: time.Now().Add(ordersAgain), Silent: silent}
	m.OrdersStuck[to] = h
	wait := 0
	for _, o := range m.Jobs {
		if at := m.plannedAt(o); at != nil && !at.IsZero() && (o.ID != j.ID || !atSwitch) && o.State != "done" && m.ordersTo(o) == to {
			wait++
		}
	}
	does, again := "takes orders and does not begin them", "begins orders again"
	if silent {
		does, again = "does not answer", "answers again"
		h.Next = time.Now().Add(silentAgain)
	}
	switch {
	case atSwitch:
		m.notify("problem", "destination.orders", j, fmt.Sprintf("its new VM could not be switched to its own disk: %s %s. Its source goes on. Other cutovers to it wait (%d planned now), and start by themselves when it %s", j.Destination, does, wait, again))
	case wait > 0 || j.ThenCutover:
		m.notify("problem", "destination.orders", j, fmt.Sprintf("%s %s. Cutovers to it wait (%d planned now), nothing is done to their sources before, and they start by themselves when it %s", j.Destination, does, wait, again))
	}
}

// ordersOver: to began an order for the new VM of j (nil: which is gone by now). m.mu held.
func (m *Manager) ordersOver(to string, j *Job) {
	h := m.OrdersStuck[to]
	delete(m.OrdersStuck, to)
	m.platSaid(to)
	if j == nil {
		return
	}
	again := "begins orders"
	if h.Silent {
		again = "answers"
	}
	j.logStep(trace.Info, "destination.orders", trace.PhOK, fmt.Sprintf("%s %s again. It did not since %s. The cutovers that waited for it go on", j.Destination, again, clockAt(h.Since)), trace.F{"destination": j.Destination})
}

// cutoverWaitsBefore: the cutover of j, which was asked for or has had its copies before the
// final one, waits like a planned one, with nothing done to its source (waitsBefore). A member
// of an application group does not: its group may be off already, and a person is told at once.
// m.mu held.
func (m *Manager) cutoverWaitsBefore(j *Job, now time.Time, why, step string) error {
	if j.State != "synced" || m.groupHolding(j) != nil {
		return errors.New(cutoverNotNow(why))
	}
	waitOver(j) // a copy that waited: the cutover makes the copy it needs
	var at, until *time.Time
	if j.ThenCutover {
		at, until = j.CutoverFor, j.CutoverUntil // its time stays the one it began with
		if asked := j.CutoverAsked; asked != nil && until != nil {
			now = *asked
		}
	}
	j.noCutoverAfter()
	j.waitsToCutOver(now, why)
	if j.CutoverUntil = until; at != nil {
		j.CutoverPlan, j.CutoverOrdered = at, nil
	}
	level := trace.Warn
	if step == "cutover.plan" {
		level = trace.Info // (the new VM reads its disks: nobody has anything to do)
	}
	j.logStep(level, step, trace.PhStart, "the cutover waits: "+why+". It starts by itself as soon as that is over, until "+clockAt(j.planUntil(*j.CutoverPlan)), nil)
	m.save()
	return nil
}

// ordersWait: why a cutover of j waits before anything is done to its source, or "".
// m.mu held.
func (m *Manager) ordersWait(j *Job) string {
	if why := m.platLocked(j); why != "" {
		return why
	}
	to := m.ordersTo(j)
	h := m.OrdersStuck[to]
	if h == nil {
		if a := m.platAnswers[to]; a != nil && !a.asked.IsZero() && time.Since(a.asked) >= platSoon {
			return platSilent(j.Destination, a.asked)
		}
		return ""
	}
	if h.Silent {
		return platSilent(j.Destination, h.Since)
	}
	if h.Job == "" {
		return ""
	}
	if o := m.Jobs[h.Job]; o != nil && (o.ThenCutover || o.State == "cutover") {
		if g := m.groupHolding(o); o == j || g != nil && g == m.groupHolding(j) {
			return "" // it is the one that goes first, or goes with it
		}
		return fmt.Sprintf("%s took orders and did not begin them (since %s). Another cutover goes first to find out whether it does now", j.Destination, clockAt(h.Since))
	}
	return fmt.Sprintf("%s takes orders and does not begin them (since %s). hcimig asks it every %d minutes", j.Destination, clockAt(h.Since), int(ordersAgain/time.Minute))
}

// ordersFirst: the cutover of j has begun. Where nobody can be asked, it is the one that
// goes first. m.mu held.
func (m *Manager) ordersFirst(j *Job) {
	if h := m.OrdersStuck[m.ordersTo(j)]; h != nil && h.Job == "" && (j.ThenCutover || j.State == "cutover") {
		h.Job, h.Next = j.ID, time.Now()
	}
}

// ordersRole says it in the Cut over dialog. m.mu held.
func (m *Manager) ordersRole(j *Job) []cutoverRole {
	why := m.ordersWait(j)
	if why == "" {
		return nil
	}
	kind, label := "orders", j.Destination
	if m.platLocked(j) != "" {
		if kind, label = "sign-in", m.connOf(j).Name; !m.connOf(j).needsSignIn() {
			kind = "certificate"
		}
	} else if h := m.OrdersStuck[m.ordersTo(j)]; h == nil || h.Silent {
		kind = "silent"
	}
	return []cutoverRole{{Kind: kind, Label: label, Note: why + ". The cutover waits for it, and nothing is done to the source before"}}
}

// ordersTick asks the platforms that did not begin an order, where the time has come. m.mu
// held.
func (m *Manager) ordersTick(now time.Time) {
	for to, h := range m.OrdersStuck {
		if h.asking || now.Before(h.Next) {
			continue
		}
		if h.Job == "" {
			if now.Sub(h.Next) > 24*time.Hour { // no cutover came since: it says nothing any more
				delete(m.OrdersStuck, to)
				m.save()
			}
			continue
		}
		j := m.Jobs[h.Job]
		if j != nil && (j.busy != "" || j.State == "cutover") {
			continue // an order for it may be under way, or comes at the end
		}
		mayAsk := func(j *Job) bool { return j != nil && j.VM != nil && j.State != "done" && m.ordersTo(j) == to }
		if h.Silent && !mayAsk(j) { // any new VM there will do for that question
			for _, o := range m.Jobs {
				if mayAsk(o) && o.busy == "" && o.State != "cutover" {
					j, h.Job = o, o.ID
					break
				}
			}
		}
		var p dest.OrderProver
		var ask dest.PowerReporter
		if mayAsk(j) {
			drv, _ := m.driverFor(j)
			p, _ = drv.(dest.OrderProver)
			if h.Silent {
				ask, _ = drv.(dest.PowerReporter)
			}
		}
		if p == nil && ask == nil {
			h.Job, h.Silent = "", false // nobody to ask
			m.save()
			continue
		}
		h.asking = true
		go func(to string, h *ordersHeld, id string, vm dest.VM) {
			var err error
			if ask != nil {
				if _, err = ask.Power(&vm); !errors.Is(err, dest.ErrNoAnswer) {
					err = nil // it answers. Does it begin orders, too?
				}
			}
			if err == nil && p != nil {
				err = p.ProveOrders(&vm)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			h.asking, h.Next = false, time.Now().Add(ordersAgain)
			j, silent := m.Jobs[id], errors.Is(err, dest.ErrNoAnswer)
			switch {
			case m.OrdersStuck[to] != h: // it began another one meanwhile
			case err == nil:
				m.ordersOver(to, j)
			case silent || errors.As(err, new(*dest.NotBegunError)):
				h.Silent = silent
			case h.Job == id && (j == nil || !j.ThenCutover):
				h.Job, h.Silent = "", false // it does not take the order for this VM
			}
			m.save()
		}(to, h, j.ID, *j.VM)
	}
}
