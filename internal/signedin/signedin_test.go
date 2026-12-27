package signedin

import (
	"encoding/binary"
	"testing"
	"time"
)

// How many people are signed in, and for how long nobody did anything.
func TestSignedIn(t *testing.T) {
	const now = uint64(134110944000000000) // a FILETIME in 2025
	info := func(last uint64) []byte {
		b := make([]byte, wtsInfoLen)
		binary.LittleEndian.PutUint64(b[wtsLastInput:], last)
		binary.LittleEndian.PutUint64(b[wtsLogon:], now-3*3600*10000000)
		binary.LittleEndian.PutUint64(b[wtsNow:], now)
		return b
	}
	ago := func(d time.Duration) []byte { return info(now - uint64(d/100)) }
	services := winSession{id: 0, state: wtsDisconnected}
	signInScreen := winSession{id: 1, state: wtsActive, info: ago(0)}
	at := func(id uint32, state int32, info []byte) winSession {
		return winSession{id: id, state: state, user: true, info: info}
	}
	for _, c := range []struct {
		name   string
		ss     []winSession
		people int
		idle   time.Duration
	}{
		{"nobody", []winSession{services, signInScreen, {id: 65536, state: 6}}, 0, 0},
		{"one at work", []winSession{services, at(1, wtsActive, ago(2*time.Minute))}, 1, 2 * time.Minute},
		{"several, the last one counts", []winSession{at(1, wtsActive, ago(9*time.Hour)), at(3, wtsDisconnected, ago(time.Minute)), at(4, wtsActive, ago(time.Hour))}, 3, time.Minute},
		{"one of them not known", []winSession{at(1, wtsActive, info(0)), at(2, wtsDisconnected, ago(72*time.Hour))}, 2, -1},
		{"an older Windows", []winSession{at(1, wtsActive, nil)}, 1, -1},
		{"a shorter answer", []winSession{at(1, wtsActive, ago(time.Minute)[:200])}, 1, -1},
		{"a time ahead of now", []winSession{at(1, wtsActive, info(now+600000000))}, 1, -1},
		{"no time at all", []winSession{at(1, wtsActive, make([]byte, wtsInfoLen))}, 1, -1},
	} {
		if got := signedIn(c.ss); got.People != c.people || got.Idle != c.idle {
			t.Errorf("%s: %+v, want %d people, idle %s", c.name, got, c.people, c.idle)
		} else if len(got.Since) != c.people || c.name == "one at work" && got.Since[1] != 3*time.Hour || c.name == "an older Windows" && got.Since[1] >= 0 {
			t.Errorf("%s: signed in since %v", c.name, got.Since)
		}
	}
}
