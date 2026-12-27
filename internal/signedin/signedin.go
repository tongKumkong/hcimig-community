// Package signedin says who works on this Windows: how many people are signed in,
// since when, and for how long none of them has touched keyboard or mouse. Nothing
// else about them: that a session has a user's name is looked at, the name itself
// is not kept.
package signedin

import (
	"encoding/binary"
	"time"
)

// State is that. Idle is negative where Windows does not say it.
type State struct {
	People int
	Idle   time.Duration
	// Since: by session, how long ago that person signed in; negative: not told.
	Since map[uint32]time.Duration
}

// winSession is one of Windows' sessions, as it was read.
type winSession struct {
	id    uint32
	state int32  // WTS_CONNECTSTATE_CLASS
	user  bool   // it has a user's name
	info  []byte // its WTSINFOW; nil: not told
}

const (
	wtsActive       = 0
	wtsDisconnected = 4 // signed in still, the window to it closed
	// WTSINFOW is the same for 32 and 64 bit: eight 32-bit numbers, three
	// names (32, 17 and 21 UTF-16 units), and from the next multiple of eight
	// on five times: connect, disconnect, last input, logon, now.
	wtsInfoLen   = 216
	wtsLastInput = 192
	wtsLogon     = 200
	wtsNow       = 208
)

func signedIn(ss []winSession) State {
	out := State{Since: map[uint32]time.Duration{}}
	known := true
	for _, s := range ss {
		// Session 0 is the services'; one without a name shows the sign-in
		// screen.
		if s.id == 0 || !s.user || s.state != wtsActive && s.state != wtsDisconnected {
			continue
		}
		out.Since[s.id] = agoOf(s.info, wtsLogon)
		d := agoOf(s.info, wtsLastInput)
		if known = known && d >= 0; out.People == 0 || d < out.Idle {
			out.Idle = d
		}
		out.People++
	}
	if !known {
		out.Idle = -1 // the one that is not known may be at work now
	}
	return out
}

// agoOf: how long ago one of a session's times is, such as its last input; -1: not
// told. (Some Windows leave that one empty for the screen of the computer itself.)
func agoOf(info []byte, at int) time.Duration {
	if len(info) < wtsInfoLen {
		return -1
	}
	then, now := binary.LittleEndian.Uint64(info[at:]), binary.LittleEndian.Uint64(info[wtsNow:])
	const year = 365 * 24 * 3600 * 10000000 // in FILETIME's 100 ns
	if then < 400*year || now < then || now-then > 10*year {
		return -1 // no time between the year 2001 and now
	}
	return time.Duration(now-then) * 100
}
