package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// A server has cards for networks that the manager does not reach, and some without a
// cable. When its main address gives no answer before the cutover, the look asks at the
// one from which its agent speaks with the manager, and the later looks go where it
// answered: that the new VM lost that address is found then. (Lab, 2026-12-26: the first
// card of a Windows Server 2008 R2 was on a network of its own. The new VM lacked the
// address of the other one, and its check said that nobody can know.)
func TestTheLookGoesWhereTheSourceAnswers(t *testing.T) {
	const apart, office = "198.51.100.20", "192.0.2.50"
	for _, c := range []struct {
		name    string
		main    string // the source's main address answers
		remote  string // where its agent comes from
		addr    string // where the look before the cutover ended
		how     string
		asked   int // how many addresses it asked
		state   string
		says    string
		newAddr string // what the new system reports ("": nothing)
	}{
		{"its agent's address", "", office + ":50123", office, "accepted", 2, rowLook, "the new VM does not answer at " + office + ", as the source did before the cutover", ""},
		{"the new system reports another one there", "", office + ":50123", office, "accepted", 2, rowUnknown, "no answer from 192.0.2.77", "192.0.2.77/24"},
		{"its fixed second address came along, and the other one is new", "", office + ":50123", office, "accepted", 2, rowUnknown, "no answer from 192.0.2.77", apart + "/24 192.0.2.77/24"},
		{"its main address answers", "accepted", office + ":50123", apart, "accepted", 1, rowLook, "does not answer at " + apart, ""},
		{"its agent comes through a router", "", "203.0.113.9:50123", apart, "none", 1, rowUnknown, "no answer from " + apart, ""},
		{"nothing is known of where it comes from", "", "", apart, "none", 1, rowUnknown, "no answer from " + apart, ""},
		{"its agent comes over IPv6", "", "[2001:db8::50]:50123", apart, "none", 1, rowUnknown, "no answer from " + apart, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newCheckRig(t)
			m := r.m
			tab := map[string]string{office + ":3389": "accepted"}
			if c.main != "" {
				tab[apart+":3389"] = c.main
			}
			setDial(t, tab)
			src := r.source("src-run", apart, true, "Windows Server 2008 R2")
			src.Machine.NICs = append(src.Machine.NICs, inventory.NIC{Addrs: []string{office + "/24", "2001:db8::50/64"}})
			src.Remote = c.remote
			j := &Job{ID: "run", Name: "run", Destination: "d", State: "synced", StartDest: true, SourceNode: src.ID, SourceAfter: "shutdown",
				VM: &dest.VM{ID: "1", Name: "run"}, Spec: &dest.VMSpec{Name: "run", DiskMB: []int64{1000}}, Passes: []Pass{{Final: true}}}
			wait := func(what string, ok func() bool) {
				t.Helper()
				tickUntil(t, m, what, ok)
			}
			m.mu.Lock()
			m.Jobs[j.ID] = j
			m.answerBeforeStart(j)
			m.mu.Unlock()
			wait("the look before the cutover", func() bool { return j.AnswerBefore != nil })
			dialMu.Lock()
			asked := dialPorts[3389]
			dialMu.Unlock()
			m.mu.Lock()
			if b := j.AnswerBefore; b.Addr != c.addr || b.How != c.how || asked != c.asked {
				t.Fatalf("the look before: %+v, %d address(es) asked", b, asked)
			}
			before := j.AnswerBefore
			m.answerBeforeStart(j) // a second try of the same cutover
			if j.AnswerBefore != before {
				t.Error("it is looked once more a moment later")
			}
			setDial(t, map[string]string{})
			j.State = "cutover"
			m.passDone(j, &transfer.SendResult{FinalizeOK: true}, "")
			if j.State != "done" || j.Check == nil {
				t.Fatalf("cutover: %s %+v", j.State, j.Check)
			}
			if c.newAddr != "" {
				j.VMAddrs = []VMAddr{{Addrs: strings.Fields(c.newAddr), From: "guest", At: time.Now()}}
			}
			m.mu.Unlock()
			m.offWG.Wait()
			for n := 1; n <= len(answerAt); n++ {
				m.mu.Lock()
				j.Check.Since = time.Now().Add(-answerAt[n-1] - time.Second)
				j.checkNext = j.Check.Since.Add(answerAt[n-1])
				m.checkTick()
				m.mu.Unlock()
				wait("a look after the start", func() bool { return !j.checkLooking && j.Check.Looks >= n })
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			rowIs(t, j, rowAnswers, c.state, c.says)
		})
	}
}

// The same address is named where a person is told that the new VM came up on another
// network than its source.
func TestTheAddressNamedIsTheOneThatAnswered(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	const apart, office = "198.51.100.20", "192.0.2.50"
	src := r.source("src-x", apart, true, "Windows Server 2022")
	for _, c := range []struct {
		before *AnswerLook
		want   string
	}{
		{nil, apart},
		{&AnswerLook{Addr: office, How: "refused"}, office},
		{&AnswerLook{Addr: office, How: "none"}, apart},
		{&AnswerLook{Addr: "192.0.2.60", How: "accepted"}, apart}, // it had that one before
	} {
		j := &Job{ID: "x", SourceNode: src.ID, NetApart: "look", AnswerBefore: c.before, SrcAddrsCut: [][]string{{apart + "/24"}, {office + "/24"}}}
		if a := m.elsewhere(j); a != c.want {
			t.Errorf("%+v: %s, want %s", c.before, a, c.want)
		}
	}
}
