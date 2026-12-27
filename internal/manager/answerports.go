package manager

// Which ports the looks before and after a cutover ask for, and what the
// two answers say together.
//
// A look used to end at the first port that accepted, and file sharing or
// Remote Desktop accept as soon as Windows runs: "checked" was said, and
// the next tier of a group started, while the database was still down. Now
// the look before the cutover asks every port the machine serves (its agent
// lists them; for a machine read through its platform, where its roles
// usually listen) and keeps those that accepted. The new VM is checked when
// they accept again. Nobody keeps a list of programs, and a port the manager
// cannot reach accepted before neither, so nothing is asked of it.

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"

	"hcimig/internal/inventory"
)

const (
	// answerPortsMost: a look asks for at most this many ports.
	answerPortsMost = 24
	// answerPortsAtOnce: so many of them at the same time.
	answerPortsAtOnce = 4
	// answerMute: a new VM on whose address nothing at all has answered by
	// this look counts by what else says that its system is up: the
	// manager may have no way into its network.
	answerMute = 3
)

// answerSoon: the pause between two looks while a system is up and a port
// that accepted before does not accept yet. A service starts within a few
// minutes after its system, and a tier may be waiting for it.
var answerSoon = 15 * time.Second

// notLookedAt begins the row of a machine without an address to look at.
const notLookedAt = "not looked at: "

// AnswerPort is one port of a look, and what listens there when it is known.
type AnswerPort struct {
	Port int    `json:"port"`
	UDP  bool   `json:"udp,omitempty"`
	By   string `json:"by,omitempty"`
	// Alone: none of the servers that stand in for the source had it open when its cutover
	// started. At: the one that has it open since then (workmoved.go).
	Alone bool   `json:"alone,omitempty"`
	At    string `json:"at,omitempty"`
}

// String: "1433 (sqlservr)", "514/udp (syslog-ng)".
func (p AnswerPort) String() string {
	n := inventory.Listen{Port: p.Port, UDP: p.UDP}.Number()
	if p.By == "" {
		return n
	}
	return fmt.Sprintf("%s (%s)", n, p.By)
}

// portWords: "port 1433 (sqlservr)", "ports 445 and 3389".
func portWords(ps []AnswerPort) string {
	l := make([]string, len(ps))
	for i, p := range ps {
		l[i] = p.String()
	}
	if len(l) == 1 {
		return "port " + l[0]
	}
	return "ports " + andList(l)
}

// rolePorts: where a role is served unless somebody moved it.
var rolePorts = map[string][]int{
	inventory.RoleDC:       {389, 88, 53},
	inventory.RoleSQL:      {1433},
	inventory.RoleExchange: {25, 443},
	inventory.RolePostgres: {5432},
	inventory.RoleMySQL:    {3306},
	inventory.RoleOracle:   {1521},
	inventory.RoleMongo:    {27017},
}

// portsBefore: what the look before the cutover asks for: the usual ports
// of such a system and those of its roles (the first usual of them), and
// those its agent says it serves. m.mu held.
func (m *Manager) portsBefore(j *Job) (out []AnswerPort, usual int) {
	var mc *inventory.Machine
	if src := m.Nodes[j.SourceNode]; src != nil {
		mc = src.Machine
	}
	by := map[int]string{}
	var ports []int
	add := func(p int, name string) {
		if _, ok := by[p]; !ok {
			ports = append(ports, p)
		}
		if name != "" {
			by[p] = name
		} else if by[p] == "" {
			by[p] = ""
		}
	}
	for _, p := range m.answerPorts(j) {
		add(p, "")
	}
	roles := rolesOf(j)
	if mc != nil {
		roles = append(append([]inventory.Role(nil), mc.Roles...), roles...)
	}
	for _, r := range roles {
		if r.Kind == inventory.RoleSQL && r.Name != "" && !strings.EqualFold(r.Name, "MSSQLSERVER") {
			continue // a named instance has a port of its own choice
		}
		for _, p := range rolePorts[r.Kind] {
			add(p, inventory.RoleLabel(r))
		}
	}
	usual = len(ports)
	if mc != nil {
		for _, l := range mc.Listens {
			add(l.Port, l.By)
		}
	}
	if len(ports) > answerPortsMost {
		ports = ports[:answerPortsMost]
	}
	if usual > len(ports) {
		usual = len(ports)
	}
	out = make([]AnswerPort, len(ports))
	for i, p := range ports {
		out[i] = AnswerPort{Port: p, By: by[p]}
	}
	return out, usual
}

