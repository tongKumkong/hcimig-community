package main

// Where the manager is.
//
// An agent is installed with one address of its manager: the manager's own one, or at
// another site its public one. Neither has to stay: a line gets another public address,
// the manager moves to another network, a VPN between two sites ends. Until 2026-12-26
// an agent that knew a number went on calling it for ever, and somebody had to run the
// install command again on each machine of each site.
//
// Now the manager says with the answer to a poll at which addresses it is reached
// (manager.Addresses), and its nodes keep them. A node
//
//   - asks the others when the one in use has not answered for a minute, and goes on at
//     the first that does;
//   - goes to the one it belongs to as soon as that one answers: the manager's present
//     address of the kind it was installed with. So when a person changes an address in
//     hcimig, the machines move by themselves while the old one still works.
//
// Who answers there must hold the manager's key, the one of the install command. A node
// that was not given one asks nobody and believes nobody. The question itself carries no
// credential.

import (
	"encoding/json"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// addrWaits is how long a node waits before it looks for its manager at another address, and
// before it goes back to the one it belongs to.
type addrWaits struct {
	// silence: an address that has not answered for so long is not waited for alone.
	// Shorter than what a source takes back by itself without its manager: a pause of its
	// writes, a network that is shut (pauseNoContact).
	silence time.Duration
	// askAgain: until the others are asked again.
	askAgain time.Duration
	// While a node uses another address than the one it belongs to, it asks that one: at
	// once and soon again (homeSoon, doubled) after a word of the manager that it has
	// changed, every homeward after it had fallen silent, and half as often each time
	// that it did so within homeHeld of the return, up to homeMost.
	homeSoon, homeward, homeHeld, homeMost time.Duration
}

var usualWaits = addrWaits{
	silence: time.Minute, askAgain: 2 * time.Minute,
	homeSoon: 15 * time.Second, homeward: 10 * time.Minute, homeHeld: time.Hour, homeMost: 24 * time.Hour,
}

// mgrPlaces is what a node knows of the manager's addresses, each "https://host:port".
type mgrPlaces struct {
	given           string // the one it was started with
	is              string // which of the manager's that was: "own", "ip", "public", or "" for neither
	own, ip, public string // as the manager says them (manager.Addresses)
	also            string // the last one to try: a reader on the manager's own machine has it
}

// home is the address the node belongs to.
func (p *mgrPlaces) home() string {
	switch {
	case p.is == "ip" && p.ip != "":
		return p.ip
	case (p.is == "own" || p.is == "ip") && p.own != "":
		return p.own
	case p.is == "public" && p.public != "":
		return p.public
	}
	return p.given
}

// but: every address except one, home first.
func (p *mgrPlaces) but(one string) (l []string) {
next:
	for _, a := range []string{p.home(), p.own, p.ip, p.public, p.given, p.also} {
		if a == "" || sameAddr(a, one) {
			continue
		}
		for _, had := range l {
			if sameAddr(a, had) {
				continue next
			}
		}
		l = append(l, a)
	}
	return l
}

// sameAddr: a and b name the same host and port.
func sameAddr(a, b string) bool {
	x, y := hostPort(a), hostPort(b)
	return x != "" && x == y
}

// hostPort of "https://Host/": "host:443".
func hostPort(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// hostName: the name or IP address in the address s, as it is dialled.
func hostName(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// at is the address in use.
func (c *mgrClient) at() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.base
}

// pinnedAt is the same with the manager's key, as other programs take it.
func (c *mgrClient) pinnedAt() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return firstNonEmpty(c.pinned, c.base)
}

// heardIt: the manager answered, whatever it said.
func (c *mgrClient) heardIt() {
	c.mu.Lock()
	c.heard = time.Now()
	c.mu.Unlock()
}

// placesFrom goes on with what the node file ns says: the address in use last. Not when
// the program is started with another one than when that file was written: then a person
// gave it that.
func (c *mgrClient) placesFrom(ns *nodeState) {
	if sameAddr(ns.Given, c.places.given) && c.startAt(ns.Manager) {
		c.places.is, c.places.own, c.places.ip, c.places.public = ns.GivenIs, ns.Own, ns.OwnIP, ns.Public
		c.names.known(hostName(c.base), ns.At)
	}
}

// startAt begins at u, another address of the same manager (with its key): a reader goes on
// where its collector or host found it.
func (c *mgrClient) startAt(u string) bool {
	at, key := proto.SplitPin(u)
	if at = strings.TrimRight(at, "/"); at == "" || key == "" || key != c.pin {
		return false
	}
	c.base, c.pinned = at, at+"#sha256="+key
	return true
}

// besideManager: this reader runs on the manager's own machine. It belongs to the IP there,
// whatever name the manager has, and finds it at u (this machine itself) when that IP is
// another one.
func (c *mgrClient) besideManager(u string) {
	if at, key := proto.SplitPin(u); at != "" && key == c.pin {
		c.places.is, c.places.also = "ip", strings.TrimRight(at, "/")
	}
}

// putPlaces writes them into ns. c.mu held.
func (c *mgrClient) putPlaces(ns *nodeState) {
	ns.Manager, ns.At = firstNonEmpty(c.pinned, c.base), c.names.last(hostName(c.base))
	if c.pin != "" {
		ns.Given, ns.GivenIs, ns.Own, ns.OwnIP, ns.Public = c.places.given, c.places.is, c.places.own, c.places.ip, c.places.public
	}
}

// keepPlaces writes them to the node file, or, while this machine's writes are paused, as
// soon as they go on (see takeSecret). Used by the goroutine of loop only.
func (c *mgrClient) keepPlaces() {
	c.keepInImage()
	c.laterPlaces = false
	if c.nodeFile == "" || c.leaving.Load() {
		return
	}
	if writesArePaused() {
		c.laterPlaces = true
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ns, err := readNodeState(c.nodeFile)
	if err != nil {
		return // removed, or never written: the next enrolment writes it
	}
	c.putPlaces(ns)
	if err := writeNodeState(c.nodeFile, ns); err != nil {
		logf("keeping the manager's addresses in %s: %v", c.nodeFile, err)
	}
}

// bootConfigEnv: the settings of the boot image that this program was started from. They are
// in memory there.
const bootConfigEnv = "HCIMIG_BOOT_CONFIG"

// keepInImage writes them into those settings. The machine's screen shows and tests the
// address that stands there, and the program begins with it when it is started again: with
// the one of the image it would look for the manager where it was before, and the screen said
// "no answer" of a machine that was connected (the lab, 2026-12-26).
func (c *mgrClient) keepInImage() {
	f := os.Getenv(bootConfigEnv)
	if f == "" || c.pin == "" || c.leaving.Load() {
		return
	}
	var b bootConfig
	if j, err := os.ReadFile(f); err != nil || json.Unmarshal(j, &b) != nil {
		return
	}
	if _, key := proto.SplitPin(b.Manager); key != c.pin {
		return // somebody typed another manager there
	}
	c.mu.Lock()
	set := map[string]string{"manager": c.pinned}
	if p := c.places; p.own != "" {
		for k, u := range map[string]string{"manager_local": p.own, "manager_ip": p.ip, "manager_public": p.public} {
			if set[k] = u; u != "" {
				set[k] += "#sha256=" + c.pin
			}
		}
	}
	c.mu.Unlock()
	if err := setConfigKeys(f, set); err != nil {
		logf("keeping the manager's addresses in %s: %v", f, err)
	}
}

// knownPlaces is what the node says with a poll; nil: it goes by the one address.
func (c *mgrClient) knownPlaces() *manager.Addresses {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pin == "" {
		return nil
	}
	return &manager.Addresses{Own: c.places.own, IP: c.places.ip, Public: c.places.public}
}

// told takes the manager's word on its addresses.
func (c *mgrClient) told(a manager.Addresses) {
	if c.pin == "" || a.Own == "" {
		return
	}
	c.mu.Lock()
	p := &c.places
	was := p.home()
	p.own, p.ip, p.public = a.Own, a.IP, a.Public
	switch {
	case p.is != "":
	case sameAddr(p.given, a.Own) || sameAddr(p.given, a.IP):
		p.is = "own" // by its IP too: where the manager has a name, that is the better way
	case sameAddr(p.given, a.Public):
		p.is = "public"
	}
	home := p.home()
	c.mu.Unlock()
	if !sameAddr(was, home) {
		c.homeWait, c.homeNext = c.waits.homeSoon, time.Time{} // asked at once
		tl().Event(trace.Info, "manager.address", "the manager's address for this machine is "+hostPort(home)+" now, and was "+hostPort(was)+": this program goes there as soon as it answers", trace.F{"now": home, "was": was})
	}
	c.keepPlaces()
}

// elsewhere asks for the manager at its other addresses once the one in use has not
// answered for waits.silence, that one with them, and goes on at the first that does. false:
// none does, or it is not time. Used by the goroutine of loop only.
func (c *mgrClient) elsewhere() bool {
	now := time.Now()
	c.mu.Lock()
	at, home, others, quiet := c.base, c.places.home(), c.places.but(c.base), now.Sub(c.heard)
	c.mu.Unlock()
	if c.pin == "" || len(others) == 0 || quiet < c.waits.silence || now.Sub(c.askedOthers) < c.waits.askAgain {
		return false
	}
	c.askedOthers = now
	to := firstToAnswer(append([]string{at}, others...), func(u string) error { return managerAnswers(u + "#sha256=" + c.pin) })
	if to == "" || to == at {
		return to == at // there it is again
	}
	if sameAddr(at, home) {
		if c.homeWait *= 2; c.homeWait < c.waits.homeward || now.Sub(c.homeSince) >= c.waits.homeHeld {
			c.homeWait = c.waits.homeward
		} else if c.homeWait > c.waits.homeMost {
			c.homeWait = c.waits.homeMost
		}
		c.homeNext = now.Add(c.homeWait)
	}
	c.moveTo(to, "the manager did not answer at "+hostPort(at)+" for "+quiet.Round(time.Second).String())
	return true
}

// firstToAnswer asks all of them at once and gives the first of the list that answers.
func firstToAnswer(l []string, ask func(string) error) string {
	said := make([]chan error, len(l))
	for i := range l {
		i := i
		said[i] = make(chan error, 1)
		go func() { said[i] <- ask(l[i]) }()
	}
	for i := range l {
		if <-said[i] == nil {
			return l[i]
		}
	}
	return ""
}

// homeward asks, while another address is in use, whether the one this node belongs to
// answers, and goes there when it does. It waits for nothing: the question runs beside the
// polls. Used by the goroutine of loop only.
func (c *mgrClient) homeward() {
	now := time.Now()
	c.mu.Lock()
	at, home := c.base, c.places.home()
	c.mu.Unlock()
	if c.pin == "" || sameAddr(at, home) {
		return
	}
	select {
	case got := <-c.homeSaid:
		c.askingHome = false
		if got != "" && sameAddr(got, home) {
			c.homeSince = now
			c.moveTo(home, "the manager answers there")
			return
		}
	default:
	}
	if c.askingHome || now.Before(c.homeNext) {
		return
	}
	if c.homeWait == 0 {
		c.homeWait = c.waits.homeward
	}
	c.askingHome, c.homeNext = true, now.Add(c.homeWait)
	if c.homeWait < c.waits.homeward {
		if c.homeWait *= 2; c.homeWait > c.waits.homeward {
			c.homeWait = c.waits.homeward
		}
	}
	go func() {
		if managerAnswers(home+"#sha256="+c.pin) != nil {
			c.homeSaid <- ""
			return
		}
		c.homeSaid <- home
	}()
}

// moveTo uses the address u from now on. The node stays who it is: nothing is enrolled.
func (c *mgrClient) moveTo(u, why string) {
	c.mu.Lock()
	was := c.base
	c.base, c.pinned, c.heard = u, u+"#sha256="+c.pin, time.Now()
	c.mu.Unlock()
	c.hc.CloseIdleConnections()
	if c.logs != nil {
		c.logs.CloseIdleConnections()
	}
	tl().Event(trace.Info, "manager.address", why+": this program calls it at "+hostPort(u)+" from now on", trace.F{"now": u, "was": was})
	c.keepPlaces()
	if c.moved != nil {
		c.moved(c.pinnedAt()) // the readers that are started from now on
	}
}
