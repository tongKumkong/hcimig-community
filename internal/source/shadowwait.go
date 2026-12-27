package source

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"hcimig/internal/transfer"
)

// What passes by itself is waited for.
//
// Windows makes one shadow copy at a time and refuses a second caller
// (0x80042316). On a large volume the first one needs minutes, and backups
// run at night, as cutovers do. Until 2026-12-24 a copy tried twice, 10 s
// apart, and then read every volume while Windows wrote to it: the final copy
// too, whose file table and free map are then from different moments. A disk
// too busy for a shadow copy (0x80042313, 0x80042314) got the same 10 s,
// where Microsoft's advice is some minutes, up to three times.
//
// Now a copy asks again until the other program is done, for as long as a
// backup's shadow copy may take, and gives a busy disk three tries some
// minutes apart. A final copy waits less by itself, because the machine's
// users may be waiting with it: the manager tries it again (manager/held.go),
// and asks before a service is stopped for it (Busy). A final copy that has no
// shadow copy of a volume the copy before had one of does not read at all
// (missed).

// First values.
const (
	// shadowRetryWait: a writer that was busy (a freeze that ran out) is
	// usually free a moment later.
	shadowRetryWait = 10 * time.Second
	shadowAskEvery  = 15 * time.Second
	shadowBusyMost  = 20 * time.Minute
	shadowBusyFinal = 3 * time.Minute
	// shadowBusyVain: the copy before waited in vain, and so may this one.
	shadowBusyVain = time.Minute
)

// The waits before the second and the third try on a machine too busy for a
// shadow copy.
var (
	shadowSlowWaits = []time.Duration{2 * time.Minute, 5 * time.Minute}
	shadowSlowFinal = []time.Duration{10 * time.Second, 20 * time.Second}
)

// shadowVain: the last wait of this program ended without a shadow copy. A
// machine whose shadow copy service hangs is not waited for at every copy.
var shadowVain atomic.Bool

// shadowWait is one copy's patience.
type shadowWait struct {
	final   bool
	say     func(string)
	stopped func() bool
	// rest is told when a wait begins and when it is over: nothing is asked
	// of Windows meanwhile.
	rest  func(resting bool)
	now   func() time.Time
	sleep func(time.Duration)
	vain  *atomic.Bool
	// until: the wait for another program ends here, for all volumes of the
	// copy together. Zero: it has not begun.
	until time.Time
	// gaveUp: another program was still at it then.
	gaveUp bool
}

func newShadowWait(final bool, say func(string), stopped func() bool) *shadowWait {
	if stopped == nil {
		stopped = func() bool { return false }
	}
	return &shadowWait{final: final, say: say, stopped: stopped, rest: func(bool) {}, now: time.Now, sleep: time.Sleep, vain: &shadowVain}
}

// pause waits; false when the copy was stopped meanwhile.
func (w *shadowWait) pause(d time.Duration) bool {
	w.rest(true)
	defer w.rest(false)
	for end := w.now().Add(d); !w.stopped(); {
		left := end.Sub(w.now())
		if left <= 0 {
			return true
		}
		if left > time.Second {
			left = time.Second
		}
		w.sleep(left)
	}
	return false
}

// free waits while ask answers that another program is making its shadow
// copy; err is the answer met before. It gives the last answer.
func (w *shadowWait) free(err error, ask func() error) error {
	if !shadowBusy(err) {
		return err
	}
	t0 := w.now()
	if w.until.IsZero() {
		most := shadowBusyMost
		if w.final {
			most = shadowBusyFinal
		}
		if w.vain.Load() {
			most = shadowBusyVain
		}
		w.until = t0.Add(most)
	}
	for said := false; shadowBusy(err); {
		left := w.until.Sub(w.now())
		if left <= 0 {
			w.gaveUp = true
			w.vain.Store(true)
			return err
		}
		if !said {
			said = true
			w.say(fmt.Sprintf("waiting for another program's shadow copy (a backup?): Windows makes one at a time. Asked again every %s, until %s at the latest", shadowAskEvery, w.until.UTC().Format("15:04:05 UTC")))
		}
		if left > shadowAskEvery {
			left = shadowAskEvery
		}
		if !w.pause(left) {
			return err
		}
		if err = ask(); !shadowBusy(err) {
			w.say(fmt.Sprintf("the other program's shadow copy is made (waited %s): this copy goes on with its own", w.now().Sub(t0).Round(time.Second)))
		}
	}
	return err
}

