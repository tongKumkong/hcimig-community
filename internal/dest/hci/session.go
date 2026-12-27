package hci

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/trace"
)

// One signed-in session per HCI and account.
//
// The manager builds a driver for every question it asks a destination,
// and every driver used to sign in anew: a creation cost 4 extra calls, the
// guest-tools question every 30 s per VM 4 of its 5 calls, and a thousand
// creations a thousand sessions. Drivers now share one session per HCI
// address, account, password and certificate fingerprint. Each driver gets
// a copy of the client with its own record (trace), sharing the session's
// connections and token. When HCI answers 401 the session signs in again
// once (whichever caller sees it first) and the call is repeated.
//
// Signing out: no sign-out call of HCI is known to this driver (none was
// seen on the lab). A session not used for sessionIdle is dropped here and
// its connections closed; HCI ends it by its own timeout.

const sessionIdle = 10 * time.Minute

// How long a VM that HCI has shown as off, or as running, counts as that when hcimig has
// ordered nothing else since. A look takes HCI 2 s, often with the source off. A system can go
// off by itself.
const (
	offKnown = 10 * time.Minute
	onKnown  = time.Minute
)

// seenPower is what HCI said of a VM's power, and when.
type seenPower struct {
	state, node string
	at          time.Time
}

type session struct {
	mu                      sync.Mutex
	base, user, pass, thumb string
	c                       *Client // the signed-in client; nil before the first sign-in
	used                    time.Time
	logins                  int
	power                   map[string]seenPower             // by VM
	lists                   askonce.Answers[json.RawMessage] // what creations share (shared.go)
	vms                     askonce.Answers[[]VMBrief]       // vmsNow
}

var (
	sessMu    sync.Mutex
	sessions  = map[string]*session{}
	reapStart sync.Once
)

func sessionKey(base, user, pass, thumb string) string {
	h := sha256.Sum256([]byte(base + "\x00" + user + "\x00" + pass + "\x00" + thumb))
	return hex.EncodeToString(h[:])
}

// SignIn is Shared, and signs in whatever session there is: the caller asks whether HCI takes
// the account. The others go on with the new session.
func SignIn(base, user, pass, thumb string, tl *trace.Logger) (c *Client, signedIn bool, err error) {
	if c, err = LoginTraced(base, user, pass, thumb, tl); err != nil {
		return nil, true, err
	}
	s := sessionOf(base, user, pass, thumb)
	s.mu.Lock()
	s.took(c)
	s.mu.Unlock()
	c, _, err = shared(base, user, pass, thumb, tl)
	return c, true, err
}

// Shared is a client on the session that all share who ask this HCI with this account, for
// what the manager asks without a driver. signedIn: this call had to sign in for it.
func Shared(base, user, pass, thumb string, tl *trace.Logger) (c *Client, signedIn bool, err error) {
	return shared(base, user, pass, thumb, tl)
}

// sharedClient returns a client on the shared session, signing in when
// there is none yet. tl receives this caller's API calls.
func sharedClient(base, user, pass, thumb string, tl *trace.Logger) (*Client, error) {
	c, _, err := shared(base, user, pass, thumb, tl)
	return c, err
}

func sessionOf(base, user, pass, thumb string) *session {
	reapStart.Do(func() { go reapSessions() })
	key := sessionKey(base, user, pass, thumb)
	sessMu.Lock()
	defer sessMu.Unlock()
	s := sessions[key]
	if s == nil {
		s = &session{base: base, user: user, pass: pass, thumb: thumb}
		sessions[key] = s
	}
	return s
}

// took puts a new sign-in in place of the one there was. s.mu held.
func (s *session) took(c *Client) {
	if s.c != nil {
		s.c.hc.CloseIdleConnections()
	}
	s.c, s.logins, s.used = c, s.logins+1, time.Now()
}

func shared(base, user, pass, thumb string, tl *trace.Logger) (cl *Client, signedIn bool, err error) {
	s := sessionOf(base, user, pass, thumb)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c == nil {
		c, err := LoginTraced(base, user, pass, thumb, tl)
		if err != nil {
			return nil, true, err
		}
		s.took(c)
		signedIn = true
	}
	s.used = time.Now()
	cc := *s.c
	cc.tr, cc.sess = tl, s
	return &cc, signedIn, nil
}

// sawPower keeps what HCI said of a VM's power, and on which node it runs; "": an order that
// changes it goes out.
func (c *Client) sawPower(vmid, state, node string) {
	if c.sess == nil {
		return
	}
	c.sess.mu.Lock()
	defer c.sess.mu.Unlock()
	if c.sess.power == nil {
		c.sess.power = map[string]seenPower{}
	}
	for id, p := range c.sess.power {
		if time.Since(p.at) > offKnown {
			delete(c.sess.power, id)
		}
	}
	c.sess.power[vmid] = seenPower{state, node, time.Now()}
}

// power: "stopped" or "running" when that is known without asking HCI, else "".
func (c *Client) power(vmid string) (state, node string) {
	if c.sess == nil {
		return "", ""
	}
	c.sess.mu.Lock()
	defer c.sess.mu.Unlock()
	p := c.sess.power[vmid]
	if ago := time.Since(p.at); p.state == "stopped" && ago < offKnown || p.state == "running" && ago < onKnown {
		return p.state, p.node
	}
	return "", ""
}

// current: the session's client and token now.
func (s *session) current() (*http.Client, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used = time.Now()
	if s.c == nil {
		return nil, ""
	}
	return s.c.hc, s.c.csrf
}

// renew signs in again unless another caller already did since stale was
// the token. tl records the sign-in.
func (s *session) renew(stale string, tl *trace.Logger) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c != nil && s.c.csrf != stale {
		return nil
	}
	c, err := LoginTraced(s.base, s.user, s.pass, s.thumb, tl)
	if err != nil {
		return err
	}
	s.took(c)
	return nil
}

func reapSessions() {
	for range time.Tick(time.Minute) {
		dropIdle(time.Now().Add(-sessionIdle))
	}
}

func dropIdle(before time.Time) {
	sessMu.Lock()
	defer sessMu.Unlock()
	for k, s := range sessions {
		if !s.mu.TryLock() {
			continue // in use: perhaps a sign-in to an HCI that does not answer
		}
		if s.used.Before(before) {
			if s.c != nil {
				s.c.hc.CloseIdleConnections()
			}
			delete(sessions, k)
		}
		s.mu.Unlock()
	}
}

// signIns: how many times all sessions signed in (tests).
func signIns() int {
	sessMu.Lock()
	defer sessMu.Unlock()
	n := 0
	for _, s := range sessions {
		s.mu.Lock()
		n += s.logins
		s.mu.Unlock()
	}
	return n
}
