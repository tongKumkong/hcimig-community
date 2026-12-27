package manager

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// goneCase: a machine that is copied, and whose source died for good since.
type goneCase struct {
	*groupFix
	j        *Job
	src, rcv *Node
	at       time.Time // when its last good copy began
	older    bool      // the new VM's program does not say which order its status is about
}

// ofACopy: a status that is about a copy, not about the order to adapt (goneCase.says).
const ofACopy = -1

func newGoneCase(t *testing.T, platform, after string) *goneCase {
	t.Helper()
	c := &goneCase{groupFix: newGroupFix(t)}
	// Nothing answers at any address, unless a test says so.
	old := answerDial
	answerDial = func(string, int, time.Duration) error { return errors.New("no route") }
	t.Cleanup(func() { quiet("offLook"); c.m.mu.Lock(); answerDial = old; c.m.mu.Unlock() })
	c.j = c.add("erp", "", 0, after, platform, "")
	c.with(func(m *Manager) {
		c.src, c.rcv = m.Nodes["s-erp"], m.Nodes["r-erp"]
		c.src.LastSeen = time.Now().Add(-3 * time.Hour)
		if platform == "vmware" {
			c.src.VMRef = "vm-7"
		}
		c.src.Machine.Hostname = "erp"
		c.src.Machine.Disks = []inventory.Disk{{Name: "sda", Size: 40 << 30}}
		c.src.JobID = "erp"
		c.at = time.Now().Add(-4 * time.Hour).UTC().Truncate(time.Second)
		c.j.Passes[0].Start, c.j.Passes[0].Compared = c.at, 40<<30
		kept := true
		c.says(transfer.Status{Run: "run-1", Phase: "idle", Updated: time.Now().Add(-3 * time.Hour), Kept: &kept, Machine: c.src.Machine})
	})
	return c
}

// says: the new VM's status, as its poll brings it. Under the lock.
func (c *goneCase) says(st transfer.Status) {
	c.rcv.LastSeen = time.Now()
	if !c.older {
		if st.Kept == nil {
			st.Kept = new(bool)
		}
		if st.Adapt == ofACopy {
			st.Adapt = 0
		} else if st.Phase != "idle" {
			st.Adapt = c.j.PassNo
		}
	}
	c.rcv.Status, _ = json.Marshal(st)
	c.m.fromCopyStatus(c.rcv)
}

// asked: the orders to adapt that wait for the new VM. Under the lock.
func (c *goneCase) asked() (l []Command) {
	for _, x := range c.rcv.queue {
		if x.Cmd == "adapt" {
			l = append(l, x)
		}
	}
	return l
}

// adapted: the new VM answers that order.
func (c *goneCase) adapted(ok bool, log string) {
	c.t.Helper()
	c.with(func(m *Manager) {
		if n := len(c.asked()); n != 1 {
			c.t.Fatalf("%d orders to adapt: %s, %s", n, c.j.State, c.j.Detail)
		}
		c.rcv.queue = nil
		st := transfer.Status{Run: c.j.FromCopy.Asked.Run, Phase: "finalizing", Updated: time.Now().Add(-time.Second), Machine: c.src.Machine}
		c.says(st)
		if c.j.State != "cutover" || c.j.FromCopy.goes {
			c.t.Fatalf("it has only begun: %s, %+v", c.j.State, c.j.FromCopy)
		}
		if st.Phase, st.Finalized, st.Log, st.Updated = "finalized", ok, log, time.Now(); !ok {
			st.Phase = "failed"
		}
		c.says(st)
	})
	c.wait("its answer is taken", func() bool {
		return c.j.FromCopy == nil || c.j.FromCopy.Asked == nil && c.j.busy == "" && c.j.State != "cutover"
	})
}

func (c *goneCase) wait(what string, ok func() bool) { c.t.Helper(); waitUntil(c.t, c.m, what, ok) }

func (c *goneCase) refused(arg string, parts ...string) {
	c.t.Helper()
	err := c.m.Action("erp", "start-from-copy", arg)
	if err == nil {
		c.t.Fatalf("%q was taken", arg)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			c.t.Fatalf("%q: %q lacks %q", arg, err, p)
		}
	}
}

func (c *goneCase) offered() (l *LastCopy) {
	c.with(func(m *Manager) { l = m.lastCopyOf(c.j) })
	return l
}

const goneAdapted = "[finalize] RESULT virtio=yes\n[finalize] RESULT boot=yes"

