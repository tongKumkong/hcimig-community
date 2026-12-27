package iscsi

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Session is a logged-in normal session to one target. It is safe for
// concurrent use.
type Session struct {
	cfg    Config
	isid   [6]byte
	target string
	sem    chan struct{} // QueueDepth slots

	mu     sync.Mutex
	c      *conn
	reconn chan struct{} // not nil while a new login runs
	dead   *LostError    // set when no new login worked; the session is over
	closed bool
	quit   chan struct{} // closed with the session
}

// LostError: the connection of a session was lost and no new login worked
// for as long as Config.Relogin says. The session is over; a new one may
// still work.
type LostError struct {
	Target string
	Tried  time.Duration // for how long
	Cause  error         // what ended the connection
	Err    error         // the last login
}

func (e *LostError) Error() string {
	return fmt.Sprintf("iscsi: the session to %s ended (%v) and logging in again failed for %s: %v", e.Target, e.Cause, e.Tried.Round(time.Second), e.Err)
}

func (e *LostError) Unwrap() error { return e.Err }

// BrokenError: one command ended several connections, one after the other, though
// each new login worked. Perhaps the target cannot answer it, perhaps what serves
// the session is in trouble.
type BrokenError struct {
	Op    string
	LUN   uint64
	Tries int
	Err   error // the last
}

func (e *BrokenError) Error() string {
	return fmt.Sprintf("iscsi: %s on LUN %d ended %d connections, one after the other: %v", e.Op, e.LUN, e.Tries, e.Err)
}

func (e *BrokenError) Unwrap() error { return e.Err }

// The pauses between two logins of a lost session grow from reloginStep to
// reloginStepMax.
var reloginStep = time.Second

const reloginStepMax = 15 * time.Second

// cmdTries: how often one command is given to a new connection before its
// failure counts. A target that moves can cut the first connections again.
const cmdTries = 4

// Discover runs a SendTargets=All discovery session at cfg.Portal and
// returns the targets it lists for this initiator.
func Discover(ctx context.Context, cfg Config) ([]Target, error) {
	cfg, err := cfg.normalized()
	if err != nil {
		return nil, err
	}
	c, err := login(ctx, &cfg, newISID(), true, "")
	if err != nil {
		return nil, err
	}
	defer c.close()
	kvs, err := c.textRequest(ctx, []kv{{"SendTargets", "All"}})
	if err != nil {
		return nil, fmt.Errorf("iscsi: discovery at %s failed: %w", c.addr, err)
	}
	ts := parseSendTargets(kvs)
	if err := c.logout(ctx); err != nil {
		cfg.Logf("iscsi: logging out of the discovery session at %s: %v", c.addr, err)
	}
	return ts, nil
}

// Dial logs in to the target and returns the session. When cfg.Target is
// empty, it runs discovery first and picks the target by cfg.TargetHint.
func Dial(ctx context.Context, cfg Config) (*Session, error) {
	cfg, err := cfg.normalized()
	if err != nil {
		return nil, err
	}
	target := cfg.Target
	if target == "" {
		ts, err := Discover(ctx, cfg)
		if err != nil {
			return nil, err
		}
		if target, err = pickTarget(ts, cfg.TargetHint, cfg.Portal); err != nil {
			return nil, err
		}
		cfg.Logf("iscsi: discovery at %s picked target %s", cfg.Portal, target)
	}
	isid := newISID()
	c, err := login(ctx, &cfg, isid, false, target)
	if err != nil {
		return nil, err
	}
	cfg.Logf("iscsi: logged in to %s at %s (MaxBurstLength %d)", target, c.addr, c.p.maxBurst)
	s := &Session{
		cfg:    cfg,
		isid:   isid,
		target: target,
		sem:    make(chan struct{}, cfg.QueueDepth),
		c:      c,
		quit:   make(chan struct{}),
	}
	return s, nil
}

// TargetName is the name of the target the session is logged in to.
func (s *Session) TargetName() string { return s.target }

// Address is where the session is connected, after any login redirects.
func (s *Session) Address() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.c.addr
}

// Close logs out and closes the connection. Commands still running fail.
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.quit)
	c := s.c
	s.mu.Unlock()
	var err error
	if c.usable() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), s.cfg.Timeout)
		err = c.logout(ctx)
		cancel()
	}
	c.close()
	return err
}

