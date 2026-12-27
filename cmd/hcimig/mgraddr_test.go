package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/proto"
)

// doors is a manager that is reached at several addresses, which a test opens and shuts.
// All show the same key.
type doors struct {
	t           *testing.T
	cert        tls.Certificate
	pin         string
	mu          sync.Mutex
	srv         map[string]*http.Server
	own, public string // what it says
	last        string // the address the last poll came to
	as          string // with this id and secret
	polls       map[string]int
	knows       *manager.Addresses // what the last poll said; nil: nothing
	waits       addrWaits          // of its nodes
	enrolled    int
	end         bool
}

func newDoors(t *testing.T) *doors {
	cert, pin, err := proto.SelfSigned()
	if err != nil {
		t.Fatal(err)
	}
	d := &doors{t: t, cert: cert, pin: strings.ToLower(pin), srv: map[string]*http.Server{}, polls: map[string]int{}, waits: usualWaits}
	t.Cleanup(func() {
		d.with(func() { d.end = true }) // the client's goroutine ends with its next poll
		time.Sleep(50 * time.Millisecond)
		for u := range d.srv {
			d.shut(u)
		}
	})
	return d
}

func (d *doors) with(f func()) { d.mu.Lock(); defer d.mu.Unlock(); f() }

func (d *doors) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/node/register":
		d.with(func() { d.enrolled++ })
		w.Write([]byte(`{"id":"n1","secret":"s1"}`))
	case "/api/node/poll":
		var in struct{ Managers *manager.Addresses }
		json.NewDecoder(r.Body).Decode(&in)
		out := map[string]interface{}{"commands": []string{}}
		d.with(func() {
			d.last, d.as, d.knows = "https://"+r.Host, r.Header.Get("X-Hcimig-Node"), in.Managers
			d.polls[d.last]++
			if in.Managers != nil && (in.Managers.Own != d.own || in.Managers.Public != d.public) {
				out["managers"] = map[string]string{"own": d.own, "public": d.public}
			}
			if d.end {
				out["commands"] = []map[string]string{{"cmd": "end"}}
			}
		})
		if out["managers"] == nil {
			time.Sleep(20 * time.Millisecond)
		}
		json.NewEncoder(w).Encode(out)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// open opens the door u again, or a new one ("").
func (d *doors) open(u string) string {
	d.t.Helper()
	var ln net.Listener
	if u == "" {
		ln = e2eListen(d.t)
		u = "https://" + ln.Addr().String()
	} else {
		var err error
		if ln, err = net.Listen("tcp", strings.TrimPrefix(u, "https://")); err != nil {
			d.t.Fatal(err)
		}
	}
	s := &http.Server{Handler: http.HandlerFunc(d.handle), TLSConfig: proto.ServerTLS(d.cert)}
	go s.Serve(tls.NewListener(ln, s.TLSConfig))
	d.with(func() { d.srv[u] = s })
	return u
}

func (d *doors) shut(u string) {
	var s *http.Server
	d.with(func() { s = d.srv[u]; delete(d.srv, u) })
	if s != nil {
		s.Close()
	}
}

func (d *doors) url(u string) string { return u + "#sha256=" + d.pin }

// polled waits until the node polls at u, and that this holds what says besides.
func (d *doors) polled(u, what string, also func() bool) {
	d.t.Helper()
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		ok, last := false, ""
		d.with(func() { ok, last = d.last == u && (also == nil || also()), d.last })
		if ok {
			return
		}
		if time.Now().After(end) {
			d.t.Fatalf("%s: the node polls at %q, want %q", what, last, u)
		}
	}
}

// quick makes a minute of silence a moment for its nodes.
func (d *doors) quick() *doors {
	d.waits.silence, d.waits.askAgain, d.waits.homeSoon, d.waits.homeward = 300*time.Millisecond, 100*time.Millisecond, 50*time.Millisecond, 200*time.Millisecond
	return d
}

func (d *doors) node(u, file string) *mgrClient {
	c := newMgrClient(d.url(u), "code")
	c.nodeFile = file
	c.shipOnce.Do(func() {}) // no log shipping
	c.waits = d.waits
	return c
}

func (c *mgrClient) run() {
	c.loop(func() *manager.RegisterReq { return &manager.RegisterReq{Kind: "agent", Name: "app01"} }, nil, func(cmd manager.Command) {
		if cmd.Cmd == "end" {
			runtime.Goexit()
		}
	})
}

