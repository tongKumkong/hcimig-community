package manager

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// againWorld: the source "app9", enrolled with one install command and with a
// migration set up for it; its machine is installed again with another.
type againWorld struct {
	*testing.T
	m                  *Manager
	url, first, second string // first: of the command that installed it
	n                  *Node
	j                  *Job
}

const (
	againID  = "dmi=4c4c4544-0042-4a10-8053-b7c04f4d3732;guid=6f1e8b2a-1b2c-4d3e-9f40-112233445566"
	againMAC = "00:50:56:00:09:09"
	againIP  = "192.0.2.90"
)

func newAgainWorld(t *testing.T) *againWorld {
	t.Helper()
	was := earlierAnswers
	earlierAnswers = 200 * time.Millisecond
	t.Cleanup(func() { earlierAnswers = was })
	m, srv := testManager(t)
	w := &againWorld{T: t, m: m, url: srv.URL}
	w.second, w.first = w.command(""), w.command("")
	n, err := w.enrol(w.first, "app9", againIP, againID, againMAC)
	if err != nil {
		t.Fatal(err)
	}
	w.n, w.j = n, &Job{ID: "now", Name: "app9", State: "synced", SourceNode: n.ID, PassNo: 1}
	m.locked(func() {
		n.JobID, n.AgentFiles = "now", &inventory.AgentFiles{OS: "windows", Program: `C:\Program Files\hcimig\hcimig.exe`}
		m.Jobs["now"] = w.j
		m.track(w.j)
	})
	return w
}

// command: the code of an install command that is shown nowhere else.
func (w *againWorld) command(account string) string {
	w.Helper()
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	code, c, err := w.m.makeCodeLocked("agent", "test", 24, 100000, false)
	if err != nil {
		w.Fatal(err)
	}
	c.Account = account
	return code
}

func againReq(name, id string, macs ...string) *RegisterReq {
	mc := &inventory.Machine{Hostname: name, Platform: "windows", MachineID: id}
	for _, a := range macs {
		mc.NICs = append(mc.NICs, inventory.NIC{Name: "Ethernet0", MAC: a})
	}
	return &RegisterReq{Kind: "agent", Name: name, Version: "test", Machine: mc, MACs: macs}
}

func (w *againWorld) enrol(code, name, from, id string, macs ...string) (*Node, error) {
	return w.m.registerWith(againReq(name, id, macs...), from, code, false)
}

// same: the machine has its entry and its migration, and is told nothing of
// before.
func (w *againWorld) same(n *Node, err error) {
	w.Helper()
	if err != nil {
		w.Fatal(err)
	}
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	if n != w.n || w.j.SourceNode != n.ID || n.JobID != "now" || !n.online() || n.Removal != nil || n.ordered("uninstall") {
		w.Fatalf("entry %s (before %s), migration of %s, job %q, online %v, removal %+v, orders %+v", n.ID, w.n.ID, w.j.SourceNode, n.JobID, n.online(), n.Removal, n.queue)
	}
	if k := len(w.m.Nodes); k != 1 {
		w.Fatalf("%d entries for one machine", k)
	}
}

