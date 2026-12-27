package manager

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// dialsLike replaces the connects of a look for one test.
func dialsLike(t *testing.T, f func(addr string, port int) error) {
	t.Helper()
	threads := []string{"answerLook", "lookedFirst", "lookBoth", "askUDP"}
	quiet(threads...)
	dial, holds, most, silent := answerDial, lookHolds, lookFirstMost, answerSilent
	answerDial = func(addr string, port int, _ time.Duration) error { return f(addr, port) }
	lookHolds = true
	t.Cleanup(func() {
		quiet(threads...)
		answerDial, lookHolds, lookFirstMost, answerSilent = dial, holds, most, silent
	})
}

var errSilent = errors.New("i/o timeout")

// at gives the source these addresses.
func (a *again) at(addrs ...string) {
	a.with(func(*Manager) {
		a.src.Machine.NICs = nil
		for _, x := range addrs {
			a.src.Machine.NICs = append(a.src.Machine.NICs, inventory.NIC{Addrs: []string{x + "/24"}})
		}
	})
}

// The lab, 2026-12-27: a Windows server with two addresses, whose first one the manager does not
// reach. The order for the final copy closed its network within a second, the ports of the
// second address were asked 11 seconds later, and those that stay open in a closed network were
// called "every port on which the source accepted".
func TestTheSourceIsLookedAtBeforeItsNetworkIsClosed(t *testing.T) {
	const far, near = "192.0.2.50", "198.51.100.60"
	for _, platform := range []string{"agent", "vmware"} {
		a := newAgain(t, "vmware")
		var mu sync.Mutex
		closed := false
		dialsLike(t, func(addr string, port int) error {
			if addr == far {
				time.Sleep(60 * time.Millisecond)
				return errSilent
			}
			time.Sleep(2 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case port == 3389 || port == 5985, !closed && (port == 445 || port == 1433):
				return nil
			case closed:
				return errSilent
			}
			return fmt.Errorf("dial: %w", syscall.ECONNREFUSED)
		})
		a.at(far, near)
		a.with(func(*Manager) {
			answerSilent = 15 * time.Millisecond
			a.src.Machine.OS = "Windows Server 2025"
			if platform == "agent" {
				a.src.Machine.Platform, a.src.AgentFiles = "windows", &inventory.AgentFiles{}
				a.src.Knows, a.j.Params = append(a.src.Knows, KnowsNetShut), map[string]string{"net_shut": "on"}
			}
			a.src.Machine.Listens = []inventory.Listen{{Port: 445, By: "System"}, {Port: 1433, By: "sqlservr"}, {Port: 5985}}
			a.src.Remote = near + ":50123"
		})
		a.do("cutover", "")
		q, err := a.m.poll("s-db", "ss-db", nil, 5*time.Second)
		if err != nil || len(q) == 0 || !q[len(q)-1].Final || !q[len(q)-1].ShutNet && !q[len(q)-1].ShutdownFirst {
			t.Fatalf("%q: the source gets %+v (%v)", platform, q, err)
		}
		mu.Lock()
		closed = true
		mu.Unlock()
		a.with(func(*Manager) {
			if b := a.j.AnswerBefore; b == nil || b.Addr != near || portList(b.Open) != "3389 445 (System) 5985 1433 (sqlservr)" {
				t.Errorf("%q: known when the order went out: %+v", platform, b)
			}
			if a.src.notFetched("db", a.j.PassNo) {
				t.Errorf("%q: the order still waits", platform)
			}
		})
	}
}

// No place among the looks gets free: the cutover goes on without one.
func TestTheOrderDoesNotWaitForALookThatDoesNotCome(t *testing.T) {
	a := newAgain(t, "vmware")
	a.at("192.0.2.50")
	dialsLike(t, func(string, int) error { return nil })
	lookFirstMost = 80 * time.Millisecond
	for i := 0; i < cap(beforeSem); i++ {
		beforeSem <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < cap(beforeSem); i++ {
			<-beforeSem
		}
	})
	a.do("cutover", "")
	if q, _ := a.m.poll("s-db", "ss-db", nil, 10*time.Millisecond); len(q) > 0 {
		t.Fatalf("the order went out before the look: %+v", q)
	}
	began := time.Now()
	q, err := a.m.poll("s-db", "ss-db", nil, 5*time.Second)
	if err != nil || len(q) != 1 || !q[0].Final || time.Since(began) > 2*time.Second {
		t.Fatalf("after %s: %+v (%v)", time.Since(began), q, err)
	}
	a.with(func(*Manager) {
		if a.j.AnswerBefore != nil {
			t.Errorf("a look that was not made: %+v", a.j.AnswerBefore)
		}
	})
}

