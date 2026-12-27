package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// addrDriver records what a cutover asks of the destination.
type addrDriver struct {
	calls    *[]string
	cardsOff bool // the platform can start a VM with its cards disconnected
}

func (addrDriver) Check(*dest.VMSpec) error               { return nil }
func (addrDriver) Create(*dest.VMSpec) (*dest.VM, error)  { return &dest.VM{ID: "1"}, nil }
func (addrDriver) BootImage(*dest.VM, *dest.VMSpec) error { return nil }
func (addrDriver) Manual() bool                           { return false }
func (d addrDriver) BootDisk(_ *dest.VM, o dest.BootOptions) error {
	what := "switch"
	if o.Disconnect {
		what += " cards-disconnected"
	}
	*d.calls = append(*d.calls, what)
	return nil
}
func (d addrDriver) Start(*dest.VM) error { *d.calls = append(*d.calls, "start"); return nil }

// addrDriverCards is one whose platform can disconnect the cards.
type addrDriverCards struct{ addrDriver }

func (addrDriverCards) DisconnectsCards() bool { return true }

const (
	srcMAC   = "00:50:56:aa:bb:01"
	otherMAC = "00:50:56:cc:dd:09"
)

func addrLog(result string) string {
	l := "[finalize] RESULT virtio=yes\n"
	if result != "" {
		l += "[finalize] RESULT addr-probe=" + result + "\n"
	}
	return l
}

type addrCase struct {
	m     *Manager
	calls []string
	drv   dest.Driver
}

func newAddrCase(t *testing.T) *addrCase {
	t.Helper()
	c := &addrCase{}
	c.drv = addrDriver{calls: &c.calls}
	name := "addr-test-" + strings.ReplaceAll(t.Name(), "/", "-")
	dest.Register(name, func(map[string]string) (dest.Driver, error) { return c.drv, nil })
	c.m, _ = collectorManager(t, t.TempDir())
	c.m.mu.Lock()
	c.m.Dests["a"] = &Destination{Name: "a", Driver: name}
	c.m.mu.Unlock()
	return c
}

// job makes a machine at the end of its final copy; set changes it before
// the copy's end is taken in. Returns the job, its source and its new VM's
// node. Called without the lock.
func (c *addrCase) job(id, platform, result string, set func(j *Job, src *Node)) (*Job, *Node, *Node) {
	return c.jobLog(id, platform, addrLog(result), set)
}

// jobLog is job with the whole log of the adaptation.
func (c *addrCase) jobLog(id, platform, log string, set func(j *Job, src *Node)) (*Job, *Node, *Node) {
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	c.calls = nil
	src := &Node{ID: "src-" + id, Name: id, Kind: "agent", LastSeen: time.Now(), tookAt: takesOrders, wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Platform: platform, NICs: []inventory.NIC{{Name: "ens192", MAC: strings.ToUpper(srcMAC), Addrs: []string{"192.0.2.10/24"}}}}}
	rcv := &Node{ID: "rcv-" + id, Name: "vm-" + id, Kind: "receiver", JobID: id, LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[src.ID], m.Nodes[rcv.ID] = src, rcv
	j := &Job{ID: id, Name: id, Destination: "a", State: "cutover", StartDest: true, KeepAgent: true, SourceNode: src.ID, Receiver: rcv.ID, PassNo: 1,
		VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id}, Passes: []Pass{{Final: true, Start: time.Now().Add(-30 * time.Second)}}}
	if set != nil {
		set(j, src)
	}
	m.Jobs[id] = j
	m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: log}, "")
	return j, src, rcv
}

func (c *addrCase) log(j *Job) string {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	return strings.Join(j.Log, "\n")
}

// saysOff: once it is told to, the source of j says that it goes off.
func saysOff(m *Manager, j *Job) {
	go func() {
		for i := 0; i < 5000; i++ {
			m.mu.Lock()
			if !j.srcToldAt.IsZero() {
				m.sourceSaid(j, true, time.Millisecond)
				m.mu.Unlock()
				return
			}
			m.mu.Unlock()
			time.Sleep(time.Millisecond)
		}
	}()
}

func told(n *Node, cmd string) *Command {
	for i := range n.queue {
		if n.queue[i].Cmd == cmd {
			return &n.queue[i]
		}
	}
	return nil
}

