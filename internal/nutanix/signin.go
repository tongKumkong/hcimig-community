package nutanix

// The sign-in to Prism.
//
// Prism takes basic authentication with every call, and for an account of a
// directory (AD) that can mean a question to the directory at every call: one
// that it does not answer in time is a 401, the same answer as for a wrong
// password. So:
//
//   - the session cookies Prism gives are kept and sent with the calls. A
//     session ends; a call refused with a cookie is repeated without, so an
//     ended one costs a call, not an error;
//   - a sign-in that Prism took within the last hour and refuses now is tried
//     again twice while a copy is open, by one caller for all. Not more, and
//     not outside a copy: a directory locks an account after a few refusals,
//     and the password may really have been changed. Outside a copy the reader
//     says it to the manager, which holds the other readers back.

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"sync"
	"sync/atomic"
	"time"
)

// signInFresh: a refusal is asked about again only when the sign-in worked
// this short a time ago.
const signInFresh = time.Hour

// signIn is what a client knows of its sign-in.
type signIn struct {
	copies atomic.Int32 // sessions open (Client.OpenContext)
	okAt   atomic.Int64 // when Prism last took it, in Unix nanoseconds

	mu        sync.Mutex // one caller asks again, the others wait for the outcome
	refusedAt time.Time  // ... and it was refused to the end
	waits     []time.Duration

	cmu sync.Mutex
	jar *cookiejar.Jar
}

// addCookies puts the session's cookies on a request and returns the header
// ("": there is no session).
func (s *signIn) addCookies(req *http.Request) string {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	if s.jar == nil {
		return ""
	}
	for _, k := range s.jar.Cookies(req.URL) {
		req.AddCookie(k)
	}
	return req.Header.Get("Cookie")
}

func (s *signIn) keepCookies(req *http.Request, resp *http.Response) {
	l := resp.Cookies()
	if len(l) == 0 {
		return
	}
	s.cmu.Lock()
	defer s.cmu.Unlock()
	if s.jar == nil {
		s.jar, _ = cookiejar.New(nil) // fails only on options
	}
	s.jar.SetCookies(req.URL, l)
}

// dropCookies forgets the session that sent these cookies, not a newer one.
func (s *signIn) dropCookies(req *http.Request, sent string) {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	if s.jar == nil {
		return
	}
	now := &http.Request{Header: http.Header{}}
	for _, k := range s.jar.Cookies(req.URL) {
		now.AddCookie(k)
	}
	if now.Header.Get("Cookie") == sent {
		s.jar = nil
	}
}

// takenSince: Prism took the sign-in after t.
func (s *signIn) takenSince(t time.Time) bool { return s.okAt.Load() > t.UnixNano() }

// signInAgain: a call begun at asked was refused with 401. True: Prism takes
// the sign-in (again), and the call can be repeated.
func (c *Client) signInAgain(ctx context.Context, asked time.Time) bool {
	s := &c.sign
	if s.copies.Load() < 1 || !s.takenSince(asked.Add(-signInFresh)) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.takenSince(asked) {
		return true
	}
	if s.refusedAt.After(asked) {
		return false
	}
	for _, w := range s.waits {
		c.logf("nutanix: Prism refused the sign-in that it took before; trying it again in %s", w)
		if !sleepCtx(ctx, w) {
			return false
		}
		if _, err := c.callOnce(ctx, "GET", v2Base, "/cluster", nil, nil, nil); !IsStatus(err, 401) {
			return true
		}
	}
	s.refusedAt = time.Now()
	return false
}

// signInTries: how often one call is repeated after signInAgain said yes.
const signInTries = 3