// A cutover that is stopped while its order waits never reaches the source.
func TestACutoverStoppedBeforeItsOrderWentOut(t *testing.T) {
	a := newAgain(t, "vmware")
	a.at("192.0.2.50")
	hold := make(chan struct{})
	dialsLike(t, func(string, int) error { <-hold; return nil })
	a.do("cutover", "")
	a.with(func(*Manager) {
		if a.j.lookFirst.over || !a.src.notFetched("db", a.j.PassNo) {
			t.Error("the order does not wait for the look")
		}
	})
	a.do("stop", "")
	close(hold)
	quiet("lookBoth")
	a.with(func(m *Manager) { m.mu.Unlock(); time.Sleep(20 * time.Millisecond); m.mu.Lock() })
	q, err := a.m.poll("s-db", "ss-db", nil, 30*time.Millisecond)
	for _, c := range q {
		if c.Cmd == "sync" || strings.HasPrefix(c.Cmd, "shutdown") {
			t.Errorf("the source gets %+v (%v)", c, err)
		}
	}
}

// What a cutover that was refused had begun to look at says nothing of the machine later.
func TestTheLookOfARefusedCutoverIsNotKept(t *testing.T) {
	a := newAgain(t, "vmware")
	a.at("192.0.2.50")
	hold := make(chan struct{})
	dialsLike(t, func(string, int) error { <-hold; return nil })
	a.with(func(m *Manager) {
		back := a.j.asItWas()
		m.answerBeforeStart(a.j)
		back()
	})
	close(hold)
	quiet("lookBoth", "lookedFirst", "lookedBefore")
	a.with(func(*Manager) {
		if a.j.AnswerBefore != nil {
			t.Errorf("kept: %+v", a.j.AnswerBefore)
		}
	})
}

// Only the machine that is looked at waits, with all that is ordered for it, and only from what
// ends its service on. The others behind the same reader do not.
func TestOneLookHoldsUpNoOtherMachine(t *testing.T) {
	a := newAgain(t, "vmware")
	dialsLike(t, func(string, int) error { return nil })
	names := func(q []Command) (s string) {
		for _, c := range q {
			s += c.Job + ":" + c.Cmd + " "
		}
		return strings.TrimSpace(s)
	}
	for _, x := range []struct {
		order Command
		waits bool
	}{
		{Command{Cmd: "sync", Final: true}, false},
		{Command{Cmd: "sync", ShutNet: true}, false},
		{Command{Cmd: "sync", Final: true, ShutNet: true}, true},
		{Command{Cmd: "sync", Final: true, ShutdownFirst: true}, true},
		{Command{Cmd: "sync", Final: true, DisconnectFirst: true}, true},
		{Command{Cmd: "sync", Final: true, StopServices: []string{"MSSQLSERVER"}}, true},
		{Command{Cmd: "shutdown-source"}, true},
		{Command{Cmd: "disconnect-source"}, true},
		{Command{Cmd: "look-source"}, false},
	} {
		first := &lookFirst{}
		var now, waits string
		a.with(func(m *Manager) {
			n := &Node{ID: "c", Kind: "agent", wake: make(chan struct{}, 1)}
			m.Nodes["c"] = n
			// The orders of other jobs of this reader stand there as well.
			m.Jobs["a"] = &Job{ID: "a", Name: "a", State: "cutover", SourceNode: "c", PassNo: 3, lookFirst: first}
			m.Jobs["b"] = &Job{ID: "b", Name: "b", State: "cutover", SourceNode: "c", PassNo: 3}
			for _, c := range []Command{x.order, {Cmd: "x"}, {Cmd: "x"}} {
				if c.Job = "a"; c.Cmd == "x" {
					c.Cmd = "look-disks"
				}
				c.Pass = 3
				m.enqueue(n, c)
				c.Job = "b"
				m.enqueue(n, c)
			}
			all := len(n.queue)
			now, waits = names(m.takeOrders(n, m.orderNo)), names(n.queue)
			if got := len(strings.Fields(now)) + len(n.queue); got > all || strings.Contains(waits, "b:") || (waits != "") != x.waits || x.waits && strings.Contains(now, "a:") {
				t.Errorf("%+v: goes out: %q, waits: %q", x.order, now, waits)
			}
			for len(n.wake) > 0 {
				<-n.wake
			}
		})
		a.m.lookedFirst("a", first)
		a.with(func(m *Manager) {
			n := m.Nodes["c"]
			if len(n.wake) != 1 {
				t.Errorf("%+v: the poll that waits is not told", x.order)
			}
			if got := names(m.takeOrders(n, m.orderNo)); got != waits || len(n.queue) > 0 {
				t.Errorf("%+v: goes out then: %q, of %q; waits: %q", x.order, got, waits, names(n.queue))
			}
			delete(m.Jobs, "a")
			delete(m.Jobs, "b")
			delete(m.Nodes, "c")
		})
	}
}

