package manager

import (
	"fmt"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// A new VM at another site than its source.
//
// What stays at the source's site then works with it over a link. For one page a program
// can ask a database, or a file in a shared folder, hundreds of small questions, one after
// the other, and each waits for the way there and back: 300 of them take 0.2 seconds in
// one building and 6 at 20 ms. Nothing is broken then, and the new platform gets the
// blame. So a person is told before the cutover, while it can still be tried: once in the
// machine's check before starting, and in the Cut over and Plan dialogs. Nothing is asked,
// and no cutover waits for it.
//
// It is said only of a machine with such a database or such folders, and only where the
// way is known: the manager sees how far each of the two is from itself (farsource.go), so
// it knows how far they are from each other when it stands at the site of one of them.

// apartEvery: how often the machines are gone through for it.
const apartEvery = time.Minute

// apart: how long a round trip between j's source and its new VM takes (ms), for a machine
// that others work with directly; 0: it is short, or not known. rounds: placeRounds. m.mu
// held.
func (m *Manager) apart(j *Job, rounds map[string]float64) float64 {
	src := m.Nodes[j.SourceNode]
	near, far := rounds[placeOf(src)], rounds[placeOf(m.Nodes[j.Receiver])]
	if near > far {
		near, far = far, near
	}
	if near == 0 || near >= nearRound || far < farRound || src.Machine == nil {
		return 0
	}
	for _, r := range rolesOf(j) {
		if inventory.ServesOthers(r, src.Machine.Listens) {
			return far
		}
	}
	return 0
}

// apartTick says it, once for each machine. m.mu held (scheduler).
func (m *Manager) apartTick() {
	now := m.now()
	if now.Sub(m.apartAt) < apartEvery {
		return
	}
	m.apartAt = now
	rounds := m.placeRounds()
	for _, j := range m.Jobs {
		if j.ApartSaid || j.State == "cutover" || j.State == "done" {
			continue
		}
		if ms := m.apart(j, rounds); ms > 0 {
			j.ApartSaid = true
			l := fmt.Sprintf("preflight: a ping from the source's site to the new VM takes %s ms, within a building under 1 ms. "+
				"Programs that stay at that site and use this machine's database or shared folders directly get slower: one page can take hundreds of such round trips. "+
				"Try one before the cutover: run it on a computer at the new VM's site and let it work with the source", trace.Num(ms, 0))
			m.logEvent(j, l, trace.Event{Level: trace.Warn, Step: "preflight", Msg: l, F: trace.F{"round_ms": ms}})
			m.save()
		}
	}
}

// apartRole is the same for the Cut over and Plan dialogs. m.mu held.
func apartRole(ms float64) cutoverRole {
	return cutoverRole{Kind: "far", Label: trace.Num(ms, 0) + " ms", Note: "a ping from the source's site to the new VM takes " + trace.Num(ms, 0) + " ms. Programs that stay there and use this machine's database or shared folders directly get slower. " +
		"Try one first: \"Checked before starting\" on this machine's page says how"}
}