// conn returns a connection to run a command on, logging in again first
// when the current one has ended.
func (s *Session) conn(ctx context.Context) (*conn, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errSessionClosed
	}
	if s.dead != nil {
		err := s.dead
		s.mu.Unlock()
		return nil, err
	}
	c := s.c
	s.mu.Unlock()
	if err := c.usable(); err != nil {
		var ce *connError
		if !errors.As(err, &ce) {
			return nil, err
		}
		return s.reconnect(ctx, c, err)
	}
	return c, nil
}

// reconnect replaces old with a new login: callers that find old ended at
// the same time share it. When none works in time the session is over.
func (s *Session) reconnect(ctx context.Context, old *conn, cause error) (*conn, error) {
	s.mu.Lock()
	for {
		switch {
		case s.closed:
			s.mu.Unlock()
			return nil, errSessionClosed
		case s.dead != nil:
			err := s.dead
			s.mu.Unlock()
			return nil, err
		case s.c != old:
			c := s.c
			s.mu.Unlock()
			return c, nil
		case s.reconn == nil:
			ch := make(chan struct{})
			s.reconn = ch
			go s.relogin(old, cause, ch)
		}
		ch := s.reconn
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		s.mu.Lock()
	}
}

func (s *Session) relogin(old *conn, cause error, ch chan struct{}) {
	old.mu.Lock()
	draining := old.draining != nil
	old.mu.Unlock()
	if draining {
		// The target asked us to log out and that is under way. A new
		// login with the same ISID would end the old session at once, so
		// let the logout finish first.
		t := time.NewTimer(s.cfg.Timeout)
		select {
		case <-old.done:
		case <-t.C:
		}
		t.Stop()
	}
	old.fail(cause)
	s.cfg.Logf("%v; logging in again", cause)
	began := time.Now()
	c, err := s.loginAgain(began)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reconn = nil
	close(ch)
	switch {
	case s.closed:
		if err == nil {
			c.close()
		}
	case err != nil:
		s.dead = &LostError{Target: s.target, Tried: time.Since(began), Cause: cause, Err: err}
	default:
		s.cfg.Logf("iscsi: logged in to %s again at %s, %s after the connection was lost", s.target, c.addr, time.Since(began).Round(100*time.Millisecond))
		s.c = c
	}
}

// loginAgain logs in until it works, the session is closed or
// Config.Relogin has passed since began.
func (s *Session) loginAgain(began time.Time) (*conn, error) {
	for pause := reloginStep; ; {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(maxRedirects+2)*s.cfg.Timeout)
		c, err := login(ctx, &s.cfg, s.isid, false, s.target)
		cancel()
		if err == nil || time.Since(began)+pause > s.cfg.Relogin {
			return c, err
		}
		if pause == reloginStep {
			s.cfg.Logf("iscsi: no new login to %s yet (%v); trying for up to %s", s.target, err, s.cfg.Relogin)
		}
		t := time.NewTimer(pause)
		select {
		case <-t.C:
		case <-s.quit:
			t.Stop()
			return nil, err
		}
		if pause *= 2; pause > reloginStepMax {
			pause = reloginStepMax
		}
	}
}

// exec runs one SCSI command, again on a new login when the connection
// fails. Reads are idempotent, so that is safe.
func (s *Session) exec(ctx context.Context, lun uint64, cdb []byte, buf []byte) (*task, error) {
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-s.sem }()
	c, err := s.conn(ctx)
	if err != nil {
		return nil, err
	}
	for try := 1; ; try++ {
		t, err := c.scsi(ctx, lun, cdb, buf)
		var ce *connError
		if err == nil || ctx.Err() != nil || !errors.As(err, &ce) {
			return t, err
		}
		if try == cmdTries {
			return nil, &BrokenError{Op: opName(cdb), LUN: lun, Tries: try, Err: err}
		}
		if c, err = s.reconnect(ctx, c, err); err != nil {
			return nil, err
		}
	}
}

// chunkBytes is the largest read per command: the negotiated
// MaxBurstLength, at most 1 MiB.
func (s *Session) chunkBytes() int {
	s.mu.Lock()
	n := s.c.p.maxBurst
	s.mu.Unlock()
	if n > 1<<20 {
		n = 1 << 20
	}
	return n
}
