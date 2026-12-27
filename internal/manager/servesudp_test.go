package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// No test of this package asks a real name or time server: from the table of the
// looks, "address:53/udp".
func init() {
	answerAsk = func(addr string, port int, _ time.Duration) error {
		dialMu.Lock()
		defer dialMu.Unlock()
		if dialTable[fmt.Sprintf("%s:%d/udp", addr, port)] == "answers" {
			return nil
		}
		return errors.New("no answer")
	}
}

// udpRig: a machine that is cut over, with these UDP ports open on the source.
func udpRig(t *testing.T, id, log string, udp ...inventory.Listen) (*checkRig, *Job) {
	t.Helper()
	r := newCheckRig(t)
	r.m.mu.Lock()
	t.Cleanup(r.m.mu.Unlock)
	r.source("src-"+id, "192.0.2.60", false, "Debian GNU/Linux 12").Machine.ListensUDP = udp
	j := r.cut(t, id, log, func(j *Job) {
		j.SourceAfter, j.Tools, j.ToolsKey = "shutdown", "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
		r.m.lookBefore(j)
	})
	return r, j
}

const lookPlaced = "RESULT tools=scheduled\nRESULT look=placed"

func openNow(ports ...inventory.Listen) *inventory.OpenPorts { return &inventory.OpenPorts{UDP: ports} }

// hearOpen: the program in the new system says this at now. m.mu held, as in all that is
// around it.
func hearOpen(m *Manager, j *Job, o *inventory.OpenPorts, now time.Time) time.Duration {
	m.mu.Unlock()
	defer m.mu.Lock()
	again, _ := m.lookSaid(j.ID, &toolsReportIn{Open: o}, now)
	return again
}

// A log server was called checked although nobody had seen that it runs: whoever
// sends by UDP is not told, and the looks from outside ask by TCP. The new system says
// by itself what it has open: until then, and while the service is missing, the machine
// is not checked; one that never comes is named.
func TestUDPServicesAreWaitedFor(t *testing.T) {
	syslog, snmp := inventory.Listen{Port: 514, By: "syslog-ng"}, inventory.Listen{Port: 161, By: "snmpd"}
	for _, comes := range []bool{true, false} {
		t.Run(fmt.Sprintf("comes %v", comes), func(t *testing.T) {
			r, j := udpRig(t, "log", lookPlaced, snmp, syslog)
			m := r.m
			rowIs(t, j, rowServes, rowUnknown, "ports 161/udp (snmpd) and 514/udp (syslog-ng): the new system itself says what it has open")
			m.checkUp(j, "the platform reports its guest tools from inside the VM")
			g, mem := &AppGroup{Name: "g"}, &GroupMember{}
			if up, why := m.memberUp(g, j, mem, time.Now()); up || j.Check.State != checkPending || !strings.Contains(why, "waits for word of ports 161/udp") {
				t.Fatalf("up before anything was heard: %v %q %s", up, why, j.Check.State)
			}
			now := time.Now()
			if again := hearOpen(m, j, openNow(snmp), now); again != openAgain {
				t.Fatalf("again %s", again)
			}
			rowIs(t, j, rowServes, rowUnknown, "port 514/udp (syslog-ng): not open again yet on the new VM")
			if up, why := m.memberUp(g, j, mem, now); up || !strings.Contains(why, "does not have port 514/udp (syslog-ng) open yet") {
				t.Fatalf("%v %q", up, why)
			}
			if comes {
				if again := hearOpen(m, j, openNow(snmp, syslog), now.Add(time.Minute)); again != 0 || j.lookOpen() {
					t.Fatalf("all is there, and it goes on: %s", again)
				}
				rowIs(t, j, rowServes, rowChecked, "ports 161/udp (snmpd) and 514/udp (syslog-ng): open again on the new VM")
				if up, _ := m.memberUp(g, j, mem, now); !up || j.Check.State != checkOK || logCount(j, "open again on the new VM") != 1 {
					t.Fatalf("%v %s", up, j.Check.State)
				}
				return
			}
			late := now.Add(answerAt[len(answerAt)-1] + time.Second)
			m.servesTick(j, late)
			rowIs(t, j, rowServes, rowLook, "the new VM does not have port 514/udp (syslog-ng) open, as the source did before the cutover")
			if j.Check.State != checkLook || j.servesOpen() || !j.lookOpen() {
				t.Fatalf("%s, open %v, look %v", j.Check.State, j.servesOpen(), j.lookOpen())
			}
			// Somebody starts it: the finding goes by itself.
			if again := hearOpen(m, j, openNow(snmp), late); again != openAgainLate {
				t.Fatalf("again %s", again)
			}
			hearOpen(m, j, openNow(snmp, syslog), late.Add(time.Hour))
			rowIs(t, j, rowServes, rowChecked, "514/udp (syslog-ng): open again")
			if j.Check.State != checkOK {
				t.Fatal(j.Check.State, j.Check.Why)
			}
		})
	}
}