// The address that the manager's name had last was only in the memory of this program:
// started again on a machine that asks itself for names, while its DNS service was stopped
// for a cutover, it did not find its manager.
func TestTheLastAddressOfTheManagersNameIsKept(t *testing.T) {
	d := newDoors(t).quick()
	door := strings.TrimPrefix(d.open(""), "https://")
	_, port, _ := net.SplitHostPort(door)
	name, file := "https://hcimig.example.com:"+port, filepath.Join(t.TempDir(), "node.json")
	d.with(func() { d.own = name })
	var noNames int32
	node := func() *mgrClient {
		c := d.node(name, file)
		dial := c.names.dial
		c.names.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			switch host, _, _ := net.SplitHostPort(addr); {
			case net.ParseIP(host) != nil:
			case atomic.LoadInt32(&noNames) != 0:
				return nil, &net.OpError{Op: "dial", Err: &net.DNSError{Err: "server misbehaving", Name: host}}
			default:
				addr = door
			}
			return dial(ctx, network, addr)
		}
		return c
	}
	go node().run()
	var ns *nodeState
	d.polled(name, "at the start", func() bool { ns, _ = readNodeState(file); return ns != nil && ns.At == "127.0.0.1" })
	d.with(func() { d.end = true })
	time.Sleep(100 * time.Millisecond)
	d.with(func() { d.end, d.last = false, "" })

	atomic.StoreInt32(&noNames, 1)
	c := node()
	c.id, c.secret = ns.ID, ns.Secret
	c.placesFrom(ns)
	go c.run()
	d.polled(name, "started again without its DNS service", nil)
}

// The manager's own address falls silent (it got another one, a VPN between two sites
// ended): the node goes on at the public one, as who it was, and comes back when the own one
// answers again.
func TestTheManagerIsFoundAtItsOtherAddress(t *testing.T) {
	d := newDoors(t).quick()
	own, public := d.open(""), d.open("")
	d.own, d.public = own, public
	file := filepath.Join(t.TempDir(), "node.json")
	c := d.node(own, file)
	var toldMu sync.Mutex
	told := ""
	c.moved = func(u string) { toldMu.Lock(); told = u; toldMu.Unlock() }
	go c.run()
	knows := func() bool { return d.knows != nil && *d.knows == manager.Addresses{Own: own, Public: public} }
	d.polled(own, "at the start", knows)
	ns, err := readNodeState(file)
	if err != nil || ns.Manager != d.url(own) || ns.Given != own || ns.GivenIs != "own" || ns.Own != own || ns.Public != public {
		t.Fatalf("the node file: %+v %v", ns, err)
	}

	d.shut(own)
	d.polled(public, "the own one is silent", knows)
	if ns, _ = readNodeState(file); ns.Manager != d.url(public) || ns.Given != own || ns.ID != "n1" || ns.Secret != "s1" {
		t.Fatalf("the node file after it went over: %+v", ns)
	}
	toldMu.Lock()
	if told != d.url(public) {
		t.Fatalf("its readers are told %q", told)
	}
	toldMu.Unlock()
	// Started again with the same command it begins where it was; a person who gives the
	// command with another address is obeyed.
	if again := d.node(own, ""); true {
		again.placesFrom(ns)
		if again.at() != public || again.places.home() != own {
			t.Fatalf("started again: at %s, home %s", again.at(), again.places.home())
		}
	}
	if other := d.node("https://192.0.2.9:8443", ""); true {
		other.placesFrom(ns)
		if other.at() != "https://192.0.2.9:8443" {
			t.Fatalf("started with another address: at %s", other.at())
		}
	}

	d.open(own)
	d.polled(own, "the own one answers again", knows)
	d.with(func() {
		if d.enrolled != 1 || d.as != "n1:s1" {
			t.Fatalf("enrolled %d times, polls as %s", d.enrolled, d.as)
		}
	})
	if ns, _ = readNodeState(file); ns.Manager != d.url(own) {
		t.Fatalf("the node file at home again: %+v", ns)
	}
}