// The whole way: a server dies for good after its last copy. The new VM is started from
// that copy: the copied system is adapted, switched and started, nothing is ordered from
// the dead machine and nothing waits for it, and the record, the check and the report say
// what the new VM holds. (Found by reading, 2026-12-25: hcimig held a whole copy of such a
// server and had no way to start it.)
func TestStartFromTheLastCopy(t *testing.T) {
	c := newGoneCase(t, "vmware", "shutdown")
	j := c.j
	if l := c.offered(); l == nil || !l.DataAt.Equal(c.at) || l.DataTo != nil || l.Mixed != nil {
		t.Fatalf("offered: %+v", l)
	}
	c.refused("", `this needs your word ("yes")`, "the new VM is started as the source was at "+clockDay(c.at), "What was written there after that is lost, and the old machine must stay off the network")
	c.refused("please", "this needs your word")
	var token string
	c.with(func(m *Manager) {
		if j.State != "synced" || len(c.rcv.queue) != 0 || j.FromCopy != nil {
			t.Fatalf("a refused order changed something: %s, %+v", j.State, c.rcv.queue)
		}
		token = j.Token
		plan := time.Now().Add(time.Hour)
		j.CutoverPlan, j.CutoverPlanBy = &plan, "somchai"
		j.Params = map[string]string{"stop_services": "postgresql"}
		m.enqueue(c.src, Command{Cmd: "sync", Job: j.ID}) // never fetched
	})
	code, out := c.post("/api/jobs/erp/start-from-copy?arg=yes", "")
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	c.with(func(m *Manager) {
		o := c.asked()
		if j.State != "cutover" || j.Detail != fromCopyRunning || len(o) != 1 || !o[0].Final || o[0].Job != "erp" || o[0].Pass != j.PassNo || o[0].Machine == nil || len(o[0].Machine.Disks) != 1 {
			t.Fatalf("%s (%s), ordered %+v", j.State, j.Detail, o)
		}
		if f := j.FromCopy; !f.Gone || f.By == "" || !f.DataAt.Equal(c.at) || j.CutoverBy != f.By {
			t.Fatalf("from copy: %+v, by %q", f, j.CutoverBy)
		}
		if j.Token == token || j.CutoverPlan != nil || len(c.src.queue) != 0 || !m.adapting(j) || running(j) || passRunning(j) {
			t.Fatalf("token kept: %v, plan %v, the source's orders %+v, adapting %v, running %v %v", j.Token == token, j.CutoverPlan, c.src.queue, m.adapting(j), running(j), passRunning(j))
		}
		m.passWatchTick()
	})
	if err := c.m.Action("erp", "stop", ""); err == nil {
		t.Fatal("stopped in the middle of the adaptation")
	}
	if err := c.m.Action("erp", "sync", ""); err == nil {
		t.Fatal("a copy into a new VM that is prepared")
	}
	c.adapted(true, goneAdapted)
	c.with(func(m *Manager) {
		if j.State != "done" {
			t.Fatalf("%s: %s\n%s", j.State, j.Detail, strings.Join(j.Log, "\n"))
		}
		if a, b := c.drv.did("switch"), c.drv.did("start"); len(a) != 1 || len(b) != 1 {
			t.Fatalf("switched %v, started %v", a, b)
		}
		if len(c.src.queue) != 0 || j.CutAfter != afterGone || j.SrcUnsure == nil || j.SrcUnsure.On {
			t.Fatalf("the source: %+v, %q, %+v", c.src.queue, j.CutAfter, j.SrcUnsure)
		}
		rowIs(t, j, rowSource, rowUnknown, "the source does not report any more (last heard "+clockDay(c.src.LastSeen)+"), and a person said that it is gone")
		if r := j.Check.row(rowFromCopy); r != nil || j.Check.State == checkLook {
			t.Fatalf("a snapshot's copy is of one point in time: %+v", j.Check)
		}
		if logCount(j, "CUTOVER started without a final copy, as ordered") != 1 || logCount(j, "nothing is ordered from the source: it does not report any more") != 1 || logCount(j, "the adaptation (no final copy was made)") != 1 {
			t.Fatalf("the record:\n%s", strings.Join(j.Log, "\n"))
		}
		if s := summarizePasses(j); s.OKCopies != 1 || s.LastOKPass == nil || s.LastOKPass.FromCopy {
			t.Fatalf("its copies: %+v", s)
		}
	})
	c.m.Flush()
	h := reportPageOf(t, c.m, "job=erp&tz=0")
	for _, s := range []string{"The new VM has the source&#39;s last state", "No final copy was made", "What was written there after that is missing", "The old machine is off the network",
		"hcimig did not check that", "start from the last copy", "Keep the old machine off the network for good", "did not report any more when the new VM was started"} {
		if !strings.Contains(h, s) {
			t.Errorf("the page lacks %q", s)
		}
	}
	for _, s := range []string{"shut down before the final copy", "Check the data on the new VM", "The services stopped", "left running"} {
		if strings.Contains(h, s) {
			t.Errorf("the page says %q", s)
		}
	}
	th := reportPageOf(t, c.m, "job=erp&tz=0&lang=th")
	for _, s := range []string{"ไม่มีการคัดลอกรอบสุดท้าย", "เครื่องเดิมไม่ได้อยู่บนเครือข่าย", "อย่าให้เครื่องเดิมกลับเข้าเครือข่ายอีก"} {
		if !strings.Contains(th, s) {
			t.Errorf("the Thai page lacks %q", s)
		}
	}
	c.with(func(m *Manager) {
		r := m.reportData("erp")[0]
		if r.copiesMade() != 1 || r.finalCopy() != nil || r.after() != afterGone {
			t.Fatalf("copies %d, final %+v, after %q", r.copiesMade(), r.finalCopy(), r.after())
		}
		if res, why := reportVerdict(r); res == resLook {
			t.Fatalf("the verdict: %s", why)
		}
	})
}

