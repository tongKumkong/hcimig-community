package manager

// What a machine serves by UDP, looked at after its cutover.
//
// A log server, RADIUS, DHCP, SNMP traps: whoever sends there is not told that nobody
// takes it, and a question from outside gets no answer from a service that runs. The
// looks at the ports ask by TCP alone (answerports.go), so such a machine was called
// checked although its service had not come up.
//
// So the agent on the source notes which UDP ports it has open (internal/sockets), and
// the new system itself says which of them it has open again (newlook.go). Where nothing
// in it can say so, the check says "not checked" of them. A name server and a time
// server answer everybody: those the manager asks itself, before the cutover and after
// it.

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// rowServes: the UDP ports the source had open are open again.
const rowServes = "serves"

// ServesUDP is Job.ServesUDP: what the source had open by UDP when its cutover
// started, and what is known of it on the new VM.
type ServesUDP struct {
	Before []AnswerPort `json:"before"`
	At     time.Time    `json:"at"`
	// Answered: of those, the ones that answered a question of the manager's then.
	Answered []AnswerPort `json:"answered,omitempty"`
	// Back: open again on the new VM, as its system says, or answering.
	Back []AnswerPort `json:"back,omitempty"`
	// Judged: the tick has nothing more to decide.
	Judged bool `json:"judged,omitempty"`
}

// openWait: how long a machine whose system is up is not called checked while nothing is
// known of these ports yet. Then it is: the new system may have no way to the manager.
const openWait = 3 * time.Minute

// servesBefore: what j's source has open by UDP now, when its cutover starts; nil:
// nothing. others: those that stand in for it.
func servesBefore(j *Job, src *Node, others []taker) *ServesUDP {
	if len(src.Machine.ListensUDP) == 0 {
		return nil
	}
	now := time.Now()
	s := &ServesUDP{Before: portsOf(src.Machine.ListensUDP, true), At: now.UTC()}
	alone(s.Before, others)
	if was := j.ServesUDP; was != nil && now.Sub(was.At) < 10*time.Minute { // a second try: it was asked then (answerBeforeStart)
		s.Answered = was.Answered
	}
	return s
}

// askable: those that answer everybody.
func askable(ports []AnswerPort) (out []AnswerPort) {
	for _, p := range ports {
		if udpQuestions[p.Port] != nil {
			out = append(out, p)
		}
	}
	return out
}

// udpQuestions: a question each such server answers and that changes nothing in it. A
// name server is asked for the address of "localhost" from what it knows itself; a
// refusal is an answer too. A time server is asked for the time.
var udpQuestions = map[int][]byte{
	53:  append([]byte{0x48, 0x43, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 9}, "localhost\x00\x00\x01\x00\x01"...),
	123: append([]byte{0x23}, make([]byte, 47)...),
}

// answerAsk asks one of them. Tests replace it.
var answerAsk = func(addr string, port int, timeout time.Duration) error {
	return askServer(addr, port, udpQuestions[port], port, timeout)
}

// askServer: does a server of this kind (53, 123) answer q at that port?
func askServer(addr string, at int, q []byte, kind int, timeout time.Duration) error {
	c, err := net.DialTimeout("udp", net.JoinHostPort(addr, strconv.Itoa(at)), timeout)
	if err != nil {
		return err
	}
	defer c.Close()
	b := make([]byte, 512)
	for i := 0; i < 2; i++ { // a packet may be lost
		if _, err = c.Write(q); err != nil {
			return err
		}
		c.SetReadDeadline(time.Now().Add(timeout / 2))
		n := 0
		if n, err = c.Read(b); err == nil {
			if kind == 53 && (n < 12 || !bytes.Equal(b[:2], q[:2]) || b[2]&0x80 == 0) || kind == 123 && (n < 48 || b[0]&7 != 4) {
				return errors.New("not the answer of such a server")
			}
			return nil
		}
	}
	return err
}

