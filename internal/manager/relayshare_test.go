package manager

import (
	"net"
	"testing"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/transfer"
)

// The way from the relay to the new VM can be the narrow one, so the relay shares it as
// the source shares its own.
func TestTheRelaySharesTheLinkToTheNewVM(t *testing.T) {
	m, j, _, _ := strayJob(t)
	r := newRelayEnds(t, m)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	for i, c := range []struct {
		name  string
		final bool
		prio  string
		how   proto.Manner
	}{
		{"an ordinary copy", false, "", proto.GiveWay},
		{"a final copy", true, "", proto.GiveHalf},
		{"an ordinary copy that gives way to nobody", false, "normal", proto.TakeAll},
		{"a final copy that gives way to nobody", true, "normal", proto.TakeAll},
	} {
		m.mu.Lock()
		j.PassNo, j.State, j.Passes, j.Params = i+1, "syncing", append(j.Passes, Pass{Start: time.Now()}), map[string]string{"copy_priority": c.prio}
		m.mu.Unlock()
		a, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		b, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		go m.relayConn(b, "raw", 3*time.Second)
		vm := proto.NewConn(a)
		if err := proto.ClientHandshake(vm, proto.RoleReceiver, "j1", j.Token, r.fp); err != nil {
			t.Fatal(err)
		}
		var out *proto.Conn // the relay's end of the way to the new VM
		for end := time.Now().Add(5 * time.Second); out == nil && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			m.locked(func() {
				if p := m.parked["j1"]; p != nil {
					out = p.pc
				}
			})
		}
		if out == nil {
			t.Fatalf("%s: the new VM does not wait at the relay", c.name)
		}
		snd, sc, err := r.join(proto.RoleSender, "j1", j.Token)
		if err != nil {
			t.Fatal(err)
		}
		snd.WriteJSON(transfer.Msg{Op: "hello", Pass: i + 1, Final: c.final})
		a.SetReadDeadline(time.Now().Add(5 * time.Second))
		var h transfer.Msg
		if err := vm.ReadJSON(&h); err != nil || h.Op != "hello" || h.Final != c.final {
			t.Fatalf("%s: the new VM got %+v, %v", c.name, h, err)
		}
		if got := out.LineShare().How; got != c.how {
			t.Errorf("%s: shares the link as %d, not as %d", c.name, got, c.how)
		}
		sc.Close()
		a.Close()
	}
}