// What was read from a machine at work is not of one point in time, and what a broken
// later copy had written already is of another one: said before, and in the check after
// the cutover, which then needs a person's look.
func TestStartFromACopyOfAMachineAtWork(t *testing.T) {
	c := newGoneCase(t, "linux", "shutdown")
	j := c.j
	to := c.at.Add(100 * time.Second)
	if l := c.offered(); l == nil || l.DataTo == nil || !l.DataTo.Equal(to) || l.Mixed != nil {
		t.Fatalf("offered: %+v", l)
	}
	c.refused("", "as the source was between "+clockDay(c.at)+" and "+clockDay(to))
	// A later copy broke off. Whether it had written, the new VM says.
	broke := c.at.Add(time.Hour)
	c.with(func(m *Manager) {
		j.State = "failed"
		j.Passes = append(j.Passes, Pass{Start: broke, Seconds: 60, Compared: 1 << 30, Error: "connection lost"})
	})
	if l := c.offered(); l == nil || l.Mixed != nil {
		t.Fatalf("the new VM says that nothing was written since: %+v", l)
	}
	c.with(func(m *Manager) {
		kept := false
		c.says(transfer.Status{Run: "run-1", Phase: "idle", Updated: time.Now().Add(-3 * time.Hour), Kept: &kept, Machine: c.src.Machine})
	})
	if l := c.offered(); l == nil || l.Mixed == nil || !l.Mixed.Equal(broke) || !l.DataAt.Equal(c.at) {
		t.Fatalf("a part of it was written: %+v", l)
	}
	c.refused("yes", "a copy that began at "+clockDay(broke)+" broke off after it had changed some of the new VM's disks", "Make a snapshot of the new VM on its platform first", `order it with "mixed"`)
	if err := c.m.Action("erp", "start-from-copy", "mixed"); err != nil {
		t.Fatal(err)
	}
	c.adapted(true, goneAdapted)
	c.with(func(m *Manager) {
		if j.State != "done" {
			t.Fatalf("%s: %s", j.State, j.Detail)
		}
		rowIs(t, j, rowFromCopy, rowLook, "and a later one, begun at "+clockDay(broke)+", had changed some of its disks before it broke off. File systems, files and databases may be damaged: check them on the new VM")
		if j.Check.State != checkLook {
			t.Fatalf("the check: %+v", j.Check)
		}
		r := m.reportData("erp")[0]
		res, why := reportVerdict(r)
		if res != resLook || !strings.Contains(why, "Check the data on the new VM") || !strings.Contains(why, "A later copy") || !strings.Contains(why, "between ") {
			t.Fatalf("the verdict: %s, %s", res, why)
		}
	})
	// A person looked, and says so.
	if err := c.m.Action("erp", "mark-checked", "databases checked"); err != nil {
		t.Fatal(err)
	}
	c.with(func(m *Manager) {
		if j.Check.State != checkOK {
			t.Fatalf("the check: %+v", j.Check)
		}
		if res, why := reportVerdict(m.reportData("erp")[0]); res == resLook {
			t.Fatalf("the verdict: %s", why)
		}
	})
}

// A later copy ended because its reader could not read the source any more, or gave
// it up for want of space. With its reason such a reader hands over the disks that
// were through; of a machine with one disk that is none. The new VM's disk had been
// written to all the same, and whoever starts it is told (a real host, 2026-12-26:
// the figures of such copies left out the disk in work).
func TestStartFromACopyAfterOneThatItsReaderEnded(t *testing.T) {
	c := newGoneCase(t, "linux", "shutdown")
	j := c.j
	broke := c.at.Add(time.Hour)
	c.with(func(m *Manager) {
		c.says(transfer.Status{Run: "run-1", Phase: "failed", Updated: time.Now().Add(-2 * time.Hour), Machine: c.src.Machine}) // Kept: false
		j.Passes = append(j.Passes, Pass{Start: broke})
		j.PassNo++
		j.State = "syncing"
		j.Progress, j.progPass = &transfer.Progress{Phase: "syncing", TotalSize: 40 << 30, TotalDone: 9 << 30, SentBytes: 1 << 30, WireBytes: 1 << 30}, j.PassNo
		m.passDone(j, &transfer.SendResult{}, "the source could not be read at offset 9663676416, 3 times in a row at the same place (input/output error)")
		if j.State != "failed" || j.RetryAt != nil {
			t.Fatalf("not the end that was meant: %s, %v", j.State, j.RetryAt)
		}
	})
	if l := c.offered(); l == nil || l.Mixed == nil || !l.Mixed.Equal(broke) {
		t.Fatalf("offered without a word on the copy that wrote after it: %+v", l)
	}
	c.refused("yes", "a copy that began at "+clockDay(broke)+" broke off after it had changed some of the new VM's disks")
}

