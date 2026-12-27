package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// ports makes the table of what accepts at the source's address; a negative port refuses.
func atSource(ports ...int) map[string]string {
	tab := map[string]string{}
	for _, p := range ports {
		if p < 0 {
			tab[fmt.Sprintf("%s:%d", srcAt, -p)] = "refused"
		} else {
			tab[fmt.Sprintf("%s:%d", srcAt, p)] = "accepted"
		}
	}
	return tab
}

func open(ports ...int) (l []AnswerPort) {
	for _, p := range ports {
		l = append(l, AnswerPort{Port: p})
	}
	return l
}

// strangerCase: a cutover of a Windows VM read through its platform, whose source
// accepted on before. between: who answers while neither machine is on. The new VM
// runs when it returns, and the look right before its start is over.
func strangerCase(t *testing.T, before, between []int, set func(j *Job, src *Node)) *goneRig {
	t.Helper()
	r := newGoneRig(t, "vmware", func(j *Job, src *Node) {
		src.Machine.OS = "Windows Server 2019"
		j.AnswerBefore = &AnswerLook{Addr: srcAt, How: "none", At: time.Now().UTC()}
		if len(before) > 0 {
			j.AnswerBefore.How, j.AnswerBefore.Port, j.AnswerBefore.Open = "accepted", before[0], open(before...)
		}
		if set != nil {
			set(j, src)
		}
	})
	setDial(t, atSource(between...))
	r.starts(addrLog(""))
	return r
}

// starts ends the cutover with this record of the adaptation: the source's platform
// says that the source is off, and the new VM is started. It returns when the look
// right before the start is over, where one is made.
func (r *goneRig) starts(log string) {
	r.t.Helper()
	r.cutLog(log)
	r.fetches()
	r.says(true, 0)
	r.ended()
	r.wait("the start", func() bool {
		return r.j.State == "done" && r.j.between == nil && (r.j.AnswerBetween != nil || r.j.VMCardsOff != nil)
	})
}

// looks lets the scheduler make the look n (the last one: 0) and waits for it.
func (r *goneRig) looks(n int) {
	r.t.Helper()
	if n == 0 {
		n = len(answerAt)
	}
	r.m.mu.Lock()
	c := r.j.Check
	c.Since = time.Now().Add(-answerAt[n-1] - time.Second)
	c.Looks, r.j.looksFrom, r.j.checkNext = n-1, time.Time{}, time.Time{}
	r.m.checkTick()
	r.m.mu.Unlock()
	r.wait("the look", func() bool { return !r.j.checkLooking && r.j.Check.Looks >= n })
}

func (r *goneRig) check(state, up, answers, says string) {
	r.t.Helper()
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	u, a := r.j.Check.row(rowUp), r.j.Check.row(rowAnswers)
	if r.j.Check.State != state || u.State != up || a.State != answers || !strings.Contains(a.Text, says) {
		r.t.Fatalf("want %s, up %s, answers %s with %q; have %s\nup: %+v\nanswers: %+v\n%s", state, up, answers, says, r.j.Check.State, u, a, strings.Join(r.j.Log, "\n"))
	}
}

