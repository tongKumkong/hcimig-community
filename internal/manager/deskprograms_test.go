package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// deskRig: a Windows that is cut over, with programs that ran there at the desktop of
// somebody who was signed in.
func deskRig(t *testing.T, id, log, after string, programs ...string) (*checkRig, *Job) {
	t.Helper()
	r := newCheckRig(t)
	r.m.mu.Lock()
	t.Cleanup(r.m.mu.Unlock)
	src := r.source("src-"+id, "192.0.2.60", false, "Windows 10 Pro")
	src.Machine.ByHand = []inventory.ByHand{{What: "service Old (old, port 8080)", Fix: "set its start type to automatic"}}
	for _, p := range programs {
		src.Machine.ByHand = append(src.Machine.ByHand, inventory.ByHand{What: "a program in somebody's session (" + p + ")", Fix: "x", Desk: p})
	}
	j := r.cut(t, id, log, func(j *Job) {
		j.SourceAfter, j.Tools, j.ToolsKey = after, "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
		r.m.lookBefore(j)
	})
	return r, j
}

// hearDesk: the program in the new system says at now how many people are signed in, and
// which of the programs run; people < 0: it is an older one that does not say it. m.mu held.
func hearDesk(m *Manager, j *Job, now time.Time, people int, runs ...string) time.Duration {
	in := &toolsReportIn{}
	if people >= 0 {
		in.Desk = &deskSaidIn{People: people, Runs: runs}
	}
	m.mu.Unlock()
	defer m.mu.Lock()
	again, _ := m.lookSaid(j.ID, in, now)
	return again
}

// A program that ran at somebody's desktop does not come with a start. The new VM stood
// at its sign-in screen and was called checked; that nothing collected the values of the
// ovens was seen on Monday.
func TestProgramsOfADesktopAreLookedFor(t *testing.T) {
	r, j := deskRig(t, "a", lookPlaced, "shutdown", "control", "scale")
	m, now := r.m, time.Now()
	rowIs(t, j, rowDesk, rowUnknown, "control, scale: this ran at the desktop of somebody who was signed in to the old machine, so on the new VM it starts only after a sign-in there. hcimig has no word yet whether it runs")
	m.checkUp(j, "the platform reports its guest tools from inside the VM")
	if j.Check.State != checkOK {
		t.Fatalf("held before anything was heard: %s %s", j.Check.State, j.Check.Why)
	}
	if again := hearDesk(m, j, now, -1); again != openAgain || strings.Join(m.deskWanted(j), " ") != "control scale" {
		t.Fatalf("the first word: again %s, asked for %q", again, m.deskWanted(j))
	}
	if again := hearDesk(m, j, now, 0); again != openAgain {
		t.Fatalf("again %s", again)
	}
	rowIs(t, j, rowDesk, rowLook, "not seen running on the new VM yet: control, scale. On the old machine this ran at the desktop of somebody who was signed in, and here nobody was yet. Sign in on the new VM's console, and start it if it does not start by itself")
	if j.Check.State != checkLook || !j.Check.wayOnly() || j.Check.Told != toldWay {
		t.Fatalf("%s, holds others: %v, told %q", j.Check.State, !j.Check.wayOnly(), j.Check.Told)
	}
	if up, why := m.memberUp(&AppGroup{Name: "g"}, j, &GroupMember{}, now); !up {
		t.Fatalf("the next tier waits for a sign-in: %s", why)
	}
	n := len(j.Log)
	hearDesk(m, j, now.Add(time.Minute), 0)
	if len(j.Log) != n {
		t.Fatalf("said again: %q", j.Log[n:])
	}
	hearDesk(m, j, now.Add(2*time.Minute), 1, "scale")
	rowIs(t, j, rowDesk, rowLook, "not seen running on the new VM yet: control. On the old machine this ran at the desktop of somebody who was signed in. Somebody was signed in here too: start it there")
	// A cutover on Saturday, and the first sign-in on Monday.
	if again := hearDesk(m, j, now.Add(40*time.Hour), 0); again != openAgainLate || !j.lookOpen() {
		t.Fatalf("after a weekend: again %s", again)
	}
	rowIs(t, j, rowDesk, rowLook, "not seen running on the new VM yet: control. ") // scale was started, and closed again
	if again := hearDesk(m, j, now.Add(41*time.Hour), 1, "CONTROL"); again != 0 || j.lookOpen() || m.deskWanted(j) != nil {
		t.Fatalf("all run: again %s, asked for %q", again, m.deskWanted(j))
	}
	rowIs(t, j, rowDesk, rowChecked, "running on the new VM: control, scale")
	if j.Check.State != checkOK {
		t.Fatal(j.Check.State, j.Check.Why)
	}
	b, _ := json.Marshal(j)
	if !strings.Contains(string(b), `"desk":{"programs":["control","scale"]`) {
		t.Fatalf("%s", b)
	}
}