// Whoever answers at the other address without the manager's key is not talked to.
func TestAnotherKeyAtTheOtherAddressIsNotTheManager(t *testing.T) {
	d, stranger := newDoors(t).quick(), newDoors(t)
	own, public := d.open(""), stranger.open("")
	d.own, d.public = own, public
	go d.node(own, "").run()
	d.polled(own, "at the start", func() bool { return d.knows != nil && d.knows.Public == public })
	d.shut(own)
	time.Sleep(2500 * time.Millisecond) // some tries
	d.with(func() { d.last = "" })
	d.open(own)
	d.polled(own, "the manager is back", nil)
	stranger.with(func() {
		if len(stranger.polls) != 0 || stranger.enrolled != 0 {
			t.Fatalf("the stranger was talked to: %v, %d", stranger.polls, stranger.enrolled)
		}
	})
}

// The manager is told to use another address. Its nodes hear of it while the old one works
// and are there as soon as the new one answers: at once, or after a while without either.
func TestNodesGoAheadToTheNewAddress(t *testing.T) {
	d := newDoors(t).quick()
	was, now := d.open(""), d.open("")
	d.own = was
	file := filepath.Join(t.TempDir(), "node.json")
	c := d.node(was, file)
	go c.run()
	d.polled(was, "at the start", func() bool { return d.knows != nil && d.knows.Own == was })
	d.with(func() { d.own = now })
	d.polled(now, "both work", nil)
	d.shut(was)

	// Now one that is not there yet.
	ln := e2eListen(t)
	next := "https://" + ln.Addr().String()
	ln.Close()
	d.with(func() { d.own = next })
	d.polled(now, "the next one does not answer yet", func() bool { return d.knows != nil && d.knows.Own == next })
	d.shut(now)
	time.Sleep(500 * time.Millisecond)
	d.open(next)
	d.polled(next, "it answers", nil)
	if ns, err := readNodeState(file); err != nil || ns.Manager != d.url(next) || ns.Given != was || ns.Own != next {
		t.Fatalf("the node file: %+v %v", ns, err)
	}
	d.with(func() {
		if d.enrolled != 1 {
			t.Fatalf("enrolled %d times", d.enrolled)
		}
	})
}

// On a machine started from the boot image, the settings there follow the manager: its screen
// tests the address in use, and the program begins with it when it is started again.
func TestTheBootImagesSettingsFollowTheManager(t *testing.T) {
	d := newDoors(t).quick()
	was, now, public := d.open(""), d.open(""), d.open("")
	d.own = was
	cfg := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(cfg, []byte(`{"mode":"source","manager":"`+d.url(was)+`","enroll":"k1","after_final":"","listen":":7443"}`), 0o600)
	t.Setenv(bootConfigEnv, cfg)
	says := func() (b bootConfig, rest string) {
		j, _ := os.ReadFile(cfg)
		var m map[string]string
		if err := json.Unmarshal(j, &b); err != nil || json.Unmarshal(j, &m) != nil {
			t.Fatalf("half written: %s", j)
		}
		return b, m["mode"] + m["listen"] + b.Enroll
	}
	c := d.node(was, "")
	go c.run()
	d.polled(was, "at the start", func() bool { return d.knows != nil && d.knows.Own == was })
	d.with(func() { d.own, d.public = now, public })
	d.polled(now, "both work", nil)
	if b, rest := says(); b.Manager != d.url(now) || b.ManagerLocal != d.url(now) || b.ManagerPublic != d.url(public) || b.ManagerIP != "" || rest != "source:7443k1" {
		t.Fatalf("after the change: %+v %s", b, rest)
	}
	// Started again: those are where it looks, the present one first.
	if b, _ := says(); strings.Join(managerURLs(b), " ") != d.url(now)+" "+d.url(public) {
		t.Fatalf("started again it looks at %v", managerURLs(b))
	}
	d.shut(now)
	d.polled(public, "the own one is silent", nil)
	if b, _ := says(); b.Manager != d.url(public) || strings.Join(managerURLs(b), " ") != d.url(now)+" "+d.url(public) {
		t.Fatalf("at the public one: %+v", b)
	}
	// Another manager typed on the screen meanwhile stays.
	other := "https://192.0.2.9:8443#sha256=" + strings.Repeat("ab", 32)
	setConfigKeys(cfg, map[string]string{"manager": other, "manager_public": ""})
	d.with(func() { d.public = "" })
	d.polled(public, "it hears of the change", func() bool { return d.knows != nil && d.knows.Public == "" })
	if b, _ := says(); b.Manager != other || b.ManagerPublic != "" {
		t.Fatalf("the typed one is gone: %+v", b)
	}
}

