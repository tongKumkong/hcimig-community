package proto

import (
	"bytes"
	"io"
	"math"
	"math/rand"
	"net"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// A line, as far as it matters here: so many bytes a second, a queue in front
// of it that takes so much, and a way of a certain length. Over it go
// connections that behave as TCP does with CUBIC, among them the copy, held
// to what lineWay says, and small questions as a till asks them.

type parcel struct {
	f    *flow
	n    int
	at   time.Duration // when it was put into the queue
	till bool          // a question of the till
}

type ack struct {
	at, sent time.Duration
	n        int
}

// flow is one TCP connection that sends.
type flow struct {
	name          string
	from, to      time.Duration // it has something to send in this time
	mss           int
	cwnd          float64 // bytes
	ssthresh      float64
	wmax, k       float64
	epoch         time.Duration
	flight        int
	unsent        int  // in the socket, not sent yet
	ahead         int  // the most that may be; 0: as much as the socket takes
	greedy        bool // always has something to send
	acks          []ack
	losses        []time.Duration // when a loss is noticed
	again         int             // bytes to be sent again
	lone          bool            // the other end has had one packet that it has not acknowledged
	lastCut       time.Duration
	srtt, minimal time.Duration
	round         int64 // up to here goes the round of its slow start
	seen          int   // so many round trips in it
	shortest      time.Duration
	got           int64 // bytes that arrived
	way           *lineWay
	wait          time.Duration // the copy: nothing is written before
	block, whole  int           // of the copy: what is left of the piece the program writes, and all of it
	source        float64       // bytes a second that the copy can read; 0: as many as it likes
	credit        float64
	clock         time.Duration // of the copy's machine: so far ahead
}

type line struct {
	now     time.Duration
	rate    float64                              // bytes a second
	trip    time.Duration                        // the round trip of the quiet line
	room    int                                  // bytes the queue takes
	jitter  func(at time.Duration) time.Duration // what the way takes longer, asked once a step
	longer  time.Duration
	slower  func(at time.Duration) float64 // the part of rate that there is
	camera  float64                        // bytes a second that something sends that does not go by the line
	cam     float64
	q       []parcel
	inQueue int
	credit  float64
	flows   []*flow
	mss     int
	tills   []time.Duration // how much longer than on the quiet line the till waited for its answers
}

var lineZero = time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)

const lineStep = time.Millisecond

func (l *line) add(name string, from, to time.Duration) *flow {
	f := &flow{name: name, from: from, to: to, mss: l.mss, cwnd: float64(10 * l.mss), ssthresh: 1e12, minimal: time.Hour, greedy: true}
	l.flows = append(l.flows, f)
	return f
}

// copyFlow is a copy: held to what lineWay says.
func (l *line) copyFlow(how Manner, from time.Duration) *flow {
	f := l.add("copy", from, time.Hour)
	f.greedy = false
	f.srtt = l.trip // of the handshake
	if how != TakeAll {
		f.way = &lineWay{j: &lineJudge{how: how}, rtt: func() (now, least time.Duration, ok bool) { return f.srtt, 0, true }, unsent: func(most int) { f.ahead = most }}
	}
	return f
}

func (l *line) queueTime() time.Duration {
	return time.Duration(float64(l.inQueue) / l.rate * float64(time.Second))
}

func (l *line) put(p parcel) bool {
	if l.inQueue+p.n > l.room {
		return false
	}
	p.at = l.now
	l.q = append(l.q, p)
	l.inQueue += p.n
	return true
}

// step: one millisecond.
func (l *line) step() {
	l.now += lineStep
	if l.jitter != nil {
		l.longer = l.jitter(l.now)
	}
	// The line takes from the queue.
	rate := l.rate
	if l.slower != nil {
		rate *= l.slower(l.now)
	}
	l.credit += rate * lineStep.Seconds()
	for l.cam += l.camera * lineStep.Seconds(); l.cam >= float64(l.mss); l.cam -= float64(l.mss) {
		l.put(parcel{n: l.mss})
	}
	for len(l.q) > 0 && l.credit >= float64(l.q[0].n) {
		p := l.q[0]
		l.q = l.q[1:]
		l.inQueue -= p.n
		l.credit -= float64(p.n)
		back := l.now + l.trip + l.longer
		if p.till {
			l.tills = append(l.tills, back-p.at-l.trip)
			continue
		}
		if p.f == nil {
			continue
		}
		// The other end acknowledges every second packet at once, and one that no
		// other follows after a while.
		if p.f.lone = !p.f.lone; p.f.lone {
			back += 40 * time.Millisecond
		} else if k := len(p.f.acks); k > 0 && p.f.acks[k-1].at > back {
			p.f.acks[k-1].at = back
		}
		p.f.acks = append(p.f.acks, ack{at: back, sent: p.at, n: p.n})
	}
	if len(l.q) == 0 && l.credit > float64(2*l.mss) {
		l.credit = float64(2 * l.mss)
	}
	if l.now%(500*time.Millisecond) == 0 && !l.put(parcel{n: 200, till: true}) {
		l.tills = append(l.tills, l.queueTime()+300*time.Millisecond) // lost: asked again
	}
	for _, f := range l.flows {
		f.step(l)
	}
}

func (f *flow) step(l *line) {
	// What was acknowledged.
	for len(f.acks) > 0 && f.acks[0].at <= l.now {
		a := f.acks[0]
		f.acks = f.acks[1:]
		f.flight -= a.n
		f.got += int64(a.n)
		m := l.now - a.sent
		if f.srtt == 0 {
			f.srtt = m
		}
		f.srtt += (m - f.srtt) / 8
		if m < f.minimal {
			f.minimal = m
		}
		// CUBIC's slow start ends when the shortest of the first eight round trips
		// that come back in one round is longer than it was (HyStart).
		if f.got >= f.round {
			f.round, f.seen, f.shortest = f.got+int64(f.flight), 0, m
		}
		if f.seen++; f.seen <= 8 && m < f.shortest {
			f.shortest = m
		}
		full := float64(f.flight+a.n+2*f.mss) >= f.cwnd // it is the window that holds it up
		switch {
		case !full:
		case f.cwnd < f.ssthresh:
			f.cwnd += float64(a.n)
			if f.seen > 8 && f.shortest > f.minimal+hyDelay(f.minimal) {
				f.ssthresh = f.cwnd
				f.wmax, f.k, f.epoch = f.cwnd, 0, l.now
			}
		default:
			t := (l.now - f.epoch).Seconds() - f.k
			want := 0.4*t*t*t*float64(f.mss) + f.wmax
			if want > f.cwnd {
				f.cwnd += math.Min(want-f.cwnd, float64(a.n)/2)
			}
		}
	}
	for len(f.losses) > 0 && f.losses[0] <= l.now {
		f.losses = f.losses[1:]
		if l.now-f.lastCut > f.srtt {
			f.lastCut = l.now
			f.wmax = f.cwnd
			f.cwnd = math.Max(f.cwnd*0.7, float64(2*f.mss))
			f.ssthresh = f.cwnd
			f.k = math.Cbrt(f.wmax / float64(f.mss) * 0.3 / 0.4)
			f.epoch = l.now
		}
	}
	on := l.now >= f.from && l.now < f.to
	if f.greedy && on {
		f.unsent = 1 << 20
	} else if f.greedy {
		f.unsent = 0
	} else if on {
		f.program(l)
	}
	burst := 0
	for f.unsent+f.again >= f.mss && float64(f.flight+f.mss) <= f.cwnd && burst < 64 {
		burst++
		if f.again > 0 {
			f.again -= f.mss
		} else if !f.greedy {
			f.unsent -= f.mss
		}
		if l.put(parcel{f: f, n: f.mss}) {
			f.flight += f.mss
		} else {
			f.again += f.mss
			f.losses = append(f.losses, l.now+f.srtt)
			break
		}
	}
}