// When it is not taken, with what to do instead.
func TestStartFromTheLastCopyRefused(t *testing.T) {
	for _, x := range []struct {
		name string
		set  func(c *goneCase, m *Manager)
		arg  string
		want []string
		offr bool // the page offers it all the same (what is asked first has a place there)
	}{
		{"the source works", func(c *goneCase, m *Manager) { c.src.LastSeen = time.Now() }, "yes", []string{"cut over instead", "The final copy brings over what was written there since "}, false},
		{"nothing was copied whole", func(c *goneCase, m *Manager) { c.j.Passes[0].OK = false; c.j.State = "failed" }, "yes", []string{"no copy of this machine has ended well yet"}, false},
		{"cut over", func(c *goneCase, m *Manager) { c.j.State = "done" }, "yes", []string{"only before its cutover"}, false},
		{"a copy runs", func(c *goneCase, m *Manager) { c.j.State = "syncing" }, "yes", []string{"only before its cutover"}, false},
		{"a whole final copy", func(c *goneCase, m *Manager) {
			c.j.State, c.j.Passes = "failed", append(c.j.Passes, Pass{Start: time.Now().Add(-time.Hour), Final: true, OK: true, Finalized: true})
		}, "yes", []string{"the final copy of this machine is complete"}, false},
		{"a cutover that waits", func(c *goneCase, m *Manager) {
			c.j.State, c.j.HookHold = "failed", &HookHold{At: time.Now(), Point: hookStart}
		}, "yes", []string{"waits for a person already"}, false},
		{"the new VM is silent", func(c *goneCase, m *Manager) { c.rcv.LastSeen = time.Now().Add(-time.Hour) }, "yes", []string{"the new VM is not reporting in", "Start it from the hcimig boot image again"}, true},
		{"zeros nobody accepted", func(c *goneCase, m *Manager) { c.j.Unreadable = &UnreadableNote{Bytes: 1 << 20} }, "yes", []string{"could not be read in the last copy", "zeros are accepted"}, true},
		{"a domain controller", func(c *goneCase, m *Manager) {
			c.j.GuestRoles = &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RoleDC}}}
		}, "yes", []string{"remove it from the domain there and build a new one", "accept-role domain-controller"}, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			c := newGoneCase(t, "vmware", "shutdown")
			c.with(func(m *Manager) { x.set(c, m) })
			state := c.j.State
			if l := c.offered(); (l != nil) != x.offr {
				t.Errorf("offered: %+v", l)
			}
			c.refused(x.arg, x.want...)
			c.with(func(m *Manager) {
				if c.j.State != state || c.j.FromCopy != nil || len(c.asked()) != 0 || len(c.drv.did("switch")) != 0 {
					t.Fatalf("a refused order changed something: %s, %+v", c.j.State, c.j.FromCopy)
				}
			})
		})
	}
}

// A source that was silent for a moment is not offered as gone; one that reports and
// cannot be read any more is.
func TestStartFromTheLastCopyIsOffered(t *testing.T) {
	c := newGoneCase(t, "vmware", "shutdown")
	c.with(func(m *Manager) { c.src.LastSeen = time.Now().Add(-5 * time.Minute) })
	if l := c.offered(); l != nil {
		t.Fatalf("silent for five minutes: %+v", l)
	}
	c.with(func(m *Manager) {
		c.src.LastSeen, c.j.State = time.Now(), "failed"
		c.j.Passes = append(c.j.Passes, Pass{Start: time.Now().Add(-time.Hour), Seconds: 5, Error: "the VM's disk cannot be opened"})
	})
	if l := c.offered(); l == nil || l.Mixed != nil {
		t.Fatalf("its last copy failed before it read anything: %+v", l)
	}
	c.with(func(m *Manager) { at := time.Now().Add(time.Minute); c.j.RetryAt = &at })
	if l := c.offered(); l != nil {
		t.Fatalf("it is tried again by itself: %+v", l)
	}
	// Its disks cannot be read, and it is still there: told to go off as after a cutover.
	c.with(func(m *Manager) { c.j.RetryAt = nil })
	if err := c.m.Action("erp", "start-from-copy", "yes"); err != nil {
		t.Fatal(err)
	}
	c.with(func(m *Manager) {
		if c.j.FromCopy.Gone {
			t.Fatal("a source that reports is not gone")
		}
	})
	c.with(func(m *Manager) {
		c.rcv.queue = nil
		c.says(transfer.Status{Run: "run-1", Phase: "finalized", Finalized: true, Log: goneAdapted, Updated: time.Now(), Machine: c.src.Machine})
	})
	c.wait("the source is told to go off", func() bool {
		for _, x := range c.src.queue {
			if x.Cmd == "shutdown-source" {
				return true
			}
		}
		return false
	})
}