// The lab, 2026-12-25 (Windows 11): hcimig removed and installed again at once,
// with a new install command. The one before had reported seconds ago and
// counted as running, so the machine was listed a second time and its
// migration lost its source.
func TestRemovedAndInstalledAgainAtOnce(t *testing.T) {
	for name, bye := range map[string]func(w *againWorld) error{
		"by the manager": func(w *againWorld) error {
			if _, err := w.m.UninstallNode(w.n.ID, false); err != nil {
				return err
			}
			return w.m.report(w.n.ID, w.n.Secret, &Report{Uninstall: &UninstallResult{State: "removed", Program: "after-exit"}})
		},
		"by hand on the machine": func(w *againWorld) (err error) {
			w.m.locked(func() {
				_, err = w.m.installReport(w.n, &InstallReport{Phase: "uninstall", Removed: []string{`C:\ProgramData\hcimig\node.json`}}, time.Now())
			})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newAgainWorld(t)
			// A poll that is still open when the agent ends says nothing of
			// after.
			over := make(chan struct{})
			go func() { w.m.poll(w.n.ID, w.n.Secret, nil, 100*time.Millisecond); close(over) }()
			for open := false; !open; time.Sleep(time.Millisecond) {
				w.m.locked(func() { open = !w.n.askedAt.IsZero() })
			}
			if err := bye(w); err != nil {
				t.Fatal(err)
			}
			<-over
			w.m.locked(func() {
				if w.n.online() {
					t.Error("it said that it was removed and still counts as running")
				}
				if r := w.n.Removal; r == nil || r.State != "removed" {
					t.Errorf("removal %+v", r)
				}
				w.m.nodeTransitions()
			})
			if e := eventMsg(w.m, "node.state"); e != "" {
				t.Errorf("a removal is told as a machine that went away: %q", e)
			}
			w.same(w.enrol(w.second, "app9", againIP, againID, againMAC))
		})
	}
}

// The same on a Hyper-V host: while the host agent of its name counted as
// running, the next one was refused.
func TestHostAgentRemovedAndInstalledAgainAtOnce(t *testing.T) {
	m, _ := testManager(t)
	enrol := func() (*Node, error) {
		m.mu.Lock()
		code, _, err := m.makeCodeLocked("hyperv", "test", 24, 1, false)
		m.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		return m.registerWith(&RegisterReq{Kind: "hyperv-host", Name: "HV-A"}, "192.0.2.20", code, false)
	}
	n, err := enrol()
	if err != nil {
		t.Fatal(err)
	}
	m.locked(func() { _, err = m.installReport(n, &InstallReport{Phase: "uninstall"}, time.Now()) })
	if err != nil {
		t.Fatal(err)
	}
	if n, err = enrol(); err != nil {
		t.Fatal(err)
	}
	m.locked(func() {
		if c := m.Conns[m.hypervConnName("HV-A")]; c == nil || c.Collector.NodeID != n.ID {
			t.Errorf("the host's connection: %+v", c)
		}
	})
}