// program: what the copy writes, as long as the socket takes it.
func (f *flow) program(l *line) {
	if f.source > 0 {
		f.credit = math.Min(f.credit+f.source*lineStep.Seconds(), 4<<20)
	}
	now := lineZero.Add(l.now + f.clock)
	if f.way != nil && f.way.asked.IsZero() {
		f.way.wrote(now, 0) // as ShareLine does
	}
	for {
		room := int(math.Max(2*f.cwnd, 87<<10)) - f.flight - f.unsent
		if f.ahead > 0 && room > f.ahead-f.unsent {
			room = f.ahead - f.unsent
		}
		n, wait := 256<<10, time.Duration(0)
		if f.source > 0 && f.credit < float64(n) {
			n = int(f.credit)
		}
		if n < 4<<10 {
			return
		}
		if f.block == 0 {
			if f.way != nil {
				if n, wait = f.way.piece(now, n); wait > 0 {
					f.way.waited(lineStep, 0)
					return
				}
			}
			f.block, f.whole = n, n
		}
		n = f.block
		if n > room {
			n = room
		}
		if n <= 0 {
			if f.way != nil {
				f.way.waited(0, lineStep)
			}
			return
		}
		f.unsent += n
		f.block -= n
		f.credit -= float64(n)
		if f.block > 0 {
			return
		}
		if f.way != nil {
			f.way.wrote(now, f.whole)
		}
	}
}

// run goes on for d. It returns the part of the line that the copies had of that, all
// together, and how much longer than on the quiet line the till waited: usually, and
// at the most.
func (l *line) run(d time.Duration) (share float64, mid, most time.Duration) {
	copies := func() (n int64) {
		for _, f := range l.flows {
			if f.name == "copy" {
				n += f.got
			}
		}
		return n
	}
	from := copies()
	l.tills = l.tills[:0]
	for end := l.now + d; l.now < end; {
		l.step()
	}
	t := append([]time.Duration(nil), l.tills...)
	sort.Slice(t, func(i, k int) bool { return t[i] < t[k] })
	if len(t) > 0 {
		mid, most = t[len(t)/2], t[len(t)-1]
	}
	return float64(copies()-from) / d.Seconds() / l.rate, mid, most
}

func newLine(mbit float64, trip, queue time.Duration) *line {
	l := &line{rate: mbit * 1e6 / 8, trip: trip, mss: 1500}
	if mbit > 300 {
		l.mss = 9000 // fewer steps
	}
	l.room = int(l.rate * queue.Seconds())
	return l
}

// shop is the line of a shop: 20 Mbit/s, 15 ms, and a router that queues a quarter of
// a second.
func shop() *line { return newLine(20, 15*time.Millisecond, 250*time.Millisecond) }

// hyDelay: how much longer a round trip may get before CUBIC leaves its slow start.
func hyDelay(d time.Duration) time.Duration {
	switch d /= 8; {
	case d < 4*time.Millisecond:
		return 4 * time.Millisecond
	case d > 16*time.Millisecond:
		return 16 * time.Millisecond
	}
	return d
}

// mobile: the way takes up to 90 ms longer, up and down all the time.
func mobile(seed int64) func(at time.Duration) time.Duration {
	r := rand.New(rand.NewSource(seed))
	var v, to float64
	return func(at time.Duration) time.Duration {
		if at%(200*time.Millisecond) == 0 {
			to = r.Float64() * 90
		}
		v += (to - v) / 40
		return time.Duration(v * float64(time.Millisecond))
	}
}

// wireless: for a tenth of the time single stretches of it take 80 ms longer.
func wireless(seed int64) func(at time.Duration) time.Duration {
	r := rand.New(rand.NewSource(seed))
	var until time.Duration
	return func(at time.Duration) time.Duration {
		if at%(100*time.Millisecond) == 0 && r.Float64() < 0.1 {
			until = at + time.Duration(50+r.Intn(200))*time.Millisecond
		}
		if at < until {
			return 80 * time.Millisecond
		}
		return 0
	}
}

// A copy that nobody disturbs takes the line, soon after it begins, and what else goes
// over it hardly waits.
func TestACopyAloneFillsTheLine(t *testing.T) {
	const ms = time.Millisecond
	poor := mobile(31)
	for _, c := range []struct {
		name        string
		mbit        float64
		trip, queue time.Duration
		jitter      func(time.Duration) time.Duration
		first       float64       // of the line in the first ten seconds
		share       float64       // and in the minute after them
		wait, most  time.Duration // of the till, usually and at the most
	}{
		{"a shop", 20, 15 * ms, 250 * ms, nil, 0.85, 0.97, 34 * ms, 45 * ms},
		{"a narrow one", 2, 30 * ms, 500 * ms, nil, 0.9, 0.95, 48 * ms, 60 * ms},
		{"a wide one", 100, 8 * ms, 100 * ms, nil, 0.7, 0.97, 34 * ms, 60 * ms},
		{"a very wide one", 500, 8 * ms, 100 * ms, nil, 0.6, 0.97, 30 * ms, 50 * ms},
		{"hardly any queue", 100, 20 * ms, 10 * ms, nil, 0.7, 0.97, 10 * ms, 10 * ms},
		{"far away", 50, 200 * ms, 200 * ms, nil, 0.7, 0.95, 40 * ms, 80 * ms},
		{"by satellite", 20, 600 * ms, 300 * ms, nil, 0.2, 0.87, 220 * ms, 300 * ms},
		{"mobile", 10, 40 * ms, 800 * ms, mobile(7), 0.5, 0.93, 110 * ms, 250 * ms},
		{"mobile and wide", 60, 40 * ms, 400 * ms, mobile(12), 0.1, 0.85, 110 * ms, 250 * ms},
		{"mobile and poor", 10, 40 * ms, 800 * ms, func(at time.Duration) time.Duration { return poor(at) * 10 / 3 }, 0.2, 0.6, 300 * ms, 1000 * ms},
		{"wireless", 50, 12 * ms, 100 * ms, wireless(3), 0.55, 0.95, 95 * ms, 180 * ms},
	} {
		for _, how := range []Manner{TakeAll, GiveWay} {
			l := newLine(c.mbit, c.trip, c.queue)
			l.jitter = c.jitter
			f := l.copyFlow(how, 0)
			first, _, _ := l.run(10 * time.Second)
			share, mid, most := l.run(60 * time.Second)
			t.Logf("%-18s %v: %3.0f %% of the line at first, then %3.0f %%, and the till waits %3d ms more, at most %3d", c.name, how, first*100, share*100, mid.Milliseconds(), most.Milliseconds())
			if how == TakeAll {
				continue
			}
			if first < c.first || share < c.share || mid > c.wait || most > c.most {
				t.Errorf("%s: %.0f %% of the line at first, then %.0f %%, and the till waits %v, at most %v", c.name, first*100, share*100, mid, most)
			}
			if gave := f.way.j.gave; gave.Seconds() > 60*(1-c.share) {
				t.Errorf("%s: alone on the line, and it gave way for %v", c.name, gave)
			}
		}
	}
}

