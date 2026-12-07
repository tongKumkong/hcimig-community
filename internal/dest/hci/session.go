package hci

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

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

type session struct {
	mu                      sync.Mutex
	base, user, pass, thumb string
	c                       *Client // the signed-in client; nil before the first sign-in
	used                    time.Time
	logins                  int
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

// sharedClient returns a client on the shared session, signing in when
// there is none yet. tl receives this caller's API calls.
func sharedClient(base, user, pass, thumb string, tl *trace.Logger) (*Client, error) {
	reapStart.Do(func() { go reapSessions() })
	key := sessionKey(base, user, pass, thumb)
	sessMu.Lock()
	s := sessions[key]
	if s == nil {
		s = &session{base: base, user: user, pass: pass, thumb: thumb}
		sessions[key] = s
	}
	sessMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c == nil {
		c, err := LoginTraced(base, user, pass, thumb, tl)
		if err != nil {
			return nil, err
		}
		s.c, s.logins = c, s.logins+1
	}
	s.used = time.Now()
	cc := *s.c
	cc.tr, cc.sess = tl, s
	return &cc, nil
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
	if s.c != nil {
		s.c.hc.CloseIdleConnections()
	}
	s.c, s.logins = c, s.logins+1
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
		s.mu.Lock()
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