// Where nothing in the new system can say it, or it has no way to the manager, the
// machine is not kept waiting, and these services are not called checked.
func TestUDPServicesNobodyCanTell(t *testing.T) {
	syslog := inventory.Listen{Port: 514, By: "syslog-ng"}
	r, j := udpRig(t, "old", "RESULT tools=scheduled", syslog)
	rowIs(t, j, rowServes, rowUnknown, "port 514/udp (syslog-ng): hcimig cannot tell from outside")
	r.m.checkUp(j, "the platform reports its guest tools from inside the VM")
	if j.Check.State != checkOK {
		t.Fatal(j.Check.State, j.Check.Why)
	}

	r, j = udpRig(t, "mute", lookPlaced, syslog)
	r.m.checkUp(j, "the platform reports its guest tools from inside the VM")
	now := time.Now()
	r.m.servesTick(j, now.Add(openWait-time.Second))
	if j.Check.State != checkPending {
		t.Fatal(j.Check.State)
	}
	r.m.servesTick(j, now.Add(openWait+time.Second))
	if j.Check.State != checkOK {
		t.Fatalf("a system that cannot reach the manager keeps its machine unchecked: %s", j.Check.Why)
	}
	r.m.servesTick(j, now.Add(answerAt[len(answerAt)-1]+time.Second))
	rowIs(t, j, rowServes, rowUnknown, "the new system has not said what it has open. Look at that service on the new VM")
	if j.servesOpen() || j.Check.State != checkOK {
		t.Fatal(j.Check.State)
	}
	// It came up only then: its time counts from its first word.
	late := now.Add(2 * time.Hour)
	if again := hearOpen(r.m, j, openNow(), late); again != openAgain || !j.servesOpen() {
		t.Fatalf("again %s, open %v", again, j.servesOpen())
	}
	rowIs(t, j, rowServes, rowUnknown, "not open again yet")
	r.m.servesTick(j, late.Add(answerAt[len(answerAt)-1]))
	rowIs(t, j, rowServes, rowLook, "514/udp (syslog-ng)")

	// A machine that served nothing by UDP has no word of it, and neither has one of an
	// agent that does not tell.
	if _, j = udpRig(t, "none", lookPlaced); j.ServesUDP != nil || j.Check.row(rowServes) != nil {
		t.Fatalf("%+v", j.Check.Rows)
	}
}

// A program that takes new ports at each start (a DHCP server, for its own questions)
// is not said to miss the old ones.
func TestUDPPortsThatAreNewAtEachStart(t *testing.T) {
	r, j := udpRig(t, "dhcp", lookPlaced, inventory.Listen{Port: 67, By: "dhcpd"}, inventory.Listen{Port: 20713, By: "dhcpd"})
	if again := hearOpen(r.m, j, openNow(inventory.Listen{Port: 67, By: "dhcpd"}, inventory.Listen{Port: 11870, By: "dhcpd"}), time.Now()); again != 0 {
		t.Fatalf("again %s: %s", again, j.Check.row(rowServes).Text)
	}
	rowIs(t, j, rowServes, rowChecked, "port 67/udp (dhcpd): open again")
	r, j = udpRig(t, "own", lookPlaced, inventory.Listen{Port: 20713, By: "agentd"})
	if again := hearOpen(r.m, j, openNow(inventory.Listen{Port: 11870, By: "agentd"}), time.Now()); again != 0 || j.Check.row(rowServes) != nil || j.Check.State != checkOK {
		t.Fatalf("again %s, %s: %+v", again, j.Check.State, j.Check.Rows)
	}
}