// A source that has nothing for a while, or little for long: what was known of the queue
// is old then, and the copy may not send without end when the source has all again.
func TestASourceThatRests(t *testing.T) {
	l := shop()
	f := l.copyFlow(GiveWay, 0)
	l.run(20 * time.Second)
	var sum float64
	for i := 0; i < 8; i++ {
		f.source, f.credit = 1, 0
		l.run(3 * time.Second)
		f.source, f.credit = 0, 0
		share, _, _ := l.run(5 * time.Second)
		sum += share / 8
	}
	t.Logf("%.0f %% of the line while the source has something", sum*100)
	if sum < 0.92 {
		t.Errorf("%.0f %% of the line while the source has something", sum*100)
	}
	j, at, sent := &lineJudge{how: GiveWay}, lineZero, int64(0)
	for i := 0; i < 36000; i++ { // an hour of 100 KB/s
		at, sent = at.Add(lineEvery), sent+10e3
		j.look(lineLook{at: at, sent: sent, rtt: 15 * time.Millisecond})
	}
	if j.rate > 500e3 {
		t.Errorf("after an hour of 100 KB/s it may send %.0f bytes a second", j.rate)
	}
}

func TestACopyLeavesTheLineToOthers(t *testing.T) {
	for _, c := range []struct {
		name          string
		source, limit float64 // bytes a second that it can read, and that it was told
	}{{"as it likes", 0, 0}, {"a slow source", 1e6, 0}, {"with a limit", 0, 1.5e6}} {
		l := shop()
		f := l.copyFlow(GiveWay, 0)
		f.source, f.way.max = c.source, c.limit
		before, _, _ := l.run(60 * time.Second)
		l.add("others", l.now, l.now+40*time.Second)
		l.run(2 * time.Second)
		share, _, _ := l.run(38 * time.Second)
		if share < 0.08*before || share > 0.2 { // a tenth of what it had
			t.Errorf("%s: beside others it takes %.0f %% of the line", c.name, share*100)
		}
		if gave := f.way.j.gave; gave < 25*time.Second || gave > 45*time.Second {
			t.Errorf("%s: it says that it gave way for %v", c.name, gave)
		}
		l.run(2 * time.Second) // what the others still have in the queue
		soon, _, _ := l.run(5 * time.Second)
		again, mid, most := l.run(30 * time.Second)
		t.Logf("%-14s %3.0f %% of the line, beside others %3.0f %%, then %3.0f %% in the first seconds and %3.0f %% after them, and the till waits %v, at most %v", c.name, before*100, share*100, soon*100, again*100, mid, most)
		if soon < 0.7*before || again < before-0.05 || mid > 40*time.Millisecond {
			t.Errorf("%s: %.0f %% of the line before, %.0f %% as soon as they are gone and then %.0f %%, and the till waits %v", c.name, before*100, soon*100, again*100, mid)
		}
	}
	// It begins while others are at it, and does not see the quiet line at first. They stay
	// for so long that it could take their queue for a longer way.
	l := shop()
	l.add("others", 0, 320*time.Second)
	l.copyFlow(GiveWay, 20*time.Second).srtt = 200 * time.Millisecond
	l.run(30 * time.Second)
	share, _, _ := l.run(290 * time.Second)
	l.run(5 * time.Second)
	again, mid, _ := l.run(30 * time.Second)
	t.Logf("begun beside others %3.0f %% of the line, and %3.0f %% when they are gone; the till waits %v", share*100, again*100, mid)
	if share > 0.2 || again < 0.95 || mid > 40*time.Millisecond {
		t.Errorf("begun beside others it takes %.0f %% of the line, and %.0f %% when they are gone; the till waits %v", share*100, again*100, mid)
	}
}

// The way there is another one all of a sudden, or takes less.
func TestTheLineIsAnotherOne(t *testing.T) {
	const ms = time.Millisecond
	shaky := mobile(1)
	after := func(d time.Duration) func(time.Duration) time.Duration {
		return func(at time.Duration) time.Duration {
			if at > 60*time.Second {
				return d
			}
			return 0
		}
	}
	for _, c := range []struct {
		name  string
		l     *line
		left  float64 // of the line, from 60 s on
		way   func(time.Duration) time.Duration
		after time.Duration // so long it may take to find that out
		wait  time.Duration
	}{
		{"20 ms longer", shop(), 1, after(20 * ms), 10 * time.Second, 80 * ms},
		{"45 ms longer", shop(), 1, after(45 * ms), 130 * time.Second, 100 * ms},
		{"45 ms longer, and a fifth is left", shop(), 0.2, after(45 * ms), 130 * time.Second, 130 * ms},
		{"30 ms longer, and a fifth is left", shop(), 0.2, after(30 * ms), 130 * time.Second, 130 * ms},
		{"a fifth is left", shop(), 0.2, nil, 20 * time.Second, 80 * ms},
		{"a twentieth is left", newLine(100, 15*ms, 100*ms), 0.05, nil, 20 * time.Second, 80 * ms},
		{"a download fills the other way", shop(), 1, func(at time.Duration) time.Duration {
			if at < 60*time.Second {
				return 0
			}
			return 170*ms + (at%(8*time.Second))/100 // up and down as CUBIC does
		}, 210 * time.Second, 300 * ms},
		{"the same, and the way is a shaky one", shop(), 1, func(at time.Duration) time.Duration {
			if at < 60*time.Second {
				return shaky(at) / 6
			}
			return 160*ms + ((at+5*time.Second)%(7*time.Second))/77 + shaky(at)/6
		}, 210 * time.Second, 300 * ms},
	} {
		c.l.jitter = c.way
		c.l.slower = func(at time.Duration) float64 {
			if at > 60*time.Second {
				return c.left
			}
			return 1
		}
		c.l.copyFlow(GiveWay, 0)
		c.l.run(60*time.Second + c.after)
		share, mid, _ := c.l.run(2 * time.Minute) // with a try in it, or not
		t.Logf("%-32s %3.0f %% of what is left, the till waits %3d ms more", c.name, share/c.left*100, mid.Milliseconds())
		if share < 0.85*c.left || mid > c.wait {
			t.Errorf("%s: %.0f %% of what is left, and the till waits %v", c.name, share/c.left*100, mid)
		}
	}
}