// The manager asks for the look with every final copy, unless a person
// switched it off for the machine or for the whole manager; never for a
// test copy.
func TestAddressLookIsAskedFor(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := &Job{ID: "o", Params: map[string]string{}}
	opts := func(test bool) map[string]string {
		o := map[string]string{}
		m.adaptOptions(j, nil, nil, o, test)
		return o
	}
	if opts(false)["addr_probe"] != "1" {
		t.Fatal("a final copy's adaptation is asked to look")
	}
	if _, ok := opts(true)["addr_probe"]; ok {
		t.Fatal("a test copy does not look: its cards are disconnected and it is never given the source's addresses")
	}
	j.Params["address_check"] = "warn"
	if opts(false)["addr_probe"] != "1" {
		t.Fatal("warn still looks")
	}
	j.Params["address_check"] = "off"
	if _, ok := opts(false)["addr_probe"]; ok {
		t.Fatal("off for the machine: no look")
	}
	delete(j.Params, "address_check")
	m.Options.NoAddressCheck = true
	if _, ok := opts(false)["addr_probe"]; ok || m.addrMode(j) != "off" {
		t.Fatal("off for the manager: no look")
	}
	j.Params["address_check"] = "hold"
	if opts(false)["addr_probe"] != "1" || m.addrMode(j) != "hold" {
		t.Fatal("a machine's own setting wins over the manager's")
	}
	for _, v := range []string{"hold", "warn", "off"} {
		if err := checkJobParams(map[string]string{"address_check": v}); err != nil {
			t.Fatalf("address_check=%s: %v", v, err)
		}
	}
	if err := checkJobParams(map[string]string{"address_check": "yes"}); err == nil || !strings.Contains(err.Error(), "hold") {
		t.Fatalf("a wrong value is refused with the choices: %v", err)
	}
}