// An answer at the machine's address says that the new VM is up only when nobody
// answered there while the new VM was off: a firewall that accepts every connection, a
// machine that has the same address near the manager, a proxy on the web port.
func TestWhoAnswersBeforeTheStartIsNotTheNewVM(t *testing.T) {
	t.Run("nobody", func(t *testing.T) {
		r := strangerCase(t, []int{3389, 1433}, nil, nil)
		r.want("done", "switch; start", "right before the new VM could be on the network, from the manager: nobody answered at "+srcAt)
		setDial(t, atSource(3389, 1433))
		r.looks(1)
		r.check(checkOK, rowChecked, rowChecked, "That is every port on which the source accepted before the cutover")
	})
	t.Run("a firewall that accepts all", func(t *testing.T) {
		r := strangerCase(t, []int{3389, 445}, []int{3389, 445, 135, 5985, 443, 80, offLookNobody}, nil)
		r.want("done", "switch; start", "accepts every connection, also on a port that nothing uses: something on the way does that")
		r.check(checkPending, rowUnknown, rowUnknown, "not looked at: something on the way to "+srcAt+" accepts every connection")
		r.see(func() {
			if r.j.Check.answerOpen() || r.j.Check.Waits != "" {
				t.Fatalf("no look can tell anything: %+v", r.j.Check)
			}
			// What the platform says from inside the VM still counts.
			r.m.checkUp(r.j, "the platform reports its guest tools from inside the VM")
		})
		r.check(checkOK, rowChecked, rowUnknown, "not looked at")
	})
	t.Run("another machine", func(t *testing.T) {
		r := strangerCase(t, []int{3389, 445}, []int{3389, 445}, nil)
		r.want("done", "switch; start", srcAt+" accepted connections on ports 3389 and 445. That was not the new VM, so answers there are not taken for its own")
		r.check(checkPending, rowUnknown, rowUnknown, "not looked at: somebody else answered at "+srcAt+" (ports 3389 and 445) right before the new VM was started")
	})
	t.Run("a proxy on a web port", func(t *testing.T) {
		r := strangerCase(t, []int{443, 3389, 1433}, []int{443}, nil)
		r.want("done", "switch; start", "After the start hcimig looks at what accepted before the cutover and was silent now: ports 3389 and 1433")
		setDial(t, atSource(443))
		r.looks(1)
		r.check(checkPending, rowUnknown, rowUnknown, "no answer yet")
		if dialPorts[443] != 0 {
			t.Fatal("the proxy's port was asked")
		}
		setDial(t, atSource(443, 3389))
		r.looks(2)
		r.check(checkPending, rowChecked, rowUnknown, "Not yet on port 1433")
		setDial(t, atSource(443, 3389, 1433))
		r.looks(3)
		r.check(checkOK, rowChecked, rowChecked, "accepted connections on ports 3389 and 1433")
		r = strangerCase(t, []int{443, 3389}, []int{443}, nil) // and one that never comes
		setDial(t, atSource(443))
		r.looks(0)
		r.check(checkLook, rowUnknown, rowLook, "the new VM does not answer at "+srcAt+", as the source did before the cutover")
	})
	t.Run("a source that names no address", func(t *testing.T) {
		silent := func(j *Job, src *Node) {
			src.Machine.NICs, j.AnswerBefore = nil, nil
		}
		for _, c := range []struct {
			between             []int
			state, up, row, say string
		}{{nil, checkOK, rowChecked, rowChecked, "accepted a connection on port 3389"},
			{[]int{3389}, checkPending, rowUnknown, rowUnknown, "somebody else answered at " + srcAt + " (port 3389)"}} {
			r := newGoneRig(t, "vmware", silent)
			setDial(t, atSource(c.between...))
			r.starts("[finalize] RESULT virtio=yes\n[finalize] RESULT addrs=" + srcAt + "\n")
			if c.between == nil {
				setDial(t, atSource(3389))
				r.looks(1)
			}
			r.check(c.state, c.up, c.row, c.say)
		}
	})
	t.Run("a firewall that refuses for what is off", func(t *testing.T) {
		r := strangerCase(t, []int{3389}, []int{-3389, -445}, nil)
		r.want("done", "switch; start", "That was not the new VM, so a refusal there is not taken for its answer")
		r.looks(1)
		r.check(checkPending, rowUnknown, rowUnknown, "no answer yet: "+srcAt+" did not answer")
		r.looks(0)
		r.check(checkLook, rowUnknown, rowLook, "does not answer at "+srcAt) // and not "it is on the network"
	})
	t.Run("the platform is asked twice to start it", func(t *testing.T) {
		old := startAgain
		startAgain = []time.Duration{time.Millisecond}
		defer func() { startAgain = old }()
		r := strangerCase(t, []int{3389}, nil, nil)
		setDial(t, atSource(3389)) // the first order was carried out: that is the new VM
		if err := r.m.orderStart(r.j); err != nil {
			t.Fatal(err)
		}
		r.wait("no other look", func() bool { return r.j.between == nil })
		r.see(func() {
			if b := r.j.AnswerBetween; b == nil || b.How != "none" {
				t.Fatalf("the new VM was taken for somebody else: %+v", b)
			}
		})
	})
}

// Where no look before the start was possible, the first answer after it is checked
// for something on the way that accepts all.
func TestSomethingOnTheWayAcceptsAll(t *testing.T) {
	r := strangerCase(t, []int{3389}, nil, nil)
	r.see(func() { r.j.AnswerBetween = nil })
	setDial(t, atSource(3389, offLookNobody))
	r.looks(1)
	r.check(checkPending, rowUnknown, rowUnknown, "not looked at: something on the way to "+srcAt+" accepts every connection")

	r = strangerCase(t, []int{3389, 1433}, nil, nil)
	r.see(func() { r.j.AnswerBetween = nil })
	setDial(t, atSource(3389))
	r.looks(1)
	r.check(checkPending, rowChecked, rowUnknown, "Not yet on port 1433")
	if n := dialPorts[offLookNobody]; n != 1 {
		t.Fatalf("knocked %d times at a port that nothing uses, want 1", n)
	}
	r.looks(2)
	if n := dialPorts[offLookNobody]; n != 1 {
		t.Fatalf("knocked %d times, want once", n)
	}
}