// A node that has not enrolled yet finds the manager too (a service that starts while the
// address in its command is gone).
func TestANodeThatStartsFindsTheManagerAtItsOtherAddress(t *testing.T) {
	d := newDoors(t).quick()
	ln := e2eListen(t)
	own := "https://" + ln.Addr().String()
	ln.Close()
	public := d.open("")
	d.own, d.public = own, public
	c := d.node(own, "")
	c.places.is, c.places.own, c.places.public = "own", own, public // from its node file
	go c.run()
	d.polled(public, "the own one is silent", nil)
}

// A machine whose writes are paused is not written to: the addresses wait.
func TestTheAddressesWaitForThePause(t *testing.T) {
	d := newDoors(t)
	file := filepath.Join(t.TempDir(), "node.json")
	c := d.node("https://192.0.2.1:8443", file)
	if err := writeNodeState(file, &nodeState{Manager: d.url("https://192.0.2.1:8443"), ID: "n1", Secret: "s1"}); err != nil {
		t.Fatal(err)
	}
	pz := newPauseWatch(func() {})
	c.told(manager.Addresses{Own: "https://192.0.2.2:8443"})
	if ns, _ := readNodeState(file); ns.Own != "" || !c.laterPlaces {
		t.Fatalf("written during the pause: %+v", ns)
	}
	pz.gone()
	c.keepPlaces()
	if ns, _ := readNodeState(file); ns.Own != "https://192.0.2.2:8443" || ns.Secret != "s1" || c.laterPlaces {
		t.Fatalf("after the pause: %+v", ns)
	}
}

// What belongs to whom: the address of the install command says which of the manager's a node
// follows; one that is neither (a name, a port that is forwarded) stays the node's own.
func TestWhereANodeBelongs(t *testing.T) {
	d := newDoors(t)
	a := manager.Addresses{Own: "https://192.0.2.1:8443", Public: "https://mgr.example.com:443"}
	b := manager.Addresses{Own: "https://192.0.2.2:8443", Public: "https://198.51.100.7:443"}
	for _, c := range []struct{ given, is, home, others string }{
		{"https://192.0.2.1:8443", "own", b.Own, b.Public + " https://192.0.2.1:8443"},
		{"https://MGR.example.com/", "public", b.Public, b.Own + " https://MGR.example.com"},
		{"https://hcimig.corp.example:8443", "", "https://hcimig.corp.example:8443", b.Own + " " + b.Public},
	} {
		n := d.node(c.given, "")
		n.told(a)
		n.told(b)
		if n.places.is != c.is || n.places.home() != c.home || strings.Join(n.places.but(c.home), " ") != c.others {
			t.Errorf("%s: %q, home %s, others %v", c.given, n.places.is, n.places.home(), n.places.but(c.home))
		}
		n.places.own, n.places.public = "https://192.0.2.1:8443", "https://198.51.100.7:443"
		got := strings.Join(managerAddrs(n), " ")
		if !strings.Contains(got, "192.0.2.1") || !strings.Contains(got, "198.51.100.7") {
			t.Errorf("%s: a network that is shut leaves %s open", c.given, got)
		}
	}
	// Told once, it is where it was installed to be, whatever the addresses become later.
	n := d.node("https://192.0.2.1:8443", "")
	n.told(a)
	if got := strings.Join(n.places.but(a.Public), " "); got != a.Own {
		t.Errorf("the same address twice: %s", got)
	}
	n.told(manager.Addresses{Own: b.Own, Public: "https://192.0.2.1:8443"})
	if n.places.is != "own" || n.places.home() != b.Own {
		t.Errorf("its old address became the public one: %q, home %s", n.places.is, n.places.home())
	}
	// A reader on the manager's own machine stays with the IP, also where the manager has a
	// name, and has that machine itself to fall back to. Only with the manager's own key.
	n = d.node("https://192.0.2.1:8443", "")
	n.besideManager("https://127.0.0.1:8443#sha256=" + strings.Repeat("ab", 32))
	if n.places.is != "" || n.places.also != "" {
		t.Errorf("another key: %+v", n.places)
	}
	n.besideManager(d.url("https://127.0.0.1:8443"))
	n.told(manager.Addresses{Own: "https://hcimig.example.com:8443", IP: "https://192.0.2.2:8443"})
	if got := strings.Join(n.places.but(n.places.home()), " "); n.places.home() != "https://192.0.2.2:8443" || got != "https://hcimig.example.com:8443 https://192.0.2.1:8443 https://127.0.0.1:8443" {
		t.Errorf("beside the manager: home %s, others %s", n.places.home(), got)
	}
	// Without the manager's key a node believes no address, and says that it does not.
	n = newMgrClient("https://192.0.2.1:8443", "code")
	if n.told(b); n.knownPlaces() != nil || n.places.own != "" || n.elsewhere() {
		t.Errorf("without a key: %+v", n.places)
	}
}