// What the manager does with each thing the boot image can say.
func TestAddressLookDecides(t *testing.T) {
	oldWait, oldPoll, oldAgent := SourceOffWait, sourceOffPoll, AgentHeadStart
	SourceOffWait, sourceOffPoll, AgentHeadStart = 60*time.Millisecond, 2*time.Millisecond, map[string]time.Duration{"linux": 20 * time.Millisecond, "windows": 20 * time.Millisecond}
	defer func() { SourceOffWait, sourceOffPoll, AgentHeadStart = oldWait, oldPoll, oldAgent }()
	c := newAddrCase(t)
	answered := "answered 192.0.2.10#0=" + srcMAC + "@eth0"
	foreign := "answered 192.0.2.10#0=" + otherMAC + "@eth0"
	shut := func(j *Job, _ *Node) { j.ShutdownSrc = true }

	// Nobody answers: the cutover goes on, one quiet line.
	j, _, _ := c.job("clear", "linux", "clear 192.0.2.10#0=-", nil)
	if j.State != "done" || strings.Join(c.calls, ";") != "switch;start" || j.SourceHold != nil {
		t.Fatalf("clear: %q %v", j.State, c.calls)
	}
	// H5 (lab 2026-12-11): the line says what the look saw, and that a
	// source still on its own network that did not answer is on one the
	// look cannot see.
	if l := c.log(j); !strings.Contains(l, "looked for 192.0.2.10 on the new VM's network before the start: nobody answered there. The source was still on its network and none of its cards answered: the source's own network was not visible to the look") || strings.Contains(l, "ANSWERS") {
		t.Fatalf("clear: record\n%s", l)
	}

	// The default cutover: the source is left running and it answers. The
	// cutover waits: nothing switched, nothing started, source untouched.
	j, src, _ := c.job("kept", "linux", answered, nil)
	h := j.SourceHold
	if j.State != "failed" || j.FailedStep != "address.look" || len(c.calls) != 0 || h == nil || h.Why != "address" || h.After != "keep" {
		t.Fatalf("source left running and answering: %q step=%q calls=%v hold=%+v", j.State, j.FailedStep, c.calls, h)
	}
	if len(h.Addrs) != 1 || h.Addrs[0].IP != "192.0.2.10" || h.Addrs[0].MAC != srcMAC || !h.Addrs[0].Source || h.Addrs[0].Card != "eth0" || h.Look != "192.0.2.10#0" || h.Final == nil || h.CardsOff {
		t.Fatalf("what the hold says: %+v", h)
	}
	if len(src.queue) != 0 {
		t.Fatalf("nothing is ordered of the source: %+v", src.queue)
	}
	if !strings.Contains(j.Detail, "the new VM is ready but was not started") || !strings.Contains(j.Detail, "192.0.2.10 answers from "+srcMAC+" (the source itself) on its network") ||
		!strings.Contains(j.Detail, "Nothing was done to the source") || !strings.Contains(j.Detail, "Look again and start") {
		t.Fatalf("detail: %s", j.Detail)
	}
	// As the API gives it.
	b, _ := json.Marshal(j)
	var view struct {
		Hold struct {
			Why   string
			Addrs []struct {
				IP, MAC string
				Source  bool
			}
		} `json:"source_hold"`
	}
	if json.Unmarshal(b, &view) != nil || view.Hold.Why != "address" || len(view.Hold.Addrs) != 1 || !view.Hold.Addrs[0].Source {
		t.Fatalf("the job as the API gives it: %s", b)
	}

	// Another machine holds the address: waits whatever is done to the source.
	j, src, _ = c.job("foreign", "linux", foreign, shut)
	if j.State != "failed" || j.SourceHold == nil || j.SourceHold.Addrs[0].Source || len(c.calls) != 0 || told(src, "shutdown-source") != nil {
		t.Fatalf("another machine answers: %q hold=%+v calls=%v", j.State, j.SourceHold, c.calls)
	}
	if !strings.Contains(j.Detail, " (another machine, not the source) on its network") {
		t.Fatalf("detail: %s", j.Detail)
	}

	// Of a source that is read through its platform only the cards are known. A bridge inside
	// it answers with an address of its own (the lab, 2026-12-27: "another machine, not the
	// source", and it was the source): what is not known is not said.
	j, _, _ = c.job("outside", "scp", foreign, func(j *Job, _ *Node) { j.SourceAfter = "keep" })
	if j.State != "failed" || j.SourceHold == nil || j.SourceHold.Addrs[0].Source || !j.SourceHold.Addrs[0].Outside ||
		!strings.Contains(j.Detail, " (no card of the source: another machine, or a bridge inside the source) on its network") {
		t.Fatalf("read from outside: %q hold=%+v detail: %s", j.State, j.SourceHold, j.Detail)
	}

	// The source answers and this cutover is to shut it down next: that is
	// expected, the cutover goes on and starts the new VM when the source
	// is off, as before. Without its word it does not: the two are on one
	// network (srcgone.go).
	j, _, _ = c.job("shut-silent", "linux", answered, shut)
	if j.State != "failed" || strings.Join(c.calls, ";") != "switch" || j.SourceHold == nil || j.SourceHold.Why != "silent" || !j.SourceHold.SameNet {
		t.Fatalf("source answers, is told to shut down and says nothing: %q %v hold=%+v\n%s", j.State, c.calls, j.SourceHold, c.log(j))
	}
	j, _, _ = c.job("shut-after", "linux", answered, func(j *Job, src *Node) { shut(j, src); saysOff(c.m, j) })
	if j.State != "done" || strings.Join(c.calls, ";") != "switch;start" || j.SourceHold != nil {
		t.Fatalf("source answers and is shut down next: %q %v hold=%+v\n%s", j.State, c.calls, j.SourceHold, c.log(j))
	}
	if l := c.log(j); !strings.Contains(l, "That is expected") || !strings.Contains(l, "this cutover is to shut down next") {
		t.Fatalf("record:\n%s", l)
	}

	// The source was shut down BEFORE the final copy, and its card still
	// answers: it is not off the network after all. Waits.
	j, _, _ = c.job("off-first", "vmware", answered, func(j *Job, _ *Node) { j.ShutdownSrc, j.SrcOffFirst = true, true })
	if j.State != "failed" || j.SourceHold == nil || len(c.calls) != 0 {
		t.Fatalf("shut down first and still answering: %q %v", j.State, c.calls)
	}
	if !strings.Contains(j.Detail, "The source was shut down before the final copy and stays off while the cutover waits") {
		t.Fatalf("says what happens to the source: %s", j.Detail)
	}

	// What could not be seen never stops a cutover.
	for name, res := range map[string]string{
		"old-image": "", "none": "none", "not-known": "not-known 192.0.2.10#0=? (192.0.2.10: eth0: the card has no link)", "garbage": "who knows"} {
		j, _, _ = c.job(name, "linux", res, nil)
		if j.State != "done" || j.SourceHold != nil || strings.Join(c.calls, ";") != "switch;start" {
			t.Fatalf("%s: %q %v", name, j.State, c.calls)
		}
		l := c.log(j)
		want := map[string]string{"old-image": "from before this look", "garbage": "from before this look", "none": "no IPv4 address of the source is known", "not-known": "the card has no link"}[name]
		if !strings.Contains(l, want) || !strings.Contains(l, "left alone") && !strings.Contains(l, "nothing is done to the source") {
			t.Fatalf("%s: record lacks %q or the usual warning about a source left running:\n%s", name, want, l)
		}
	}

	// address_check=warn: said loudly, started all the same.
	j, _, _ = c.job("warn", "linux", answered, func(j *Job, _ *Node) { j.Params = map[string]string{"address_check": "warn"} })
	if j.State != "done" || j.SourceHold != nil || !strings.Contains(c.log(j), "an IP address of the source is in use") || !strings.Contains(c.log(j), "address_check=warn") {
		t.Fatalf("warn: %q\n%s", j.State, c.log(j))
	}
	// address_check=off: not a word, as before the look existed.
	j, _, _ = c.job("off", "linux", answered, func(j *Job, _ *Node) { j.Params = map[string]string{"address_check": "off"} })
	if j.State != "done" || strings.Contains(c.log(j), "address") && strings.Contains(c.log(j), "ANSWERS") {
		t.Fatalf("off: %q\n%s", j.State, c.log(j))
	}

	// A new VM hcimig does not start (as chosen): nothing to hold; whoever
	// starts it is told.
	j, _, _ = c.job("not-started", "linux", answered, func(j *Job, _ *Node) { j.StartDest = false })
	if j.State != "done" || j.SourceHold != nil || strings.Join(c.calls, ";") != "switch" || !strings.Contains(c.log(j), "Do not start the new VM yet") {
		t.Fatalf("not started by hcimig: %q %v\n%s", j.State, c.calls, c.log(j))
	}
}