// Others fill the line for many minutes. The copies must not take their queue for the way
// itself after a while, and be back as soon as the others are gone.
func TestCopiesBesideATransferThatLasts(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		copies, others int
		apart          time.Duration // the clocks of their machines
		most           float64
	}{{1, 1, 0, 0.15}, {1, 4, 0, 0.15}, {3, 1, 40 * ms, 0.25}} {
		l := newLine(20, 40*ms, 100*ms)
		for i := 0; i < c.copies; i++ {
			l.copyFlow(GiveWay, time.Duration(i)*3*time.Second).clock = time.Duration(i) * c.apart
		}
		l.run(30 * time.Second)
		for i := 0; i < c.others; i++ {
			l.add("others", l.now, l.now+4*time.Minute)
		}
		l.run(100 * time.Second)
		share, _, _ := l.run(140 * time.Second)
		l.run(3 * time.Second)
		again, mid, _ := l.run(20 * time.Second)
		t.Logf("%d copies beside %d others: %3.0f %% of the line, and %3.0f %% when they are gone; the till waits %v", c.copies, c.others, share*100, again*100, mid)
		if share > c.most || again < 0.9 || mid > 45*ms {
			t.Errorf("%d copies beside %d others take %.0f %% of the line, and %.0f %% when they are gone; the till waits %v", c.copies, c.others, share*100, again*100, mid)
		}
	}
}

// Looks at a line that a copy knows, 10 Mbit/s and 20 ms: what is on it says how much of
// what the copy may send it takes, and the round trip then.
type knownLine struct {
	j    *lineJudge
	at   time.Time
	sent int64
	full time.Duration
	near float64     // bytes a second: what it sent in the last seconds
	own  float64     // the queue that is its own, in seconds
	try  []time.Time // when one began
	stop int         // the source has nothing in so many of every ten seconds
	idle bool        // it is the source that gives no more, not the system that takes no more
}

const knownRate = 1.25e6

func newKnownLine() *knownLine {
	return &knownLine{j: &lineJudge{how: GiveWay, base: 20 * time.Millisecond, best: knownRate, known: true}, at: lineZero.Add(7 * time.Second)}
}

func (l *knownLine) run(d time.Duration, on func(l *knownLine, may float64) (took float64, rtt time.Duration)) (share float64) {
	was := l.sent
	for end := l.at.Add(d); l.at.Before(end); l.at = l.at.Add(lineEvery) {
		if l.at.Second()%10 < l.stop {
			continue
		}
		took, rtt := on(l, l.j.rate)
		l.near += (took - l.near) / 20
		l.sent += int64(took * lineEvery.Seconds())
		if took < l.j.rate && !l.idle {
			l.full += lineEvery
		}
		ran := l.j.try.runs
		l.j.look(lineLook{at: l.at, sent: l.sent, rtt: rtt, full: l.full})
		if l.j.try.runs && !ran {
			l.try = append(l.try, l.at)
		}
	}
	return float64(l.sent-was) / d.Seconds() / knownRate
}

// besideOthers: they have a queue of 100 ms, and leave the copy at the most this part of the line. For
// what it has they made room.
func besideOthers(most float64) func(l *knownLine, may float64) (float64, time.Duration) {
	return func(l *knownLine, may float64) (float64, time.Duration) {
		took := math.Min(may, most*knownRate)
		return took, 120*time.Millisecond + time.Duration((took-l.near)/knownRate*float64(120*time.Millisecond))
	}
}

// withNobody: the way takes so long, up to so much longer again and again, and the line gives
// this part of what it gave. The queue is the copy's own.
func withNobody(rtt, more time.Duration, part float64) func(l *knownLine, may float64) (float64, time.Duration) {
	return func(l *knownLine, may float64) (float64, time.Duration) {
		took := may
		if l.own += (may/part/knownRate - 1) * lineEvery.Seconds(); l.own > 0.15 {
			l.own, took = 0.15, part*knownRate
		}
		l.own = math.Max(l.own, 0)
		return took, rtt + more*time.Duration(l.at.UnixNano()%7e9)/7e9 + time.Duration(l.own*float64(time.Second))
	}
}

// A moment does not bring the round trip of the quiet line back: a try finds out why.
func TestATryShowsWhoFillsTheLine(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		what  string
		on    func(l *knownLine, may float64) (float64, time.Duration)
		alone bool
		share float64 // of the line when that is known: at the least, or beside others at the most
		// The first one when it had looked for half a minute, the next one soon when that found
		// something else than was thought, and then every ten minutes, by the clock.
		tries string
	}{
		{"others, who leave it little", besideOthers(0.15), false, 0.13, "01:30 10:00 20:00 30:00"},
		{"others, who make room for all it wants", besideOthers(1), false, 0.13, "01:30 10:00 20:00 30:00"},
		{"a longer way", withNobody(70*ms, 0, 1), true, 0.9, "01:30 04:00 10:00 20:00 30:00"},
		{"a longer way that is never quite the same", withNobody(90*ms, -2*ms, 1), true, 0.9, "01:30 04:00 10:00 20:00 30:00"},
		{"a download fills the other direction", withNobody(90*ms, 30*ms, 1), true, 0.8, "01:30 04:00 10:00 20:00 30:00"},
		{"a longer way that takes a fifth", withNobody(70*ms, 0, 0.2), true, 0.18, "01:30 04:00 10:00 20:00 30:00"},
	} {
		l := newKnownLine()
		l.run(10*time.Second, withNobody(20*ms, 0, 1))
		l.run(2*time.Minute, c.on)
		share := l.run(36*time.Minute, c.on)
		if l.j.doubt.alone != c.alone || c.alone && share < c.share || !c.alone && (share > c.share || l.j.base > 20*ms) {
			t.Errorf("%s: found nobody else: %v, and it takes %.0f %% of the line, %v for the quiet one", c.what, l.j.doubt.alone, share*100, l.j.base)
		}
		var at []string
		for _, x := range l.try {
			at = append(at, x.Truncate(lineEvery).Format("04:05"))
		}
		if got := strings.Join(at, " "); got != c.tries {
			t.Errorf("%s: tries at %s, not at %s", c.what, got, c.tries)
		}
		// Others are gone, or it is as it was. A way that is as short again shows in the
		// next moment.
		if share = l.run(10*time.Second, withNobody(20*ms, 0, 1)); share < 0.6 {
			t.Errorf("%s: over, and it takes %.0f %% of the line", c.what, share*100)
		}
		if l.run(40*time.Second, withNobody(20*ms, 0, 1)); l.j.doubt.old != 0 || l.j.base > 22*ms {
			t.Errorf("%s: over, and it is still in doubt, %v for the quiet line", c.what, l.j.base)
		}
	}
}