// Nobody said goodbye (the program was ended and deleted by hand, the network
// was away): the machine waits until the one before counts as stopped, and is
// told so. It is not counted as a guess of its address.
func TestInstalledAgainWaitsForTheOneBefore(t *testing.T) {
	w := newAgainWorld(t)
	w.m.locked(func() { w.n.LastSeen = time.Now().Add(-10 * time.Second) })
	b, _ := json.Marshal(againReq("app9", againID, againMAC))
	for try := 0; try < 7; try++ { // five failures lock an address out
		req, _ := http.NewRequest("POST", w.url+"/api/node/register", bytes.NewReader(b))
		req.Header.Set("X-Hcimig-Enroll", w.second)
		if try > 0 {
			earlierAnswers = time.Millisecond
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out struct{ Error string }
		json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if s, _ := strconv.Atoi(resp.Header.Get("Retry-After")); resp.StatusCode != 429 || s < 70 || s > 82 || !strings.Contains(out.Error, "90 seconds") {
			t.Fatalf("try %d: %d, again in %d s: %q", try, resp.StatusCode, s, out.Error)
		}
	}
	w.m.locked(func() {
		if len(w.m.Nodes) != 1 {
			t.Fatalf("%d entries while it waits", len(w.m.Nodes))
		}
		w.n.LastSeen = time.Now().Add(-91 * time.Second)
	})
	w.same(w.enrol(w.second, "app9", againIP, againID, againMAC))
}

// One PC, many rounds: an older entry of it, under the PC's own name, has a migration
// that nobody finished, and the one it was cut over with, under a name of its own
// (--name), went back. Installed again without a name, the PC is the source it was
// last: the migration that went back has it, not the one of weeks ago.
func TestOfTwoEntriesTheOneItWasLast(t *testing.T) {
	for _, installed := range []string{"with the command of both", "with a new command"} {
		t.Run(installed, func(t *testing.T) {
			w := newAgainWorld(t)
			code := w.first
			if installed == "with a new command" {
				code = w.second
			}
			w.m.locked(func() {
				w.n.Name, w.n.LastSeen = "round-9", time.Now().Add(-10*time.Minute)
				w.j.State, w.j.FailedStep, w.j.Back = "failed", stepGoBack, &WentBack{}
				old := &Node{ID: "old", Kind: "agent", Name: "app9", JoinCode: w.n.JoinCode, JobID: "before", LastSeen: time.Now().Add(-30 * 24 * time.Hour), wake: make(chan struct{}, 1),
					Machine: &inventory.Machine{Hostname: "app9", Platform: "windows", MachineID: againID, NICs: w.n.Machine.NICs}}
				w.m.Nodes["old"], w.m.Jobs["before"] = old, &Job{ID: "before", Name: "app9", State: "synced", SourceNode: "old"}
				c := w.m.Codes[w.n.JoinCode]
				c.Nodes = append(c.Nodes, "old")
			})
			n, err := w.enrol(code, "app9", againIP, againID, againMAC)
			if err != nil || n != w.n || !n.online() {
				t.Fatalf("it is entry %v, not %s: %v", n, w.n.ID, err)
			}
		})
	}
}

// The entry of a migration that went back has left the list, and an older one of the
// same machine is there: the machine takes that entry, and the migration goes on with
// it. Not when the machine is only started again, and not where another machine still
// reports as that migration's source.
func TestAMigrationThatWentBackFindsItsMachineInAnOlderEntry(t *testing.T) {
	for _, c := range []struct {
		what  string
		other bool // the older entry has a migration of its own that is not finished
		want  string
	}{{"nothing waits for the older entry", false, "back"}, {"it has a migration of its own", true, "before"}} {
		t.Run(c.what, func(t *testing.T) {
			w := newAgainWorld(t)
			w.m.locked(func() {
				w.n.LastSeen, w.n.JobID = time.Now().Add(-time.Hour), ""
				delete(w.m.Jobs, "now")
				for id, ago := range map[string]time.Duration{"back": time.Hour, "back-1": 48 * time.Hour, "back-2": 72 * time.Hour} { // several rounds
					w.m.Jobs[id] = &Job{ID: id, Name: "round-9", State: "failed", FailedStep: stepGoBack, Back: &WentBack{At: time.Now().Add(-ago)}, SourceNode: "gone", SrcMachineID: againID}
				}
				if c.other {
					w.m.Jobs["before"], w.n.JobID = &Job{ID: "before", Name: "app9", State: "synced", SourceNode: w.n.ID}, "before"
				}
			})
			for _, code := range []string{w.first, w.second} {
				n, err := w.enrol(code, "app9", againIP, againID, againMAC)
				if err != nil || n != w.n {
					t.Fatalf("entry %v, not %s: %v", n, w.n.ID, err)
				}
				w.m.locked(func() {
					if j := w.m.Jobs["back"]; n.JobID != c.want || (j.SourceNode == n.ID) != (c.want == "back") {
						t.Errorf("it belongs to %q; the migration that went back is read from %s", n.JobID, j.SourceNode)
					}
					n.LastSeen = time.Now().Add(-time.Hour)
				})
			}
		})
	}
}

// Two machines with one identity (a copy that kept the hardware UUID and the
// network card's address): the one that still answers keeps its entry, its
// secret and its migration, and the other is a machine of its own, at once.
func TestACopyOfARunningSourceTakesNoPlace(t *testing.T) {
	for _, from := range []string{againIP, "198.51.100.90"} {
		t.Run(from, func(t *testing.T) { copyBeside(t, from) })
	}
}

func copyBeside(t *testing.T, from string) {
	w := newAgainWorld(t)
	earlierAnswers = 20 * time.Second
	id, secret, stop := w.n.ID, w.n.Secret, w.runs()
	for open := false; !open; time.Sleep(time.Millisecond) {
		w.m.locked(func() { open = !w.n.askedAt.IsZero() })
	}
	began := time.Now()
	n, err := w.enrol(w.second, "app9", from, againID, againMAC)
	if err != nil || n.ID == id {
		t.Fatalf("the copy took the place of the one that runs: %v", err)
	}
	if d := time.Since(began); d > 10*time.Second {
		t.Errorf("the copy waited %s", d)
	}
	w.m.locked(func() {
		if w.j.SourceNode != id || w.n.Secret != secret || n.JobID != "" {
			t.Errorf("the migration of %s, secret kept %v, the copy's job %q", w.j.SourceNode, w.n.Secret == secret, n.JobID)
		}
	})
	if err := stop(); err != nil {
		t.Errorf("the source was turned away: %v", err)
	}
}

// runs: the source's agent asks for work, again and again, until it is stopped.
// stop says why it was turned away.
func (w *againWorld) runs() (stop func() error) {
	id, secret, end, over := w.n.ID, w.n.Secret, make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			if _, err := w.m.poll(id, secret, nil, 30*time.Second); err != nil {
				over <- err
				return
			}
			select {
			case <-end:
				over <- nil
				return
			default:
			}
		}
	}()
	return func() error {
		close(end)
		w.m.locked(func() {
			select {
			case w.n.wake <- struct{}{}:
			default:
			}
		})
		return <-over
	}
}