// portsAfter: what a look at the new VM asks for: the ports that accepted
// before, and the usual ones, which say whether the system answers at all;
// none on which somebody else answered while the new VM was off.
// all: every one is asked; with nothing to compare the first that accepts
// is enough. m.mu held.
func (m *Manager) portsAfter(j *Job) (ports []AnswerPort, all bool) {
	if b := j.lookBefore(); b != nil {
		ports = append(ports, b.Open...)
	}
	all = len(ports) > 0
	others := j.AnswerBetween
	for _, p := range m.answerPorts(j) {
		have := others != nil && others.has(p) // somebody else's (stranger.go)
		for _, o := range ports {
			have = have || o.Port == p
		}
		if !have {
			ports = append(ports, AnswerPort{Port: p})
		}
	}
	return ports, all
}

// answerLook connects to the ports and closes the connections again. With
// all it asks every one, a few at a time (one that stays silent holds up no
// other), and lists those that accept;
// without it asks one after the other and ends at the first that accepts.
func answerLook(addr string, ports []AnswerPort, all bool) AnswerLook {
	res := AnswerLook{Addr: addr, How: "none", At: time.Now().UTC()}
	errs := make([]error, len(ports))
	if all {
		var wg sync.WaitGroup
		slots := make(chan struct{}, answerPortsAtOnce)
		for i := range ports {
			wg.Add(1)
			slots <- struct{}{}
			go func(i int) {
				defer wg.Done()
				var once sync.Once
				free := func() { once.Do(func() { <-slots }) }
				silent := time.AfterFunc(answerSilent, free)
				errs[i] = answerDial(addr, ports[i].Port, answerTimeout)
				silent.Stop()
				free()
			}(i)
		}
		wg.Wait()
	}
	for i, p := range ports {
		if !all {
			errs[i] = answerDial(addr, p.Port, answerTimeout)
		}
		switch err := errs[i]; {
		case err == nil && !all:
			res.Port, res.How = p.Port, "accepted"
			return res
		case err == nil:
			if len(res.Open) == 0 {
				res.Port, res.How = p.Port, "accepted"
			}
			res.Open = append(res.Open, p)
		case errors.Is(err, syscall.ECONNREFUSED) && res.How == "none":
			res.Port, res.How = p.Port, "refused"
		}
	}
	return res
}

// missing: the ports that accepted before the cutover and do not in res,
// which found the machine on the network with something else accepting. Not those that
// another server has open since then.
func (a *AnswerLook) missing(res AnswerLook) (out []AnswerPort) {
	if a == nil || res.How != "accepted" {
		return nil
	}
	for _, b := range a.Open {
		have := false
		for _, o := range res.Open {
			have = have || o.Port == b.Port
		}
		if !have && b.At == "" {
			out = append(out, b)
		}
	}
	return out
}

// nextLook sets the time of the look after the n looks at their times
// (answerAt): the next of those times, or soon while the system is up and
// only a port is missing. m.mu held.
func (m *Manager) nextLook(j *Job, n int, now time.Time) {
	c := j.Check
	j.checkNext = j.looksSince().Add(answerAt[n])
	if r := c.row(rowUp); c.Waits != "" && r != nil && r.State == rowChecked && now.Add(answerSoon).Before(j.checkNext) {
		j.checkNext = now.Add(answerSoon)
	}
}

// answersKnown: the new system named its addresses. Where none was known to
// look at until then (a card with a new address from DHCP), the looks begin
// now. m.mu held.
func (m *Manager) answersKnown(j *Job) {
	c := j.Check
	if c == nil || j.State != "done" || j.checkLooking {
		return
	}
	r := c.row(rowAnswers)
	if r == nil || r.State != rowUnknown || !strings.HasPrefix(r.Text, notLookedAt) {
		return
	}
	if addr, _ := m.answerTarget(j); addr == "" {
		return
	}
	now := time.Now()
	m.answerRowBegin(j, now)
	j.checkNext = now
	m.checkReopen(j)
	m.checkJudge(j, now)
}

// looksSince: from when the times of the looks (answerAt) count.
func (j *Job) looksSince() time.Time {
	if !j.looksFrom.IsZero() {
		return j.looksFrom
	}
	return j.Check.Since
}

// looksAnew: the cards of a new VM that runs were connected now: from here on it can
// answer, and the looks begin. m.mu held.
func (m *Manager) looksAnew(j *Job) {
	if j.Check == nil || j.State != "done" || j.checkLooking {
		return
	}
	now := time.Now()
	j.looksFrom = now
	m.answerRowBegin(j, now)
	if j.Check.answerOpen() {
		m.checkReopen(j)
	}
	m.checkJudge(j, now)
}
