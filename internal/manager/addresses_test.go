package manager

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// pollAt is one poll of n through the door h, as a node that knows the addresses said (nil:
// an older program), and what it is told of them.
func pollAt(t *testing.T, h http.Handler, n *Node, host, remote string, said *Addresses) *Addresses {
	t.Helper()
	in := map[string]interface{}{"order": ""}
	if said != nil {
		in["managers"] = said
	}
	b, _ := json.Marshal(in)
	r := httptest.NewRequest("POST", "https://"+host+"/api/node/poll", bytes.NewReader(b))
	r.RemoteAddr = remote
	r.Header.Set("X-Hcimig-Node", n.ID+":"+n.Secret)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out struct{ Managers *Addresses }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("poll of %s: %d %s", n.Name, w.Code, w.Body.String())
	}
	return out.Managers
}

// Every poll of every machine is told the manager's addresses. The system is not asked for
// them each time: it takes its time for the answer, and the manager's lock is held.
func TestPollsDoNotAskTheSystemForItsAddresses(t *testing.T) {
	w := addrWorld(t)
	m := w.m
	m.cfg.Advertise = "auto"
	n := w.node(t, "app01", "")
	var asked int32
	was := askAddrs
	askAddrs = func() []addrView { atomic.AddInt32(&asked, 1); return was() }
	t.Cleanup(func() { askAddrs = was })
	m.locked(func() { m.live.at = time.Time{} })
	began := time.Now()
	for i := 0; i < 50; i++ {
		var a Addresses
		m.locked(func() { a = m.addresses() })
		for _, said := range []*Addresses{{Own: "https://192.0.2.5:9443"}, &a} { // one that knows an address of before, and one that knows the present ones
			select {
			case n.wake <- struct{}{}: // the poll ends at once
			default:
			}
			pollAt(t, m.Handler(), n, "mgr", "192.0.2.20:5000", said)
		}
	}
	if most := int32(time.Since(began)/time.Second) + 1; atomic.LoadInt32(&asked) > most {
		t.Errorf("the system was asked %d times in 100 polls, want %d", asked, most)
	}
	// A new address that is set here counts at once.
	atomic.StoreInt32(&asked, 0)
	m.setOwnNext("", 0)
	m.liveIP()
	if atomic.LoadInt32(&asked) != 1 {
		t.Error("the old address is said for a while after a change")
	}
}

// throughPublic has h see its requests as the public listener does.
func throughPublic(m *Manager) http.Handler {
	h := m.PublicHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := net.Pipe()
		h.ServeHTTP(w, r.WithContext(withConn(r.Context(), &pubConn{Conn: c, ip: hostOf(r.RemoteAddr), born: time.Now()})))
	})
}

func quickPolls(t *testing.T) {
	a, b := PollWait, tellMost
	PollWait, tellMost = 20*time.Millisecond, time.Second
	t.Cleanup(func() { PollWait, tellMost = a, b })
}

func addrWorld(t *testing.T) *wanRig {
	quickPolls(t)
	w := newWANRig(t)
	return w
}