// A new VM that a person starts: its line names what comes before that. Once its system has reported
// in, or a person says that it is in order, the line does not ask for the start any more.
func TestTheLineOfANewVMThatAPersonStarts(t *testing.T) {
	c := newAddrCase(t)
	c.m.mu.Lock()
	c.m.Dests["hand"] = &Destination{Name: "hand", Driver: "manual"}
	c.m.mu.Unlock()
	const off, start = `" switches itself off. `, "Set it to boot from disk 1, or take the boot image out of its CD drive, then start it."
	for id, x := range map[string]struct{ look, first string }{
		"free":  {"clear 192.0.2.10#0=-", ""},
		"taken": {"answered 192.0.2.10#0=" + srcMAC + "@eth0", "Do not start the new VM yet: 192.0.2.10 answers from " + srcMAC + " (the source itself) on its network. Take that machine off the network first. "},
	} {
		j, _, _ := c.job(id, "linux", x.look, func(j *Job, _ *Node) { j.Destination = "hand" })
		c.m.mu.Lock()
		if want := `The new VM "` + id + off + x.first + start; j.State != "done" || !strings.HasPrefix(j.Detail, want) {
			t.Errorf("%s: %s %q, not %q", id, j.State, j.Detail, want)
		}
		if id == "free" {
			c.m.checkUp(j, "the new system itself reported to the manager")
		} else if err := c.m.checkedByPerson(j, ""); err != nil {
			t.Error(err)
		}
		if j.Detail != "the new VM boots from its own disk" {
			t.Errorf("%s: it runs, and its line says %q", id, j.Detail)
		}
		c.m.mu.Unlock()
		if id == "free" {
			continue
		}
		// The report: what was found, and not that "a person started it all the same", which nobody
		// knows, nor that it must not be started, which is over (lab, 2026-12-27).
		var said string
		for _, l := range strings.Split(c.log(j), "\n") {
			if strings.Contains(l, addrNotOurs) {
				said = l
			}
		}
		r := &reportMachine{Done: true, AddrLook: addrlook.Answered, AddrFound: "192.0.2.10", Trail: []reportFact{{Step: "address.look", Ph: trace.PhOK, Warn: true, Msg: said}}}
		for _, lang := range []string{"en", "th"} {
			w, ev := reportWords[lang], ""
			for _, g := range (reportCtx{w: w, z: time.UTC}).checks(r) {
				for _, row := range g.Rows {
					if row.Key == "addr" && row.K == rsBad {
						ev = row.Ev
					}
				}
			}
			if said == "" || !strings.HasSuffix(ev, strings.SplitN(w["p.addr.notours"], "%s", 2)[1]) {
				t.Errorf("%s: the report says %q (record: %q)", lang, ev, said)
			}
		}
	}
}

// How old the data on a held new VM is counts from the final copy's moment, not from the
// end of its adaptation (the lab, 2026-12-25: "3s ago" for data of 55 seconds before).
func TestAHeldCutoverSaysHowOldItsDataIs(t *testing.T) {
	c := newAddrCase(t)
	moment := time.Now().Add(-10 * time.Minute).UTC()
	j, _, _ := c.job("aged", "linux", "answered 192.0.2.10#0="+srcMAC+"@eth0", func(j *Job, _ *Node) { j.FinalMoment = &moment })
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	if j.SourceHold == nil || j.SourceHold.Final == nil || !j.SourceHold.Final.Equal(moment) {
		t.Fatalf("held: %+v; the moment was %s", j.SourceHold, moment)
	}
}