// An address that comes and goes is gone back to less and less often.
func TestAnAddressThatComesAndGoes(t *testing.T) {
	d := newDoors(t)
	public := d.open("")
	c := d.node("https://"+closedPort(t), "")
	c.places.is, c.places.own, c.places.public = "own", c.places.given, public
	home := c.places.given
	lost := func() time.Duration {
		t.Helper()
		c.askedOthers, c.heard = time.Time{}, time.Now().Add(-c.waits.silence)
		if !c.elsewhere() || c.at() != public {
			t.Fatalf("not gone over: at %s", c.at())
		}
		return time.Until(c.homeNext).Round(time.Minute)
	}
	back := func(ago time.Duration) {
		c.moveTo(home, "the manager answers there")
		c.homeSince = time.Now().Add(-ago)
	}
	var got []string
	for _, held := range []time.Duration{0, time.Minute, 5 * time.Minute, time.Minute, 2 * time.Hour, time.Minute} {
		if held > 0 {
			back(held)
		}
		got = append(got, fmt.Sprint(lost()))
	}
	if s := strings.Join(got, " "); s != "10m0s 20m0s 40m0s 1h20m0s 10m0s 20m0s" {
		t.Fatalf("asked again after %s", s)
	}
	for i := 0; i < 12; i++ {
		back(time.Minute)
		lost()
	}
	if c.homeWait != c.waits.homeMost {
		t.Fatalf("at the most every %s", c.homeWait)
	}
	// A question without an answer does not make it sooner.
	c.homeNext = time.Time{}
	c.homeward()
	if <-c.homeSaid != "" || time.Until(c.homeNext) < 23*time.Hour {
		t.Fatalf("next question in %s", time.Until(c.homeNext))
	}
}

// When a node asks at the other addresses, and what it makes of the answers.
func TestWhenANodeAsksElsewhere(t *testing.T) {
	d, stranger := newDoors(t), newDoors(t)
	own, public, theirs := "https://"+closedPort(t), d.open(""), stranger.open("")
	c := d.node(own, "")
	c.told(manager.Addresses{Own: own, Public: public})
	silent := time.Now().Add(-2 * c.waits.silence)
	for _, s := range []struct {
		what         string
		heard, asked time.Time
		at           string
	}{
		{"it answered a moment ago", time.Now(), time.Time{}, own},
		{"asked a moment ago", silent, time.Now(), own},
		{"silent", silent, time.Time{}, public},
	} {
		c.heard, c.askedOthers = s.heard, s.asked
		if went := c.elsewhere(); went != (s.at != own) || c.at() != s.at {
			t.Fatalf("%s: %v, at %s", s.what, went, c.at())
		}
	}
	// It stays there until the own one answers, and does not ask at every poll.
	c.homeNext = time.Now().Add(time.Hour)
	if c.homeward(); c.askingHome {
		t.Error("asked before its time")
	}
	c.askingHome = true
	c.homeSaid <- "" // no answer
	if c.homeward(); c.at() != public || c.askingHome {
		t.Errorf("no answer: at %s, asking %v", c.at(), c.askingHome)
	}
	// A word of the manager that its address is another one is followed at once.
	c.homeWait = time.Hour
	if c.told(manager.Addresses{Own: d.open(""), Public: public}); !c.homeNext.IsZero() || c.homeWait != c.waits.homeSoon {
		t.Errorf("told of a new address: asked in %s, then every %s", time.Until(c.homeNext), c.homeWait)
	}

	// Another machine that has the address now is not the manager.
	c = d.node(own, "")
	c.told(manager.Addresses{Own: own, Public: theirs})
	if c.heard = silent; c.elsewhere() || c.at() != own {
		t.Errorf("went to a stranger: %s", c.at())
	}
	c.placesFrom(&nodeState{Given: own, GivenIs: "own", Manager: stranger.url(theirs), Own: theirs})
	if c.at() != own || c.places.own != own {
		t.Errorf("the node file of another manager: at %s, %+v", c.at(), c.places)
	}
}
