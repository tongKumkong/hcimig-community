package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// publicRig: a Windows whose shared folders and Remote Desktop answered the manager before
// the cutover; the program in the new system was placed.
func publicRig(t *testing.T, id, os string) (*checkRig, *Job) {
	t.Helper()
	r := newCheckRig(t)
	r.m.mu.Lock()
	t.Cleanup(r.m.mu.Unlock)
	r.source("src-"+id, "192.0.2.61", false, os)
	j := r.cut(t, id, lookPlaced, func(j *Job) {
		j.SourceAfter, j.Tools, j.ToolsKey = "shutdown", "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
		r.m.lookBefore(j)
		j.AnswerBefore = &AnswerLook{Addr: "192.0.2.61", Port: 445, How: "accepted", At: time.Now().Add(-time.Minute), Open: []AnswerPort{{Port: 445, By: "System"}, {Port: 3389, By: "TermService"}}}
	})
	return r, j
}

// hearFire: the program in the new system speaks at now: which ports are open there, and
// what its firewall keeps closed (nil: it does not say). m.mu held.
func hearFire(m *Manager, j *Job, now time.Time, open []int, f *fireSaidIn) time.Duration {
	in := &toolsReportIn{Open: &inventory.OpenPorts{}, Firewall: f}
	for _, p := range open {
		in.Open.TCP = append(in.Open.TCP, inventory.Listen{Port: p})
	}
	m.mu.Unlock()
	defer m.mu.Lock()
	again, _ := m.lookSaid(j.ID, in, now)
	return again
}

// The nth look at the address of j's new VM finds these ports open; none: nobody answers.
func lookFinds(m *Manager, j *Job, n int, open ...int) {
	res := AnswerLook{Addr: "192.0.2.61", How: "none", At: j.Check.Since.Add(answerAt[n-1])}
	for _, p := range open {
		res.How, res.Port = "accepted", open[0]
		res.Open = append(res.Open, AnswerPort{Port: p})
	}
	j.Check.Looks = n
	m.answerSaid(j, res, n)
}

const (
	closedThere = "Windows on the new VM treats its network as public, and its firewall keeps port 445 (System) closed there. "
	setPrivate  = "If this is your own network, make it a private one, in PowerShell as Administrator: Set-NetConnectionProfile -InterfaceIndex 12 -NetworkCategory Private"
)

// A file server of a small firm behind another router: it answers by Remote Desktop, and
// nobody opens the shared folder. The search went through the VPN and the provider's
// firewall for an hour.
func TestAPublicNetworkIsNamedAsTheCause(t *testing.T) {
	r, j := publicRig(t, "a", "Windows Server 2019 Standard")
	m, start := r.m, j.newFrom()
	if again := hearFire(m, j, start.Add(time.Minute), []int{445, 3389}, nil); again != openAgain || m.fireAsk(j) != nil {
		t.Fatalf("before the first look: again %s, asked for %v", again, m.fireAsk(j))
	}
	lookFinds(m, j, 1, 3389)
	if p := m.fireAsk(j); len(p) != 1 || p[0] != 445 {
		t.Fatalf("asked for %v", p)
	}
	if again := hearFire(m, j, start.Add(2*time.Minute), []int{445, 3389}, &fireSaidIn{Closed: []int{445}, Card: 12}); again != openAgain {
		t.Fatalf("again %s", again)
	}
	lookFinds(m, j, 2, 3389)
	rowIs(t, j, rowAnswers, rowUnknown, answersPartly) // Windows may still be looking what network it is
	lookFinds(m, j, 3, 3389)
	rowIs(t, j, rowAnswers, rowLook, "the new VM does not accept connections on port 445 (System), as the source did before the cutover. "+closedThere+setPrivate+". hcimig looked 3 times")
	if j.Check.answerOpen() || j.Check.State != checkLook {
		t.Fatalf("it looks on: %+v", j.Check)
	}
	n := len(j.Log)
	if again := hearFire(m, j, start.Add(3*time.Hour), []int{445, 3389}, &fireSaidIn{Closed: []int{445}, Card: 12}); again != openAgainLate || len(j.Log) != n {
		t.Fatalf("until somebody sets it right: again %s, %q", again, j.Log[n:])
	}
	// Somebody made it a private one: hcimig looks again by itself, and the finding goes.
	if again := hearFire(m, j, start.Add(4*time.Hour), []int{445, 3389}, &fireSaidIn{Card: 12}); !j.Check.answerOpen() || !strings.Contains(strings.Join(j.Log[n:], "\n"), "no longer closes what was open on the source") {
		t.Fatalf("not looked at again (%s): %+v %q", again, j.Check, j.Log)
	}
	lookFinds(m, j, 1, 3389, 445)
	rowIs(t, j, rowAnswers, rowChecked, "")
	if again := hearFire(m, j, start.Add(4*time.Hour+time.Minute), []int{445, 3389}, nil); again != 0 || m.fireAsk(j) != nil {
		t.Fatalf("again %s, asked for %v", again, m.fireAsk(j))
	}
}