// The new VM is restarted while it prepares the copied system: ordered again. It does not
// begin, or fails: nothing was switched, and the order can be given again.
func TestStartFromTheLastCopyThatStops(t *testing.T) {
	c := newGoneCase(t, "vmware", "shutdown")
	j := c.j
	order := func() {
		t.Helper()
		if err := c.m.Action("erp", "start-from-copy", "yes"); err != nil {
			t.Fatal(err)
		}
	}
	order()
	c.with(func(m *Manager) {
		c.rcv.queue = nil
		c.says(transfer.Status{Run: "run-2", Phase: "idle", Updated: time.Now()})
		if l := c.asked(); len(l) != 1 || l[0].Machine == nil || len(l[0].Machine.Disks) != 1 || j.FromCopy.Asked.Try != 2 || j.FromCopy.Asked.Run != "run-2" {
			t.Fatalf("after a restart: %+v, %+v", l, j.FromCopy.Asked)
		}
		// An answer to the order before the restart says nothing of this one.
		c.rcv.queue = nil
		j.FromCopy.Asked.At = time.Now().Add(-adaptBegins - time.Second)
		m.fromCopyLook(j)
		if j.State != "failed" || j.FailedStep != "finalize" || !strings.Contains(j.Detail, "the new VM did not begin to prepare the copied system. Look at its screen on the platform") {
			t.Fatalf("it does not begin: %s, %s", j.State, j.Detail)
		}
	})
	if l := c.offered(); l == nil || !l.DataAt.Equal(c.at) {
		t.Fatalf("offered again: %+v", l)
	}
	order()
	c.with(func(m *Manager) {
		c.rcv.queue = nil
		// The copy before broke off, and the new VM says so once more: no answer.
		c.says(transfer.Status{Run: "run-2", Phase: "failed", Updated: time.Now().Add(time.Second), LastError: "connection lost", Adapt: ofACopy})
		if j.State != "cutover" || j.FromCopy.goes {
			t.Fatalf("the end of an earlier copy was taken for the answer: %s, %s", j.State, j.Detail)
		}
		c.says(transfer.Status{Run: "run-2", Phase: "failed", Updated: time.Now().Add(2 * time.Second), LastError: "/dev/vda could not be read"})
	})
	c.wait("its answer is taken", func() bool { return j.State == "failed" && j.FromCopy.Asked == nil })
	c.with(func(m *Manager) {
		if !strings.Contains(j.Detail, "Fix that and start from the last copy again") || logCount(j, "FINALIZE FAILED: /dev/vda could not be read") != 1 || len(c.drv.did("switch")) != 0 {
			t.Fatalf("%s\n%s", j.Detail, strings.Join(j.Log, "\n"))
		}
	})
	if l := c.offered(); l == nil || !l.DataAt.Equal(c.at) {
		t.Fatalf("offered again: %+v", l)
	}
	order()
	c.with(func(m *Manager) {
		c.rcv.LastSeen = time.Now().Add(-adaptSilent - time.Minute)
		m.fromCopyLook(j)
		if j.State != "failed" || !strings.Contains(j.Detail, "the new VM stopped reporting while the copied system was prepared") {
			t.Fatalf("silent: %s, %s", j.State, j.Detail)
		}
	})
}