// One moment can fall on a dip of the other direction's queue, or on one in which the others
// had nothing to send. What most of them show counts, and then the try is over.
func TestMostMomentsDecide(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		shows string // the moments one by one: with others (o), or as if with nobody (n)
		alone bool
		after time.Duration // so long the try takes
	}{
		{"nnn", true, 15 * time.Second},
		{"onnn", true, 20 * time.Second},
		{"ononn", true, 25 * time.Second},
		{"ooo", false, 15 * time.Second},
		{"nooo", false, 20 * time.Second},
		{"nonoo", false, 25 * time.Second},
	} {
		l := newKnownLine()
		l.run(10*time.Second, withNobody(20*ms, 0, 1))
		var over time.Time
		l.run(110*time.Second, func(l *knownLine, may float64) (float64, time.Duration) {
			took, rtt := withNobody(90*ms, 0, 1)(l, may)
			switch n := l.j.try.n; {
			case !l.j.try.runs:
				if len(l.try) == 1 && over.IsZero() {
					over = l.at
				}
			case n < len(c.shows) && c.shows[n] == 'o' && !l.j.till.IsZero():
				rtt -= 40 * ms // they had made room, and it is empty now
			}
			return took, rtt
		})
		if len(l.try) != 1 || l.j.doubt.alone != c.alone || over.Sub(l.try[0]).Round(5*time.Second) != c.after {
			t.Errorf("%s: found nobody else: %v, tries at %v, over at %v", c.shows, l.j.doubt.alone, l.try, over)
		}
	}
}

// A copy that does not send its half in a try, though nobody else is there: the source gives
// no more. Or it does send it, and the system lets it wait all the same.
func TestASlowSourceIsNobodyElse(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		what         string
		most, system float64 // of what the line gives: what the source gives; of what it may send: what the system takes at once
	}{{"a slow source", 0.2, 1}, {"the system lets it wait", 1, 0.9}} {
		l := newKnownLine()
		l.run(10*time.Second, withNobody(20*ms, 0, 1))
		l.idle = c.most < 1
		l.run(110*time.Second, func(l *knownLine, may float64) (float64, time.Duration) {
			return math.Min(may*c.system, c.most*knownRate), 110 * ms
		})
		if len(l.try) == 0 || !l.j.doubt.alone {
			t.Errorf("%s: found nobody else: %v, tries at %v", c.what, l.j.doubt.alone, l.try)
		}
	}
}

// Single long round trips say nothing of the way: what counts before a try is the shortest one
// of the last looks.
func TestLongOnesBeforeATry(t *testing.T) {
	const ms = time.Millisecond
	l := newKnownLine()
	l.run(10*time.Second, withNobody(20*ms, 0, 1))
	n := 0
	for l.j.doubt.n < lineLooks {
		l.run(time.Second, func(l *knownLine, may float64) (float64, time.Duration) {
			if n++; n%2 == 0 {
				return may, 150 * ms
			}
			return may, 90 * ms
		})
	}
	if m := l.j.doubt.mean; m > 0.092 {
		t.Errorf("the usual round trip is %.0f ms, not 90", m*1000)
	}
}

// What was found once is not true for ever.
func TestWhatATryFoundIsLookedAtAgain(t *testing.T) {
	const ms = time.Millisecond
	// The way got longer, and then others fill the line there.
	l := newKnownLine()
	l.run(5*time.Minute, withNobody(70*ms, 0, 1))
	if !l.j.doubt.alone || l.j.base != 70*ms {
		t.Fatalf("a longer way: %+v, %v for the quiet line", l.j.doubt, l.j.base)
	}
	busy := func(l *knownLine, may float64) (float64, time.Duration) {
		took, rtt := besideOthers(0.15)(l, may)
		return took, rtt + 50*ms
	}
	l.run(3*time.Minute, busy)
	if share := l.run(20*time.Minute, busy); l.j.doubt.alone || share > 0.13 {
		t.Errorf("others on the longer way: it takes %.0f %% of the line", share*100)
	}
	// The queue in the other direction gets shorter: that it is so long there is no longer true.
	l = newKnownLine()
	l.run(4*time.Minute, withNobody(90*ms, 0, 1))
	if l.run(6*time.Minute, withNobody(65*ms, 0, 1)); !l.j.doubt.alone || l.j.base < 65*ms || l.j.base > 71*ms {
		t.Errorf("the way is 65 ms long now, and it takes it for %v; found nobody else: %v", l.j.base, l.j.doubt.alone)
	}
	// A download is over, and others send just then who make the round trip as long.
	l = newKnownLine()
	l.run(5*time.Minute, withNobody(120*ms, 0, 1))
	l.run(7*time.Minute, besideOthers(0.4))
	if share := l.run(4*time.Minute, besideOthers(0.4)); l.j.doubt.alone || share > 0.13 || l.j.base != 20*ms {
		t.Errorf("others after a download: it takes %.0f %% of the line, %v for the quiet one", share*100, l.j.base)
	}
	// It is one of many who fill the line, gets as much as each of them, and takes that for
	// all there is: when it has more it finds the others.
	l = newKnownLine()
	l.j.best = knownRate / 20
	most := 0.05
	many := func(l *knownLine, may float64) (float64, time.Duration) { return besideOthers(most)(l, may) }
	l.run(2*time.Minute, many)
	most = 0.4
	l.run(3*time.Minute, many)
	if share := l.run(4*time.Minute, many); l.j.doubt.alone || share > 0.13 {
		t.Errorf("a small one beside others: it takes %.0f %% of the line", share*100)
	}
}

