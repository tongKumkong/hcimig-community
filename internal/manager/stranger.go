package manager

// Who answers at a machine's address when neither the old nor the new machine can.
//
// After the start of a new VM an answer at its address says that its system is up,
// "which a system that did not start does not". That holds only where nobody else
// answers there: a firewall that completes every connection itself before it asks the
// machine behind it, a proxy that takes every connection to a web port, a partner that
// has the same address on purpose, or a machine near the manager that happens to have
// the address which the source has at another site. Each of them was taken for the new
// VM: "Migrated, checked" for one that stood at a blue screen (found by reading,
// 2026-12-25).
//
// One look tells them all apart. When the new VM is ordered to start, its firmware has
// not begun yet and the source is off. Whoever answers then is neither of them (or the
// source, where it was left on), and says nothing about the new VM afterwards.

import (
	"strings"
	"sync"
	"time"

	"hcimig/internal/trace"
)

// strangerSem: so many of these looks at once. One that finds no place within a second
// is not made: the new VM could answer it.
var strangerSem = make(chan struct{}, 16)

// strangerLook makes the look for j, right before its new VM can be on the network: at
// the order to start it, or (wait) before its cards are connected while it runs, when
// it has to be over first. One of this cutover that found nobody stands: at a second
// order the new VM may run already. Called without m.mu.
func (m *Manager) strangerLook(j *Job, wait bool) {
	m.mu.Lock()
	addr, _, _ := m.answerAddr(j)
	if b := j.AnswerBetween; addr == "" || b != nil && b.Addr == addr && b.How != "accepted" {
		m.mu.Unlock()
		return
	}
	j.AnswerBetween = nil
	ports, _ := m.portsAfter(j)
	look := &AnswerLook{Addr: addr}
	id := j.ID
	j.between = look
	m.offWG.Add(1)
	m.mu.Unlock()
	run := func() {
		defer m.offWG.Done()
		free := time.NewTimer(time.Second)
		defer free.Stop()
		select {
		case strangerSem <- struct{}{}:
		case <-free.C:
			return
		}
		res := strangersAt(addr, ports)
		<-strangerSem
		m.mu.Lock()
		defer m.mu.Unlock()
		if j := m.Jobs[id]; j != nil && j.between == look {
			j.between = nil
			m.strangerSaid(j, res, "right before the new VM could be on the network, from the manager: ")
		}
	}
	if wait {
		run()
		return
	}
	go run()
}

// strangersAt connects to all the ports at once, and to one that nothing uses.
func strangersAt(addr string, ports []AnswerPort) AnswerLook {
	res := AnswerLook{Addr: addr, How: "none", At: time.Now().UTC()}
	how := make([]string, len(ports)+1)
	var wg sync.WaitGroup
	for i := range how {
		p := offLookNobody
		if i < len(ports) {
			p = ports[i].Port
		}
		wg.Add(1)
		go func(i, p int) {
			defer wg.Done()
			how[i], _ = offLook(addr, p, answerTimeout)
		}(i, p)
	}
	wg.Wait()
	for i, h := range how {
		switch {
		case h == "refused":
			res.Refused = true
			if res.How == "none" && i < len(ports) {
				res.How, res.Port = h, ports[i].Port
			}
		case h == "accepted" && i == len(ports):
			res.Any = true
		case h == "accepted":
			if len(res.Open) == 0 {
				res.How, res.Port = h, ports[i].Port
			}
			res.Open = append(res.Open, AnswerPort{Port: ports[i].Port})
		}
	}
	if res.Any {
		res.How = "accepted"
	}
	return res
}

// strangerSaid keeps what the look found, and says it in the record. m.mu held.
func (m *Manager) strangerSaid(j *Job, res AnswerLook, said string) {
	j.AnswerBetween = &res
	switch {
	case res.Any:
		said += res.Addr + " accepts every connection, also on a port that nothing uses: something on the way does that. Answers there are not taken for the new VM's"
	case res.How == "none":
		said += "nobody answered at " + res.Addr + ". An answer there from now on is the new VM's"
	case res.How == "refused":
		said += res.words() + ". That was not the new VM, so a refusal there is not taken for its answer"
	case j.othersAnswer(res.Addr) == "":
		said += res.words() + ". That was not the new VM, and is not taken for it later. After the start hcimig looks at what accepted before the cutover and was silent now: " + portWords(j.lookBefore().Open)
	default:
		said += res.words() + ". That was not the new VM, so answers there are not taken for its own"
	}
	j.logStep(trace.Info, "check.between", trace.PhOK, said, trace.F{"addr": res.Addr, "port": res.Port, "how": res.How, "any": res.Any})
	c := j.Check
	if res.How == "accepted" && j.State == "done" && c != nil {
		// The check had begun already.
		now := time.Now()
		if r := c.row(rowAnswers); r != nil && (res.Any || strings.HasPrefix(r.Text, notLookedAtYet)) {
			m.answerRowBegin(j, now)
			if u := c.row(rowUp); u != nil && u.State == rowUnknown {
				c.set(rowUp, rowUnknown, m.upAwaits(j), now)
			}
			m.checkJudge(j, now)
		}
	}
	m.save()
}

// strangersPort: somebody else took connections on that port of addr while neither the
// source nor the new VM could.
func (j *Job) strangersPort(addr string, port int) bool {
	b := j.AnswerBetween
	return b != nil && b.Addr == addr && b.How == "accepted" && (b.Any || b.has(port))
}

// has: that port accepted at this look.
func (a *AnswerLook) has(port int) bool {
	for _, p := range a.Open {
		if p.Port == port {
			return true
		}
	}
	return false
}

// lookBefore is Job.AnswerBefore without the ports on which somebody else answered too
// (AnswerBetween).
func (j *Job) lookBefore() *AnswerLook {
	a, b := j.AnswerBefore, j.AnswerBetween
	if a == nil || b == nil || b.How != "accepted" || a.Addr != b.Addr {
		return a
	}
	own := *a
	own.Open = nil
	for _, p := range a.Open {
		if !b.Any && !b.has(p.Port) {
			own.Open = append(own.Open, p)
		}
	}
	if len(own.Open) > 0 {
		own.Port = own.Open[0].Port
	}
	return &own
}

// othersAnswer: why an answer at addr would say nothing about j's new VM, "" when it
// would: nobody else was found there, or the source had ports of its own there, which
// went silent with it.
func (j *Job) othersAnswer(addr string) string {
	b := j.AnswerBetween
	if b == nil || b.Addr != addr || b.How != "accepted" {
		return ""
	}
	if b.Any {
		return "something on the way to " + addr + " accepts every connection, also on a port that nothing uses: an answer there would not say that the new VM is up"
	}
	if a := j.lookBefore(); a != nil && len(a.Open) > 0 {
		return ""
	}
	return "somebody else answered at " + addr + " (" + portWords(b.Open) + ") right before the new VM was started: an answer there would not say that the new VM is up"
}

// refusedByOthers: somebody refused connections at addr while the new VM was off (a
// firewall that turns away what goes to a machine that is not there).
func (j *Job) refusedByOthers(addr string) bool {
	b := j.AnswerBetween
	return b != nil && b.Addr == addr && b.Refused
}
