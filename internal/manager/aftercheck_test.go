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
	dialPorts = map[int]int{} // how often each port was asked
)

func init() {
	answerDial = func(addr string, port int, _ time.Duration) error {
		dialMu.Lock()
		defer dialMu.Unlock()
		dialCount++
		dialPorts[port]++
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
	dialTable, dialCount, dialPorts = tab, 0, map[int]int{}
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

// startDriver can start the VM as well.
type startDriver struct{ checkDriver }

func (d startDriver) Start(*dest.VM) error { *d.power = "running"; return nil }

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
	dest.Register("check-test-start", func(map[string]string) (dest.Driver, error) {
		return startDriver{checkDriver{recDriver{&got}, &r.power, &r.stopErr, &r.stopped}}, nil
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

// listen: as if somebody were to be told: told shows what is.
func (r *checkRig) listen() {
	r.m.ntf.mu.Lock()
	r.m.ntf.running = true
	r.m.ntf.mu.Unlock()
}

// told: what people were told of machine id, by its kind.
func (r *checkRig) told(id string) string {
	r.m.ntf.mu.Lock()
	defer r.m.ntf.mu.Unlock()
	var l []string
	for _, ev := range r.m.ntf.queue {
		if ev.ID == id {
			l = append(l, ev.Kind)
		}
	}
	return strings.Join(l, " ")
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

	// Left off because its source was off, and started by somebody on the platform: once its
	// system is up, the row no longer says that there is nothing to check.
	j = r.cut(t, "left", "", func(j *Job) { j.StartDest = false })
	j.Check.set(rowUp, rowChecked, "the new system itself reported to the manager", time.Now())
	rowIs(t, j, rowStarted, rowChecked, itRuns)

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

	// The lab, 2026-12-26: the settings of one card were given back, and those of the
	// other were not. Its address is on no card of the new VM: not "checked".
	two := func(j *Job) {
		j.SrcAddrsCut = [][]string{{"fe80::2/64", "198.51.100.20/24"}, {"2001:db8::10/64", "192.0.2.25/24", "192.0.2.26/24"}}
	}
	j = r.cut(t, "two", "[finalize] RESULT network=scheduled (Bank line: 198.51.100.20/24 routes 2)", two)
	in := map[string]string{"network": "set: 1 of 1 card(s) have their fixed settings", "addrs": "00:50:56:00:00:01=198.51.100.20/255.255.255.0;00:50:56:00:00:02=192.0.2.117/255.255.255.0"}
	m.toolsReportIn(j, &toolsReportIn{Event: "up", Env: in}, time.Now())
	rowIs(t, j, rowCards, rowUnknown, "it now has: 198.51.100.20, 192.0.2.117. It does not have 192.0.2.25, 192.0.2.26, which the source had. If this machine is reached by that one, set it on the new VM (one given by DHCP may change)")
	j = r.cut(t, "two2", "[finalize] RESULT network=scheduled (Bank line: 198.51.100.20/24 routes 2)", two)
	in["network"] = "not all set: 1 of 1 card(s) have their fixed addresses, 2 other setting(s) FAILED, see above"
	m.toolsReportIn(j, &toolsReportIn{Event: "up", Env: in}, time.Now())
	rowIs(t, j, rowCards, rowLook, "the new system has its fixed IP addresses (198.51.100.20), but another network setting is missing")
	rowIs(t, j, rowCards, rowLook, "It does not have 192.0.2.25, 192.0.2.26, which the source had")

	// A card with DHCP on which DNS servers were set by hand: they are given
	// back, and the address is still told apart from the source's.
	r.source("src-dns", "192.0.2.24", true, "Windows Server 2022")
	j = r.cut(t, "dns", "[finalize] RESULT network=scheduled (Office: DHCP dns 192.0.2.53)", nil)
	m.toolsReportIn(j, &toolsReportIn{Event: "up", Env: map[string]string{"network": "set: 1 of 1 card(s) have their settings",
		"addrs": "00:50:56:00:00:01=192.0.2.124/255.255.255.0"}}, time.Now())
	rowIs(t, j, rowCards, rowChecked, "the source had 192.0.2.24 from DHCP, and the new VM's card, which has a MAC address of its own, gets another one; its first start says of the other settings: set: 1 of 1 card(s) have their settings; to be set were: Office: DHCP dns 192.0.2.53")
	j = r.cut(t, "dns2", "[finalize] RESULT network=scheduled (Office: DHCP dns 192.0.2.53)", func(j *Job) { j.SourceNode = "src-dns" })
	m.toolsReportIn(j, &toolsReportIn{Event: "up", Env: map[string]string{"network": "not all set: 1 of 1 card(s) have their settings, 1 other setting(s) FAILED, see above",
		"addrs": "00:50:56:00:00:01=192.0.2.124/255.255.255.0"}}, time.Now())
	rowIs(t, j, rowCards, rowLook, "another network setting is missing")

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

	// The gateway of many VLANs: that it answers in one of them says nothing of the others.
	for id, at := range map[string]map[string]int{"ownaddr": nil, "invlan": {"192.0.2.40": 10}} {
		src := r.source("src-"+id, "192.0.2.40", true, "Debian GNU/Linux 12 (bookworm)")
		src.Machine.NICs[0].Within = &inventory.Within{Tagged: "10,100-319", On: at}
		j = r.cut(t, id, "", func(j *Job) { j.SourceAfter = "shutdown" })
		m.answerSaid(j, res("refused", 3389), 1)
		m.answerSaid(j, res("accepted", 22), 1)
		want := " (10, 100-319). Try one of them from a machine there"
		if at != nil {
			want = " (100-319). Try one of them from a machine there"
		}
		if text := j.Check.row(rowAnswers).Text; !strings.HasSuffix(text, ". This says nothing of its tagged VLANs: "+src.Machine.NICs[0].Name+want) || j.Check.State != checkOK {
			t.Errorf("%s: %s", id, text)
		}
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
	// A network that admits only registered cards is named as a cause where the new VM has
	// another MAC address, with both addresses; not where it kept the source's.
	for id, keep := range map[string]bool{"newmac": false, "samemac": true} {
		src := r.source("src-"+id, "192.0.2.40", true, "Windows Server 2019")
		src.Machine.NICs[0].MAC = "00:50:56:00:00:40"
		j = r.cut(t, id, "", func(j *Job) {
			j.SourceAfter, j.KeepMAC, j.VM.MACs = "shutdown", keep, []string{"FE:FC:FE:00:00:40"}
			j.Spec = dest.SpecFor(src.Machine, id, keep)
		})
		j.AnswerBefore = &AnswerLook{Addr: "192.0.2.40", Port: 3389, How: "accepted", At: time.Now().Add(-10 * time.Minute).UTC()}
		j.Check.Looks = last
		m.answerSaid(j, res("none", 0), last)
		rowIs(t, j, rowAnswers, rowLook, "or its firewall blocks.")
		says := " If both are in order, ask whoever runs the network whether it admits only registered MAC addresses: the new VM has fe:fc:fe:00:00:40, the source had 00:50:56:00:00:40. hcimig looked"
		if text := j.Check.row(rowAnswers).Text; strings.Contains(text, says) == keep || strings.Contains(text, "MAC") == keep {
			t.Errorf("%s: %s", id, text)
		}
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
	if j.Check.State != checkLook || j.Check.Told != toldOff || logCount(j, "That is not a failure by itself") != 0 {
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
	okj.NotAdapted = "bitlocker"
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
	if rl.NotAdapted != "" || ro.NotAdapted != "bitlocker" {
		t.Fatalf("a row says that nothing was adapted, as the page does: %q %q", rl.NotAdapted, ro.NotAdapted)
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

// Two machines of a wave need a look: the wave waits until both are put right, one after
// the other, and people are told once that it waits. What a person let pass, and what is no
// reason to wait, does not take the hold over.
func TestAWaveWaitsForAllThatNeedALook(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	r.listen()
	w := &Wave{Name: "w"}
	m.Waves = map[string]*Wave{"w": w}
	at := time.Now().Add(time.Hour)
	next := &Job{ID: "next", Name: "next", State: "synced", Wave: "w", CutoverPlan: &at}
	m.Jobs["next"] = next
	jobs := map[string]*Job{}
	for _, id := range []string{"one", "two", "clock", "old"} {
		jobs[id] = r.cut(t, id, "", func(j *Job) { j.Wave = "w" })
		m.checkUp(jobs[id], "the platform says the guest tools run")
	}
	// No reason to wait: a clock, and an old machine that somebody started much later.
	m.wayRow(jobs["clock"], rowClock, rowLook, "its clock is 4 min ahead", false, nil)
	jobs["old"].SrcUnsure = &SrcUnsure{Found: foundOnAgain}
	m.checkRow(jobs["old"], rowSource, rowLook, "the source is on again")
	look := func(id string) { m.checkRow(jobs[id], rowDisks, rowLook, "a disk of "+id+" is offline") }
	right := func(id string) { m.checkRow(jobs[id], rowDisks, rowChecked, "every disk is there") }
	is := func(when, by string) {
		t.Helper()
		if got := m.waveHeld(next); (by == "") != (got == "") || !strings.Contains(got, by) || w.Hold != nil && w.Hold.Job != by {
			t.Fatalf("%s: %q, hold %+v; want it held by %q", when, got, w.Hold, by)
		}
	}
	is("nothing to wait for", "")
	look("one")
	look("two")
	is("the first one holds", "one")
	right("one")
	is("the second one still needs a look", "two")
	if w.Hold.Why != "a disk of two is offline" || logCount(jobs["two"], "the planned cutovers of wave w wait") != 1 ||
		logCount(jobs["one"], "says: checked. Another machine of the wave needs a look, and its planned cutovers wait for that one") != 1 { // which one: only on the wave's page
		t.Errorf("hold %+v, the records: %q; %q", w.Hold, jobs["one"].Log, jobs["two"].Log)
	}
	if got := r.told("one") + ", " + r.told("two"); got != "check.look check.wave-held, check.look" {
		t.Errorf("told of the two: %q", got)
	}
	m.checkRow(jobs["two"], rowServices, rowLook, "a service of two is stopped")
	right("two")
	is("something else is left on the second one", "two")
	if w.Hold.Why != "a service of two is stopped" {
		t.Errorf("the wave names what is in order by now: %q", w.Hold.Why)
	}
	m.checkRow(jobs["two"], rowServices, rowChecked, "every service runs")
	is("both are right", "")
	if logCount(jobs["two"], "wave w is no longer held") != 1 {
		t.Errorf("the record of the second: %q", jobs["two"].Log)
	}

	// The one that holds it leaves the wave.
	look("one")
	look("two")
	jobs["one"].Wave = ""
	is("the first one left the wave", "two")
	jobs["one"].Wave = "w"

	// A person lets the others go on: neither holds the wave again, whoever else does meanwhile.
	if err := m.waveRelease(w, "ann"); err != nil {
		t.Fatal(err)
	}
	is("released", "")
	m.checkRow(jobs["old"], rowDisks, rowLook, "a disk of old is offline")
	is("a new one", "old")
	right("old")
	is("it is right: the others were let pass", "")
	m.checkRow(jobs["two"], rowServices, rowLook, "a service of two is stopped")
	is("a second one on one that was let pass", "two")
	m.checkRow(jobs["two"], rowServices, rowChecked, "every service runs")
	is("only what was let pass is left on it", "")
	m.checkRow(jobs["two"], rowDisks, rowLook, "another disk is offline")
	is("something new on one that was let pass", "two")
}

// What no other machine waits for (wayRows) hides nothing that they do wait for: not from
// the machine's line, a person, its wave or its group, whichever of the two was found first.
func TestALesserFindingHidesNoOther(t *testing.T) {
	for _, c := range []struct{ way, real string }{{rowActivation, rowServices}, {rowClock, rowAddr}, {rowUsers, rowHook}, {rowCalls, rowMoment}} {
		for _, first := range []string{c.way, c.real} {
			t.Run(c.way+" and "+c.real+", "+first+" first", func(t *testing.T) {
				r := newCheckRig(t)
				m := r.m
				m.mu.Lock()
				defer m.mu.Unlock()
				r.listen()
				w := &Wave{Name: "w"}
				m.Waves = map[string]*Wave{"w": w}
				m.Jobs["next"] = &Job{ID: "next", Name: "next", State: "synced", Wave: "w"}
				j := r.cut(t, "one", "", func(j *Job) { j.Wave = "w" })
				m.checkUp(j, "the platform says the guest tools run")
				const lesser, real = "nobody waits for this", "the others wait for this"
				is := func(when, why string, told int) {
					t.Helper()
					up, _ := m.memberUp(&AppGroup{Name: "g"}, j, &GroupMember{}, time.Now())
					if j.Check.State != checkLook || j.Check.Why != why || up != (why == lesser) || (w.Hold == nil) != (why == lesser) || strings.Count(r.told("one"), "check.look") != told {
						t.Fatalf("%s: %s, line %q, up for its group: %v, its wave held: %v, told %q; want the line %q, told %d times", when, j.Check.State, j.Check.Why, up, w.Hold != nil, r.told("one"), why, told)
					}
				}
				told := 1
				if first == c.way {
					m.wayRow(j, c.way, rowLook, lesser, false, nil)
					is("the lesser one alone", lesser, told)
					told++
					m.checkRow(j, c.real, rowLook, real)
				} else {
					m.checkRow(j, c.real, rowLook, real)
					is("the other one alone", real, told)
					m.wayRow(j, c.way, rowLook, lesser, false, nil)
				}
				is("both", real, told)
				m.checkRow(j, c.real, rowChecked, "it is right now")
				is("the lesser one is left", lesser, told)
				m.checkRow(j, c.real, rowLook, real)
				is("both again", real, told+1)
			})
		}
	}
}

// What is found after an earlier trouble is over is told again, whether the machine was
// checked in between or not. Putting something right is followed by no message.
func TestTheNextTroubleIsToldAgain(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	r.listen()
	is := func(j *Job, when, state string, told int) {
		t.Helper()
		m.checkTick()
		if got := r.told(j.ID); j.Check.State != state || strings.Count(got, "check.look") != told || strings.Contains(got, "check.pending") {
			t.Fatalf("%s, %s: %s, told %q; want %s, told %d times", j.ID, when, j.Check.State, got, state, told)
		}
	}
	for _, up := range []bool{true, false} {
		over := map[bool]string{true: checkOK, false: checkPending}[up]
		j := r.cut(t, "up-"+over, "", nil)
		if up {
			m.checkUp(j, "the platform says the guest tools run")
		}
		m.checkRow(j, rowCards, rowLook, "a card has no settings")
		is(j, "the first trouble", checkLook, 1)
		j.Check.Since = time.Now().Add(-3 * time.Hour) // "not checked yet" would be due
		m.checkRow(j, rowCards, rowChecked, "every card has its settings")
		is(j, "it is over", over, 1)
		m.checkRow(j, rowDisks, rowLook, "a disk is offline")
		is(j, "the second trouble", checkLook, 2)
	}
	// The record of an earlier version: checked, and still at what was told.
	j := r.cut(t, "before", "", nil)
	m.checkUp(j, "the platform says the guest tools run")
	j.Check.Told, j.Check.Closed, m.checkOpen = checkLook, true, nil
	is(j, "after the start of this version", checkOK, 0)
	m.checkRow(j, rowDisks, rowLook, "a disk is offline")
	is(j, "its next trouble", checkLook, 1)
}

// The old machine that still runs is the reason for others of what is found: the new VM does not
// get an address that the old one has (the lab, 2026-12-27: "set what is missing on its console"
// was said, and to switch the old one off only after it). It is said first by the machine's line,
// its wave and its group, whichever was found first.
func TestTheOldMachineThatStillRunsIsSaidFirst(t *testing.T) {
	const old, card = "the new VM was started while the source was not confirmed off", "not every fixed IP setting is in place"
	for _, order := range [][2]string{{rowCards, rowSource}, {rowSource, rowCards}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			r := newCheckRig(t)
			m := r.m
			m.mu.Lock()
			defer m.mu.Unlock()
			w := &Wave{Name: "w"}
			m.Waves = map[string]*Wave{"w": w}
			m.Jobs["next"] = &Job{ID: "next", Name: "next", State: "synced", Wave: "w"}
			j := r.cut(t, "one", "", func(j *Job) { j.Wave = "w" })
			m.checkUp(j, "the platform says the guest tools run")
			j.SrcUnsure = &SrcUnsure{At: time.Now(), On: true, Text: old}
			say := map[string]string{rowSource: old, rowCards: card}
			is := func(when, why string) {
				t.Helper()
				_, waits := m.memberUp(&AppGroup{Name: "g"}, j, &GroupMember{}, time.Now())
				if j.Check.Why != why || w.Hold == nil || w.Hold.Why != why || !strings.Contains(waits, why) {
					t.Fatalf("%s: line %q, wave %+v, group %q; want %q", when, j.Check.Why, w.Hold, waits, why)
				}
			}
			m.checkRow(j, order[0], rowLook, say[order[0]])
			is("one alone", say[order[0]])
			m.checkRow(j, order[1], rowLook, say[order[1]])
			is("both", old)
			m.checkRow(j, rowSource, rowChecked, "the source is off")
			is("the old machine is off", card)
		})
	}
}

// Of what no other machine waits for, the old machine that works on is said first, and told
// also when something else was told before: what it takes is missing on the new VM.
func TestTheOldMachineThatWorksOnIsSaidFirst(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	r.listen()
	j := r.cut(t, "one", "", nil)
	m.checkUp(j, "the platform says the guest tools run")
	m.wayRow(j, rowClock, rowLook, "its clock is 4 min ahead", false, nil)
	m.wayRow(j, rowOldWorks, rowLook, "the old machine works on", false, nil)
	if got := r.told("one"); j.Check.Why != "the old machine works on" || !j.Check.wayOnly() || got != "check.look check.look" {
		t.Errorf("line %q, told %q", j.Check.Why, got)
	}
	m.wayRow(j, rowUsers, rowLook, "nobody of a network has come", false, nil)
	if got := r.told("one"); j.Check.Why != "the old machine works on" || got != "check.look check.look" {
		t.Errorf("and one more: line %q, told %q", j.Check.Why, got)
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
	// What no other machine waits for changes nothing of that, in either direction: the
	// old machine that works on beside a new VM which never came up does not make it up.
	m.wayRow(j, rowClock, rowLook, "its clock is 4 min ahead", false, nil)
	if up, why := m.memberUp(g, j, &GroupMember{Started: &now}, now); !up {
		t.Fatalf("up, and its clock is wrong: %q", why)
	}
	j = r.cut(t, "c", "", nil)
	j.Tools = "waiting"
	m.wayRow(j, rowOldWorks, rowLook, "the old machine works on", false, nil)
	mem = &GroupMember{Started: &now}
	if up, why := m.memberUp(g, j, mem, now); up || !strings.Contains(why, "its system has not said that it started") {
		t.Fatalf("never up, and the old machine works on: %v %q %q", up, why, mem.UpHow)
	}
	if err := m.checkedByPerson(j, ""); err != nil {
		t.Fatal(err)
	}
	m.wayRow(j, rowUsers, rowLook, "nobody of a network has come", false, nil)
	if up, why := m.memberUp(g, j, mem, now); !up {
		t.Fatalf("a person said that it is in order, and nobody has come: %q", why)
	}
	j = r.cut(t, "b", "[finalize] RESULT network=not-restored (no card found)", nil)
	j.Tools = "running" // even with tools that answer
	mem = &GroupMember{Started: &now}
	if up, why := m.memberUp(g, j, mem, now); up || !strings.Contains(why, "needs a look: its fixed IP settings were not given back") {
		t.Fatalf("needs a look: %v %q", up, why)
	}
}

// A new VM that needs a look for something else already, and is off: its platform is asked for
// that as well, once a new VM should have come up, and its people hear of it beside what they
// were told before. One that runs is asked about once.
func TestANewVMThatNeedsALookIsAskedAboutToo(t *testing.T) {
	for _, c := range []struct{ power, told string }{{"stopped", toldOff}, {"running", checkLook}} {
		t.Run(c.power, func(t *testing.T) {
			r := newCheckRig(t)
			m := r.m
			r.listen()
			m.mu.Lock()
			r.power = c.power
			r.source("src-vm", "192.0.2.50", true, "Ubuntu 22.04")
			j := r.cut(t, "vm", "[finalize] RESULT network=not-restored (no card found)", func(j *Job) { j.SourceAfter = "keep" })
			k := j.Check
			if k.State != checkLook || k.Told != checkLook || r.told("vm") != "check.look" {
				t.Fatalf("the case: it needs a look, and that was told: %s, told %q, %q", k.State, k.Told, r.told("vm"))
			}
			if m.checkTick(); !m.checkOpen["vm"] || j.checkAsking || !j.offNext.IsZero() {
				t.Fatalf("just started: the check is open, and nobody is asked yet: %v, %v, %s", m.checkOpen["vm"], j.checkAsking, j.offNext)
			}
			k.Since = time.Now().Add(-checkTellFirst - time.Minute)
			if m.checkTick(); j.offNext.IsZero() || time.Until(j.offNext) > checkOffAgain {
				t.Fatalf("it is asked about in the next minutes: %s", j.offNext)
			}
			j.offNext = time.Now()
			m.checkTick()
			m.mu.Unlock()
			waitSoon(t, "the platform's word", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return !j.checkAsking })
			m.mu.Lock()
			defer m.mu.Unlock()
			if k.Told != c.told {
				t.Errorf("told %q, want %q", k.Told, c.told)
			}
			if c.power == "running" {
				rowIs(t, j, rowStarted, rowChecked, "the platform says the new VM runs")
				if m.checkTick(); m.checkOpen["vm"] || r.told("vm") != "check.look" {
					t.Errorf("nothing more is asked or told: open %v, %q", m.checkOpen["vm"], r.told("vm"))
				}
				return
			}
			rowIs(t, j, rowStarted, rowLook, "the new VM is off, 21 min after hcimig started it")
			if !strings.HasPrefix(k.Why, "the new VM is off") || r.told("vm") != "check.look check.look" {
				t.Errorf("it is what the machine needs first, and it is told: %q; %q", k.Why, r.told("vm"))
			}
			m.checkRow(j, rowCards, rowLook, "another text")
			if r.told("vm") != "check.look check.look" || !m.checkOpen["vm"] {
				t.Errorf("once: %q; open %v", r.told("vm"), m.checkOpen["vm"])
			}
		})
	}
}

// The platform says that the new VM is off, and somebody starts it: in hcimig, or on the
// platform, where its own system reports, or nothing but the platform says that it runs. The
// finding goes by itself, the wave goes on, and the port that nobody could answer while the
// VM was off is asked for again.
func TestANewVMThatWasFoundOffIsStarted(t *testing.T) {
	for _, how := range []string{"in hcimig", "its system reports", "the platform says so"} {
		t.Run(how, func(t *testing.T) {
			r := newCheckRig(t)
			m := r.m
			r.listen()
			setDial(t, map[string]string{})
			wait := func(what string, ok func() bool) {
				t.Helper()
				waitSoon(t, what, func() bool { m.mu.Lock(); defer m.mu.Unlock(); return ok() })
			}
			m.mu.Lock()
			w := &Wave{Name: "w"}
			m.Waves = map[string]*Wave{"w": w}
			m.Jobs["next"] = &Job{ID: "next", Name: "next", State: "synced", Wave: "w"}
			r.source("src-vm", "192.0.2.50", true, "Ubuntu 22.04")
			r.power = "stopped"
			j := r.cut(t, "vm", "", func(j *Job) {
				j.Wave, j.SourceAfter = "w", "shutdown"
				j.AnswerBefore = &AnswerLook{Addr: "192.0.2.50", How: "accepted", Port: 22, Open: []AnswerPort{{Port: 22, By: "sshd"}}}
			})
			c := j.Check
			c.Since = time.Now().Add(-checkTellFirst - time.Minute)
			c.Looks, c.Waits = len(answerAt), ""
			m.checkTick()
			m.mu.Unlock()
			wait("the platform's word", func() bool { return !j.checkAsking })
			m.mu.Lock()
			m.checkRow(j, rowAnswers, rowLook, "it does not answer on port 22")
			rowIs(t, j, rowStarted, rowLook, "the new VM is off, 21 min after hcimig started it")
			if w.Hold == nil {
				t.Fatal("the case: its wave waits")
			}
			// Asked again while it is off: nothing new, and nothing is said again.
			if m.checkTick(); j.checkAsking || time.Until(j.offNext) > checkOffAgain {
				t.Fatalf("the platform was asked a moment ago: again at %s", j.offNext)
			}
			j.offNext = time.Now()
			m.checkTick()
			m.mu.Unlock()
			wait("the second word", func() bool { return !j.checkAsking })
			m.mu.Lock()
			if !m.checkOpen["vm"] || c.State != checkLook || !strings.HasPrefix(c.Why, "the new VM is off") {
				t.Fatalf("still off: open %v, %s, %q", m.checkOpen["vm"], c.State, c.Why)
			}
			if how != "in hcimig" {
				r.power = "running"
			}
			setDial(t, map[string]string{"192.0.2.50:22": "accepted"})
			started := itRuns
			switch how {
			case "in hcimig":
				m.Dests["d"].Driver = "check-test-start"
				j.ToolsKey = &ToolsKey{Expires: time.Now().Add(time.Hour)} // its first start reports with it
				m.mu.Unlock()
				err := m.Action("vm", "start-vm", "")
				m.mu.Lock()
				if err != nil || time.Since(c.Since) > time.Minute || c.Told != "" || time.Until(j.ToolsKey.Expires) < toolsReportTTL-time.Minute {
					t.Fatalf("the check starts anew: %v %+v, reports until %s", err, c, j.ToolsKey.Expires)
				}
				started = "the platform took the order to start the new VM at"
				m.checkUp(j, "the platform reports its guest tools from inside the VM")
				rowIs(t, j, rowStarted, rowDone, started)
			case "its system reports":
				m.checkUp(j, "the new system itself reported to the manager at its first start")
				rowIs(t, j, rowStarted, rowChecked, started)
			default:
				j.offNext = time.Now()
				m.checkTick()
				m.mu.Unlock()
				wait("the third word", func() bool { return !j.checkAsking })
				m.mu.Lock()
				rowIs(t, j, rowStarted, rowChecked, "the platform says the new VM runs")
				j.checkNext = time.Now()
			}
			if c.State != checkPending || w.Hold != nil || !strings.Contains(c.Waits, "22") {
				t.Fatalf("it runs, and its port is asked for again: %s %q, waits %q, the wave: %+v, %+v", c.State, c.Why, c.Waits, w.Hold, c.row(rowAnswers))
			}
			m.checkTick()
			m.mu.Unlock()
			wait("its port", func() bool { return !j.checkLooking })
			m.mu.Lock()
			defer m.mu.Unlock()
			rowIs(t, j, rowAnswers, rowChecked, "192.0.2.50")
			if got := r.told("vm"); c.State != checkOK || got != "check.look check.wave-held" {
				t.Errorf("up: %s %q, told %q", c.State, c.Why, got)
			}
			if n := len(m.upTook["d"]); n != 0 && how != "in hcimig" {
				t.Errorf("how long a new VM takes to come up: this one was off, and counts")
			}
			words := reportWords["th"]
			for _, g := range (reportCtx{w: words, z: time.UTC, rec: true}).checks(m.reportOf(j)) {
				for _, x := range g.Rows {
					if x.Key == rowStarted && (x.K != rsOK || how != "the platform says so" && !strings.HasPrefix(x.Ev, words["p.up.started"])) {
						t.Errorf("in the report: %+v", x)
					}
				}
			}
		})
	}
}

// How long a platform is asked again whether a new VM runs that it said was off.
func TestAPlatformIsAskedAgainForADay(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		state, tools string
		ago          time.Duration
		person       bool
		want         bool
	}{
		"found off":                {rowLook, "waiting", time.Hour, false, true},
		"a day ago":                {rowLook, "waiting", 25 * time.Hour, false, false},
		"it runs":                  {rowChecked, "waiting", time.Hour, false, false},
		"no longer there":          {rowLook, "vm-gone", time.Hour, false, false},
		"a person said it is fine": {rowLook, "waiting", time.Hour, true, false},
	} {
		j := &Job{State: "done", Tools: c.tools, Check: &AfterCheck{State: checkLook, Since: now.Add(-30 * time.Hour)}}
		j.Check.set(rowStarted, c.state, "its start", now.Add(-c.ago))
		if c.person {
			j.Check.takeWord("", now)
		}
		if got := j.offOpen(now); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	// Many at once, as after a restart of the manager: each has its own moment.
	r, at := newCheckRig(t), map[time.Time]bool{}
	for i := 0; i < 50; i++ {
		j := &Job{State: "done", Check: &AfterCheck{State: checkLook, Since: now.Add(-time.Hour)}}
		j.Check.set(rowStarted, rowLook, "the new VM is off", now.Add(-time.Hour))
		r.m.mu.Lock()
		r.m.offTick(j, now)
		r.m.mu.Unlock()
		if at[j.offNext] = true; j.checkAsking || j.offNext.Before(now) || j.offNext.Sub(now) >= checkOffAgain {
			t.Fatalf("asked %v, next at %s, now %s", j.checkAsking, j.offNext, now)
		}
	}
	if len(at) < 40 {
		t.Errorf("50 machines are asked about at %d moments", len(at))
	}
}

// A new VM for which a person had to do something says nothing of how long new VMs of its
// destination take to come up.
func TestHowLongNewVMsTakeToComeUp(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, c := range []struct {
		id   string
		mod  func(j *Job)
		want int
	}{
		{"by itself", func(j *Job) {}, 1},
		{"its cards were set by a person", func(j *Job) {
			m.checkRow(j, rowCards, rowLook, "a card has no settings")
			m.checkRow(j, rowCards, rowChecked, "every card has its settings")
		}, 1},
		{"its cards were connected later", func(j *Job) { m.looksAnew(j) }, 1},
		{"by itself again", func(j *Job) {}, 2},
	} {
		j := r.cut(t, fmt.Sprint("vm", i), "", nil)
		j.Check.Since = time.Now().Add(-time.Hour)
		c.mod(j)
		m.checkUp(j, "the platform says the guest tools run")
		if n := len(m.upTook["d"]); j.Check.State != checkOK || n != c.want {
			t.Errorf("%s: %s, %d times kept, want %d", c.id, j.Check.State, n, c.want)
		}
	}
}

// Once the new system has said that it is up, the row on the start no longer says that
// nobody asked whether the VM runs.
func TestTheStartedRowOnceItIsUp(t *testing.T) {
	c, now := &AfterCheck{}, time.Now()
	c.set(rowStarted, rowDone, "the platform took the order to start the new VM"+notAsked, now)
	c.set(rowUp, rowUnknown, "nothing has said yet that its system is up", now)
	if r := c.row(rowStarted); !strings.HasSuffix(r.Text, notAsked) {
		t.Fatalf("before that: %s", r.Text)
	}
	c.set(rowUp, rowChecked, "the new system itself reported", now)
	if r := c.row(rowStarted); r.State != rowDone || r.Text != "the platform took the order to start the new VM" {
		t.Fatalf("after that: %s %s", r.State, r.Text)
	}
}