// A copy that has nothing to send does not see the round trip: what it saw of it says
// nothing then, and there is no try.
func TestNoTryWithoutLooks(t *testing.T) {
	l := newKnownLine()
	l.stop = 9
	l.run(20*time.Minute, besideOthers(0.15))
	if l.j.doubt.old == 0 || len(l.try) > 0 {
		t.Fatalf("in doubt: %v, tries at %v", l.j.doubt.old != 0, l.try)
	}
	l.stop = 0
	l.run(2*time.Minute, besideOthers(0.15))
	if len(l.try) != 1 {
		t.Fatalf("it has all to send again: tries at %v", l.try)
	}
	// What the looks before one try showed is not for the next one.
	l.stop = 9
	l.run(20*time.Minute, besideOthers(0.15))
	if len(l.try) != 1 {
		t.Fatalf("nothing to send, once more: tries at %v", l.try)
	}
}

// What a line gave once is not what it gives for ever: some minutes after it became a slower
// one the least that a copy takes is a tenth of what it gives now.
func TestTheLeastGoesByTheLineOfNow(t *testing.T) {
	l := shop()
	l.slower = func(at time.Duration) float64 {
		if at > 30*time.Second {
			return 0.25
		}
		return 1
	}
	l.copyFlow(GiveWay, 0)
	l.run(12 * time.Minute)
	l.add("others", l.now, l.now+time.Minute)
	l.run(10 * time.Second)
	share, _, _ := l.run(50 * time.Second)
	t.Logf("beside others %3.0f %% of what the line gives", share/0.25*100)
	if share > 0.2*0.25 {
		t.Errorf("beside others it takes %.0f %% of what the line gives", share/0.25*100)
	}
}

// Copies of several machines over one line come to about equal parts, and do not build
// up the queue for each other.
func TestSeveralCopiesShareTheLine(t *testing.T) {
	for _, c := range []struct {
		n    int
		mbit float64
	}{{2, 20}, {4, 20}, {8, 20}, {2, 100}} {
		l := newLine(c.mbit, 15*time.Millisecond, 250*time.Millisecond)
		for i := 0; i < c.n; i++ {
			l.copyFlow(GiveWay, time.Duration(i)*7*time.Second)
			l.flows[i].srtt += time.Duration(i) * 5 * time.Millisecond // those before it have a queue
		}
		l.run(2 * time.Minute)
		var was []int64
		for _, f := range l.flows {
			was = append(was, f.got)
		}
		share, mid, most := l.run(2 * time.Minute)
		least, largest := 1e9, 0.0
		for i, f := range l.flows {
			part := float64(f.got-was[i]) / 120 / l.rate * float64(c.n)
			least, largest = math.Min(least, part), math.Max(largest, part)
		}
		t.Logf("%d copies on %3.0f Mbit/s: %3.0f %% of the line, from %.2f to %.2f times their part, and the till waits %v, at most %v", c.n, c.mbit, share*100, least, largest, mid, most)
		if share < 0.95 || mid > 45*time.Millisecond || most > 120*time.Millisecond || least < 0.25 || largest > 2 {
			t.Errorf("%d copies on %.0f Mbit/s: %.0f %% of the line, from %.2f to %.2f times their part, and the till waits %v, at most %v", c.n, c.mbit, share*100, least, largest, mid, most)
		}
	}
}

// A machine stands still for a final copy: beside others it keeps half of the line, and
// other copies give way to it.
func TestAFinalCopyComesFirst(t *testing.T) {
	for _, others := range []int{1, 3} {
		l := shop()
		l.copyFlow(GiveHalf, 0)
		if share, mid, _ := l.run(60 * time.Second); share < 0.95 || mid > 90*time.Millisecond {
			t.Errorf("alone: %.0f %% of the line, and the till waits %v", share*100, mid)
		}
		for i := 0; i < others; i++ {
			l.add("others", l.now, l.now+40*time.Second)
		}
		if share, _, _ := l.run(40 * time.Second); share < 0.4 {
			t.Errorf("beside %d others: %.0f %% of the line", others, share*100)
		}
	}
	for _, begins := range []time.Duration{67 * time.Second, 87 * time.Second, 95 * time.Second, 112 * time.Second} {
		l := shop()
		for i := 0; i < 3; i++ {
			l.copyFlow(GiveWay, time.Duration(i)*5*time.Second).name = "other"
		}
		l.run(begins)
		f := l.copyFlow(GiveHalf, l.now)
		f.srtt += 30 * time.Millisecond
		f.way.j.base, f.way.j.best, f.way.j.known = 17*time.Millisecond, 1.2e6, true // of the copy before
		l.run(30 * time.Second)
		share, mid, most := l.run(3 * time.Minute)
		t.Logf("beside three other copies, from %v on: %3.0f %% of the line, and the till waits %v, at most %v", begins, share*100, mid, most)
		if share < 0.8 || mid > 80*time.Millisecond || most > 120*time.Millisecond {
			t.Errorf("beside three other copies, from %v on: %.0f %% of the line, and the till waits %v, at most %v", begins, share*100, mid, most)
		}
	}
}

// The clocks of two machines are never quite the same: a copy has its moment when another
// one has it. Once each has its part of the line none thinks that others fill it.
func TestMomentsWhenClocksDiffer(t *testing.T) {
	l := shop()
	for i := 0; i < 3; i++ {
		l.copyFlow(GiveWay, time.Duration(i)*7*time.Second).clock = time.Duration(i) * 5 * time.Second
	}
	l.run(2 * time.Minute)
	for i := 0; i < 10; i++ {
		l.run(30 * time.Second)
		for k, f := range l.flows {
			if f.way.j.doubt.old > 0 {
				t.Fatalf("after %v copy %d is in doubt: %+v, %v for the quiet line", l.now, k, f.way.j.doubt, f.way.j.base)
			}
		}
	}
}

// Nor does a transfer that lasts take that half away, and a download into the site holds
// it back no longer than any other copy.
func TestAFinalCopyWhenTheLineStaysFull(t *testing.T) {
	const ms = time.Millisecond
	l := shop()
	f := l.copyFlow(GiveHalf, 0)
	l.run(time.Minute)
	l.add("others", l.now, l.now+5*time.Minute)
	l.run(2 * time.Minute)
	share, _, _ := l.run(3 * time.Minute)
	t.Logf("beside a transfer that lasts %3.0f %% of the line", share*100)
	if share < 0.45 || share > 0.65 || f.way.j.doubt.alone {
		t.Errorf("beside a transfer that lasts: %.0f %% of the line, found nobody else: %v", share*100, f.way.j.doubt.alone)
	}
	l = shop()
	l.jitter = func(at time.Duration) time.Duration {
		if at < time.Minute {
			return 0
		}
		return 170*ms + (at%(8*time.Second))/100
	}
	l.copyFlow(GiveHalf, 0)
	l.run(3 * time.Minute)
	share, _, _ = l.run(3 * time.Minute)
	t.Logf("a download fills the other way: %3.0f %% of the line", share*100)
	if share < 0.85 {
		t.Errorf("a download fills the other way: %.0f %% of the line", share*100)
	}
}

