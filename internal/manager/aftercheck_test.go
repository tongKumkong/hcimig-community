package manager

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// No test of this package connects to a real address: the look of the
// check after a cutover goes through answerDial, which answers from this
// table (address:port -> "accepted" | "refused"; anything else: no answer).
var (
	dialMu    sync.Mutex
	dialTable = map[string]string{}
	dialCount = 0
)

func init() {
	answerDial = func(addr string, port int, _ time.Duration) error {
		dialMu.Lock()
		defer dialMu.Unlock()
		dialCount++
		switch dialTable[fmt.Sprintf("%s:%d", addr, port)] {
		case "accepted":
			return nil
		case "refused":
			return fmt.Errorf("dial tcp: %w", syscall.ECONNREFUSED)
		}
		return &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
	}
}

func setDial(t *testing.T, tab map[string]string) {
	t.Helper()
	dialMu.Lock()
	dialTable, dialCount = tab, 0
	dialMu.Unlock()
	t.Cleanup(func() {
		dialMu.Lock()
		dialTable = map[string]string{}
		dialMu.Unlock()
	})
}

// checkDriver is recDriver plus what the check and the going back use:
// the platform's word on the VM's power, and its power-off.
type checkDriver struct {
	recDriver
	power   *string
	stopErr *error
	stopped *int
}

func (d checkDriver) Power(*dest.VM) (string, error) { return *d.power, nil }
func (d checkDriver) Stop(*dest.VM) error {
	if *d.stopErr != nil {
		return *d.stopErr
	}
	*d.stopped++
	return nil
}

type manualDriver struct{ recDriver }

func (manualDriver) Manual() bool { return true }

type checkRig struct {
	m       *Manager
	power   string
	stopErr error
	stopped int
}

func newCheckRig(t *testing.T) *checkRig {
	t.Helper()
	r := &checkRig{power: "running"}
	var got dest.BootOptions
	dest.Register("check-test", func(map[string]string) (dest.Driver, error) {
		return checkDriver{recDriver{&got}, &r.power, &r.stopErr, &r.stopped}, nil
	})
	dest.Register("check-test-manual", func(map[string]string) (dest.Driver, error) { return manualDriver{recDriver{&got}}, nil })
	r.m, _ = collectorManager(t, t.TempDir())
	// A test that fails while it holds the manager's lock must not hang
	// in the manager's Close: this runs before it and lets the lock go.
	// Only a lock the failed test left behind is let go: the lock may be
	// held for a moment by the manager's own writer, and releasing that
	// one ended the whole test run ("unlock of unlocked mutex", about one
	// run in twelve, 2026-12-10).
	t.Cleanup(func() {
		for i := 0; i < 200; i++ {
			if r.m.mu.TryLock() {
				r.m.mu.Unlock()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		if t.Failed() {
			r.m.mu.Unlock()
		}
	})
	r.m.Dests["d"] = &Destination{Name: "d", Driver: "check-test"}
	r.m.Dests["hand"] = &Destination{Name: "hand", Driver: "check-test-manual"}
	return r
}

// source adds a source node. reader: a VM read through its platform.
func (r *checkRig) source(id, addr string, reader bool, os string) *Node {
	n := &Node{ID: id, Name: id, Kind: "agent", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "vmware", OS: os}}
	if addr != "" {
		n.Machine.NICs = []inventory.NIC{{Addrs: []string{addr + "/24"}}}
	}
	if reader {
		n.VMRef = "vm-" + id
	} else {
		n.Machine.Platform = "physical"
	}
	r.m.Nodes[id] = n
	return n
}

// cut finishes a cutover of a new job, as the last report of its final
// copy does. m.mu held.
func (r *checkRig) cut(t *testing.T, id, log string, mod func(j *Job)) *Job {
	t.Helper()
	j := &Job{ID: id, Name: id, Destination: "d", State: "cutover", StartDest: true, SourceNode: "src-" + id,
		VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id, DiskMB: []int64{1000}}, Passes: []Pass{{Final: true}}}
	if mod != nil {
		mod(j)
	}
	r.m.Jobs[id] = j
	r.m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: log}, "")
	if j.State != "done" {
		t.Fatalf("%s: state %q (%s)", id, j.State, j.Detail)
	}
	if j.Check == nil {
		t.Fatalf("%s: a finished cutover has no check", id)
	}
	return j
}

func rowIs(t *testing.T, j *Job, key, state, part string) {
	t.Helper()
	r := j.Check.row(key)
	if r == nil {
		t.Fatalf("%s: no row %q (rows %+v)", j.ID, key, j.Check.Rows)
	}
	if r.State != state || !strings.Contains(r.Text, part) {
		t.Fatalf("%s: row %s is %q %q, want %q with %q", j.ID, key, r.State, r.Text, state, part)
	}
}

func logCount(j *Job, s string) int { return strings.Count(strings.Join(j.Log, "\n"), s) }

