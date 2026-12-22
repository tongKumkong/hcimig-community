package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
)

// A collector whose readers were refused by the platform says so with its
// status: the connection's card then says "sign in again", exactly as when
// the manager's own sign-in is refused; a new sign-in is sent to the
// collector's readers at once; the note goes when they read again.
func TestCollectorsRefusedSignInIsNotedOnTheConnection(t *testing.T) {
	f := newESX(t)
	m, _ := collectorManager(t, t.TempDir())
	c := signIn(m, f)
	n, _ := m.register(&RegisterReq{Kind: "collector", Name: "hcimig-collector-ab12"}, "192.0.2.9")
	m.mu.Lock()
	c.Collector = &Collector{Name: "hcimig-collector-ab12", State: "ready", NodeID: n.ID, VMs: []CollectorVM{{VM: "vm-1"}, {VM: "vm-2"}}}
	n.queue = nil
	secret := n.Secret
	m.mu.Unlock()
	say := func(vms ...collector.VMStatus) {
		t.Helper()
		b, _ := json.Marshal(collector.Status{Collector: true, VMs: vms})
		if _, err := m.poll(n.ID, secret, b, time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	words := "the platform refused the sign-in of connection " + c.Name + ": this VM is not read (SIGN-IN REFUSED: InvalidLogin)"
	say(collector.VMStatus{VM: "vm-1", Connection: c.Name, Error: words, SignInRefused: true},
		collector.VMStatus{VM: "vm-2", Connection: c.Name, Error: words, SignInRefused: true})
	m.mu.Lock()
	r := m.Conns[c.Name].Refused
	if r == nil || r.Via != "hcimig-collector-ab12" || r.N != 1 || !strings.Contains(r.Text, "InvalidLogin") || !m.Conns[c.Name].needsSignIn() {
		m.mu.Unlock()
		t.Fatalf("the connection must say its sign-in was refused, through the collector: %+v", r)
	}
	at := r.At
	m.mu.Unlock()
	// Said again with every poll: one note, not one per poll.
	say(collector.VMStatus{VM: "vm-1", Connection: c.Name, Error: words, SignInRefused: true})
	m.mu.Lock()
	if r := m.Conns[c.Name].Refused; r == nil || r.N != 1 || !r.At.Equal(at) {
		m.mu.Unlock()
		t.Fatalf("one note for one refusal: %+v", r)
	}
	// A person signs in again with the new password: the readers get it.
	n.queue = nil
	nc := *m.Conns[c.Name]
	nc.password, nc.Refused, nc.fresh = "the-new-password-1!", nil, true
	m.mu.Unlock()
	m.addConnection(&nc)
	m.mu.Lock()
	sent := 0
	for _, cmd := range n.queue {
		if cmd.Cmd == "attach" && cmd.Attach != nil && cmd.Attach.Password == "the-new-password-1!" {
			sent++
		}
	}
	m.mu.Unlock()
	if sent != 2 {
		t.Fatalf("the new sign-in must be sent for both readers, sent %d", sent)
	}
	// The same password saved again sends nothing.
	m.mu.Lock()
	n.queue = nil
	same := *m.Conns[c.Name]
	m.mu.Unlock()
	m.addConnection(&same)
	m.mu.Lock()
	if len(n.queue) != 0 {
		m.mu.Unlock()
		t.Fatalf("an unchanged sign-in is not sent again: %d orders", len(n.queue))
	}
	// A refusal noted through the collector goes when its readers read again.
	m.Conns[c.Name].Refused = &SignInRefused{At: time.Now(), Next: time.Now().Add(time.Hour), N: 1, Via: "hcimig-collector-ab12"}
	m.mu.Unlock()
	say(collector.VMStatus{VM: "vm-1", Connection: c.Name, Running: true}, collector.VMStatus{VM: "vm-2", Connection: c.Name, Running: true})
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Conns[c.Name].Refused != nil {
		t.Fatal("the note must go when the collector's readers read again")
	}
	// A refusal the manager met itself is not taken away by a collector.
	m.Conns[c.Name].Refused = &SignInRefused{At: time.Now(), Next: time.Now().Add(time.Hour), N: 1}
	m.collectorSignIn(n)
	if m.Conns[c.Name].Refused == nil {
		t.Fatal("the manager's own note stays")
	}
}

// One reader of fifty finds the sign-in refused: the connection says so and
// the other forty-nine are told once to leave it alone. A person signs in
// again, here with the same password (the account was unlocked): the
// collector ends its hold, every reader starts again with it, and what is
// still said of the refusal before does not turn the card back.
func TestOneRefusedLookHoldsAllReaders(t *testing.T) {
	f := newESX(t)
	m, _ := collectorManager(t, t.TempDir())
	c := signIn(m, f)
	col, _ := m.register(&RegisterReq{Kind: "collector", Name: "hcimig-collector-ab12"}, "192.0.2.9")
	m.mu.Lock()
	c.Collector = &Collector{Name: "hcimig-collector-ab12", State: "ready", NodeID: col.ID, VMs: []CollectorVM{{VM: "vm-1"}, {VM: "vm-2"}}}
	var rs []*Node
	for i := 0; i < 50; i++ {
		n := &Node{ID: fmt.Sprintf("r%02d", i), Kind: "agent", Name: fmt.Sprintf("web%02d", i), Conn: c.Name, Secret: "s", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "vmware"}, wake: make(chan struct{}, 1)}
		m.Nodes[n.ID] = n
		rs = append(rs, n)
	}
	other := &Node{ID: "x", Kind: "agent", Name: "x", Conn: "another", Secret: "s", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "vmware"}, wake: make(chan struct{}, 1)}
	m.Nodes["x"] = other
	col.queue = nil
	colSecret := col.Secret
	m.mu.Unlock()
	count := func(n *Node, cmd string) (k int) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, q := range n.queue {
			if q.Cmd == cmd {
				k++
			}
		}
		return k
	}
	const words = "InvalidLogin: Cannot complete login due to an incorrect user name or password."
	m.noteReaderRefused("r00", "wrong secret", words)
	if m.Conns[c.Name].Refused != nil {
		t.Fatal("taken from a machine with a wrong secret")
	}
	for i := 0; i < 3; i++ { // a few met it in the same moment
		m.noteReaderRefused(rs[i].ID, "s", words)
	}
	m.mu.Lock()
	r := m.Conns[c.Name].Refused
	m.mu.Unlock()
	if r == nil || r.N != 1 || !strings.Contains(r.Text, "InvalidLogin") {
		t.Fatalf("the connection does not say it: %+v", r)
	}
	for _, n := range rs[3:] {
		if k := count(n, CmdHoldLooks); k != 1 {
			t.Fatalf("%s was told %d times to hold", n.Name, k)
		}
	}
	if count(other, CmdHoldLooks) != 0 {
		t.Fatal("a reader of another connection was held")
	}
	m.mu.Lock()
	nc := *m.Conns[c.Name]
	nc.Refused, nc.fresh = nil, true
	m.mu.Unlock()
	m.addConnection(&nc)
	first, all := 0, 0
	m.mu.Lock()
	for _, q := range col.queue {
		if q.Cmd == "attach" {
			all++
			if q.Attach.SignedIn {
				first++
			}
		}
	}
	m.mu.Unlock()
	if all != 2 || first != 1 {
		t.Fatalf("the collector got %d attach orders, %d say signed in again; want 2 and 1", all, first)
	}
	for _, n := range rs {
		if count(n, CmdRenewSignIn) != 1 {
			t.Fatalf("%s is not started again with the new sign-in", n.Name)
		}
	}
	// Late words of the refusal before: a reader, and the collector's status.
	m.noteReaderRefused("r09", "s", words)
	b, _ := json.Marshal(collector.Status{Collector: true, VMs: []collector.VMStatus{{VM: "vm-1", Connection: c.Name, Error: words, SignInRefused: true}}})
	if _, err := m.poll(col.ID, colSecret, b, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Conns[c.Name].Refused != nil {
		t.Fatalf("the card went back to refused right after a good sign-in: %+v", m.Conns[c.Name].Refused)
	}
}