// A program whose only port is new at each start was waited for since the new system is
// up. Its first word names the new port: nothing is waited for any more, so the machine is
// checked with that word, and its application group goes on.
func TestOnlyPortsThatAreNewAtEachStart(t *testing.T) {
	for name, first := range map[string]func(m *Manager, j *Job, now time.Time){
		"its tools were seen first": func(m *Manager, j *Job, _ time.Time) {
			m.checkUp(j, "the platform reports its guest tools from inside the VM")
		},
		"nothing was open at its first word": func(m *Manager, j *Job, now time.Time) { hearOpen(m, j, openNow(), now) },
	} {
		t.Run(name, func(t *testing.T) {
			r, j := udpRig(t, "app", lookPlaced, inventory.Listen{Port: 40123, By: "agentd"})
			now := time.Now()
			first(r.m, j, now)
			if j.Check.State != checkPending || !strings.Contains(j.Check.Why, "40123/udp") {
				t.Fatalf("the case: it is waited for: %s %q", j.Check.State, j.Check.Why)
			}
			now = now.Add(20 * time.Second)
			again := hearOpen(r.m, j, openNow(inventory.Listen{Port: 51234, By: "agentd"}), now)
			if c := j.Check; again != 0 || c.State != checkOK || c.waits() != "" || c.row(rowServes) != nil {
				t.Fatalf("again %s, %s %q, waits %q, %+v", again, c.State, c.Why, c.waits(), c.row(rowServes))
			}
			if up, why := r.m.memberUp(&AppGroup{Name: "erp"}, j, &GroupMember{}, now); !up {
				t.Errorf("its application group waits: %s", why)
			}
		})
	}
}

// A name server and a time server answer everybody: the manager asks them itself,
// before the cutover and after it.
func TestNameAndTimeServersAreAsked(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	setDial(t, map[string]string{"192.0.2.60:22": "accepted", "192.0.2.60:53/udp": "answers", "192.0.2.60:123/udp": "answers"})
	src := r.source("src-dns", "192.0.2.60", false, "Debian GNU/Linux 12")
	src.Machine.ListensUDP = []inventory.Listen{{Port: 53, By: "named"}, {Port: 123, By: "ntpd"}}
	j := &Job{ID: "dns", Name: "dns", Destination: "d", State: "synced", StartDest: true, SourceNode: src.ID, SourceAfter: "shutdown",
		VM: &dest.VM{ID: "1", Name: "dns"}, Spec: &dest.VMSpec{Name: "dns", DiskMB: []int64{1000}}, Passes: []Pass{{Final: true}}}
	m.mu.Lock()
	m.Jobs[j.ID] = j
	m.answerBeforeStart(j)
	m.mu.Unlock()
	tickUntil(t, m, "the look before the cutover", func() bool { return j.AnswerBefore != nil })
	m.mu.Lock()
	if n := len(j.ServesUDP.Answered); n != 2 {
		t.Fatalf("%d answered", n)
	}
	setDial(t, map[string]string{"192.0.2.60:22": "accepted", "192.0.2.60:123/udp": "answers"})
	j.State = "cutover"
	m.passDone(j, &transfer.SendResult{FinalizeOK: true}, "")
	rowIs(t, j, rowServes, rowUnknown, "ports 53/udp (named) and 123/udp (ntpd): hcimig asks there when the new VM has started")
	j.Check.Since, j.checkNext = time.Now().Add(-answerAt[0]), time.Time{}
	m.mu.Unlock()
	tickUntil(t, m, "the name server that is missing", func() bool {
		return strings.Contains(j.Check.row(rowServes).Text, "port 53/udp (named): not open again yet")
	})
	setDial(t, map[string]string{"192.0.2.60:22": "accepted", "192.0.2.60:123/udp": "answers", "192.0.2.60:53/udp": "answers"})
	m.mu.Lock()
	j.udpNext = time.Time{}
	m.mu.Unlock()
	tickUntil(t, m, "the name server that is back", func() bool { return j.Check.row(rowServes).State == rowChecked && j.Check.State == checkOK })
}

// The questions change nothing in such a server, and only its own answer counts.
func TestTheQuestionsToNameAndTimeServers(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer pc.Close()
	for port, answer := range map[int]func(q []byte) []byte{
		53:  func(q []byte) []byte { return append([]byte{q[0], q[1], 0x81, 5}, q[4:]...) }, // refused
		123: func(q []byte) []byte { return append([]byte{0x24}, make([]byte, 47)...) },
	} {
		for _, good := range []bool{true, false} {
			go func(good bool, answer func([]byte) []byte) {
				b := make([]byte, 512)
				for i := 0; i < 1; i++ {
					n, from, err := pc.ReadFrom(b)
					if err != nil {
						return
					}
					a := []byte("something else on this port, which is no such server at all")
					if good {
						a = answer(b[:n])
					}
					pc.WriteTo(a, from)
				}
			}(good, answer)
			at := pc.LocalAddr().(*net.UDPAddr).Port
			if err := askServer("127.0.0.1", at, udpQuestions[port], port, 2*time.Second); (err == nil) != good {
				t.Fatalf("port %d, good %v: %v", port, good, err)
			}
		}
	}
	if q := udpQuestions[53]; len(q) != 27 || q[2] != 0 || !strings.Contains(string(q), "localhost") || len(udpQuestions[123]) != 48 {
		t.Fatalf("%x", q)
	}
}