// slowWait: how long to wait before try number next on a machine too busy for
// a shadow copy; false when there is no such try.
func (w *shadowWait) slowWait(next int) (time.Duration, bool) {
	waits := shadowSlowWaits
	if w.final {
		waits = shadowSlowFinal
	}
	if next-2 >= len(waits) || w.vain.Load() {
		return 0, false
	}
	return waits[next-2], true
}

// askShadow begins an empty shadow copy set and gives it up at once: Windows
// refuses it while another program is making one. No writer is asked and
// nothing is frozen.
func askShadow(open vssOpener) error {
	s, err := open(false)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.Start()
}

// shadowAsked: a question of askShadowFor is out.
var shadowAsked atomic.Bool

// askShadowFor is askShadow for one who cannot wait longer than most (0: as
// long as the calls may take). No answer by then is an answer, too: the service
// hangs, or another program keeps it busy. The question is left to itself, and
// the next one is not put beside it.
func askShadowFor(open vssOpener, most time.Duration) error {
	if most <= 0 {
		return askShadow(open)
	}
	if !shadowAsked.CompareAndSwap(false, true) {
		return &errNoAnswer{}
	}
	back := make(chan error, 1)
	go func() {
		err := askShadow(open)
		shadowAsked.Store(false)
		back <- err
	}()
	t := time.NewTimer(most)
	defer t.Stop()
	select {
	case err := <-back:
		return err
	case <-t.C:
		return &errNoAnswer{most}
	}
}

// errOpenStopped: the copy was stopped while its source was being opened.
var errOpenStopped = errors.New("the copy was stopped while it waited for a shadow copy")

const anotherShadow = "it is making its shadow copy (a backup?), and Windows makes one at a time"

// busyError is shadowBusy's answer to a copy that has not touched the machine
// yet (nil: nothing in its way).
func busyError(err error) error {
	if !shadowBusy(err) {
		return nil
	}
	return fmt.Errorf("%s: %s (%v). Nothing was read, and nothing was done to this machine", transfer.HeldText, anotherShadow, err)
}

// missed: this final copy would read volumes while Windows writes to them that
// the copy before it read from a shadow copy (need, by label). It then does
// not read: at this point the source still does its work, and a cutover that
// did not happen can be started again. busy: only because another program was
// making its shadow copy.
func (n *ShadowNote) missed(need []string, busy bool) error {
	live := n.liveOf(need)
	if len(live) == 0 {
		return nil
	}
	why := "no shadow copy of " + strings.Join(live, "; ")
	if busy {
		why = transfer.HeldText + ": " + anotherShadow
	}
	return errors.New(notStarted + why + notStartedThen)
}

const (
	notStarted     = "the final copy did not start, and the cutover did not happen: "
	notStartedThen = ". What is read while Windows writes may not fit together, so nothing was read. " +
		"Cut over again when the cause is gone. Or make another copy first: if the volume has to be read while Windows runs, you can accept that before the cutover"
)

// liveOf: the entries of Live that are about these volumes ("D:").
func (n *ShadowNote) liveOf(labels []string) (l []string) {
	for _, v := range n.Live {
		for _, label := range labels {
			if liveIs(v, label) {
				l = append(l, v)
				break
			}
		}
	}
	return l
}

// liveIs: the entry v of Live ("D: (why)") is about the volume label ("D:").
func liveIs(v, label string) bool { return v == label || strings.HasPrefix(v, label+" (") }
