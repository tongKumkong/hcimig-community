package manager

import (
	"time"
)

// When a cutover starts, the manager looks at what the source serves (answerBeforeStart): the
// check after the cutover compares with it. An order that takes the source off its network, shuts
// it down or stops its services does so within a second of its arrival. So it goes out when that
// look is over; until then the source works on, and nothing is lost by it. (The lab,
// 2026-12-27: a Windows whose first address the manager does not reach. Its second one was asked
// 11 seconds after the order. Of seven ports only the three that stay open in a closed network
// accepted, and the page called them "every port on which the source accepted".)

var (
	// lookFirstMost: so long at most waits the order for a place among the looks, and for the
	// web sites. The ports themselves take a few seconds and are waited for.
	lookFirstMost = 15 * time.Second
	// beforeSem: so many sources are looked at at once. They do not wait behind the looks at
	// new VMs (answerSem), which have the time.
	beforeSem = make(chan struct{}, 32)
	// answerSilent: what says nothing for so long is behind a firewall or out of reach. The
	// next port, or the other address, is asked meanwhile.
	answerSilent = 300 * time.Millisecond
	// lookHolds is off in tests that are about something else: their sources have addresses
	// at which nobody answers.
	lookHolds = true
)

// lookFirst is one such look. In memory.
type lookFirst struct{ over bool }

// waitsForLook: c ends what its source serves, and the manager is looking at just that. m.mu held.
func (m *Manager) waitsForLook(c *Command) bool {
	j := m.Jobs[c.Job]
	if !lookHolds || j == nil || j.lookFirst == nil || j.lookFirst.over {
		return false
	}
	if c.Cmd == "sync" {
		return c.Final && (c.ShutNet || c.ShutdownFirst || c.DisconnectFirst || len(c.StopServices) > 0)
	}
	return offOrder(j, c)
}

// lookedFirst: what waited for this look of a job goes out now.
func (m *Manager) lookedFirst(id string, f *lookFirst) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f.over = true
	if j := m.Jobs[id]; j != nil && m.Nodes[j.SourceNode] != nil {
		select {
		case m.Nodes[j.SourceNode].wake <- struct{}{}:
		default:
		}
	}
}

// lookBoth looks at the addresses of a source (lookAddrs), at the second one as well as soon as
// the first says nothing. The first one counts where it says anything. While it is silent, it is not
// waited for once the other one has answered. said: what was seen, in words.
func lookBoth(addrs []string, ports []AnswerPort) (res AnswerLook, said string) {
	look := func(a string) chan AnswerLook {
		c := make(chan AnswerLook, 1)
		go func() { c <- answerLook(a, ports, true) }()
		return c
	}
	first := look(addrs[0])
	if len(addrs) < 2 {
		res = <-first
		return res, res.words()
	}
	wait := time.NewTimer(answerSilent)
	defer wait.Stop()
	over := false
	select {
	case res = <-first:
		over = true
	case <-wait.C:
	}
	if over && res.How != "none" {
		return res, res.words()
	}
	second := <-look(addrs[1])
	switch {
	case over:
	case second.How == "none":
		res = <-first
	default:
		wait.Reset(answerSilent)
		select {
		case res = <-first:
		case <-wait.C:
			res = AnswerLook{Addr: addrs[0], How: "none"}
		}
	}
	if res.How == "none" && second.How != "none" {
		return second, res.words() + ", " + second.words()
	}
	return res, res.words()
}