// While a copy finds out how much the line takes a single long round trip does not hold it
// up, as there are many of them on a wireless line; two of them in a row do.
func TestOneLongRoundTripStopsNothing(t *testing.T) {
	for _, long := range []int{1, 2} {
		j, at, sent := &lineJudge{how: GiveWay}, lineZero, int64(0)
		held := false
		for i := 0; i < 20; i++ {
			l := lineLook{at: at, sent: sent, rtt: 20 * time.Millisecond}
			if i >= 12 && i < 12+long {
				l.rtt = 120 * time.Millisecond
			}
			was := j.rate
			j.look(l)
			held = held || j.rate < was
			at, sent = at.Add(lineEvery), sent+int64(j.rate*lineEvery.Seconds())
		}
		if held != (long > 1) {
			t.Errorf("%d long round trips: held up: %v", long, held)
		}
	}
}

// The moments in which next to nothing is sent: what they show, and what they do not.
func TestWhatAQuietMomentShows(t *testing.T) {
	const ms = time.Millisecond
	// The round trip as it is, and as it gets in a moment, looked at for so long.
	run := func(rtt, still time.Duration, d time.Duration) *lineJudge {
		j := &lineJudge{how: GiveWay, base: 20 * ms, best: 1e6, known: true}
		at, sent := lineZero, int64(0)
		for end := at.Add(d); at.Before(end); at = at.Add(lineEvery) {
			sent += int64(j.rate * lineEvery.Seconds())
			l := lineLook{at: at, sent: sent, rtt: rtt}
			if !j.till.IsZero() {
				l.rtt = still
			}
			moment, was := !j.till.IsZero(), j.was
			j.look(l)
			if moment && j.till.IsZero() {
				// Little was sent in it: that says nothing of the line.
				for i := 0; i < 3; i++ {
					at = at.Add(lineEvery)
					sent += int64(j.rate * lineEvery.Seconds())
					j.look(lineLook{at: at, sent: sent, rtt: rtt})
				}
				if rtt < 40*ms && j.rate < 0.9*was {
					t.Errorf("%v, %v in a moment: %.0f bytes a second after it, and %.0f before", rtt, still, j.rate, was)
				}
			}
		}
		return j
	}
	for _, c := range []struct {
		what       string
		rtt, still time.Duration
		after      time.Duration
		base       time.Duration
	}{
		{"the queue is its own", 38 * ms, 20 * ms, 5 * time.Minute, 20 * ms},
		{"it does not get shorter, once", 90 * ms, 88 * ms, 20 * time.Second, 20 * ms},
		{"nor a second time", 90 * ms, 88 * ms, 60 * time.Second, 20 * ms},
		{"it gets shorter, not as short as it was", 90 * ms, 60 * ms, 5 * time.Minute, 20 * ms},
	} {
		if j := run(c.rtt, c.still, c.after); j.base != c.base {
			t.Errorf("%s: after %v it takes %v for the round trip of the quiet line, not %v", c.what, c.after, j.base, c.base)
		}
	}
}

// In one building nothing is held back, however long the queue.
func TestNothingIsHeldBackInOneBuilding(t *testing.T) {
	var got [2]int64
	for i, how := range []Manner{TakeAll, GiveWay} {
		l := newLine(1000, 300*time.Microsecond, 20*time.Millisecond)
		f := l.copyFlow(how, 0)
		if how == GiveWay {
			f.way.wrote(lineZero, 0) // ShareLine
		}
		l.run(10 * time.Second)
		got[i] = f.got
	}
	if got[0] != got[1] {
		t.Fatalf("%d bytes, and %d with giving way", got[0], got[1])
	}
	// The system knows of a short round trip, although this one was long.
	j := &lineJudge{how: GiveWay}
	j.look(lineLook{at: lineZero, rtt: 9 * time.Millisecond, least: 400 * time.Microsecond})
	if !j.near {
		t.Fatal("not in one building")
	}
}

// A copy of what changed is over before it would have found out how much the line takes.
func TestTheNextCopyKnowsTheLine(t *testing.T) {
	defer func() { linesKnown.at = nil }()
	l := shop()
	f := l.copyFlow(GiveWay, 0)
	f.way.to = "192.0.2.7"
	l.run(30 * time.Second)
	f.way.remember()
	next := shop().copyFlow(GiveWay, 0)
	next.way.to = "192.0.2.7"
	next.way.recall()
	next.way.wrote(lineZero, 0)
	if j := next.way.j; j.rate < 1e6 || j.rate > 1.5e6 || j.base < 15*time.Millisecond || j.base > 20*time.Millisecond {
		t.Fatalf("the next one begins with %.0f bytes a second and %v", j.rate, j.base)
	}
	// Others filled the line then: it does not begin with a try, nor takes their queue for
	// the way.
	f.way.j.doubt = lineDoubt{old: 15 * time.Millisecond, next: lineZero.Add(-time.Minute), n: 300}
	f.way.j.base = 2 * time.Millisecond
	f.way.remember()
	next = shop().copyFlow(GiveWay, 0)
	next.way.to = "192.0.2.7"
	next.way.recall()
	for i := 0; i < 3; i++ {
		next.way.wrote(lineZero.Add(time.Duration(i)*lineEvery), 0)
		if j := next.way.j; j.try.runs {
			t.Fatalf("the next one begins with a try: %+v", j.doubt)
		}
	}
	if j := next.way.j; j.doubt.old != 0 || j.base != 15*time.Millisecond {
		t.Fatalf("the line is quiet again, and the next one is in doubt of it: %+v, %v", j.doubt, j.base)
	}
	other := shop().copyFlow(GiveWay, 0)
	other.way.to = "192.0.2.8"
	other.way.recall()
	other.way.wrote(lineZero, 0)
	if other.way.j.rate != lineStart {
		t.Fatalf("one to another address begins with %.0f bytes a second", other.way.j.rate)
	}
}

// What the system has taken it sends as it likes. So it is told to take little ahead, by
// the speed, as long as the copy gives way.
func TestTheSystemHoldsLittle(t *testing.T) {
	var told []int
	w := &lineWay{rtt: func() (now, least time.Duration, ok bool) { return 20 * time.Millisecond, 0, true }, unsent: func(most int) { told = append(told, most) }}
	w.share(GiveWay, 0, false)
	at := time.Now()
	look := func() {
		at = at.Add(lineEvery)
		w.wrote(at, 1000)
	}
	look()
	w.j.known, w.j.best = true, 100e6
	for _, rate := range []float64{50e6, 52e6, 40e6, 10e6, 1e6} {
		w.j.rate = rate
		w.little()
	}
	w.max = 20e6 // a limit that a person gave: it does not send more than that
	w.j.rate = 50e6
	w.little()
	w.share(TakeAll, 0, true)
	if want := []int{lineUnsent, 1e6, 200e3, lineUnsent, 400e3, 0}; !reflect.DeepEqual(told, want) {
		t.Fatalf("the system was told %v, not %v", told, want)
	}
	// In one building it is left alone.
	told = nil
	w = &lineWay{rtt: func() (now, least time.Duration, ok bool) { return time.Millisecond, 0, true }, unsent: w.unsent}
	w.share(GiveWay, 0, false)
	look()
	if told != nil {
		t.Fatalf("in one building the system was told %v", told)
	}
}

