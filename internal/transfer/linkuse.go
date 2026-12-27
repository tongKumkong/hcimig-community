package transfer

import (
	"fmt"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// What a copy says of the link to the new VM that it shares with others
// (proto.ShareLine). A link on which nobody needs anything is not worth a word.

// linkSayAfter: a copy that gave way for so long says so in the record. linkSpan: by
// so much time is judged whether it gives way now, so a page does not say one thing and
// the other in turns.
const (
	linkSayAfter = 10 * time.Second
	linkSpan     = 10 * time.Second
)

// LinkUse is told with the progress of a copy that goes over a link to another site,
// or that has a limit.
type LinkUse struct {
	// HeldMS: so much of SendMS the copy waited for its turn, because others need
	// the link or because of the limit: not for the network nor for the new VM.
	HeldMS int64 `json:"held_ms,omitempty"`
	// Gives: it leaves the link to others now. Rate, Best: the bytes a second it
	// sends meanwhile at the most, and what it had reached.
	Gives bool  `json:"gives,omitempty"`
	Rate  int64 `json:"rate,omitempty"`
	Best  int64 `json:"best,omitempty"`
	// Limited: for so many hundredths of the time since the last report the copy was held up
	// by its limit, sending or reading: with a higher one it would be faster.
	Limited int `json:"limited,omitempty"`
}

// linkTold is what one copy has said of its link.
type linkTold struct {
	at    time.Time // of was
	was   proto.LineShare
	gives bool
	said  bool
	// The last report, and for how long the limit had held the copy up by then.
	told               time.Time
	heldLine, heldRead time.Duration
}

// look judges by what the link was like since the last time, once linkSpan is over.
func (t *linkTold) look(l proto.LineShare, now time.Time) {
	if now.Sub(t.at) < linkSpan {
		return
	}
	// Not when it hardly waits for its turn: then something else holds it up.
	t.gives = l.Gives && (l.Gave-t.was.Gave)*2 > l.Total-t.was.Total && (l.Turn-t.was.Turn)*5 > now.Sub(t.at)
	t.at, t.was = now, l
}

// limited: LinkUse.Limited. reads: for how long the limit held a reader up so far.
func (t *linkTold) limited(l proto.LineShare, reads time.Duration, now time.Time) (pct int) {
	most := l.Held - t.heldLine
	if r := reads - t.heldRead; r > most {
		most = r
	}
	if d := now.Sub(t.told); !t.told.IsZero() && d > 0 {
		pct = int(100 * most / d)
	}
	t.told, t.heldLine, t.heldRead = now, l.Held, reads
	if pct > 100 {
		return 100
	}
	return pct
}

// use is what the progress says of the link. The record is told once that the copy
// gives way. held: see LinkUse.HeldMS. Not for use by several goroutines at a time.
func (t *linkTold) use(l proto.LineShare, held int64, reads time.Duration, now time.Time, tl *trace.Logger) *LinkUse {
	t.look(l, now)
	limited := t.limited(l, reads, now)
	if t.gives && !t.said && l.Gave >= linkSayAfter {
		t.said = true
		ms := func(d time.Duration) string { return trace.Num(d.Seconds()*1000, 0) }
		tl.Event(trace.Info, "link", fmt.Sprintf("the link to the new VM is busy (a round trip takes %s ms, and %s when the link is quiet): the copy gives way to what else goes over it and sends %s MB/s now, %s at the best so far. "+
			"It sends more again as soon as the link is free. Set to full speed (Times and speed) it does not give way", ms(l.Now), ms(l.Quiet), trace.Num(l.Rate/1e6, 1), trace.Num(l.Best/1e6, 1)),
			trace.F{"round_trip_ms": trace.Round(l.Now.Seconds()*1000, 0), "quiet_ms": trace.Round(l.Quiet.Seconds()*1000, 0), "mb_per_s": trace.Round(l.Rate/1e6, 2), "best_mb_per_s": trace.Round(l.Best/1e6, 2)})
	}
	if held == 0 && limited == 0 && !t.gives {
		return nil
	}
	u := &LinkUse{HeldMS: held, Gives: t.gives, Limited: limited}
	if t.gives {
		u.Rate, u.Best = int64(l.Rate), int64(l.Best)
	}
	return u
}

// over sums it up when every disk is copied.
func (t *linkTold) over(l proto.LineShare, tl *trace.Logger) {
	if t.said {
		tl.Event(trace.Info, "link", fmt.Sprintf("the copy gave way to other traffic on the link to the new VM for %s of %s", l.Gave.Round(time.Second), l.Total.Round(time.Second)),
			trace.F{"gave_way_s": int64(l.Gave.Seconds()), "of_s": int64(l.Total.Seconds())})
	}
}
