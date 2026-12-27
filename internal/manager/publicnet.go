package manager

// A port of the new VM that stays silent because its Windows takes the network for a
// public one.
//
// Windows knows a network by its gateway. Behind another router, or at another site, it
// does not know it, and outside a domain it then takes it for a public one, in which its
// firewall keeps closed what it opens in a private one: shared folders, often Remote Desktop. A
// member of a domain does so when it finds no domain controller. The service runs, and
// the check after the cutover said only that its port is silent. So the program in the new
// system (newlook.go) is asked for the firewall where a port of the source stays silent.
// hcimig does not change that setting: in a network of others, closed is right.

import (
	"fmt"
	"reflect"
	"time"

	"hcimig/internal/trace"
)

// NewFirewall is NewLook.Firewall: what the new Windows says of the ports that are silent.
type NewFirewall struct {
	// Closed: those that its firewall keeps closed because a network of it is a public
	// one. Domain: it belongs to a domain and does not find it. Card: its one card, by the
	// number that Windows gives it; 0: it has several. Old: before Windows 8 and Server
	// 2012, where no command changes it.
	Closed []int     `json:"closed,omitempty"`
	Domain bool      `json:"domain,omitempty"`
	Card   int       `json:"card,omitempty"`
	Old    bool      `json:"old,omitempty"`
	At     time.Time `json:"at"`
}

// fireSaidIn: its answer (cmd/hcimig-report, firewall.go).
type fireSaidIn struct {
	Closed []int `json:"closed"`
	Domain bool  `json:"domain"`
	Card   int   `json:"card"`
	Old    bool  `json:"old"`
}

// silent: the ports that accepted on the source, and on the new VM not since its start.
// m.mu held.
func (j *Job) silent() []AnswerPort {
	return j.lookBefore().missing(AnswerLook{How: "accepted", Open: j.portsBack})
}

// fireOpen: whether its firewall keeps ports closed is of interest: some are silent, and
// nobody said that this is right. m.mu held.
func (m *Manager) fireOpen(j *Job) bool {
	r := j.Check.row(rowAnswers)
	return r != nil && r.State != rowChecked && !j.Check.settled(rowAnswers) && len(j.silent()) > 0 && m.windowsThere(j)
}

// fireAsk: the ports that the new system is asked for with the answer to its word, from
// the first look at its address on; nil: none. m.mu held.
func (m *Manager) fireAsk(j *Job) (ports []int) {
	if j == nil || j.Check == nil || j.Check.Looks == 0 || !m.fireOpen(j) {
		return nil
	}
	for _, p := range j.silent() {
		ports = append(ports, p.Port)
	}
	return ports
}

// fireSaid takes the answer, and returns after how long the new system is to say it again
// (0: not for this). m.mu held.
func (m *Manager) fireSaid(j *Job, in *toolsReportIn, now time.Time) time.Duration {
	if !m.fireOpen(j) {
		return 0
	}
	l := j.NewLook
	if in.Firewall != nil {
		f := &NewFirewall{Domain: in.Firewall.Domain, Card: in.Firewall.Card, Old: in.Firewall.Old, At: now.UTC()}
		for _, p := range in.Firewall.Closed {
			if in.Open == nil || len(portsLess([]AnswerPort{{Port: p}}, portsOf(in.Open.TCP, false))) == 0 { // else its service does not run, whatever the firewall does
				f.Closed = append(f.Closed, p)
			}
		}
		var was []int
		if l.Firewall != nil {
			was = l.Firewall.Closed
		}
		l.Firewall = f
		switch why, _ := j.whyPublic(j.silent()); {
		case reflect.DeepEqual(was, f.Closed):
		case why != "":
			j.logStep(trace.Info, "check.firewall", "", why, trace.F{"closed": fmt.Sprint(f.Closed), "domain": f.Domain, "card": f.Card})
		case len(in.Firewall.Closed) == 0:
			j.logStep(trace.Info, "check.firewall", "", "the firewall on the new VM no longer closes what was open on the source", nil)
			if j.Check.row(rowAnswers).State == rowLook {
				m.looksAnew(j)
			}
		}
	}
	switch age := now.Sub(j.newFrom()); {
	case j.Check.answerOpen() && age < answerAt[len(answerAt)-1]:
		return openAgain
	case l.Firewall != nil && l.Firewall.Closed != nil && age < checkStopAfter:
		return openAgainLate // until somebody sets it right
	}
	return 0
}

// whyPublic: why nothing answers on these ports, and what to do. "" when it is not that, or
// not known; all: it is that for each of them. m.mu held.
func (j *Job) whyPublic(ports []AnswerPort) (why string, all bool) {
	if j.NewLook == nil || j.NewLook.Firewall == nil {
		return "", false
	}
	f := j.NewLook.Firewall
	var by []AnswerPort
	for _, p := range f.Closed {
		by = append(by, AnswerPort{Port: p})
	}
	rest := portsLess(ports, by)
	closed := portsLess(ports, rest)
	if len(closed) == 0 {
		return "", false
	}
	why = "Windows on the new VM treats its network as public, and its firewall keeps " + portWords(closed) + " closed there. "
	const own = "If this is your own network, make it a private one, in PowerShell as Administrator: "
	switch {
	case f.Domain:
		why += "It belongs to a domain and does not find it: see that the new VM reaches a domain controller, then restart it"
	case f.Old:
		why += "If this is your own network, click \"Public network\" in its Network and Sharing Center and choose \"Work network\""
	case f.Card > 0:
		why += own + fmt.Sprintf("Set-NetConnectionProfile -InterfaceIndex %d -NetworkCategory Private", f.Card)
	default:
		why += own + "Get-NetConnectionProfile shows its number, Set-NetConnectionProfile -InterfaceIndex <number> -NetworkCategory Private sets it"
	}
	if len(rest) > 0 {
		why += ". On " + portWords(rest) + " it is something else: look at that service on the new VM, and at its firewall"
	}
	return why, len(rest) == 0
}