// Between two such starts another address is chosen. The first one is in the copied system by
// then, and no copy comes that would bring the source's back: it is what makes room.
func TestAnotherAddressAtTheNextStartFromTheLastCopy(t *testing.T) {
	c := newGoneCase(t, "vmware", "shutdown")
	j := c.j
	c.with(func(m *Manager) {
		c.src.Machine.OS = "Debian GNU/Linux 12"
		c.src.Machine.NICs = []inventory.NIC{{Name: "eth0", MAC: srcMAC, Addrs: []string{"192.0.2.10/24", "192.0.2.11/24"}, Gateway: "192.0.2.1"}}
		c.rcv.Knows = []string{KnowsNewAddress}
	})
	// start: what the adaptation is told for the address that is chosen now, "" for the source's own.
	start := func(address, want string) {
		t.Helper()
		var gw string
		if address != "" {
			gw = "198.51.100.1"
		}
		if _, err := c.m.SetAddresses("erp", []CardChoice{{Card: 1, CardAddress: CardAddress{Address: address, Gateway: gw}}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := c.m.Action("erp", "start-from-copy", "yes"); err != nil {
			t.Fatal(err)
		}
		for _, run := range []string{"run-2", "run-3"} { // and again after a restart of the new VM
			c.with(func(m *Manager) {
				if l := c.asked(); len(l) != 1 || l[0].Options["card_addrs"] != want {
					t.Fatalf("%s: got  %s\nwant %s", address, l[0].Options["card_addrs"], want)
				}
				c.rcv.queue = nil
				if run == "run-2" {
					c.says(transfer.Status{Run: j.FromCopy.Asked.Run + "+", Phase: "idle", Updated: time.Now()})
				}
			})
		}
		c.with(func(m *Manager) {
			j.FromCopy.Asked.At = time.Now().Add(-adaptBegins - time.Second)
			m.fromCopyLook(j)
			if j.State != "failed" {
				t.Fatalf("%s, %s", j.State, j.Detail)
			}
		})
	}
	start("198.51.100.20/24", `[{"ip":"198.51.100.20","cidr":"198.51.100.0/24","gw":"198.51.100.1","set":true,"was":"192.0.2.10 192.0.2.11"}]`)
	start("198.51.100.30/24", `[{"ip":"198.51.100.30","cidr":"198.51.100.0/24","gw":"198.51.100.1","set":true,"was":"198.51.100.20 192.0.2.10 192.0.2.11"}]`)
	start("", `[{"ip":"192.0.2.10","cidr":"192.0.2.0/24","gw":"192.0.2.1","set":true,"was":"198.51.100.30 198.51.100.20 192.0.2.10 192.0.2.11"}]`)
	c.with(func(m *Manager) {
		c.src.Machine.OS = "Microsoft Windows Server 2022"
		if l := m.addrsNow(j); len(l) != 0 {
			t.Fatalf("a Windows sets its address at its first start: %+v", l[0])
		}
	})
}

// The address that was chosen is another machine's: the start is held. With another one it is
// ordered again as it is. Before, that was refused until the held cutover had been given up,
// though its own words said "give this machine another address and cut over again", and the
// new VM would have come up with the first one had somebody pressed Start (lab, 2026-12-27).
func TestAnotherAddressWhileTheStartFromTheLastCopyIsHeld(t *testing.T) {
	c := newGoneCase(t, "vmware", "shutdown")
	j := c.j
	c.with(func(m *Manager) {
		c.src.Machine.OS = "Debian GNU/Linux 12"
		c.src.Machine.NICs = []inventory.NIC{{Name: "eth0", MAC: srcMAC, Addrs: []string{"192.0.2.10/24"}, Gateway: "192.0.2.1"}}
		c.rcv.Knows = []string{KnowsNewAddress}
	})
	choose := func(address string) {
		t.Helper()
		if _, err := c.m.SetAddresses("erp", []CardChoice{{Card: 1, CardAddress: CardAddress{Address: address, Gateway: "198.51.100.1"}}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	choose("198.51.100.20/24")
	if err := c.m.Action("erp", "start-from-copy", "yes"); err != nil {
		t.Fatal(err)
	}
	c.adapted(true, addrLog("answered 198.51.100.20#0="+otherMAC+"@eth0")+goneAdapted+"\n[finalize] RESULT new-addrs=192.0.2.10=198.51.100.20\n[finalize] RESULT addrs=198.51.100.20\n")
	c.with(func(*Manager) {
		if j.State != "failed" || j.SourceHold == nil || j.SourceHold.Why != "address" || !strings.Contains(j.Detail, "or give this machine another address and start it from its last copy again") {
			t.Fatalf("%s, %+v, %s", j.State, j.SourceHold, j.Detail)
		}
	})
	if c.offered() == nil {
		t.Fatal("the start from the last copy is not offered while it is held")
	}
	choose("198.51.100.30/24")
	for _, arg := range []string{"look", ""} {
		if err := c.m.Action("erp", "boot", arg); err == nil || !strings.Contains(err.Error(), "Start it from its last copy again: that sets them") {
			t.Errorf("start %q: %v", arg, err)
		}
	}
	if err := c.m.Action("erp", "start-from-copy", "yes"); err != nil {
		t.Fatal(err)
	}
	c.with(func(*Manager) {
		l := c.asked()
		if j.State != "cutover" || j.SourceHold != nil || len(l) != 1 || !strings.Contains(l[0].Options["card_addrs"], `"ip":"198.51.100.30"`) {
			t.Fatalf("%s, %+v, %+v", j.State, j.SourceHold, l)
		}
	})
}

// The start stops because something answers at the old address, and somebody presses Cut
// over, which is refused: the old machine is gone. It stays a start from the last copy: the
// next Start is not held for a word on the old machine, and the record says what the new VM
// holds.
func TestStartFromTheLastCopyAfterARefusedCutover(t *testing.T) {
	c := newGoneCase(t, "windows", "shutdown")
	j := c.j
	c.with(func(m *Manager) {
		c.src.IPs = []string{"192.0.2.77"}
		c.src.Machine.NICs = []inventory.NIC{{Name: "Ethernet", Addrs: []string{"192.0.2.77/24"}}}
		answerDial = func(a string, port int, _ time.Duration) error {
			if a == "192.0.2.77" && port != offLookNobody {
				return nil
			}
			return errors.New("no route")
		}
	})
	if err := c.m.Action("erp", "start-from-copy", "yes"); err != nil {
		t.Fatal(err)
	}
	c.wait("the look at its address", func() bool { return j.AnswerBefore != nil })
	c.adapted(true, goneAdapted)
	c.with(func(m *Manager) {
		if j.State != "failed" || j.FromCopy == nil {
			t.Fatalf("the case: %s, %s, %+v", j.State, j.Detail, j.FromCopy)
		}
	})
	if err := c.m.Action("erp", "cutover", ""); err == nil {
		t.Fatal("the case: a cutover without its source")
	}
	if err := c.m.Action("erp", "boot", ""); err != nil {
		t.Fatal(err)
	}
	c.wait("the start", func() bool { return j.State != "failed" })
	c.with(func(m *Manager) {
		if j.State != "done" || !j.sourceGone() || j.SourceHold != nil {
			t.Errorf("%s, %s: from the copy %+v, held %+v", j.State, j.Detail, j.FromCopy, j.SourceHold)
		}
	})
}

// The old machine is on again before the new VM is started: it is not started beside it.
// On again afterwards: the check says it, and says when it is over.
func TestTheOldMachineComesBack(t *testing.T) {
	c := newGoneCase(t, "vmware", "shutdown")
	j := c.j
	if err := c.m.Action("erp", "start-from-copy", "yes"); err != nil {
		t.Fatal(err)
	}
	c.with(func(m *Manager) {
		c.src.LastSeen = time.Now()
		m.goneSourceSeen(c.src)
	})
	c.adapted(true, goneAdapted)
	c.with(func(m *Manager) {
		if j.State != "failed" || !strings.Contains(j.Detail, "the new VM was not started: the source reports again since ") || !strings.Contains(j.Detail, "Cut over: the final copy brings over what is new on the source") || len(c.drv.did("start")) != 0 {
			t.Fatalf("%s: %s, started %v", j.State, j.Detail, c.drv.did("start"))
		}
		if j.sourceGone() {
			t.Fatal("still taken as gone")
		}
	})
	// It dies again, and the new VM is started from the same copy.
	c.with(func(m *Manager) { c.src.LastSeen = time.Now().Add(-time.Hour) })
	if l := c.offered(); l == nil || !l.DataAt.Equal(c.at) {
		t.Fatalf("offered again: %+v", l)
	}
	if err := c.m.Action("erp", "start-from-copy", "yes"); err != nil {
		t.Fatal(err)
	}
	c.with(func(m *Manager) {
		// Its program is the one that finished an adaptation before.
		c.rcv.queue = nil
		c.says(transfer.Status{Run: "run-1", Phase: "finalized", Finalized: true, Log: goneAdapted, Updated: time.Now().Add(time.Second), Machine: c.src.Machine})
	})
	c.wait("the new VM is started", func() bool { return j.State == "done" })
	c.with(func(m *Manager) {
		c.src.LastSeen = time.Now()
		m.goneSourceSeen(c.src)
		rowIs(t, j, rowSource, rowLook, "the old VM can be read again through its platform since "+clockDay(time.Now())[:10])
		rowIs(t, j, rowSource, rowLook, "Take it off the network")
		// The new VM may have been given another address: what is said of the two holds then too.
		rowIs(t, j, rowSource, rowLook, "It is the same machine as the new VM")
		if n := logCount(j, "the new VM's name"); n != 0 || strings.Contains(reportWords["en"]["do.source.gone"], "IP address") {
			t.Errorf("the old machine is said to have the new VM's addresses, %d times in the record", n)
		}
		if j.Check.State != checkLook {
			t.Fatalf("%+v", j.Check)
		}
		if res, why := reportVerdict(m.reportData("erp")[0]); res != resLook || !strings.Contains(why, "Take the old machine off the network") || !strings.Contains(why, "The two are the same machine") {
			t.Fatalf("the verdict: %s, %s", res, why)
		}
		c.src.LastSeen = time.Now().Add(-goneAfter - time.Minute)
		m.goneTick()
		rowIs(t, j, rowSource, rowUnknown, "and is off or silent now")
		if j.Check.State == checkLook || j.FromCopy.Back != nil {
			t.Fatalf("over: %+v", j.Check)
		}
	})
}

// Something answers at the old machine's address: it may still be at work, with only its
// hcimig gone. The new VM is started on a person's word.
func TestTheOldMachineStillAnswers(t *testing.T) {
	c := newGoneCase(t, "windows", "shutdown")
	j := c.j
	c.with(func(m *Manager) {
		c.src.IPs = []string{"192.0.2.77"}
		c.src.Machine.NICs = []inventory.NIC{{Name: "Ethernet", Addrs: []string{"192.0.2.77/24"}}}
		answerDial = func(a string, port int, _ time.Duration) error {
			if a == "192.0.2.77" && port != offLookNobody {
				return nil
			}
			return errors.New("no route")
		}
	})
	if err := c.m.Action("erp", "start-from-copy", "yes"); err != nil {
		t.Fatal(err)
	}
	c.wait("the look at its address", func() bool { return j.AnswerBefore != nil })
	c.adapted(true, goneAdapted)
	c.with(func(m *Manager) {
		if j.State != "failed" || j.FailedStep != "address.look" || !strings.Contains(j.Detail, "the new VM is ready but was not started: 192.0.2.77 accepted connections on ports ") || !strings.Contains(j.Detail, "That is the source's address, so the old machine may still be at work") || len(c.drv.did("switch")) != 0 {
			t.Fatalf("%s at %s: %s", j.State, j.FailedStep, j.Detail)
		}
	})
	if err := c.m.Action("erp", "boot", ""); err != nil {
		t.Fatal(err)
	}
	c.wait("the new VM is started", func() bool { return j.State == "done" })
	c.with(func(m *Manager) {
		if len(c.drv.did("start")) != 1 || len(c.src.queue) != 0 {
			t.Fatalf("started %v, the source's orders %+v", c.drv.did("start"), c.src.queue)
		}
	})
}

// The copied system could not be prepared, and a person starts the new VM all the same: what
// answers at the old machine's address is said then, and as it is then.
func TestTheOldMachineStillAnswersAndNothingCouldBePrepared(t *testing.T) {
	for _, now := range []bool{true, false} {
		c := newGoneCase(t, "windows", "shutdown")
		j, there := c.j, !now // the other way round while the start from the last copy begins
		c.with(func(m *Manager) {
			c.src.IPs = []string{"192.0.2.77"}
			c.src.Machine.NICs = []inventory.NIC{{Name: "Ethernet", Addrs: []string{"192.0.2.77/24"}}}
			answerDial = func(a string, port int, _ time.Duration) error {
				c.m.mu.Lock()
				defer c.m.mu.Unlock()
				if there && a == "192.0.2.77" && port != offLookNobody {
					return nil
				}
				return errors.New("no route")
			}
		})
		if err := c.m.Action("erp", "start-from-copy", "yes"); err != nil {
			t.Fatal(err)
		}
		c.wait("the look at its address", func() bool { return j.AnswerBefore != nil })
		c.adapted(false, "[finalize] FAILED: the registry of the copied system could not be opened")
		c.with(func(m *Manager) {
			if j.State != "failed" || j.FailedStep != "finalize" || !strings.Contains(j.Detail, "or start the new VM from its own disk as it is") {
				t.Fatalf("%s at %s: %s", j.State, j.FailedStep, j.Detail)
			}
			there = now
		})
		if now {
			err := c.m.Action("erp", "boot", "")
			c.with(func(m *Manager) {
				if err == nil || err.Error() != j.Detail || j.State != "failed" || j.FailedStep != "address.look" || len(c.drv.did("switch"))+len(c.drv.did("start")) != 0 ||
					!strings.HasPrefix(j.Detail, "the new VM was not started, because something answers at its address: 192.0.2.77 accepted connections on ports ") || !strings.HasSuffix(j.Detail, "Take it off the network, then start the new VM") {
					t.Fatalf("%v; %s at %s: %s; started %v", err, j.State, j.FailedStep, j.Detail, c.drv.did("start"))
				}
			})
		}
		if err := c.m.Action("erp", "boot", ""); err != nil {
			t.Fatalf("something answers: %v: %v", now, err)
		}
		c.with(func(m *Manager) {
			if j.State != "done" || len(c.drv.did("start")) != 1 || len(c.src.queue) != 0 || j.AnswerBefore != nil {
				t.Fatalf("%s; started %v, the source's orders %+v, compared with %+v", j.State, c.drv.did("start"), c.src.queue, j.AnswerBefore)
			}
		})
	}
}

// The manager is started again while the new VM prepares the copied system: its answer is
// waited for, as before.
func TestStartFromTheLastCopyAcrossARestart(t *testing.T) {
	c := newGoneCase(t, "vmware", "shutdown")
	if err := c.m.Action("erp", "start-from-copy", "yes"); err != nil {
		t.Fatal(err)
	}
	c.m.Close()
	c.srv.Close()
	m, _ := collectorManager(t, c.dir)
	c.m = m
	c.with(func(m *Manager) {
		c.j, c.src, c.rcv = m.Jobs["erp"], m.Nodes["s-erp"], m.Nodes["r-erp"]
		if c.j.State != "cutover" || c.j.Detail != fromCopyRunning || !c.j.fromCopyRuns() || c.j.FromCopy.Asked.Run != "run-1" {
			t.Fatalf("%s, %s, %+v", c.j.State, c.j.Detail, c.j.FromCopy)
		}
		c.says(transfer.Status{Run: "run-1", Phase: "finalized", Finalized: true, Log: goneAdapted, Updated: time.Now(), Machine: c.src.Machine})
	})
	c.wait("the new VM is started", func() bool { return c.j.State == "done" })
}

// A new VM is one of many: the list action, and what the new VM's disks are known by when
// its program was started anew and remembers no machine.
func TestStartManyFromTheirLastCopies(t *testing.T) {
	c := newGoneCase(t, "vmware", "shutdown")
	c.with(func(m *Manager) {
		c.j.SrcDisks = []transfer.DiskRef{{Name: "sda", Size: 40 << 30}, {Name: "sdb", Size: 7 << 30}}
		c.older = true // a boot image from before this order
		c.says(transfer.Status{Run: "run-3", Phase: "failed", LastError: "connection lost", Updated: time.Now().Add(-time.Hour)})
	})
	code, out := c.post("/api/machines/act", `{"action":"start-from-copy","arg":"yes","ids":["erp"]}`)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	c.with(func(m *Manager) {
		l := c.asked()
		if len(l) != 1 || len(l[0].Machine.Disks) != 2 || l[0].Machine.Disks[1].Size != 7<<30 {
			t.Fatalf("%v: %+v (%s)", out, l, c.j.Detail)
		}
		// It says nothing new yet: that is not its answer. A later word is.
		c.says(transfer.Status{Run: "run-3", Phase: "failed", LastError: "connection lost", Updated: c.j.FromCopy.Asked.Was})
		if c.j.State != "cutover" || c.j.FromCopy.goes {
			t.Fatalf("%s, %s", c.j.State, c.j.Detail)
		}
	})
	c.adapted(true, goneAdapted)
	c.with(func(m *Manager) {
		if c.j.State != "done" {
			t.Fatalf("%s: %s", c.j.State, c.j.Detail)
		}
	})
}

// The report's list of a wave counts such a source, and its CSV names the time of the copy.
func TestReportListOfAStartFromTheLastCopy(t *testing.T) {
	c := newGoneCase(t, "vmware", "shutdown")
	if err := c.m.Action("erp", "start-from-copy", "yes"); err != nil {
		t.Fatal(err)
	}
	c.adapted(true, goneAdapted)
	if l := csvOfReport(t, c.m, "job=erp"); len(l) != 1 || l[0]["from_copy_of"] != c.at.Format(time.RFC3339) {
		t.Fatalf("CSV: %q", l)
	}
	h := reportPageOf(t, c.m, "tz=0")
	if !strings.Contains(h, " · 1 not reporting any more") {
		t.Error("the summary does not count it")
	}
}