func (w *wanRig) node(t *testing.T, name, mac string) *Node {
	t.Helper()
	var n *Node
	w.m.mu.Lock()
	n = &Node{ID: "id-" + name, Secret: "s-" + name, Name: name, Kind: "agent", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	w.m.Nodes[n.ID] = n
	w.m.mu.Unlock()
	return n
}

// Every node is told both addresses, at once and once; an older program is told nothing. At
// which door it polls says where it belongs.
func TestNodesAreToldTheManagersAddresses(t *testing.T) {
	w := addrWorld(t)
	m, n := w.m, w.node(t, "app01", "")
	local, public := m.Handler(), throughPublic(m)
	want := Addresses{Own: "https://127.0.0.1:8443", Public: "https://mgr.example.com:443"}
	PollWait = 5 * time.Second
	t0 := time.Now()
	if a := pollAt(t, local, n, "127.0.0.1:8443", "192.0.2.20:5000", &Addresses{}); a == nil || *a != want || time.Since(t0) > 2*time.Second {
		t.Fatalf("told %+v after %s", a, time.Since(t0))
	}
	PollWait = 20 * time.Millisecond
	if a := pollAt(t, local, n, "127.0.0.1:8443", "192.0.2.20:5000", &want); a != nil || n.WAN || n.Addrs == nil || *n.Addrs != want {
		t.Fatalf("told again: %+v, kept %+v", a, n.Addrs)
	}
	if a := pollAt(t, public, n, "MGR.example.com", "203.0.113.9:6000", &want); a != nil || !n.WAN || n.Remote != "203.0.113.9:6000" || !sameHostPort(n.Calls, m.WAN.PublicAddress) {
		t.Fatalf("through the public address: told %+v, other site %v, from %s, calls %q", a, n.WAN, n.Remote, n.Calls)
	}
	m.mu.Lock()
	if m.relayFor(n) != m.publicRelay() {
		t.Error("its data does not go through the public address")
	}
	m.mu.Unlock()
	if pollAt(t, local, n, "127.0.0.1:8443", "192.0.2.20:5001", &want); n.WAN || n.Calls != "" || n.Remote != "192.0.2.20:5001" {
		t.Fatalf("at the own address again: other site %v, calls %q, from %s", n.WAN, n.Calls, n.Remote)
	}
	if a := pollAt(t, public, n, "mgr.example.com:443", "203.0.113.9:6000", nil); a != nil || n.Addrs != nil || !n.WAN {
		t.Fatalf("an older program: told %+v, kept %+v", a, n.Addrs)
	}
	// Without a public address the nodes know of none.
	if err := m.SetWAN(WANSettings{}); err != nil {
		t.Fatal(err)
	}
	if a := pollAt(t, local, n, "127.0.0.1:8443", "192.0.2.20:5000", &want); a == nil || a.Public != "" || a.Own != want.Own {
		t.Fatalf("other sites switched off: told %+v", a)
	}
}

// The public address is changed on the settings page: those that report hear of it before
// the page answers, and the page names those that do not know it until they do.
func TestWhoDoesNotKnowTheNewPublicAddress(t *testing.T) {
	w := addrWorld(t)
	m, public := w.m, throughPublic(w.m)
	was := Addresses{Own: "https://127.0.0.1:8443", Public: "https://mgr.example.com:443"}
	on, older, off, gone, reader := w.node(t, "branch1", ""), w.node(t, "branch2", ""), w.node(t, "branch3", ""), w.node(t, "branch4", ""), w.node(t, "branch1-vm", "")
	inHouse := w.node(t, "house", "")
	for _, n := range []*Node{on, off, gone, reader} {
		pollAt(t, public, n, "mgr.example.com:443", "203.0.113.9:6000", &was)
	}
	pollAt(t, public, older, "mgr.example.com:443", "203.0.113.9:6000", nil)
	pollAt(t, m.Handler(), inHouse, "127.0.0.1:8443", "192.0.2.20:5000", &was)
	m.locked(func() {
		off.LastSeen, gone.LastSeen = time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
		reader.Via, reader.LastSeen = "HV01", time.Now().Add(-time.Hour)
		m.Jobs["j1"] = &Job{ID: "j1", Name: "branch4", State: "done", SourceNode: gone.ID}
	})
	if _, v := w.adminDo(t, "GET", "/api/wan", nil); v["moved"] != nil {
		t.Fatalf("never changed: %v", v["moved"])
	}

	// The machines go on polling meanwhile, as they do.
	PollWait = 5 * time.Second
	heard := make(chan *Addresses, 2)
	for _, n := range []*Node{on, inHouse} {
		go func(n *Node) {
			h := public
			if n == inHouse {
				h = m.Handler()
			}
			a := pollAt(t, h, n, "mgr.example.com:443", "203.0.113.9:6000", &was)
			heard <- a
			if a != nil {
				PollWaitShort(t, h, n, a)
			}
		}(n)
	}
	time.Sleep(100 * time.Millisecond)
	_, v := w.adminDo(t, "POST", "/api/wan", map[string]interface{}{"enabled": true, "public_address": "198.51.100.7"})
	for i := 0; i < 2; i++ {
		if a := <-heard; a == nil || a.Public != "https://198.51.100.7:443" || a.Own != was.Own {
			t.Fatalf("told %+v", a)
		}
	}
	mv, _ := v["moved"].(map[string]interface{})
	b, _ := json.Marshal(mv)
	if mv == nil || mv["was"] != "mgr.example.com:443" || mv["know"] != 1.0 || mv["of"] != 3.0 ||
		!strings.Contains(string(b), `"name":"branch2","why":"older"`) || !strings.Contains(string(b), `"name":"branch3","why":"silent"`) || strings.Contains(string(b), "branch4") || strings.Contains(string(b), "branch1") {
		t.Fatalf("the page says: %s", b)
	}

	// One gets a newer program, the other is switched on and calls the old address, which
	// is still forwarded: both are told, and the page is silent again.
	PollWait = 20 * time.Millisecond
	now := Addresses{Own: was.Own, Public: "https://198.51.100.7:443"}
	pollAt(t, public, older, "mgr.example.com:443", "203.0.113.9:6000", &Addresses{})
	pollAt(t, public, older, "mgr.example.com:443", "203.0.113.9:6000", &now)
	if a := pollAt(t, public, off, "mgr.example.com:443", "203.0.113.9:6000", &was); a == nil || *a != now {
		t.Fatalf("one that was off: told %+v", a)
	}
	if _, v := w.adminDo(t, "GET", "/api/wan", nil); v["moved"] == nil {
		t.Fatal("told, but it has not said that it knows")
	}
	pollAt(t, public, off, "198.51.100.7", "203.0.113.9:6000", &now)
	if _, v := w.adminDo(t, "GET", "/api/wan", nil); v["moved"] != nil {
		t.Fatalf("all know it: %v", v["moved"])
	}
	// Switched off, and on again with the address of before that change: nothing is said of
	// that change any more, whoever is silent.
	m.locked(func() { off.LastSeen = time.Now().Add(-time.Hour) })
	w.adminDo(t, "POST", "/api/wan", map[string]interface{}{"enabled": false, "public_address": ""})
	if _, v := w.adminDo(t, "POST", "/api/wan", map[string]interface{}{"enabled": true, "public_address": "mgr.example.com:443"}); v["enabled"] != true || v["moved"] != nil {
		t.Fatalf("the address of before: %v", v)
	}
}

// PollWaitShort is a node's next poll, which says what it was told.
func PollWaitShort(t *testing.T, h http.Handler, n *Node, a *Addresses) {
	b, _ := json.Marshal(map[string]interface{}{"order": "", "managers": a})
	r := httptest.NewRequest("POST", "https://mgr.example.com/api/node/poll", bytes.NewReader(b))
	r.RemoteAddr = "203.0.113.9:6000"
	r.Header.Set("X-Hcimig-Node", n.ID+":"+n.Secret)
	go h.ServeHTTP(httptest.NewRecorder(), r)
}

// This manager's own address is changed, in the console or on its own screen: the machines
// know the new one before it is set, and the old one again when the change is not kept.
func TestMachinesKnowTheManagersNextAddress(t *testing.T) {
	quickPolls(t)
	m, srv := testManager(t)
	m.cfg.Advertise = ""
	now := m.advertise()
	card := ""
	for _, a := range liveAddrs() {
		if strings.HasPrefix(a.Addr, now+"/") {
			card = a.NIC
		}
	}
	if card == "" {
		t.Skip("this machine has no network card with an address")
	}
	defer func(d time.Duration) { netAnswer = d }(netAnswer)
	netAnswer = 100 * time.Millisecond
	dir := t.TempDir()
	applied := ""
	n := &Node{ID: "n1", Secret: "s1", Name: "app01", Kind: "agent", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.locked(func() { m.Nodes["n1"] = n })
	env := &netEnv{modeFile: filepath.Join(dir, "mode.manager"), static: filepath.Join(dir, "net", "10-hcimig-static.network"),
		resolv: filepath.Join(dir, "resolv.conf"), route: filepath.Join(dir, "route"), wait: 400 * time.Millisecond,
		apply: func(string) error { m.locked(func() { applied += n.Addrs.Own + " " }); return nil }}
	m.netst.env = env
	os.WriteFile(env.modeFile, nil, 0o644)

	// The machine polls and takes what it is told.
	stop, ended := make(chan struct{}), make(chan struct{})
	defer func() { close(stop); <-ended }()
	h := m.Handler()
	go func() {
		defer close(ended)
		knows := Addresses{}
		for {
			select {
			case <-stop:
				return
			default:
			}
			if a := pollAt(t, h, n, "mgr", "192.0.2.20:5000", &knows); a != nil {
				knows = *a
			}
		}
	}()
	knows := func(own, when string) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			got := ""
			m.locked(func() {
				if n.Addrs != nil {
					got = n.Addrs.Own
				}
			})
			if got == own {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s: the machine knows %q, want %q", when, got, own)
			}
		}
	}
	was, next := "https://"+now+":8443", "https://192.0.2.77:8443"
	knows(was, "at the start")
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/manager/network", `{"net":"static","ip":"192.0.2.77/24","nic":"`+card+`"}`); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	time.Sleep(2 * netAnswer)
	m.locked(func() {
		if applied != next+" " {
			t.Errorf("when the address was set, the machine knew %q", applied)
		}
	})
	knows(was, "not confirmed")

	// On its own screen.
	if err := os.WriteFile(NextFile(m.cfg.DataDir), []byte("192.0.2.77\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.nextFromFile()
	if _, err := os.Stat(NextFile(m.cfg.DataDir)); err == nil {
		t.Fatal("the file is still there")
	}
	knows(next, "said on the screen")
	m.locked(func() { m.ownNextTo = time.Now() })
	knows(was, "the address did not come")

	// Another card, DHCP, the same address: nothing to say.
	for _, in := range []NetSettings{{Net: "static", IP: "192.0.2.77/24", NIC: "other0"}, {Net: "dhcp", NIC: card}, {Net: "static", IP: now + "/16", NIC: card}} {
		if got := m.nextOwn(in, liveAddrs()); got != "" {
			t.Errorf("%+v: says %s", in, got)
		}
	}
	// Where it has a name, that stays, and the new IP is said beside it.
	m.cfg.Advertise = "mgr.example.com"
	if got := m.nextOwn(NetSettings{Net: "static", IP: "192.0.2.77/24", NIC: card}, liveAddrs()); got != "192.0.2.77" {
		t.Errorf("with a name: says %q", got)
	}
	m.setOwnNext("192.0.2.77", time.Minute)
	m.locked(func() {
		if a := m.addresses(); a != (Addresses{Own: "https://mgr.example.com:8443", IP: next}) {
			t.Errorf("with a name: %+v", a)
		}
	})
}

// While somebody changes this machine's network, netst.mu is held as long as the commands of the
// system run: seconds, and longer when its network service does not answer. The scheduler asks
// for the own address with the manager's lock held: it does not wait for them.
func TestTheSchedulerDoesNotWaitForAChangeOfTheNetwork(t *testing.T) {
	m, _ := testManager(t)
	m.netst.mu.Lock()
	over := make(chan struct{})
	go func() {
		m.locked(m.ownTick)
		close(over)
	}()
	select {
	case <-over:
	case <-time.After(time.Second):
		t.Error("it waits, and every agent and page with it")
	}
	m.netst.mu.Unlock()
	<-over
}