// What the record says right after the cutover, by what the cutover did:
// nothing is called checked that nothing looked at, and only a finding
// makes a machine "needs a look".
func TestCheckRowsAtCutover(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()

	// Started: the order was taken, nothing looked. Not checked yet.
	j := r.cut(t, "plain", "[finalize] RESULT virtio=yes", nil)
	if j.Check.State != checkPending || j.Check.Told != "" || j.Check.Closed {
		t.Fatalf("after the start: %+v", j.Check)
	}
	rowIs(t, j, rowStarted, rowDone, "the platform took the order to start")
	rowIs(t, j, rowUp, rowUnknown, "hcimig cannot tell for this machine whether its system is up")
	rowIs(t, j, rowAnswers, rowUnknown, "hcimig knows no IP address of this machine")
	rowIs(t, j, rowCards, rowUnknown, "keeps its own network settings")
	if j.Check.row(rowDisks) != nil {
		t.Fatal("one disk: there is nothing to say of data disks")
	}
	if logCount(j, "LOOK AT") != 0 {
		t.Fatalf("a good cutover has no warning: %v", j.Log)
	}

	// Left off, as chosen: nothing can be checked, and nobody is told.
	j = r.cut(t, "off", "", func(j *Job) { j.StartDest = false })
	rowIs(t, j, rowStarted, rowUnknown, "did not start the new VM")
	if j.Check.State != checkPending || !j.Check.Closed || m.checkOpen["off"] {
		t.Fatalf("a VM left off: %+v open %v", j.Check, m.checkOpen)
	}
	// Started later from the console: the check starts from there.
	m.checkStarted(j, "the platform took the order to start the new VM, given from the console")
	rowIs(t, j, rowStarted, rowDone, "given from the console")
	if j.Check.Closed || !m.checkOpen["off"] {
		t.Fatalf("after the start by hand: %+v", j.Check)
	}

	// A destination a person operates.
	j = r.cut(t, "hand", "", func(j *Job) { j.Destination = "hand" })
	rowIs(t, j, rowStarted, rowUnknown, "does not operate this destination")
	if j.Check.Closed {
		t.Fatal("a hand-made VM can still report or answer")
	}

	// The fixed IP settings.
	j = r.cut(t, "sched", "[finalize] RESULT network=scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1)", nil)
	rowIs(t, j, rowCards, rowUnknown, "does not report what it set: look at its network cards")
	j = r.cut(t, "schedrep", "[finalize] first start: the new system reports to the manager (https://192.0.2.5:8443) when the new VM can reach it\n[finalize] RESULT network=scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1)", func(j *Job) { j.ToolsKey = &ToolsKey{} })
	rowIs(t, j, rowCards, rowDone, "Ethernet0: 192.0.2.10/24")
	j = r.cut(t, "dhcp", "[finalize] RESULT network=dhcp (nothing to restore)", nil)
	rowIs(t, j, rowCards, rowDone, "DHCP")
	j = r.cut(t, "netoff", "[finalize] RESULT network=off (switched off for this machine)", nil)
	rowIs(t, j, rowCards, rowUnknown, "switched off for this machine")
	// Not given back: a finding at once. Told once, recorded once.
	j = r.cut(t, "nonet", "[finalize] RESULT network=not-restored (the card could not be told apart)", nil)
	rowIs(t, j, rowCards, rowLook, "were not given back (the card could not be told apart)")
	if j.Check.State != checkLook || j.Check.Told != checkLook || !strings.Contains(j.Check.Why, "were not given back") || logCount(j, "look at the new VM") != 1 {
		t.Fatalf("settings not given back: %+v %v", j.Check, j.Log)
	}
	if j.State != "done" {
		t.Fatal("a finding never undoes the cutover")
	}

	// Data disks.
	two := func(j *Job) { j.Spec.DiskMB = []int64{1000, 2000, 3000} }
	j = r.cut(t, "disks", `[finalize] disks: this Windows brings a disk it meets in a new place online by its new-disk policy, which is "offline for shared buses" here. For the first start the policy is "online", so that they come up`, two)
	rowIs(t, j, rowDisks, rowDone, "brings its 2 data disk(s) online at its first start. hcimig has not looked since")
	j = r.cut(t, "linuxdisks", "", two)
	rowIs(t, j, rowDisks, rowUnknown, "hcimig has not looked inside the system")
	if j.Check.State != checkPending {
		t.Fatalf("rows nothing looked at do not make a finding: %+v", j.Check)
	}
}