// askUDP: which of these answer at addr. All are asked at once.
func askUDP(addr string, ports []AnswerPort) (out []AnswerPort) {
	errs := make([]error, len(ports))
	var wg sync.WaitGroup
	for i := range ports {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = answerAsk(addr, ports[i].Port, answerTimeout)
		}(i)
	}
	wg.Wait()
	for i, p := range ports {
		if errs[i] == nil {
			out = append(out, p)
		}
	}
	return out
}

func (s *ServesUDP) missing() []AnswerPort { return portsLess(s.Before, s.Back) }

// portsLess: the ports of l that are not in gone.
func portsLess(l, gone []AnswerPort) (out []AnswerPort) {
	for _, p := range l {
		have := false
		for _, g := range gone {
			have = have || g.Port == p.Port && g.UDP == p.UDP
		}
		if !have {
			out = append(out, p)
		}
	}
	return out
}

// servesRowBegin starts the row when the new VM was started. m.mu held.
func (m *Manager) servesRowBegin(j *Job, now time.Time) {
	s := j.ServesUDP
	j.Check.WaitsUDP, j.udpNext, j.udpAsking = "", time.Time{}, false
	if s == nil {
		return
	}
	s.Back, s.Judged = nil, false
	m.servesJudge(j, now)
}

// servesJudge says in the check's row what is known of these ports now. m.mu held.
func (m *Manager) servesJudge(j *Job, now time.Time) {
	c, s, look := j.Check, j.ServesUDP, NewLook{}
	if j.NewLook != nil {
		look = *j.NewLook
	}
	addr, _ := m.answerTarget(j)
	last := now.Sub(j.newFrom()) >= answerAt[len(answerAt)-1]
	missing := s.missing()
	open := missing // not known
	switch {
	case look.SaidAt != nil:
		open = nil
	case len(j.portsBack) > 0: // the manager reaches the new VM: what answered it before and does not now is missing
		open = portsLess(missing, s.Answered)
	}
	missing = portsLess(missing, open)
	var must []AnswerPort // of those, what no other server can have now (workmoved.go)
	for _, p := range missing {
		if !p.Alone {
			must = append(must, p)
		}
	}
	waited := c.WaitsUDP
	c.WaitsUDP = ""
	state, text, wait := rowUnknown, "", false
	switch {
	case len(must) > 0 && last:
		state = rowLook
		text = "the new VM does not have " + portWords(must) + " open, as the source did before the cutover. Its system is up: look at that service on the new VM. What is sent there until it runs is lost"
	case len(missing) > 0 && last:
		text = "the new VM does not have " + portWords(missing) + " open. The server that stands in for this one may do that work now: look on " + m.takerNames(j)
	case len(missing) > 0:
		text = portWords(missing) + ": not open again yet on the new VM. hcimig looks again"
		if len(must) > 0 && c.State != checkOK { // as with the other ports (answerSaid)
			c.WaitsUDP = "its system is up, but it does not have " + portWords(must) + " open yet, as the source did before the cutover"
		}
	case len(open) > 0 && look.Placed && !last:
		text, wait = portWords(open)+": the new system itself says what it has open, once it has started", true
	case len(open) > 0 && look.Placed:
		text = portWords(open) + ": the new system has not said what it has open. Look at that service on the new VM"
	case len(open) > 0 && !last && addr != "" && len(portsLess(open, s.Answered)) == 0:
		text, wait = portWords(open)+": hcimig asks there when the new VM has started", true
	case len(open) > 0:
		text = portWords(open) + ": hcimig cannot tell from outside whether that service runs. Look at it on the new VM"
	default:
		state, text = rowChecked, portWords(s.Back)+": open again on the new VM, as on the source before the cutover"
	}
	if up := c.row(rowUp); wait && c.State != checkOK && (up == nil || up.State != rowChecked || now.Sub(up.At) < openWait) {
		c.WaitsUDP = "its system is up. hcimig waits for word of " + portWords(open) + ", which the source had open before the cutover"
	}
	if look.SaidAt != nil {
		text += fmt.Sprintf(" (the new system said so at %s)", look.SaidAt.Format(checkTime))
	}
	s.Judged = last || len(missing)+len(open) == 0
	r := c.row(rowServes)
	if r != nil && r.State == state && portState(r.Text) == portState(text) { // at most the time is another one
		if c.WaitsUDP != waited {
			m.checkJudge(j, now)
		}
		return
	}
	switch state {
	case rowLook:
		j.logStep(trace.Warn, "check.serves", trace.PhFail, text, trace.F{"missing": portWords(missing)})
	case rowChecked:
		j.logStep(trace.Info, "check.serves", trace.PhOK, text, nil)
	}
	m.checkRow(j, rowServes, state, text)
}