// A person's ways out of the wait.
func TestAddressHoldActions(t *testing.T) {
	oldLook := AddrLookWait
	AddrLookWait = 80 * time.Millisecond
	defer func() { AddrLookWait = oldLook }()
	c := newAddrCase(t)
	m := c.m
	answered := "answered 192.0.2.10#0=" + srcMAC + "@eth0"
	waitFor := func(what string, ok func() bool) {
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
		t.Fatalf("did not happen: %s", what)
	}
	say := func(rcv *Node, id, result string) {
		m.mu.Lock()
		rcv.Status, _ = json.Marshal(transfer.Status{Phase: "finalized", AddrLook: &transfer.AddrLook{ID: id, Result: result, At: time.Now()}})
		m.addrLookStatus(rcv)
		m.mu.Unlock()
	}

	// Words that belong to this wait are refused elsewhere, and the other
	// wait's order is refused here.
	j, _, rcv := c.job("look", "linux", answered, nil)
	if err := m.Action("look", "source-off", ""); err == nil || !strings.Contains(err.Error(), "an IP address of the source is in use") {
		t.Fatalf("source-off on an address wait: %v", err)
	}
	if err := m.Action("look", "boot", "sideways"); err == nil {
		t.Fatal("an unknown word is refused")
	}

	// Look again: the boot image is told which addresses; while it has not
	// answered a second order is refused.
	m.mu.Lock()
	j.VM.CopyMAC = copyCardMAC // nothing is asked on the card for the copy
	m.mu.Unlock()
	if err := m.Action("look", "boot", "look"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	cmd := told(rcv, "addr-probe")
	if cmd == nil || cmd.Job != "look" || cmd.Options["copy_mac"] != copyCardMAC || cmd.Options["addrs"] != "192.0.2.10#0" || cmd.Options["cards"] != "1" || cmd.Options["id"] == "" || j.SourceHold.Looking != cmd.Options["id"] {
		t.Fatalf("the order to the new VM: %+v hold=%+v", cmd, j.SourceHold)
	}
	id := cmd.Options["id"]
	m.mu.Unlock()
	if err := m.Action("look", "boot", "look"); err == nil || !strings.Contains(err.Error(), "already looking") {
		t.Fatalf("a second look while the first runs: %v", err)
	}
	// An answer to another order is not taken.
	say(rcv, "someone-else", "clear 192.0.2.10#0=-")
	m.mu.Lock()
	if j.SourceHold == nil || j.SourceHold.Looking != id || j.State != "failed" {
		t.Fatalf("an answer to another order was taken: %+v", j.SourceHold)
	}
	m.mu.Unlock()
	// Still answering, now from another machine: the wait goes on and says who.
	say(rcv, id, "answered 192.0.2.10#0="+otherMAC+"@eth0")
	m.mu.Lock()
	if j.State != "failed" || j.SourceHold == nil || j.SourceHold.Looking != "" || j.SourceHold.Addrs[0].MAC != otherMAC || j.SourceHold.Addrs[0].Source || len(c.calls) != 0 ||
		!strings.Contains(j.Detail, "the IP address is still in use") {
		t.Fatalf("still answering: %q hold=%+v calls=%v %s", j.State, j.SourceHold, c.calls, j.Detail)
	}
	m.mu.Unlock()
	// Looked again, could not see: keeps waiting.
	if err := m.Action("look", "boot", "look"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	id = j.SourceHold.Looking
	m.mu.Unlock()
	say(rcv, id, "not-known 192.0.2.10#0=? (192.0.2.10: eth0: the card has no link)")
	m.mu.Lock()
	if j.State != "failed" || j.SourceHold == nil || len(c.calls) != 0 {
		t.Fatalf("not known on a repeated look must keep waiting: %q", j.State)
	}
	m.mu.Unlock()
	// Nobody answers any more: the cutover goes on by itself.
	if err := m.Action("look", "boot", "look"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	id = j.SourceHold.Looking
	m.mu.Unlock()
	say(rcv, id, "clear 192.0.2.10#0=-")
	waitFor("the cutover going on after a clear look", func() bool { return j.State == "done" })
	if l := c.log(j); strings.Join(c.calls, ";") != "switch;start" || j.SourceHold != nil || !strings.Contains(l, "nobody answers there any more. A card of the source itself answered an earlier look") || !strings.Contains(l, "the cutover that waited for this goes on") ||
		strings.Contains(l, "a person started the new VM") || !strings.Contains(l, "not counted:") {
		t.Fatalf("after a clear look: %v\n%s", c.calls, l)
	}

	// A boot image that never answers the order: said after the wait.
	j, _, rcv = c.job("silent", "linux", answered, nil)
	if err := m.Action("silent", "boot", "look"); err != nil {
		t.Fatal(err)
	}
	waitFor("the look running out", func() bool { return j.SourceHold != nil && j.SourceHold.Looking == "" })
	if l := c.log(j); j.State != "failed" || !strings.Contains(l, "did not answer the order to look again") {
		t.Fatalf("no answer: %q\n%s", j.State, l)
	}
	// A new VM whose boot image is gone cannot look.
	m.mu.Lock()
	rcv.LastSeen = time.Now().Add(-10 * time.Minute)
	m.mu.Unlock()
	if err := m.Action("silent", "boot", "look"); err == nil || !strings.Contains(err.Error(), "not reporting") {
		t.Fatalf("look with the new VM gone: %v", err)
	}
	// Started on a person's word: recorded as theirs, with how old the copy is.
	if err := m.Action("silent", "boot", ""); err != nil {
		t.Fatal(err)
	}
	if l := c.log(j); j.State != "done" || strings.Join(c.calls, ";") != "switch;start" || j.SourceHold != nil ||
		!strings.Contains(l, "a person started the new VM although 192.0.2.10 answers from "+srcMAC) || !strings.Contains(l, "what the source wrote since then is not on it") {
		t.Fatalf("started on a person's word: %q %v\n%s", j.State, c.calls, l)
	}

	// The manager's own word from outside is a person's word.
	j, _, _ = c.job("outside", "linux", answered, nil)
	if err := m.Action("outside", "boot", "address-clear"); err != nil {
		t.Fatal(err)
	}
	if l := c.log(j); j.State != "done" || !strings.Contains(l, "a person started the new VM although") {
		t.Fatalf("address-clear from outside: %q\n%s", j.State, l)
	}

	// Cards disconnected: refused where the platform cannot, done where it can.
	j, _, _ = c.job("cards-no", "linux", answered, nil)
	if j.SourceHold.CardsOff {
		t.Fatal("this platform cannot disconnect cards: not offered")
	}
	if err := m.Action("cards-no", "boot", "cards-off"); err == nil || !strings.Contains(err.Error(), "cannot start a VM without its network") || j.State != "failed" {
		t.Fatalf("cards-off where the platform cannot: %v %q", err, j.State)
	}
	c.drv = addrDriverCards{addrDriver{calls: &c.calls}}
	j, _, _ = c.job("cards", "linux", answered, nil)
	if !j.SourceHold.CardsOff {
		t.Fatal("this platform can disconnect cards: offered")
	}
	if err := m.Action("cards", "boot", "cards-off"); err != nil {
		t.Fatal(err)
	}
	if l := c.log(j); j.State != "done" || strings.Join(c.calls, ";") != "switch cards-disconnected;start" || !strings.Contains(j.Detail, "it was started without its network") ||
		!strings.Contains(l, "a person started the new VM without its network, because ") || j.cardsOff {
		t.Fatalf("cards-off: %q %v %q\n%s", j.State, c.calls, j.Detail, l)
	}
	// Handed to SCP: its own edit of the cards follows the switch, so not offered.
	m.mu.Lock()
	j.Target = &Target{Pool: "pool-1"}
	if m.canCardsOff(j) {
		t.Fatal("not offered for a VM that is handed to SCP")
	}
	m.mu.Unlock()

	// A source that was shut down before the final copy STAYS OFF while
	// the cutover waits (G7, lab 2026-12-11: it was started again 2 s after
	// the hold, and the release went on from the old copy). When nobody
	// answers any more the cutover goes on: the source is off already, so
	// nothing is told and the new VM starts.
	c.drv = addrDriver{calls: &c.calls}
	j, src, rcv := c.job("off-first", "vmware", "answered 192.0.2.10#0="+otherMAC+"@eth0", func(j *Job, src *Node) {
		j.ShutdownSrc, j.SrcOffFirst, j.SrcOffFinal = true, true, "off"
		src.Knows = []string{KnowsSourceLook}
	})
	// Its reader says it is still off when asked (srclook.go).
	defer fakeLookReader(m, src, func() *SourceLook { return &SourceLook{On: false, State: "poweredOff"} })()
	m.mu.Lock()
	m.srcBackOnTick()
	if told(src, "start-source") != nil || !j.SrcOffFirst || j.SourceHold == nil || j.State != "failed" || !strings.Contains(j.Detail, "stays off while the cutover waits") {
		t.Fatalf("the source that was shut down first is kept off while the cutover waits: queue=%+v first=%v %q", src.queue, j.SrcOffFirst, j.Detail)
	}
	m.mu.Unlock()
	if err := m.Action("off-first", "boot", "look"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	id = j.SourceHold.Looking
	m.mu.Unlock()
	say(rcv, id, "clear 192.0.2.10#0=-")
	waitFor("the cutover going on when nobody answers", func() bool { return j.State == "done" })
	if strings.Join(c.calls, ";") != "switch;start" || told(src, "start-source") != nil || told(src, "shutdown-source") != nil {
		t.Fatalf("went on: %v queue=%+v", c.calls, src.queue)
	}

	// Given up while it waits: the source comes back.
	j, src, _ = c.job("off-give-up", "vmware", "answered 192.0.2.10#0="+otherMAC+"@eth0", func(j *Job, src *Node) {
		j.ShutdownSrc, j.SrcOffFirst, j.SrcOffFinal = true, true, "off"
	})
	// It went back from an earlier cutover, days ago: that record stays
	// and must not word today's refusal.
	m.mu.Lock()
	j.Back = &WentBack{At: time.Now().Add(-20 * time.Hour)}
	m.mu.Unlock()
	if err := m.Action("off-give-up", "stop", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.srcBackOnTick()
	if told(src, "start-source") == nil || j.SourceHold != nil || j.SrcOffFirst {
		t.Fatalf("given up: the source is started again: queue=%+v hold=%+v", src.queue, j.SourceHold)
	}
	m.mu.Unlock()
	// The lab, release 144: a given-up cutover kept a final copy that
	// "Start the new VM" still took, with the source working on.
	if n := len(j.Passes); n == 0 || !j.Passes[n-1].GivenUp {
		t.Fatalf("given up: the final copy is not marked as given up: %+v", j.Passes)
	}
	calls := len(c.calls)
	if err := m.Action("off-give-up", "boot", ""); err == nil || !strings.Contains(err.Error(), "its cutover was given up, and the source has worked on since") || len(c.calls) != calls {
		t.Fatalf("the new VM of a given-up cutover is started from its final copy: %v %v", err, c.calls)
	}

	// Released after the source ran again (put back by hand or by an
	// older manager): not from the old copy. A domain controller is
	// refused; another machine gets a new final copy first.
	j, src, _ = c.job("ran-dc", "hyperv", "answered 192.0.2.10#0="+otherMAC+"@eth0", func(j *Job, src *Node) {
		j.ShutdownSrc, j.SrcOffFinal = true, "off" // SrcOffFirst false: it was put back
		src.Machine.Roles = []inventory.Role{{Kind: inventory.RoleDC, Evidence: "NTDS"}}
	})
	if err := m.Action("ran-dc", "boot", ""); err == nil || !strings.Contains(err.Error(), "domain controller") || j.State != "failed" || len(c.calls) != 0 {
		t.Fatalf("a domain controller that ran again: %v %q %v", err, j.State, c.calls)
	}
	j, src, _ = c.job("ran", "vmware", "answered 192.0.2.10#0="+otherMAC+"@eth0", func(j *Job, src *Node) {
		j.ShutdownSrc, j.SrcOffFinal = true, "off"
	})
	m.Action("ran", "boot", "")
	if l := c.log(j); len(c.calls) != 0 || !strings.Contains(l, "a new final copy is made first") || j.SourceHold != nil {
		t.Fatalf("a source that ran again: calls %v hold %+v\n%s", c.calls, j.SourceHold, l)
	}
	_ = src

	// Cut over again: a new final copy ends the wait; it looks anew.
	j, _, _ = c.job("again", "linux", answered, nil)
	m.mu.Lock()
	j.cardsOff = true
	if err := m.startPass(j, true); err != nil && j.SourceHold != nil {
		t.Fatalf("a new final copy must end the wait: %v", err)
	}
	if j.SourceHold != nil || j.cardsOff {
		t.Fatalf("a new copy ends the wait: hold=%+v cardsOff=%v", j.SourceHold, j.cardsOff)
	}
	m.mu.Unlock()

	// A manager that restarts while a look is under way keeps the wait and
	// forgets the look (its answer is no longer waited for).
	j, _, _ = c.job("restart", "linux", answered, nil)
	if err := m.Action("restart", "boot", "look"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	b, err := json.Marshal(j)
	m.mu.Unlock()
	var back Job
	if err != nil || json.Unmarshal(b, &back) != nil || back.SourceHold == nil || back.SourceHold.Why != "address" || back.SourceHold.Looking == "" || back.SourceHold.Look != "192.0.2.10#0" ||
		len(back.SourceHold.Addrs) != 1 || back.State != "failed" || back.FailedStep != "address.look" {
		t.Fatalf("the wait as it is stored: %s", b)
	}

	// The words of this wait mean nothing on a machine that does not wait.
	if err := m.Action("cards", "boot", "look"); err == nil || !strings.Contains(err.Error(), "does not wait for an IP address") {
		t.Fatalf("look without a wait: %v", err)
	}
}

// H5, the lab 2026-12-11 (Hyper-V, release 140). The check after the
// cutover said "hcimig knows no address" of a source read through its
// platform although the copy named its addresses; and a look that found
// nobody was "Checked" without saying that it saw only the new VM's
// network.
func TestLookSaysWhatItSaw(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	m.Dests["a"].Params = map[string]string{"network": "net-7", "network_name": "fin-120"}
	m.mu.Unlock()
	// A Hyper-V source read through its platform: it reported no address;
	// the copied system's settings fix two. Shut down before the final copy.
	j, _, _ := c.job("hv", "hyperv", "clear 192.168.77.20#0=- 10.0.5.245#0=-", func(j *Job, src *Node) {
		src.Machine.NICs[0].Addrs = nil
		j.ShutdownSrc, j.SrcOffFirst, j.SourceAfter = true, true, "shutdown"
	})
	l := c.log(j)
	if !strings.Contains(l, "on the new VM's network (fin-120) before the start: nobody answered there. The source was off its network for this look") {
		t.Fatalf("the look's line:\n%s", l)
	}
	m.mu.Lock()
	j.Passes[len(j.Passes)-1].Finalize += "[finalize] RESULT addrs=192.168.77.20 10.0.5.245\n"
	addr, why, fromCopy := m.answerTargetFrom(j)
	m.mu.Unlock()
	if addr != "192.168.77.20" || why != "" || !fromCopy {
		t.Fatalf("the check after the cutover looks at the copied system's address: %q %q %v", addr, why, fromCopy)
	}
	// Nothing known at all: the reason says what was asked.
	m.mu.Lock()
	j.Passes[len(j.Passes)-1].Finalize = ""
	addr, why, _ = m.answerTargetFrom(j)
	m.mu.Unlock()
	if addr != "" || !strings.Contains(why, "neither the source nor the copied system's settings name one") {
		t.Fatalf("no address: %q %q", addr, why)
	}
}

// A source with its address from DHCP: the new VM's card has a MAC address
// of its own and gets another one, so what answers at the old one says
// nothing about the new VM (the lab, 2026-12-15: another machine had it).
func TestNoLookAtALeaseThatEnded(t *testing.T) {
	oldPoll, oldAgent := sourceOffPoll, AgentHeadStart
	sourceOffPoll, AgentHeadStart = 2*time.Millisecond, map[string]time.Duration{"windows": 20 * time.Millisecond}
	defer func() { sourceOffPoll, AgentHeadStart = oldPoll, oldAgent }()
	c := newAddrCase(t)
	m := c.m
	j, _, _ := c.job("lease", "windows", "clear 192.0.2.10#0=-", func(j *Job, _ *Node) { j.ShutdownSrc, j.SourceAfter = true, "shutdown" })
	m.mu.Lock()
	defer m.mu.Unlock()
	p := &j.Passes[len(j.Passes)-1]
	addr, _, _ := m.answerTargetFrom(j)
	if addr == "" {
		t.Fatal("the case has no address to begin with")
	}
	p.Network = "dhcp (nothing to restore)"
	if got, why, _ := m.answerTargetFrom(j); got != "" || !strings.Contains(why, addr+" from DHCP") {
		t.Fatalf("looked at %q: %q", got, why)
	}
	j.KeepMAC = true // the DHCP server knows the card
	if got, _, _ := m.answerTargetFrom(j); got != addr {
		t.Fatalf("MAC address kept: %q", got)
	}
	j.KeepMAC, j.Target = false, &Target{Cards: []CardTarget{{IP: addr}}}
	if got, _, _ := m.answerTargetFrom(j); got != addr {
		t.Fatalf("the platform gives this address: %q", got)
	}
}

// The copied Windows has no fixed address: that its old address from DHCP
// answers stops nothing, unless the new VM will hold it all the same.
func TestAnEndedLeaseDoesNotHoldTheCutover(t *testing.T) {
	c := newAddrCase(t)
	answered := "[finalize] RESULT network=dhcp (nothing to restore)\n[finalize] RESULT addr-probe=answered 192.0.2.10#0=" + srcMAC + "@eth0\n"
	for _, x := range []struct {
		name, log string
		keepMAC   bool
		given     string
		held      bool
	}{
		{"lease", answered, false, "", false},
		{"leasedns", strings.Replace(answered, "dhcp (nothing to restore)", "scheduled (Office: DHCP dns 192.0.2.53 routes 1)", 1), false, "", false},
		{"mackept", answered, true, "", true},
		{"given", answered, false, "192.0.2.10", true},
		{"fixed", strings.Replace(answered, "dhcp (nothing to restore)", "scheduled (Ethernet0: 192.0.2.10/24)", 1), false, "", true},
		{"notsaid", strings.SplitN(answered, "\n", 2)[1], false, "", true},
	} {
		j, src, _ := c.job(x.name, "windows", "clear 192.0.2.10#0=-", nil)
		c.m.mu.Lock()
		j.SourceHold, j.State, j.KeepMAC = nil, "cutover", x.keepMAC
		if x.given != "" {
			j.Target = &Target{Cards: []CardTarget{{IP: x.given}}}
		}
		p := &j.Passes[len(j.Passes)-1]
		p.Finalize, p.Network = x.log, networkResult(x.log)
		held := c.m.addrCheck(j, p, src)
		last := j.Log[len(j.Log)-1]
		c.m.mu.Unlock()
		if held != x.held || (!held && !strings.Contains(last, "no conflict")) {
			t.Errorf("%s: held %v, want %v (%q)", x.name, held, x.held, last)
		}
	}
}

// On a destination that a person operates the first cutover found the source at its address, so the new
// VM's line said that it must not be started yet. The machine is cut over once more with the source
// off: nobody answers, and that line has to be gone.
func TestTheSecondCutoverForgetsWhoAnsweredAtTheFirst(t *testing.T) {
	c := newAddrCase(t)
	under(c.m, func() { c.m.Dests["hand"] = &Destination{Name: "hand", Driver: "manual"} })
	j, _, _ := c.job("files", "linux", "answered 192.0.2.10#0="+srcMAC+"@eth0", func(j *Job, _ *Node) { j.Destination = "hand" })
	under(c.m, func() {
		if j.State != "done" || !strings.Contains(j.Detail, "Do not start the new VM yet") {
			t.Fatalf("first cutover: %s %q", j.State, j.Detail)
		}
		if err := c.m.goBack(j, "files"); err != nil || j.State != "failed" {
			t.Fatalf("go back: %v, %s %q", err, j.State, j.Detail)
		}
		j.State, j.PassNo = "cutover", j.PassNo+1
		j.Passes = append(j.Passes, Pass{No: j.PassNo, Final: true, Start: time.Now().Add(-20 * time.Second)})
		c.m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: addrLog("clear 192.0.2.10#0=-")}, "")
		if j.State != "done" || strings.Contains(j.Detail, "Do not start the new VM yet") {
			t.Errorf("second cutover: %s %q", j.State, j.Detail)
		}
	})
}