// The new system's word goes over the route of the first-start reports, with the same
// code, and is answered with when it is to be said again. A list of that kind does not
// use up what the reports of the install may be.
func TestLookReportIsAnswered(t *testing.T) {
	w := newToolsWorld(t)
	m := w.m
	m.mu.Lock()
	m.Nodes["n1"].Machine.Platform, m.Nodes["n1"].Machine.ListensUDP = "linux", []inventory.Listen{{Port: 514, By: "syslog-ng"}}
	m.lookBefore(w.j1)
	o := map[string]string{}
	m.toolsReportOptions(w.j1, o)
	if w.code1 = o["tools_report_token"]; o["tools_report_look"] != "1" || w.opts1["tools_report_look"] != "" {
		t.Fatalf("asked for where it is needed, and only there: %v / %v", o, w.opts1)
	}
	w.j1.State, w.j1.StartDest = "done", true
	w.j1.NewLook.Placed = true
	m.checkBegin(w.j1, nil, true)
	m.mu.Unlock()
	say := func(udp string) (int, int) {
		code, b := w.post(w.code1, `{"job":"`+w.j1.ID+`","event":"look","tool":"hcimig","tls":"pinned","open":{"tcp":[{"port":22,"by":"sshd"}],"udp":[`+udp+`]}}`)
		var a struct {
			Look struct {
				Again int `json:"again_s"`
			} `json:"look"`
		}
		json.Unmarshal([]byte(b), &a)
		return code, a.Look.Again
	}
	for i := 0; i < toolsReportMax+5; i++ {
		if code, again := say(""); code != 200 || again != 60 {
			t.Fatalf("report %d: %d, again after %d s", i, code, again)
		}
	}
	if code, b := w.post(w.code1, report(w.j1.ID, "ok", 1, "0", "")); code != 200 {
		t.Fatalf("the install's own report: %d %s", code, b)
	}
	m.mu.Lock()
	w.j1.Tools = "running"
	w.j1.endToolsKey()
	if w.j1.ToolsKey == nil {
		t.Fatal("the code went while the new system still has something to say")
	}
	m.mu.Unlock()
	if code, again := say(`{"port":514,"by":"syslog-ng"}`); code != 200 || again != 0 {
		t.Fatalf("all is there: %d, again %d", code, again)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if w.j1.ToolsKey != nil || w.j1.ToolsReport == nil || w.j1.ToolsReport.Event != "ok" {
		t.Fatalf("%+v %+v", w.j1.ToolsKey, w.j1.ToolsReport)
	}
	rowIs(t, w.j1, rowServes, rowChecked, "port 514/udp (syslog-ng): open again")
}

// What was open is of the start of the cutover; a source that an earlier try took off
// has nothing open now.
func TestUDPPortsOfACutoverThatIsTriedAgain(t *testing.T) {
	r := newCheckRig(t)
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	src := r.source("src-x", "192.0.2.60", false, "Debian GNU/Linux 12")
	src.Machine.ListensUDP = []inventory.Listen{{Port: 514, By: "syslog-ng"}}
	j := &Job{ID: "x", Name: "x", Destination: "d", State: "synced", SourceNode: src.ID}
	r.m.Jobs["x"] = j
	r.m.lookBefore(j)
	first := j.ServesUDP
	if first == nil || portList(first.Before) != "514/udp (syslog-ng)" {
		t.Fatalf("%+v", first)
	}
	src.Machine.ListensUDP = nil
	j.SrcWasOff = true
	if r.m.srcServes(j) {
		t.Fatal("the rig: the source is off")
	}
	if r.m.lookBefore(j); j.ServesUDP != first {
		t.Fatalf("lost: %+v", j.ServesUDP)
	}
	r.m.Options.NoAnswerLook = true
	if r.m.lookBefore(j); j.ServesUDP != nil || j.NewLook == nil {
		t.Fatal("the look at the ports is switched off, and the new system says its time all the same")
	}
}