// portState: a row's text without the time at its end.
func portState(text string) string {
	s, _, _ := strings.Cut(text, " (the new system said so at ")
	return s
}

// servesTick decides when a time is over, and asks the ports of the new VM that
// answered a question before the cutover. m.mu held.
func (m *Manager) servesTick(j *Job, now time.Time) {
	if !j.servesOpen() {
		return
	}
	m.servesJudge(j, now)
	c, s := j.Check, j.ServesUDP
	ask := portsLess(s.Answered, s.Back)
	addr, _ := m.answerTarget(j)
	if s.Judged || len(ask) == 0 || addr == "" || j.udpAsking || now.Before(j.udpNext) || now.Sub(j.looksSince()) < answerAt[0]/3 {
		return
	}
	select {
	case answerSem <- struct{}{}:
	default:
		return // every slot is busy: at the next tick
	}
	j.udpAsking = true
	id, since := j.ID, c.Since
	go func() {
		got := askUDP(addr, ask)
		<-answerSem
		m.mu.Lock()
		defer m.mu.Unlock()
		j := m.Jobs[id]
		if j == nil {
			return
		}
		j.udpAsking, j.udpNext = false, time.Now().Add(openAgain/2)
		if j.Check == nil || j.State != "done" || !j.Check.Since.Equal(since) || j.ServesUDP != s {
			return
		}
		s.Back = append(s.Back, portsLess(got, s.Back)...)
		m.servesJudge(j, time.Now())
	}()
}

// servesOpen: the tick has still to decide on these ports.
func (j *Job) servesOpen() bool {
	return j.ServesUDP != nil && !j.ServesUDP.Judged && j.Check.row(rowServes) != nil
}

// servesSaid compares what the new system says it has open with what the source had, and
// returns when it is to say that again; 0: it need not. m.mu held.
func (m *Manager) servesSaid(j *Job, o *inventory.OpenPorts, now time.Time) time.Duration {
	c, s := j.Check, j.ServesUDP
	if s == nil || o == nil {
		return 0
	}
	has, fresh := map[int]bool{}, map[string]bool{}
	for _, l := range o.UDP {
		has[l.Port] = true
		if by := clean(l.By, 60, false); by != "" && len(portsLess([]AnswerPort{{Port: l.Port, UDP: true}}, s.Before)) > 0 {
			fresh[by] = true
		}
	}
	s.Back = nil
	var before []AnswerPort
	for _, p := range s.Before {
		switch {
		case has[p.Port]:
			s.Back = append(s.Back, p)
		case fresh[p.By] && p.Port >= 1024:
			// A program that has a port now that it did not have before takes new ones at
			// each start (a DHCP server, for its own questions): this one is none that
			// other machines know.
			continue
		}
		before = append(before, p)
	}
	if s.Before = before; len(before) == 0 {
		j.ServesUDP, c.WaitsUDP = nil, "" // nothing was there that others knew
		c.drop(rowServes)
		m.checkJudge(j, now)
		return 0
	}
	m.servesJudge(j, now)
	switch age := now.Sub(j.newFrom()); {
	case len(s.missing()) == 0 || age > checkStopAfter:
		return 0
	case age < answerAt[len(answerAt)-1]:
		return openAgain
	}
	return openAgainLate
}