// The boot image can be older than the manager: its program in the new system does not
// know the question. It is not asked for days, and the page says what is known.
func TestProgramsOfADesktopAndAnOlderImage(t *testing.T) {
	r, j := deskRig(t, "a", lookPlaced, "shutdown", "control")
	now := j.newFrom()
	if again := hearDesk(r.m, j, now, -1); again != openAgain {
		t.Fatalf("again %s", again)
	}
	if again := hearDesk(r.m, j, now.Add(openWait+time.Second), -1); again != 0 {
		t.Fatalf("it goes on asking: again %s", again)
	}
	rowIs(t, j, rowDesk, rowUnknown, "hcimig has no word yet whether it runs")

	// None was seen on the source: nothing is said, and nothing asked.
	r, j = deskRig(t, "b", lookPlaced, "shutdown")
	if j.Desk != nil || j.Check.row(rowDesk) != nil || hearDesk(r.m, j, time.Now(), 0) != 0 {
		t.Fatalf("%+v %+v", j.Desk, j.Check.Rows)
	}
}

// The old machine was left running: the program is at work there, and must not be started
// a second time beside it.
func TestProgramsOfADesktopBesideTheOldMachine(t *testing.T) {
	r, j := deskRig(t, "a", lookPlaced, "keep", "control")
	now := time.Now()
	hearDesk(r.m, j, now, 0)
	rowIs(t, j, rowDesk, rowUnknown, "not seen running on the new VM yet: control. The old machine was left running and may still do this work. When it is off, sign in on the new VM's console: this starts only after a sign-in")
	if j.Check.State == checkLook {
		t.Fatal(j.Check.Why)
	}
	r.m.Nodes[j.SourceNode].Power, r.m.Nodes[j.SourceNode].PowerAt = "off", now
	hearDesk(r.m, j, now.Add(time.Minute), 0)
	rowIs(t, j, rowDesk, rowLook, "here nobody was yet")
}

// It served a port as well: the look at that port says why it does not answer, those who
// need it wait, and when the program runs the port is asked again, days later too.
func TestAPortOfAProgramOfADesktop(t *testing.T) {
	r, j := deskRig(t, "a", lookPlaced, "shutdown", "httpd")
	m, web := r.m, AnswerPort{Port: 80, By: "httpd"}
	j.AnswerBefore = &AnswerLook{Addr: "192.0.2.60", How: "accepted", Port: 80, Open: []AnswerPort{{Port: 3389}, web}, At: time.Now()}
	m.answerRowBegin(j, time.Now())
	m.checkUp(j, "the platform reports its guest tools from inside the VM")
	hearDesk(m, j, time.Now(), 0)
	look := AnswerLook{Addr: "192.0.2.60", How: "accepted", Port: 3389, Open: []AnswerPort{{Port: 3389}}, At: time.Now()}
	m.answerSaid(j, look, 1)
	g, mem := &AppGroup{Name: "g"}, &GroupMember{}
	if up, why := m.memberUp(g, j, mem, time.Now()); up || !strings.Contains(why, "port 80 (httpd)") {
		t.Fatalf("the next tier did not wait: %v %q", up, why)
	}
	j.Check.Looks = len(answerAt)
	m.answerSaid(j, look, len(answerAt))
	rowIs(t, j, rowAnswers, rowLook, "the new VM does not accept connections on port 80 (httpd), as the source did before the cutover. Not seen running there yet: httpd. hcimig looked ")
	if strings.Contains(j.Check.Why, "firewall") || j.Check.wayOnly() {
		t.Fatal(j.Check.Why)
	}
	j.Check.Closed = true
	hearDesk(m, j, time.Now().Add(30*time.Hour), 1, "httpd")
	if r := j.Check.row(rowAnswers); j.Check.Closed || !j.Check.answerOpen() || r.State != rowUnknown {
		t.Fatalf("the port is not asked again: closed %v, looks %d, %+v", j.Check.Closed, j.Check.Looks, r)
	}
}