// What says "the system is up": the platform's guest tools, the new
// system's own report (also the lone "up" of a system without a tools
// install), an accepted connection. The first word stands.
func TestCheckUpEvidence(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	dest.Register("check-tools", func(map[string]string) (dest.Driver, error) {
		var got dest.BootOptions
		return toolsDriver{recDriver{&got}, func() (bool, error) { return false, nil }}, nil
	})
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["tools"] = &Destination{Name: "tools", Driver: "check-tools"}

	j := r.cut(t, "tools", "[finalize] RESULT tools=scheduled", func(j *Job) { j.Destination = "tools" })
	rowIs(t, j, rowUp, rowUnknown, "the platform's guest tools")
	m.toolsAnswer(j, false, nil)
	if j.Check.State != checkPending {
		t.Fatalf("no answer yet is not a finding: %+v", j.Check)
	}
	m.toolsAnswer(j, true, nil)
	rowIs(t, j, rowUp, rowChecked, "guest tools from inside the VM")
	if j.Check.State != checkOK || j.Check.Why != "" || logCount(j, "checked after the cutover") != 1 || len(m.upTook["tools"]) != 1 {
		t.Fatalf("tools answered: %+v took %v", j.Check, m.upTook)
	}
	// A later report does not rewrite the first word.
	m.toolsReportIn(j, &toolsReportIn{Event: "ok"}, time.Now())
	rowIs(t, j, rowUp, rowChecked, "guest tools from inside the VM")

	// The platform lost the VM: a finding.
	j = r.cut(t, "gone", "[finalize] RESULT tools=scheduled", func(j *Job) { j.Destination = "tools" })
	m.toolsAnswer(j, false, fmt.Errorf("%w", dest.ErrVMGone))
	rowIs(t, j, rowStarted, rowLook, "no longer has the new VM")
	if j.Check.State != checkLook {
		t.Fatalf("VM gone: %+v", j.Check)
	}

	// The report code is issued also when no tools install is asked for.
	j = r.cut(t, "noinstall", "", nil)
	o := map[string]string{"guest_tools": "0"}
	m.toolsReportOptions(j, o)
	if j.ToolsKey == nil || o["tools_report_token"] == "" {
		t.Fatal("no report code without a tools install: the first start could not say that it is up")
	}
	// Its first-start script says "up", with what its cards got and its
	// addresses. It is no tools report.
	src := r.source("src-up", "192.0.2.20", true, "Windows Server 2019")
	_ = src
	j = r.cut(t, "up", "[finalize] RESULT network=scheduled (Ethernet0: 192.0.2.20/24 gw 192.0.2.1)", nil)
	m.toolsReportIn(j, &toolsReportIn{Event: "up", Env: map[string]string{"system": "windows", "os_name": "Windows Server 2019",
		"network": "set: 1 of 1 card(s) have their settings", "addrs": "00:50:56:00:00:01=192.0.2.20/255.255.255.0"}}, time.Now())
	if j.ToolsReport != nil {
		t.Fatalf("an \"up\" is not a report of the tools install: %+v", j.ToolsReport)
	}
	rowIs(t, j, rowUp, rowChecked, "itself reported to the manager")
	rowIs(t, j, rowCards, rowChecked, "set: 1 of 1 card(s)")
	rowIs(t, j, rowCards, rowChecked, "it now has: 192.0.2.20")
	if j.Check.State != checkOK || logCount(j, "reports from its first start that its system is up") != 1 {
		t.Fatalf("after the up report: %+v %v", j.Check, j.Log)
	}

	// Not all cards got their settings: a finding. Only a count is known
	// when the system names no addresses; with them the missing one is named.
	j = r.cut(t, "bad1", "[finalize] RESULT network=scheduled (Ethernet0: 192.0.2.21/24 gw 192.0.2.1; Ethernet1: 192.0.2.22/24)", nil)
	m.toolsReportIn(j, &toolsReportIn{Event: "up", Env: map[string]string{"network": "not all set: 1 of 2 card(s) have their settings"}}, time.Now())
	rowIs(t, j, rowCards, rowLook, "not every fixed IP setting is in place on the new VM")
	if j.Check.State != checkLook || j.Check.Told != checkLook {
		t.Fatalf("not all set: %+v", j.Check)
	}
	j = r.cut(t, "bad2", "[finalize] RESULT network=scheduled (Ethernet0: 192.0.2.21/24 gw 192.0.2.1; Ethernet1: 192.0.2.22/24)", nil)
	m.toolsReportIn(j, &toolsReportIn{Event: "start", Env: map[string]string{"network": "not all set: 1 of 2 card(s) have their settings",
		"addrs": "00:50:56:00:00:01=192.0.2.21/255.255.255.0"}}, time.Now())
	rowIs(t, j, rowCards, rowLook, "does not have 192.0.2.22")
	// The system is up all the same: both are said.
	rowIs(t, j, rowUp, rowChecked, "itself reported")
	if j.Check.State != checkLook {
		t.Fatalf("up, with a card missing its address: %+v", j.Check)
	}
	// Every address is there, and a setting given back besides them (an
	// IPv6 DNS server, WINS, the suffix) is not: a finding that says so.
	j = r.cut(t, "bad3", "[finalize] RESULT network=scheduled (Ethernet0: 192.0.2.23/24 gw 192.0.2.1)", nil)
	m.toolsReportIn(j, &toolsReportIn{Event: "up", Env: map[string]string{"network": "not all set: 1 of 1 card(s) have their fixed addresses, 1 other setting(s) FAILED, see above",
		"addrs": "00:50:56:00:00:01=192.0.2.23/255.255.255.0"}}, time.Now())
	rowIs(t, j, rowCards, rowLook, "but another network setting is missing")
	if j.Check.State != checkLook {
		t.Fatalf("a setting besides the addresses FAILED: %+v", j.Check)
	}

	// A Linux system that reports the source's addresses: checked. One
	// missing: said, not judged (it may have been a DHCP address).
	r.source("src-lin", "192.0.2.30", true, "Ubuntu 22.04")
	j = r.cut(t, "lin", "", nil)
	m.toolsReportIn(j, &toolsReportIn{Event: "start", Env: map[string]string{"system": "linux", "addrs": "52:54:00:00:00:01=192.0.2.30/24"}}, time.Now())
	rowIs(t, j, rowCards, rowChecked, "every IP address the source had: 192.0.2.30")
	r.source("src-lin2", "192.0.2.31", true, "Ubuntu 22.04")
	j = r.cut(t, "lin2", "", nil)
	m.toolsReportIn(j, &toolsReportIn{Event: "start", Env: map[string]string{"system": "linux", "addrs": "52:54:00:00:00:01=192.0.2.99/24"}}, time.Now())
	rowIs(t, j, rowCards, rowUnknown, "It does not have 192.0.2.31, which the source had")
	if j.Check.State != checkOK {
		t.Fatalf("an address that may have been DHCP is not a finding: %+v", j.Check)
	}
}

