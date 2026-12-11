package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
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