// A port that has accepted since the start is not called again while another one is
// missing: a gateway of a control system that talks to one caller at a time ended its
// talk with the control centre every 15 seconds. The last look asks for all.
func TestAPortThatAnsweredIsNotCalledAgain(t *testing.T) {
	r := strangerCase(t, []int{2404, 8080}, nil, nil)
	setDial(t, atSource(2404))
	for n := 1; n < len(answerAt); n++ {
		r.looks(n)
		r.check(checkPending, rowChecked, rowUnknown, "Not yet on port 8080")
	}
	if a, b := dialPorts[2404], dialPorts[8080]; a != 1 || b != len(answerAt)-1 {
		t.Fatalf("port 2404 was called %d times, 8080 %d times", a, b)
	}
	r.looks(0)
	r.check(checkLook, rowChecked, rowLook, "does not accept connections on port 8080")
	if a := dialPorts[2404]; a != 2 {
		t.Fatalf("the last look asks for all: port 2404 was called %d times", a)
	}
	// One that answered and is gone at the last look is found.
	r = strangerCase(t, []int{2404, 8080}, nil, nil)
	setDial(t, atSource(2404))
	r.looks(1)
	setDial(t, atSource(8080))
	r.looks(0)
	r.check(checkLook, rowChecked, rowLook, "does not accept connections on port 2404")
}

// The address of a source at another site can be another machine's near the manager:
// nobody asks there before the cutover, so that a stranger's answer does not hold the
// new VM back either. Another agent proves a silent source off only from its own site.
func TestAnAddressOfAnotherSite(t *testing.T) {
	quiet("answerLook") // one of a test before this one is counted too
	r := newCheckRig(t)
	m := r.m
	setDial(t, map[string]string{"192.0.2.50:3389": "accepted"})
	src := r.source("src-far", "192.0.2.50", false, "Windows Server 2019")
	src.WAN, src.Remote = true, "198.51.100.7:51234"
	j := &Job{ID: "far", Name: "far", SourceNode: src.ID, State: "synced"}
	m.mu.Lock()
	m.answerBeforeStart(j)
	m.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	dialMu.Lock()
	n := dialCount
	dialMu.Unlock()
	if n != 0 || j.AnswerBefore != nil {
		t.Fatalf("%d connects, %+v", n, j.AnswerBefore)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	w := &offWatch{told: time.Now().Add(-time.Minute), quiet: time.Now().Add(-30 * time.Second)}
	other := r.source("other", "192.0.2.60", false, "Windows Server 2019")
	other.LastSeen = time.Now()
	for _, c := range []struct {
		wan    bool
		remote string
		want   bool
	}{{false, "", false}, {true, "203.0.113.9:4000", false}, {true, "198.51.100.7:4000", true}} {
		if other.WAN, other.Remote = c.wan, c.remote; m.ownSilence(j, src, w) != c.want {
			t.Fatalf("%+v", c)
		}
	}
}

// With its cards disconnected the new VM cannot answer: the look for others is made
// when they are connected, and only then the looks for the new VM begin.
func TestLooksBeginWhenTheCardsAreConnected(t *testing.T) {
	r := strangerCase(t, []int{3389}, nil, func(j *Job, _ *Node) {
		j.cardsOff, j.StartedAnyway = true, "cards-off" // a machine with its address answered on its network
	})
	r.see(func() {
		if r.j.AnswerBetween != nil || r.j.VMCardsOff == nil {
			t.Fatalf("%+v %+v", r.j.AnswerBetween, r.j.VMCardsOff)
		}
	})
	r.check(checkLook, rowUnknown, rowUnknown, "not looked at: the network cards of the new VM are disconnected")
	r.see(func() { r.j.Check.Since = time.Now().Add(-2 * time.Hour) })
	if err := r.m.Action("j", "connect-cards", ""); err != nil {
		t.Fatal(err)
	}
	r.see(func() {
		if b := r.j.AnswerBetween; b == nil || b.How != "none" || !r.j.Check.answerOpen() || time.Until(r.j.checkNext) < answerAt[0]-10*time.Second {
			t.Fatalf("%+v %+v, next look in %s", b, r.j.Check, time.Until(r.j.checkNext))
		}
	})
	r.check(checkPending, rowUnknown, rowUnknown, "not looked at yet: the manager looks at "+srcAt+" from 2 h")
	setDial(t, atSource(3389))
	r.see(func() { r.j.checkNext = time.Time{}; r.m.checkTick() })
	r.wait("the look", func() bool { return r.j.Check.State == checkOK })
}