// Where nothing answers at all, what the new system says of itself comes before all
// guesses; and each instruction is one that can be followed there.
func TestAPublicNetworkOnAMuteVM(t *testing.T) {
	for name, c := range map[string]struct {
		said fireSaidIn
		open []int
		want string
	}{
		"several cards": {fireSaidIn{Closed: []int{445, 3389}}, []int{445, 3389}, "make it a private one, in PowerShell as Administrator: Get-NetConnectionProfile shows its number, Set-NetConnectionProfile -InterfaceIndex <number> -NetworkCategory Private sets it. hcimig looked 3 times"},
		"Windows 7":     {fireSaidIn{Closed: []int{445, 3389}, Card: 11, Old: true}, []int{445, 3389}, `click "Public network" in its Network and Sharing Center and choose "Work network". hcimig looked 3 times`},
		"a domain":      {fireSaidIn{Closed: []int{445, 3389}, Card: 11, Domain: true}, []int{445, 3389}, "It belongs to a domain and does not find it: see that the new VM reaches a domain controller, then restart it. hcimig looked 3 times"},
		"one of them":   {fireSaidIn{Closed: []int{445}, Card: 12}, []int{445}, "keeps port 445 (System) closed there. " + setPrivate + ". On port 3389 (TermService) it is something else: look at that service on the new VM, and at its firewall. hcimig looked 6 times"},
	} {
		r, j := publicRig(t, "a", "Windows Server 2019 Standard")
		lookFinds(r.m, j, 1)
		hearFire(r.m, j, j.newFrom().Add(2*time.Minute), c.open, &c.said)
		if lookFinds(r.m, j, 3); len(c.said.Closed) == 1 {
			lookFinds(r.m, j, len(answerAt))
		}
		row := j.Check.row(rowAnswers)
		if row.State != rowLook || !strings.HasPrefix(row.Text, "the new VM does not accept connections on ports 445 (System) and 3389 (TermService), as the source did before the cutover. Windows on the new VM treats") || !strings.Contains(row.Text, c.want) {
			t.Errorf("%s: %s %s", name, row.State, row.Text)
		}
	}
}

// What the firewall does is no cause where the service does not run, where the new system
// says that it is not that, and on a Linux.
func TestAPublicNetworkIsNotTheCause(t *testing.T) {
	r, j := publicRig(t, "a", "Windows Server 2019 Standard")
	lookFinds(r.m, j, 1, 3389)
	hearFire(r.m, j, j.newFrom().Add(2*time.Minute), []int{3389}, &fireSaidIn{Closed: []int{445}, Card: 12})
	lookFinds(r.m, j, 3, 3389)
	rowIs(t, j, rowAnswers, rowUnknown, answersPartly)
	lookFinds(r.m, j, len(answerAt), 3389)
	rowIs(t, j, rowAnswers, rowLook, "the new VM does not accept connections on port 445 (System), as the source did before the cutover. Its system is up: look at that service on the new VM, and at its firewall")
	if again := hearFire(r.m, j, j.newFrom().Add(time.Hour), []int{3389}, &fireSaidIn{Card: 12}); again != 0 {
		t.Fatalf("again %s", again)
	}
}

func TestALinuxIsNotAskedForItsFirewall(t *testing.T) {
	r, j := publicRig(t, "a", "Ubuntu 22.04.4 LTS")
	lookFinds(r.m, j, 1, 3389)
	if again := hearFire(r.m, j, j.newFrom().Add(2*time.Minute), []int{445}, nil); again != 0 || r.m.fireAsk(j) != nil {
		t.Fatalf("again %s, asked for %v", again, r.m.fireAsk(j))
	}
}
