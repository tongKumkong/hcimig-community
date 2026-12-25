package source

// Shadow copies that Windows drops while a copy reads them.
//
// Windows keeps what a volume held before each write in a storage area. When
// that area reaches its limit, or cannot grow as fast as the machine writes,
// Windows drops the volume's shadow copies, the one a copy reads among them
// (System log, source volsnap, events 36 and 25). The copy ends there and
// nothing goes over as zeros (transfer.SourceGoneError); the next one makes a
// new shadow copy and goes on where this one stopped.
//
// The first copy of a big, busy volume can take days, and a storage area with
// a limit does not last that long however often it is tried. So after two such
// losses the volume is read while Windows runs, by the record of writes, until
// one copy got through. The copies after it read only what was written since
// and take minutes: they use a shadow copy again, and the final copy does in
// any case. What was read from the running volume while it changed is in the
// record, so the final copy reads it again.

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"hcimig/internal/proto"
	"hcimig/internal/transfer"
)

// shadowDropped: what takes a shadow copy away while it is read.
const shadowDropped = "Windows drops a volume's shadow copies by itself when their storage area is full or cannot grow in time (System log, source volsnap, events 36 and 25); a backup program can remove them too"

// shadowLossesMax: so many copies may lose the shadow copy of a volume before
// the copies ahead of the cutover read it while Windows runs.
const shadowLossesMax = 2

// lostShadows counts the losses by volume, for as long as this program runs
// (as the record of writes does, which the way around them needs).
type lostShadows struct {
	mu sync.Mutex
	by map[string]lostShadow // by lower-case volume name
}

type lostShadow struct {
	times int
	room  string // what the storage area may hold, as Windows said at the last loss
}

var shadowLosses lostShadows

// lost counts one more loss and returns the line for the copy's record.
func (l *lostShadows) lost(vol, label, room string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.by == nil {
		l.by = map[string]lostShadow{}
	}
	k := strings.ToLower(vol)
	n := l.by[k].times + 1
	l.by[k] = lostShadow{times: n, room: room}
	s := "Windows dropped the shadow copy of " + label + " while it was read" + paren(room) + ". The next copy makes a new one"
	if n >= shadowLossesMax {
		s = fmt.Sprintf("Windows dropped the shadow copy of %s while it was read, for the %s time%s. Until a copy got through, %s is read while Windows runs", label, nth(n), paren(room), label)
	}
	return s + ". To keep shadow copies longer, give them more room: vssadmin list shadowstorage, then vssadmin resize shadowstorage"
}

// liveError: why this pass makes no shadow copy of a volume and reads it while
// Windows runs, although the final copy will have one.
type liveError struct{ why string }

func (e *liveError) Error() string { return e.why }

// live: nil, or why this pass reads the volume while Windows runs.
func (l *lostShadows) live(vol string, final bool) *liveError {
	l.mu.Lock()
	defer l.mu.Unlock()
	was := l.by[strings.ToLower(vol)]
	if final || was.times < shadowLossesMax {
		return nil
	}
	return &liveError{fmt.Sprintf("Windows dropped its shadow copy during %d copies%s; the final copy reads what was written since then from a shadow copy", was.times, paren(was.room))}
}

// copied: a copy got through. The volumes it read while Windows ran are read
// from a shadow copy again from now on, and one more loss is enough to go back.
func (l *lostShadows) copied() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, v := range l.by {
		if v.times >= shadowLossesMax {
			v.times = shadowLossesMax - 1
			l.by[k] = v
		} else {
			delete(l.by, k)
		}
	}
}

func paren(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

func nth(n int) string {
	switch n {
	case 2:
		return "second"
	case 3:
		return "third"
	}
	return strconv.Itoa(n) + "th"
}

// later notes a volume that is read while Windows runs because of err, when
// that is only because its shadow copies do not last through a long copy: the
// cutover is not held for it (ShadowNote.Later).
func (n *ShadowNote) later(label string, err error) bool {
	var le *liveError
	if !errors.As(err, &le) {
		return false
	}
	n.Later = append(n.Later, label)
	return true
}

// shadowRoomScript lists the shadow copy storage areas: one line each, with
// the volume they are for, and the bytes they use, hold and may hold.
const shadowRoomScript = proto.PSSay + `$ErrorActionPreference='Stop'
foreach($s in Get-WmiObject Win32_ShadowStorage){ Say ('AREA|' + $s.Volume + '|' + $s.UsedSpace + '|' + $s.AllocatedSpace + '|' + $s.MaxSpace) }`

// parseShadowRoom reads that list for one volume: "its storage area may hold
// 320.0 MiB"; "" when Windows did not say, or sets no limit.
func parseShadowRoom(out, vol string) string {
	guid := volumeGUID(vol)
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimSpace(line), "|")
		if len(f) != 5 || f[0] != "AREA" || guid == "" || !strings.Contains(strings.ToLower(f[1]), strings.ToLower(guid)) {
			continue
		}
		// No limit is the largest number there is.
		if max, err := strconv.ParseUint(f[4], 10, 64); err == nil && max > 0 && max < 1<<60 {
			return "its storage area may hold " + transfer.Human(int64(max))
		}
	}
	return ""
}