// A copy of a running source (a clone, a test VM) has the source's id and secret
// on its disks. hcimig is removed from it by hand and installed there again at
// once, with a new command: what the manager hears first is the source's own
// goodbye. The source is asked before its place is taken, here one that asks for
// work only then, and it is not left marked as removed.
func TestGoodbyeFromACopyOfARunningSource(t *testing.T) {
	for what, mac := range map[string]string{"with its network card": againMAC, "with a network card of its own": "00:50:56:00:0a:0a"} {
		t.Run(what, func(t *testing.T) {
			w := newAgainWorld(t)
			earlierAnswers = 20 * time.Second
			id, secret, stop := w.n.ID, w.n.Secret, make(chan func() error, 1)
			var err error
			w.m.locked(func() {
				_, err = w.m.installReport(w.n, &InstallReport{Phase: "uninstall"}, time.Now())
				select {
				case <-w.n.wake:
				default:
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				for asked := false; !asked && !t.Failed(); time.Sleep(time.Millisecond) {
					w.m.locked(func() { asked = len(w.n.wake) > 0 })
				}
				stop <- w.runs()
			}()
			n, err := w.enrol(w.second, "app9", againIP, againID, mac)
			if err != nil || n.ID == id {
				t.Fatalf("the copy took the place of the one that runs: %v", err)
			}
			if err := (<-stop)(); err != nil {
				t.Errorf("the source was turned away: %v", err)
			}
			w.m.locked(func() {
				if w.j.SourceNode != id || w.n.Secret != secret || w.n.Removal != nil || !w.n.online() {
					t.Errorf("the migration of %s, secret kept %v, removal %+v, online %v", w.j.SourceNode, w.n.Secret == secret, w.n.Removal, w.n.online())
				}
				if !strings.Contains(logOf(w.j), "still runs on app9") {
					t.Errorf("the record:\n%s", logOf(w.j))
				}
			})
		})
	}
}

// A source that asks for work after a removal by hand is there, and is listed. One
// that was told to remove itself ends right after its answer and may ask once more:
// that takes nothing back.
func TestAsksForWorkAfterItsRemoval(t *testing.T) {
	for _, hand := range []bool{true, false} {
		w := newAgainWorld(t)
		var err error
		w.m.locked(func() {
			delete(w.m.Jobs, "now")
			if w.n.JobID = ""; hand {
				_, err = w.m.installReport(w.n, &InstallReport{Phase: "uninstall"}, time.Now())
			}
		})
		if !hand {
			if _, err = w.m.UninstallNode(w.n.ID, false); err == nil {
				err = w.m.report(w.n.ID, w.n.Secret, &Report{Uninstall: &UninstallResult{State: "removed"}})
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		listed := func() (yes bool) {
			for _, r := range w.m.buildMachines().rows {
				yes = yes || r.ID == w.n.ID
			}
			return yes
		}
		if listed() {
			t.Errorf("by hand %v: listed after its removal", hand)
		}
		if _, err := w.m.poll(w.n.ID, w.n.Secret, nil, 0); err != nil {
			t.Fatal(err)
		}
		if in := listed(); in != hand || (w.n.Removal == nil) != hand {
			t.Errorf("by hand %v, and it asks for work: listed %v, removal %+v", hand, in, w.n.Removal)
		}
	}
}

// Another machine is another machine at once: nobody is asked, nobody waits.
func TestAnotherMachineIsNotTheOneBefore(t *testing.T) {
	guid := againID[strings.Index(againID, "guid="):]
	for _, c := range []struct {
		name, was, id, mac string
		silent             bool
	}{
		{"one name, another machine", againID, strings.Replace(againID, "4c4c4544", "4c4c4545", 1), "00:50:56:00:0a:0a", false},
		{"a copy with a network card of its own", againID, againID, "00:50:56:00:0a:0a", false},
		// The id Windows made at its setup is in every copy of its disks.
		{"a copy known by Windows' own id alone, the first is off", guid, guid, "00:50:56:00:0a:0a", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newAgainWorld(t)
			w.m.locked(func() {
				w.n.Machine.MachineID = c.was
				if c.silent {
					w.n.LastSeen = time.Now().Add(-time.Hour)
				}
			})
			n, err := w.enrol(w.second, "app9", againIP, c.id, c.mac)
			if err != nil || n == w.n {
				t.Fatalf("it took the other's place: %v", err)
			}
			w.m.locked(func() {
				if len(w.n.wake) != 0 || w.j.SourceNode != w.n.ID {
					t.Errorf("asked %d, the migration of %s", len(w.n.wake), w.j.SourceNode)
				}
			})
		})
	}
}

// Who made the command: an administrator's finds the source of an account and
// leaves it that account's; an account's finds only its own.
func TestInstalledAgainWithAnothersCommand(t *testing.T) {
	for _, c := range []struct {
		owner, maker string
		same         bool
	}{{"ops1", "ops1", true}, {"ops1", "", true}, {"ops1", "ops2", false}, {"", "ops1", false}} {
		w := newAgainWorld(t)
		w.m.locked(func() {
			w.m.Accounts = map[string]*Account{"ops1": {Name: "ops1", Role: RoleOperator}, "ops2": {Name: "ops2", Role: RoleOperator}}
			w.n.Account, w.n.LastSeen = c.owner, time.Now().Add(-time.Hour)
		})
		n, err := w.enrol(w.command(c.maker), "app9", againIP, againID, againMAC)
		if err != nil || (n == w.n) != c.same || w.n.Account != c.owner {
			t.Errorf("the source of %q, installed again with a command of %q: same %v, now of %q: %v", c.owner, c.maker, n == w.n, w.n.Account, err)
		}
	}
}

// An order to remove hcimig that the machine did not take, or whose answer was
// lost, is not for the one installed since; it is for the same one started
// again.
func TestRemovalOrderIsNotForTheNextInstall(t *testing.T) {
	for _, own := range []bool{false, true} {
		w := newAgainWorld(t)
		w.m.locked(func() {
			w.n.LastSeen = time.Now().Add(-time.Hour)
			w.m.startUninstall(w.n, w.j, "", false)
			if w.n.Removal.State != "unreachable" || !w.n.ordered("uninstall") {
				t.Fatalf("removal %+v, orders %+v", w.n.Removal, w.n.queue)
			}
		})
		if !own {
			w.same(w.enrol(w.second, "app9", againIP, againID, againMAC))
			continue
		}
		for i := 0; i < 2; i++ {
			r := againReq("app9", againID, againMAC)
			r.ID, r.Secret = w.n.ID, w.n.Secret
			n, err := w.m.registerWith(r, againIP, "", false)
			if err != nil || n != w.n || !n.ordered("uninstall") {
				t.Fatalf("started again: %v, orders %+v", err, w.n.queue)
			}
		}
	}
}

// A source that stays on the network after the cutover, with hcimig removed
// from it: an answer from its address is still not the new VM's.
func TestRemovedFromASourceThatStays(t *testing.T) {
	c := newAddrCase(t)
	j, src, _ := c.job("stays", "linux", "clear 192.0.2.10#0=-", func(j *Job, _ *Node) { c.m.cutoverBegins(j) })
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	src.AgentFiles, j.KeepAgent = &inventory.AgentFiles{Program: "/usr/local/sbin/hcimig"}, false
	src.LastSeen = time.Now()
	_, before, _ := c.m.answerTargetFrom(j)
	src.Removal = &Removal{State: "removing", Job: j.ID, At: time.Now()}
	c.m.uninstalled(src, &UninstallResult{State: "removed"})
	if addr, why, _ := c.m.answerTargetFrom(j); !strings.Contains(before, "left on the network") || why != before {
		t.Fatalf("before the removal %q, after it: look at %q, %q", before, addr, why)
	}
}

// A source installed again that reports from another network claims no new VM: that
// migration is not paused, and nobody is asked to have the new VM deleted. The same
// identity and network card are taken back; the card alone waits for a person, and the
// machine and the record say so, the record once for each address.
func TestSourceInAnotherNetworkClaimsNoNewVM(t *testing.T) {
	for _, id := range []string{againID, "dmi=" + bBoard + ";id=another"} {
		w := newAgainWorld(t)
		w.m.locked(func() {
			w.n.LastSeen, w.j.Receiver, w.j.VM = time.Now().Add(-time.Hour), "vm", &dest.VM{ID: "vm-1", MACs: []string{backMAC}}
		})
		code := w.second
		if id != againID {
			code = w.first // the command that installed it finds it by its name and card
		}
		for _, from := range []string{"198.51.100.90", "198.51.100.90", "203.0.113.91"} {
			n, err := w.enrol(code, "app9", from, id, againMAC)
			if id == againID {
				if err != nil || n != w.n {
					t.Fatalf("the same machine from %s: %v, %v", from, n == w.n, err)
				}
				w.m.locked(func() { w.n.LastSeen = time.Now().Add(-time.Hour) })
				continue
			}
			var ee errEnrol
			if !errors.As(err, &ee) || ee.reason != "source-elsewhere" || !strings.Contains(err.Error(), "another address ("+againIP+")") {
				t.Fatalf("from %s: %v, %v", from, n != nil, err)
			}
		}
		w.m.locked(func() {
			if w.j.Claimed != nil || strings.Contains(logOf(w.j), "Two machines") || len(w.m.Nodes) != 1 {
				t.Errorf("claim %+v, %d entries:\n%s", w.j.Claimed, len(w.m.Nodes), logOf(w.j))
			}
			line := "a person has to say whether it is"
			if id == againID {
				line = "the source reports from another address now"
			}
			if k := strings.Count(logOf(w.j), line); k != 2 {
				t.Errorf("%d lines %q in the record:\n%s", k, line, logOf(w.j))
			}
		})
	}
}