// Ports behind a firewall say nothing for seconds each. They are not waited for one by one.
func TestSilentPortsHoldUpNoOther(t *testing.T) {
	dialsLike(t, func(_ string, port int) error {
		if port%8 == 0 {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
		return errSilent
	})
	answerSilent = 5 * time.Millisecond
	var ports []AnswerPort
	for p := 1; p <= answerPortsMost; p++ {
		ports = append(ports, AnswerPort{Port: p})
	}
	began := time.Now()
	res := answerLook("192.0.2.50", ports, true)
	if took := time.Since(began); portList(res.Open) != "8 16 24" || took > 600*time.Millisecond {
		t.Errorf("%s for %q", took, portList(res.Open))
	}
}

// The source is off the network since a try before. What was seen then stays what the new VM is
// compared with, however long ago that was.
func TestALookIsNotMadeAgainAtASourceThatIsOffTheNetwork(t *testing.T) {
	a := newAgain(t, "vmware")
	a.at("192.0.2.50")
	dialsLike(t, func(string, int) error { return errSilent })
	a.with(func(m *Manager) {
		src := a.src
		addr := mainAddr(nodeIPs(src))
		seen := &AnswerLook{Addr: addr, Port: 1433, How: "accepted", At: time.Now().Add(-40 * time.Minute), Open: []AnswerPort{{Port: 1433}}}
		for _, off := range []bool{true, false} {
			a.j.AnswerBefore, a.j.SrcNetOffFirst = seen, off
			m.answerBeforeStart(a.j)
			if kept := a.j.AnswerBefore == seen; kept != off {
				t.Errorf("off the network %v: kept %v (address %q)", off, kept, addr)
			}
		}
	})
}

// An agent is told to go off with "uninstall". Its final copy need not have waited for the look (no
// network is shut for it, no service stopped), and can be over sooner than a look that waits for its
// place among many, or for slow web sites: what did not answer by then was missing after it.
func TestAnAgentGoesOffAfterTheLook(t *testing.T) {
	for _, after := range []string{"shutdown", "disconnect"} {
		a := newAgain(t, "vmware")
		AgentWordWait = 20 * time.Second // newAgain puts it back
		a.at("192.0.2.50")
		hold := make(chan struct{})
		dialsLike(t, func(string, int) error { <-hold; return nil })
		a.with(func(*Manager) {
			a.src.Machine.Platform, a.src.AgentFiles, a.src.VMRef = "linux", &inventory.AgentFiles{}, ""
			a.src.Machine.Listens = []inventory.Listen{{Port: 443, By: "nginx"}, {Port: 5432, By: "postgres"}}
			a.j.SourceAfter = after
		})
		a.do("cutover", "")
		q, err := a.m.poll("s-db", "ss-db", nil, 2*time.Second)
		if err != nil || len(q) == 0 || !q[len(q)-1].Final {
			t.Fatalf("%s: the source gets %+v (%v)", after, q, err)
		}
		off := func(d time.Duration) *Command { // the agent polls while the cutover waits for its word
			for end := time.Now().Add(d); time.Now().Before(end); {
				q, _ := a.m.poll("s-db", "ss-db", nil, 50*time.Millisecond)
				for i := range q {
					if q[i].Job == "db" && q[i].Cmd == "uninstall" {
						return &q[i]
					}
				}
			}
			return nil
		}
		over := make(chan struct{})
		go func() { a.says(Report{Done: true, Result: goodFinal()}); close(over) }() // it waits for the source's word
		if c := off(500 * time.Millisecond); c != nil {
			t.Errorf("%s: told to go off while it is looked at: %+v", after, c)
		}
		close(hold)
		c := off(5 * time.Second)
		a.with(func(m *Manager) {
			m.sourceOffEvent(a.j, &trace.Event{T: time.Now(), Step: "power.source-off", Role: "source", Ph: trace.PhOK, Pass: a.j.PassNo, F: trace.F{"mode": after, "delay_s": 0}})
		})
		<-over
		if c == nil || !c.Shutdown && !c.Disconnect {
			a.with(func(*Manager) { t.Errorf("%s: not told after the look: %s %q", after, a.j.State, a.j.Detail) })
		}
	}
}