// A limit is kept in small pieces: a block that goes at once fills a narrow line for as
// long as it takes.
func TestALimitIsKeptInPieces(t *testing.T) {
	const limit = 1e6
	w := &lineWay{max: limit}
	now, most, sent := lineZero, 0, 0
	var gone []int // per step of 5 ms
	for i := 0; i < 2000; i++ {
		in := 0
		for in < 1<<30 {
			n, wait := w.piece(now, 1<<20)
			if wait > 0 {
				break
			}
			w.wrote(now, n)
			in += n
		}
		sent += in
		gone = append(gone, in)
		now = now.Add(5 * time.Millisecond)
	}
	for i := 20; i < len(gone); i++ {
		sum := 0
		for _, n := range gone[i-20 : i] {
			sum += n
		}
		if sum > most {
			most = sum
		}
	}
	if sent < 9.8e6 || sent > 10.1e6 || most > 0.14*limit {
		t.Fatalf("%d bytes in 10 s at a limit of %.0f a second, and %d of them within a tenth of a second", sent, limit, most)
	}
}

// What is written in pieces arrives as it was, no write has to end within the idle time
// as a whole, and one that fails says how far it came.
func TestPiecesArriveAsTheyWere(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	got := make(chan []byte, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- nil
			return
		}
		b, _ := io.ReadAll(c)
		got <- b
	}()
	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c := NewConn(raw)
	c.dl.idle = int64(300 * time.Millisecond)
	c.ShareLine(GiveWay, 2<<20)
	want := make([]byte, 1<<20)
	rand.New(rand.NewSource(1)).Read(want)
	at := time.Now()
	n, err := c.Raw().Write(want)
	if took := time.Since(at); err != nil || n != len(want) || took < 400*time.Millisecond {
		t.Fatalf("wrote %d in %v: %v", n, took, err)
	}
	if s := c.LineShare(); s.Gives || s.Turn < 150*time.Millisecond {
		t.Fatalf("%+v", s)
	}
	c.Close()
	if b := <-got; !bytes.Equal(b, want) {
		t.Fatalf("%d bytes arrived, not what was sent", len(b))
	}
	if n, err := c.Raw().Write(want); err == nil || n != 0 {
		t.Fatalf("wrote %d to a closed connection: %v", n, err)
	}
	left := 100000
	n, err = (&lineWay{max: 1e9}).write(func(p []byte) (int, error) {
		if len(p) > left {
			return left, io.ErrClosedPipe
		}
		left -= len(p)
		return len(p), nil
	}, want)
	if n != 100000 || err != io.ErrClosedPipe {
		t.Fatalf("100000 bytes were taken before it broke, and it says %d: %v", n, err)
	}
}

// How a connection shares the line can change while it sends: the wait of a write is
// counted on, what it knew of the line is there when it is asked to give way once more,
// and without a limit its writes go as they come.
func TestTheLineIsSharedAnotherWayFromNowOn(t *testing.T) {
	raw, far := net.Pipe()
	defer raw.Close()
	defer far.Close()
	c := NewConn(raw)
	if c.ShareLine(TakeAll, 0); c.dl.way.Load() != nil {
		t.Fatal("nothing is shared, and the writes go in pieces")
	}
	c.ShareLine(TakeAll, 1<<20) // the first limit comes later
	w := c.dl.way.Load()
	if w == nil {
		t.Fatal("no limit")
	}
	now := time.Now()
	w.piece(now, 1<<20)
	if n, wait := w.piece(now.Add(-lineBurst), 1<<20); n != 0 || wait <= 0 {
		t.Fatalf("%d bytes at once, and a wait of %v", n, wait)
	}
	w.waited(3*time.Second, 0)
	trip := 40 * time.Millisecond
	w.to, w.rtt = "192.0.2.77", func() (now, least time.Duration, ok bool) { return trip, 0, true }
	if c.ShareLine(GiveWay, 2<<20); w.max != 2<<20 || w.j == nil || w.j.how != GiveWay || !w.j.late {
		t.Fatalf("%+v %+v", w, w.j)
	}
	if !w.j.next.Before(time.Now().Add(time.Millisecond)) {
		t.Fatal("a connection that may see only its own queue waits before it looks for the quiet line")
	}
	w.j.known, w.j.best, w.j.base, w.j.gave, w.j.total = true, 5e6, 9*time.Millisecond, time.Minute, 2*time.Minute
	w.j.rate = 1 << 20 // below the limit: it waits because of others
	w.piece(now, 1)
	w.waited(time.Second, 0)
	c.ShareLine(TakeAll, 0)
	if n, wait := w.piece(time.Now(), 1<<20); n != 1<<20 || wait != 0 {
		t.Fatalf("without a limit %d bytes go at once, after %v", n, wait)
	}
	if s := c.LineShare(); s.How != TakeAll || s.Gives || s.Turn != 4*time.Second || s.Held != 3*time.Second || s.Gave != time.Minute || s.Total != 2*time.Minute {
		t.Fatalf("%+v", s)
	}
	c.ShareLine(GiveHalf, 0)
	if s := c.LineShare(); w.j == nil || w.j.base != 9*time.Millisecond || w.j.best != 5e6 || s.How != GiveHalf || s.Gave != time.Minute || s.Total != 2*time.Minute {
		t.Fatalf("%+v %+v", w.j, s)
	}
	c.ShareLine(GiveWay, 0)
	if w.j.how != GiveWay || w.j.best != 5e6 {
		t.Fatalf("%+v", w.j)
	}
}

// A machine at work wakes up a sleeper late. That a write waited for its turn meanwhile is
// no sign of a slow network, so all of that time counts.
func TestAWaitCountsAsLongAsItWas(t *testing.T) {
	var slept time.Duration
	defer func(f func(time.Duration)) { lineSleep = f }(lineSleep)
	lineSleep = func(d time.Duration) {
		at := time.Now()
		time.Sleep(d + 15*time.Millisecond)
		slept += time.Since(at)
	}
	w := &lineWay{max: 4 << 20}
	if _, err := w.write(func(p []byte) (int, error) { return len(p), nil }, make([]byte, 256<<10)); err != nil {
		t.Fatal(err)
	}
	if slept == 0 || w.turn < slept {
		t.Errorf("it waited %v, and %v of that count", slept, w.turn)
	}
}