// The look at the machine's address: what each outcome says. A manager
// that cannot reach the network never makes a finding.
func TestCheckAnswersDecisions(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	mk := func(id, after string) *Job {
		r.source("src-"+id, "192.0.2.40", true, "Windows Server 2019")
		return r.cut(t, id, "", func(j *Job) { j.SourceAfter = after })
	}
	res := func(how string, port int) AnswerLook {
		return AnswerLook{Addr: "192.0.2.40", Port: port, How: how, At: time.Now().UTC()}
	}
	last := len(answerAt)

	// Accepted: the row is checked and the system is up.
	j := mk("acc", "shutdown")
	rowIs(t, j, rowAnswers, rowUnknown, "not looked at yet: the manager looks at 192.0.2.40")
	m.answerSaid(j, res("accepted", 3389), 1)
	rowIs(t, j, rowAnswers, rowChecked, "accepted a connection on port 3389")
	rowIs(t, j, rowUp, rowChecked, "it answers on the network")
	if j.Check.State != checkOK || j.Check.answerOpen() {
		t.Fatalf("accepted: %+v", j.Check)
	}

	// Refused, nothing known from before: the address is there; that alone
	// does not say the system is up.
	j = mk("ref", "shutdown")
	m.answerSaid(j, res("refused", 3389), 1)
	rowIs(t, j, rowAnswers, rowChecked, "refused a connection on port 3389")
	if j.Check.State != checkPending || j.Check.answerOpen() {
		t.Fatalf("refused: %+v", j.Check)
	}

	// No answer: looked at again, and no verdict before the last look.
	j = mk("none", "shutdown")
	j.AnswerBefore = &AnswerLook{Addr: "192.0.2.40", Port: 3389, How: "accepted", At: time.Now().Add(-10 * time.Minute).UTC()}
	m.answerSaid(j, res("none", 0), 1)
	rowIs(t, j, rowAnswers, rowUnknown, "no answer yet")
	if j.Check.State != checkPending || !j.Check.answerOpen() || !j.checkNext.Equal(j.Check.Since.Add(answerAt[1])) {
		t.Fatalf("first look unanswered: %+v next %v", j.Check, j.checkNext)
	}
	// The manager reached it before the cutover and does not now: a finding.
	j.Check.Looks = last
	m.answerSaid(j, res("none", 0), last)
	rowIs(t, j, rowAnswers, rowLook, "the new VM does not answer at 192.0.2.40, as the source did before the cutover")
	if j.Check.State != checkLook || j.Check.Told != checkLook || j.State != "done" {
		t.Fatalf("answered before, silent after: %+v", j.Check)
	}

	// Accepted before, only refused after: the machine is there, the
	// service is not.
	j = mk("svc", "shutdown")
	j.AnswerBefore = &AnswerLook{Addr: "192.0.2.40", Port: 3389, How: "accepted", At: time.Now().Add(-10 * time.Minute).UTC()}
	m.answerSaid(j, res("refused", 445), 1)
	rowIs(t, j, rowAnswers, rowUnknown, "no answer yet")
	j.Check.Looks = last
	m.answerSaid(j, res("refused", 445), last)
	rowIs(t, j, rowAnswers, rowLook, "does not accept connections on port 3389, as the source did before the cutover. It is on the network")

	// The manager got no answer before either: it cannot reach that
	// network. Not known, never a finding.
	j = mk("far", "shutdown")
	j.AnswerBefore = &AnswerLook{Addr: "192.0.2.40", How: "none", At: time.Now().Add(-10 * time.Minute).UTC()}
	j.Check.Looks = last
	m.answerSaid(j, res("none", 0), last)
	rowIs(t, j, rowAnswers, rowUnknown, "and got none before the cutover either")
	// No look before at all.
	j = mk("nobefore", "shutdown")
	j.Check.Looks = last
	m.answerSaid(j, res("none", 0), last)
	rowIs(t, j, rowAnswers, rowUnknown, "and did not look before the cutover")
	if j.Check.State != checkPending || logCount(j, "LOOK AT") != 0 {
		t.Fatalf("a manager that cannot reach the machine: %+v", j.Check)
	}

	// The source was left on the network with the address: an answer would
	// not say which machine gave it.
	j = mk("keep", "keep")
	rowIs(t, j, rowAnswers, rowUnknown, "would not say which of the two machines")
	if j.Check.answerOpen() {
		t.Fatal("no look is made at an address the source still has")
	}
	// ... also of a new VM that is started when the source's reader was ended
	// long ago (readerrest.go).
	ended := time.Now()
	m.Nodes[j.SourceNode].Rest = &ended
	if a, why := m.answerTarget(j); a != "" || !strings.Contains(why, "would not say which of the two machines") {
		t.Fatalf("its reader has ended: %q %q", a, why)
	}
	// ... unless the new system reported another address of its own.
	m.toolsReportIn(j, &toolsReportIn{Event: "start", Env: map[string]string{"addrs": "52:54:00:00:00:02=192.0.2.77/24"}}, time.Now())
	if a, why := m.answerTarget(j); a != "192.0.2.77" || why != "" {
		t.Fatalf("the new system's own address: %q %q", a, why)
	}

	// Switched off: for the site, and for one machine; a machine's own
	// setting wins.
	m.Options.NoAnswerLook = true
	j = mk("siteoff", "shutdown")
	rowIs(t, j, rowAnswers, rowUnknown, "switched off in Settings")
	r.source("src-own", "192.0.2.40", true, "Windows Server 2019")
	j = r.cut(t, "own", "", func(j *Job) { j.SourceAfter = "shutdown"; j.Params = map[string]string{"answer_look": "on"} })
	rowIs(t, j, rowAnswers, rowUnknown, "not looked at yet")
	m.Options.NoAnswerLook = false
	r.source("src-joff", "192.0.2.40", true, "Windows Server 2019")
	j = r.cut(t, "joff", "", func(j *Job) { j.SourceAfter = "shutdown"; j.Params = map[string]string{"answer_look": "off"} })
	rowIs(t, j, rowAnswers, rowUnknown, "switched off for this machine")
	if err := checkJobParams(map[string]string{"answer_look": "maybe"}); err == nil {
		t.Fatal("answer_look takes on or off")
	}
}

