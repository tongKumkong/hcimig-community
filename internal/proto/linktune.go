package proto

import (
	"fmt"
	"os"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// A connection that crawls although its link is free.
//
// A copy is one TCP connection, and the system's congestion control decides
// how fast it goes. The usual one (CUBIC) takes every lost packet for a full
// link and halves its speed again and again: at 1 Gbit/s, 9 ms round trip and
// 0.3 % loss, a tunnel or a link to another city, about 3 MB/s were left,
// where BBR, which goes by what arrives, gets 100. And over a long way the
// largest send buffer the system gives a connection by itself (4 MiB) is
// less than what is on its way at full speed.
//
// LinkTuner watches what the kernel says of the connection (TCP_INFO) while
// sending is the slow part of a copy:
//
//   - Packets are lost although no queue builds up (the round trip stays near
//     its shortest): BBR is tried on this connection, and stays only when
//     half as much again gets through, and for as long as more gets through
//     than before it. On a link that is full both give the same; the trial is
//     then taken back and not repeated for a while, so that BBR takes nothing
//     from others there.
//   - The kernel says that the send buffer is what holds the connection up:
//     it gets a larger one, where this program may give it (as root).
//
// Both are options of this one connection and end with it. BBR is named only
// when the system lists it as there already: naming another one can make the
// kernel load a module, which hcimig does not do on a source.

// linkInfo is what the kernel counts of one connection, since its start
// where it is a count.
type linkInfo struct {
	acked      int64         // bytes the other end has
	segs, lost int64         // packets sent, and sent again
	rtt, best  time.Duration // round trip: now, and the shortest of the last minutes
	busy       time.Duration // time with something to send
	short      time.Duration // of that, held up by the send buffer
	buf        int           // the send buffer
}

// linkKernel is the connection's kernel side.
type linkKernel interface {
	info() (linkInfo, bool)
	control() string // the congestion control in use
	setControl(name string) error
	offers(name string) bool // without loading anything
	setBuffer(n int) error
}

const (
	linkWindow  = 6 * time.Second // what is judged at once
	linkGain    = 1.5             // what BBR has to bring
	linkUndone  = 5               // windows without much to send before a trial ends undecided
	linkWorse   = 3               // windows in a row that say BBR no longer helps
	linkRest    = 10 * time.Minute
	linkRestMax = 2 * time.Hour
	linkBufMax  = 32 << 20
)

// LinkTuner belongs to one connection that sends. Not for use by several
// goroutines at a time.
type LinkTuner struct {
	k     linkKernel
	now   func() time.Time
	begun time.Time // of the window
	at    linkInfo
	sent  time.Duration
	// The trial of BBR: from is what was in use before (""; no trial), base
	// how much got through then.
	from   string
	base   float64
	settle bool // the first window after the change is not judged
	idle   int
	rest   time.Duration
	after  time.Time // no trial before
	kept   string    // BBR stays in place of this one ("": it does not)
	worse  int       // windows in a row in which less got through than with that
	never  bool      // no trial: this program may not choose
	noBuf  bool      // this program may not give it a larger buffer
}

// LinkTuner returns the tuner of this connection; nil where the system does
// not say what it needs (then Step does nothing).
func (c *Conn) LinkTuner() *LinkTuner {
	k := newLinkKernel(tcpConnOf(c.c))
	if k == nil {
		return nil
	}
	return &LinkTuner{k: k, now: time.Now}
}

// Step is called every few seconds; sending is the time spent in sending so
// far, all workers together. It returns what it changed, for the record ("":
// nothing).
func (l *LinkTuner) Step(sending time.Duration) string {
	if l == nil {
		return ""
	}
	now := l.now()
	in, ok := l.k.info()
	if !ok {
		return ""
	}
	wall := now.Sub(l.begun)
	if l.begun.IsZero() || sending < l.sent { // the first call; another disk
		l.begun, l.at, l.sent = now, in, sending
		return ""
	}
	if wall < linkWindow {
		return ""
	}
	was, sent := l.at, sending-l.sent
	l.begun, l.at, l.sent = now, in, sending
	busy := in.busy - was.busy
	// Sending is the slow part: something was on its way all the time, and
	// the workers stood there. (A speed limit leaves the connection idle.)
	slow := busy >= wall*8/10 && sent >= wall*6/10
	rate := float64(in.acked-was.acked) / wall.Seconds()

	if l.from != "" {
		if l.settle {
			l.settle = false
			return ""
		}
		if rate >= l.base*linkGain {
			l.from, l.kept, l.worse, l.rest = "", l.from, 0, 0
			return fmt.Sprintf("the link loses packets: this connection goes by BBR now, %s MB/s get through (%s with %s)", trace.Num(rate/1e6, 1), trace.Num(l.base/1e6, 1), l.kept)
		}
		if l.idle++; !slow && l.idle < linkUndone {
			return "" // little to send just now
		}
		return l.back(l.from, "BBR brought nothing on this link", now, rate)
	}
	if !slow {
		return ""
	}
	if l.kept != "" {
		if l.worse++; rate >= l.base {
			l.worse = 0
		} else if l.worse == linkWorse {
			return l.back(l.kept, "BBR no longer helps on this link", now, rate)
		}
	}
	if short := in.short - was.short; short >= busy/2 && in.buf > 0 && in.buf < linkBufMax && !l.noBuf {
		n := in.buf * 2
		if n > linkBufMax {
			n = linkBufMax
		}
		if err := l.k.setBuffer(n); err != nil {
			l.noBuf = true
		} else {
			return fmt.Sprintf("the way to the new VM is long: this connection's send buffer is %d MiB now (%d%% of the time it held the copy up)", n>>20, short*100/busy)
		}
	}
	segs, lost := in.segs-was.segs, in.lost-was.lost
	if l.kept != "" || l.never || now.Before(l.after) || lost < 5 || lost*10000 < segs || in.rtt > in.best*5/4+time.Millisecond {
		return ""
	}
	from := l.k.control()
	if from == "" || from == "bbr" || !l.k.offers("bbr") {
		return ""
	}
	if err := l.k.setControl("bbr"); err != nil {
		l.never = true // not allowed here: not asked again
		return ""
	}
	l.from, l.base, l.settle, l.idle = from, rate, true, 0
	return fmt.Sprintf("the link loses packets (%d of %d) although it is not full (round trip %s, at best %s), %s MB/s get through: BBR is tried in place of %s",
		lost, segs, in.rtt.Round(100*time.Microsecond), in.best.Round(100*time.Microsecond), trace.Num(rate/1e6, 1), from)
}

// back sets the former congestion control again. No trial for a while.
func (l *LinkTuner) back(from, why string, now time.Time, rate float64) string {
	l.from, l.kept = "", ""
	why = fmt.Sprintf("%s (%s MB/s, %s with %s before)", why, trace.Num(rate/1e6, 1), trace.Num(l.base/1e6, 1), from)
	if l.rest *= 2; l.rest == 0 {
		l.rest = linkRest
	} else if l.rest > linkRestMax {
		l.rest = linkRestMax
	}
	l.after = now.Add(l.rest)
	if err := l.k.setControl(from); err != nil {
		return fmt.Sprintf("%s, and %s could not be set again: %v", why, from, err)
	}
	return why + ": " + from + " is used again"
}

// Trying: a trial runs, so how fast the connection is says nothing about
// anything else.
func (l *LinkTuner) Trying() bool { return l != nil && l.from != "" }

// systemOffers: the system lists this congestion control as there already.
func systemOffers(name string) bool {
	b, _ := os.ReadFile("/proc/sys/net/ipv4/tcp_available_congestion_control")
	for _, f := range strings.Fields(string(b)) {
		if f == name {
			return true
		}
	}
	return false
}