// The looks as the scheduler makes them: one before the cutover, then at
// their times after the start; a handful of connects, and none after an
// answer.
func TestCheckAnswerLooksRun(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	setDial(t, map[string]string{"192.0.2.50:3389": "accepted"})
	src := r.source("src-run", "192.0.2.50", true, "Windows Server 2019")
	j := &Job{ID: "run", Name: "run", Destination: "d", State: "synced", StartDest: true, SourceNode: src.ID, SourceAfter: "shutdown",
		VM: &dest.VM{ID: "1", Name: "run"}, Spec: &dest.VMSpec{Name: "run", DiskMB: []int64{1000}}, Passes: []Pass{{Final: true}}}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 400; i++ {
			m.mu.Lock()
			done := ok()
			m.mu.Unlock()
			if done {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("waited in vain for %s", what)
	}
	m.mu.Lock()
	m.Jobs[j.ID] = j
	m.answerBeforeStart(j)
	m.mu.Unlock()
	wait("the look before the cutover", func() bool { return j.AnswerBefore != nil })
	m.mu.Lock()
	if b := j.AnswerBefore; b.How != "accepted" || b.Port != 3389 || logCount(j, "before the cutover, from the manager: 192.0.2.50 accepted a connection on port 3389") != 1 {
		t.Fatalf("the look before: %+v %v", b, j.Log)
	}
	// The source goes off, the new VM starts and does not answer.
	setDial(t, map[string]string{})
	j.State = "cutover"
	m.passDone(j, &transfer.SendResult{FinalizeOK: true}, "")
	if j.State != "done" || j.Check == nil {
		t.Fatalf("cutover: %s %+v", j.State, j.Check)
	}
	m.checkTick()
	if j.checkLooking || j.Check.Looks != 0 {
		t.Fatal("no look before its time")
	}
	m.mu.Unlock()
	m.offWG.Wait() // the looks at the source while it went off are not counted here
	dialMu.Lock()
	dialCount = 0
	dialMu.Unlock()
	for n := 1; n <= len(answerAt); n++ {
		m.mu.Lock()
		j.Check.Since = time.Now().Add(-answerAt[n-1] - time.Second)
		since := j.Check.Since
		j.checkNext = since.Add(answerAt[n-1])
		m.checkTick()
		m.mu.Unlock()
		wait(fmt.Sprintf("look %d", n), func() bool { return !j.checkLooking && j.Check.Looks >= n })
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rowIs(t, j, rowAnswers, rowLook, "hcimig looked 6 times in")
	dialMu.Lock()
	n := dialCount
	dialMu.Unlock()
	if want := len(answerAt) * len(answerPortsWindows); n != want {
		t.Fatalf("%d connects for %d looks, want %d: a handful per look, no more", n, len(answerAt), want)
	}
	m.checkTick()
	if j.checkLooking || j.Check.Looks != len(answerAt) {
		t.Fatal("no look after the last one")
	}
}

// A machine that stays "not checked yet": a person is told once, after a
// wait that follows how long this destination's new VMs take; a platform
// that says the VM is off makes it a finding. Never a failure by time.
func TestCheckPendingToldOnce(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	wait := func(j *Job) {
		t.Helper()
		for i := 0; i < 400; i++ {
			m.mu.Lock()
			busy := j.checkAsking
			m.mu.Unlock()
			if !busy {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("the platform's answer did not come")
	}
	m.mu.Lock()
	// The wait: a first guess, then by what was measured, or as set.
	if w, how := m.checkTellAfter("d"); w != checkTellFirst || !strings.Contains(how, "first guess") {
		t.Fatalf("no measurement yet: %v %q", w, how)
	}
	for _, d := range []time.Duration{2 * time.Minute, 9 * time.Minute, 4 * time.Minute} {
		m.upTookAdd("d", d)
	}
	if w, how := m.checkTellAfter("d"); w != 18*time.Minute || !strings.Contains(how, "twice the longest of the last 3") {
		t.Fatalf("measured: %v %q", w, how)
	}
	m.upTook["d"] = []time.Duration{time.Minute, time.Minute, time.Minute}
	if w, _ := m.checkTellAfter("d"); w != checkTellMin {
		t.Fatalf("never shorter than %v: %v", checkTellMin, w)
	}
	m.Options.CheckTellMinutes = 45
	if w, how := m.checkTellAfter("d"); w != 45*time.Minute || !strings.Contains(how, "Settings") {
		t.Fatalf("set: %v %q", w, how)
	}
	m.Options.CheckTellMinutes = 0
	delete(m.upTook, "d")

	j := r.cut(t, "slow", "", nil)
	m.checkTick()
	if j.Check.Told != "" || j.checkAsking {
		t.Fatal("told before the wait was over")
	}
	j.Check.Since = time.Now().Add(-checkTellFirst - time.Minute)
	m.checkTick()
	m.mu.Unlock()
	wait(j)
	m.mu.Lock()
	rowIs(t, j, rowStarted, rowChecked, "the platform says the new VM runs")
	if j.Check.State != checkPending || j.Check.Told != checkPending || j.State != "done" || logCount(j, "That is not a failure by itself") != 1 {
		t.Fatalf("told once, still pending: %+v %v", j.Check, j.Log)
	}
	m.checkTick()
	m.checkTick()
	if logCount(j, "That is not a failure by itself") != 1 || m.checkOpen["slow"] {
		t.Fatalf("told again, or still visited: %v", j.Log)
	}
	// What comes later still counts.
	m.checkUp(j, "the new system itself reported to the manager")
	if j.Check.State != checkOK {
		t.Fatalf("a late word: %+v", j.Check)
	}

	// A Windows that has more cards and cores than Sangfor's rule allows for
	// its memory: where to look when its screen is black.
	for id, gb := range map[string]int64{"black": 24, "enough": 32} {
		j = r.cut(t, id, "", func(j *Job) {
			j.Spec.OS, j.Spec.CPUs, j.Spec.MemoryMB, j.Spec.NICs = "Windows Server 2019 Standard", 8, gb<<10, make([]dest.NICSpec, 4)
		})
		j.Check.Since = time.Now().Add(-checkTellFirst - time.Minute)
		m.checkTick()
		m.mu.Unlock()
		wait(j)
		m.mu.Lock()
		if n := logCount(j, "If its screen stays black: Sangfor's rule for Windows is not more network cards times cores than GB of memory (4 x 8 is more than 24). Turn the VM off there"); n != map[string]int{"black": 1}[id] {
			t.Errorf("%s: said %d time(s): %v", id, n, j.Log)
		}
	}

	// The platform says the VM is off: that is a finding.
	r.power = "stopped"
	j = r.cut(t, "offvm", "", nil)
	j.Check.Since = time.Now().Add(-checkTellFirst - time.Minute)
	m.checkTick()
	m.mu.Unlock()
	wait(j)
	m.mu.Lock()
	defer m.mu.Unlock()
	rowIs(t, j, rowStarted, rowLook, "the new VM is off, 21 min after hcimig started it")
	if j.Check.State != checkLook || j.Check.Told != checkLook || logCount(j, "That is not a failure by itself") != 0 {
		t.Fatalf("a VM that is off: %+v", j.Check)
	}
}

// A list answer carries the state and the sentence, not the rows; the row
// of a machine that needs a look is the person's turn with its own cause,
// and stays "done"; Today counts the three states.
func TestCheckInListsAndSummary(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	look := r.cut(t, "look", "[finalize] RESULT network=not-restored (no card found)", nil)
	pend := r.cut(t, "pend", "", nil)
	okj := r.cut(t, "fine", "", nil)
	m.checkUp(okj, "the new system itself reported to the manager")
	cx := m.rowContext()
	rl, rp, ro := m.jobRow(look, cx), m.jobRow(pend, cx), m.jobRow(okj, cx)
	m.mu.Unlock()
	if rl.Status != "done" || rl.Group != "done" || rl.Turn != "you" || rl.Cause != "check-look" || rl.Check != checkLook || !strings.Contains(rl.Note, "were not given back") {
		t.Fatalf("the row of a machine that needs a look: %+v", rl)
	}
	if rp.Turn != "done" || rp.Cause != "" || rp.Check != checkPending || rp.dim("unchecked") != "yes" {
		t.Fatalf("not checked yet is quiet: %+v", rp)
	}
	if ro.Turn != "done" || ro.Cause != "" || ro.Check != checkOK || ro.dim("unchecked") != "no" {
		t.Fatalf("checked: %+v", ro)
	}
	if k, cat := notifyKind(rl); k != "" || cat != "" {
		t.Fatalf("the watcher of rows must not tell it a second time: %q %q", k, cat)
	}
	if causeText("check-look") != "Migrated, needs a look" || causeParts("check-look").Key != "cause.check-look" {
		t.Fatal("the cause's words")
	}
	var v struct {
		Jobs []struct {
			ID           string      `json:"id"`
			Check        *AfterCheck `json:"check"`
			AnswerBefore *AnswerLook `json:"answer_before"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(m.view(stateOpts{slim: true}), &v); err != nil || len(v.Jobs) != 3 {
		t.Fatalf("the list answer: %v, %d jobs", err, len(v.Jobs))
	}
	for _, jv := range v.Jobs {
		if jv.Check == nil || len(jv.Check.Rows) != 0 || jv.AnswerBefore != nil {
			t.Fatalf("a list answer carries no rows: %+v", jv.Check)
		}
		if jv.ID == "look" && (jv.Check.State != checkLook || jv.Check.Why == "") {
			t.Fatalf("the state and its sentence stay: %+v", jv.Check)
		}
	}
	m.mu.Lock()
	if len(look.Check.Rows) == 0 {
		t.Fatal("the machine's own record keeps its rows")
	}
	if checkWords(look.Check) != "Migrated, needs a look: "+look.Check.Why || checkWords(okj.Check) != "Migrated, checked" || !strings.HasPrefix(checkWords(pend.Check), "Migrated, not checked yet: ") {
		t.Fatal("the line for a person")
	}
	m.mu.Unlock()
}

// A wave: the first machine that needs a look holds the planned cutovers
// that are left. "Not checked yet" does not. A person releases the hold;
// it also ends when that machine goes back. A wave can be set not to hold.
func TestWaveHoldOnALook(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Waves = map[string]*Wave{"w1": {Name: "w1"}, "w2": {Name: "w2", NoCheckHold: true}}
	at := time.Now().Add(time.Hour)
	rest := &Job{ID: "rest", Name: "rest", Wave: "w1", State: "synced", CutoverPlan: &at}
	rest2 := &Job{ID: "rest2", Name: "rest2", Wave: "w2", State: "synced", CutoverPlan: &at}
	m.Jobs["rest"], m.Jobs["rest2"] = rest, rest2
	inWave := func(w string) func(j *Job) { return func(j *Job) { j.Wave = w } }

	pend := r.cut(t, "pend", "", inWave("w1"))
	if m.Waves["w1"].Hold != nil || m.waveHeld(rest) != "" || pend.Check.State != checkPending {
		t.Fatal("not checked yet does not hold a wave")
	}
	bad := r.cut(t, "bad", "[finalize] RESULT network=not-restored (no card found)", inWave("w1"))
	h := m.Waves["w1"].Hold
	if h == nil || h.Job != "bad" || !strings.Contains(h.Why, "were not given back") || logCount(bad, "the planned cutovers of wave w1 wait") != 1 {
		t.Fatalf("the wave is not held: %+v %v", h, bad.Log)
	}
	if why := m.waveHeld(rest); !strings.Contains(why, "the planned cutovers of wave w1 wait: bad needs a look") {
		t.Fatalf("a planned cutover of the wave: %q", why)
	}
	// A second machine with a finding does not replace the hold.
	r.cut(t, "bad2", "[finalize] RESULT network=not-restored (no card found)", inWave("w1"))
	if m.Waves["w1"].Hold.Job != "bad" {
		t.Fatal("the first machine holds")
	}
	// Released by a person: the machine still needs a look, and does not
	// hold the wave again.
	if err := m.waveRelease(m.Waves["w1"], "ann"); err != nil {
		t.Fatal(err)
	}
	if m.Waves["w1"].Hold != nil || m.waveHeld(rest) != "" || logCount(bad, "released by ann") != 1 || bad.Check.State != checkLook {
		t.Fatalf("after the release: %+v", m.Waves["w1"].Hold)
	}
	m.checkRow(bad, rowCards, rowLook, "another finding on the same machine")
	if m.Waves["w1"].Hold == nil {
		t.Fatal("a new finding holds again")
	}
	if err := m.waveRelease(m.Waves["w1"], "ann"); err != nil {
		t.Fatal(err)
	}
	if err := m.waveRelease(m.Waves["w1"], "ann"); err == nil {
		t.Fatal("a wave that is not held cannot be released")
	}
	// The wave set not to hold.
	r.cut(t, "bad3", "[finalize] RESULT network=not-restored (no card found)", inWave("w2"))
	if m.Waves["w2"].Hold != nil || m.waveHeld(rest2) != "" {
		t.Fatal("a wave set not to hold was held")
	}
	// The hold ends when the machine is fixed.
	m.Waves["w3"] = &Wave{Name: "w3"}
	m.Jobs["rest3"] = &Job{ID: "rest3", Name: "rest3", Wave: "w3", State: "synced"}
	fix := r.cut(t, "fix", "[finalize] RESULT network=scheduled (Ethernet0: 192.0.2.60/24)", inWave("w3"))
	m.toolsReportIn(fix, &toolsReportIn{Event: "up", Env: map[string]string{"network": "not all set: 0 of 1 card(s) have their settings"}}, time.Now())
	if m.Waves["w3"].Hold == nil {
		t.Fatal("held by the first start's word")
	}
	m.checkRow(fix, rowCards, rowChecked, "a person typed the settings; the new system reports them")
	if m.Waves["w3"].Hold != nil || fix.Check.State != checkOK || logCount(fix, "wave w3 is no longer held") != 1 {
		t.Fatalf("fixed: %+v %+v", m.Waves["w3"].Hold, fix.Check)
	}
	// A wave with nothing left to cut over is not held.
	m.Waves["w4"] = &Wave{Name: "w4"}
	r.cut(t, "lastone", "[finalize] RESULT network=not-restored (no card found)", inWave("w4"))
	if m.Waves["w4"].Hold != nil {
		t.Fatal("nothing is left in the wave to hold")
	}
}

// The planned cutover of a machine in a held wave waits, with the reason,
// and starts by itself once the hold is released.
func TestPlannedCutoverWaitsForItsWave(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Waves = map[string]*Wave{"w": {Name: "w"}}
	src := r.source("src-next", "", true, "Ubuntu 22.04")
	at := time.Now().Add(-time.Second)
	next := &Job{ID: "next", Name: "next", Wave: "w", Destination: "d", State: "synced", StartDest: true, SourceNode: src.ID, CutoverPlan: &at,
		VM: &dest.VM{ID: "2", Name: "next"}, Spec: &dest.VMSpec{Name: "next"}, Passes: []Pass{{OK: true}}}
	m.Jobs["next"] = next
	r.cut(t, "bad", "[finalize] RESULT network=not-restored (no card found)", func(j *Job) { j.Wave = "w" })
	m.cutoverPlanTick()
	if next.State != "synced" || next.CutoverPlan == nil || !strings.Contains(next.PlanWait, "the planned cutovers of wave w wait: bad needs a look") || logCount(next, "the planned cutover waits: the planned cutovers of wave w wait") != 1 {
		t.Fatalf("a planned cutover in a held wave: state %s wait %q %v", next.State, next.PlanWait, next.Log)
	}
	m.cutoverPlanTick()
	if logCount(next, "the planned cutover waits") != 1 {
		t.Fatal("said once")
	}
	if err := m.waveRelease(m.Waves["w"], "ann"); err != nil {
		t.Fatal(err)
	}
	if why := m.waveHeld(next); why != "" {
		t.Fatalf("after the release: %q", why)
	}
}

// An application group counts a machine as up by its check: one that
// needs a look is not up, one that is checked is, whatever said so.
func TestMemberUpUsesTheCheck(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	g := &AppGroup{Name: "g"}
	now := time.Now()
	j := r.cut(t, "a", "", nil)
	mem := &GroupMember{Started: &now}
	if up, _ := m.memberUp(g, j, mem, now); up {
		t.Fatal("not checked yet, inside the tier's wait: not up")
	}
	m.checkUp(j, "the new system itself reported to the manager at its first start")
	if up, _ := m.memberUp(g, j, mem, now); !up || !strings.Contains(mem.UpHow, "the check after its cutover found: the new system itself reported") {
		t.Fatalf("checked: %v %q", up, mem.UpHow)
	}
	j = r.cut(t, "b", "[finalize] RESULT network=not-restored (no card found)", nil)
	j.Tools = "running" // even with tools that answer
	mem = &GroupMember{Started: &now}
	if up, why := m.memberUp(g, j, mem, now); up || !strings.Contains(why, "needs a look: its fixed IP settings were not given back") {
		t.Fatalf("needs a look: %v %q", up, why)
	}
}
