package transfer

import (
	"math"
	"math/rand"
	"sort"
	"testing"
	"time"
)

// simDisk is a disk in a time of its own (ms) that takes one request at a time, in
// the order in which they come: what a pace has to live with on an emulated IDE
// disk, or on one that is at its limit.
type simDisk struct {
	rnd    *rand.Rand
	each   float64                                   // what every request costs, whatever its size
	mbps   float64                                   // and then its bytes
	noise  func(rnd *rand.Rand, now float64) float64 // on top of a request: other VMs on the same storage
	others func(now float64) (reads, writes float64) // small ones of the machine's programs, a second
	flush  func(now float64) float64                 // one program writes three times, one after the other, and then rests for so long; nil: there is none
	free   float64                                   // it has done all that was asked by then
	now    float64
	next   float64   // of the machine's programs
	copies []float64 // when each read of the copy that may run at once begins
	probe  float64

	own   []float64 // how long the programs' small reads took
	bytes float64
	quiet []paceLook

	wrote   []simWrite // all writes, in the order in which they are done
	turn    float64    // of the program that flushes: its next write
	nth     int
	commits int

	p     *ReadPace // the copy also stands still for writes
	burst float64   // its present stretch of reading began; 0: none has
	ended float64   // its last read
}

type simWrite struct{ at, done float64 }

func rests(ms float64) func(float64) float64 { return func(float64) float64 { return ms } }

// flow is what the system counts of the writes from one moment to another.
func (d *simDisk) flow(from, to float64) paceFlow {
	f := paceFlow{secs: (to - from) / 1e3}
	for i := len(d.wrote) - 1; i >= 0 && d.wrote[i].done > from; i-- {
		if w := d.wrote[i]; w.done > to {
			f.waiting = f.waiting || w.at <= to
		} else {
			f.writes++
			f.took += time.Duration((w.done - w.at) * 1e6)
		}
	}
	if f.writes > 0 {
		f.took /= time.Duration(f.writes)
	}
	return f
}

// serve: a request that came at `at` is done at the time returned.
func (d *simDisk) serve(at float64, bytes int) float64 {
	d.free = math.Max(d.free, at) + d.each + float64(bytes)/d.mbps/1e3
	if d.noise != nil {
		d.free += d.noise(d.rnd, at)
	}
	return d.free
}

// other serves what the programs ask up to `until`.
func (d *simDisk) other(until float64) {
	for {
		if d.flush != nil && d.turn <= math.Min(d.next, until) {
			done := d.serve(d.turn, ProbeBytes)
			d.wrote = append(d.wrote, simWrite{d.turn, done})
			if d.turn, d.nth = done, d.nth+1; d.nth%3 == 0 {
				d.turn += d.rnd.ExpFloat64() * d.flush(done)
				d.commits++
			}
			continue
		}
		if d.next > until {
			return
		}
		r, w := d.others(d.next)
		if r+w == 0 {
			d.next += 100
			continue
		}
		done := d.serve(d.next, ProbeBytes)
		if d.rnd.Float64() < r/(r+w) {
			d.own = append(d.own, done-d.next)
		} else {
			d.wrote = append(d.wrote, simWrite{d.next, done})
		}
		d.next += d.rnd.ExpFloat64() * 1e3 / (r + w)
	}
}

// ask: n small reads of the pace, with the copy beside them or not.
func (d *simDisk) ask(n int, still bool, j *paceJudge) []time.Duration {
	var w []time.Duration
	if still {
		d.now = math.Max(d.now, d.free)
	}
	for i := 0; i < n; i++ {
		if !still {
			d.run(d.now+1+d.rnd.Float64()*40, j, nil)
		}
		d.other(d.now)
		done := d.serve(d.now, ProbeBytes)
		w = append(w, time.Duration((done-d.now)*1e6))
		d.now = done
	}
	if still {
		for i := range d.copies {
			d.copies[i] = math.Max(d.copies[i], d.now)
		}
	}
	return w
}

// look: small reads without the copy, for the pace to remember.
func (d *simDisk) look(n int, fair bool, j *paceJudge, usual func([]time.Duration) time.Duration) time.Duration {
	at, w := time.Unix(0, int64(d.now*1e6)), d.ask(n, true, j)
	d.quiet = append(d.quiet, paceLook{at: at, quiet: usual(w), all: w, fair: fair})
	return usual(w)
}

// compare is what ReadPace.fair does.
func (d *simDisk) compare(j *paceJudge) bool {
	still := d.look(paceFair, true, j, usualOf)
	return j.compared(usualOf(d.ask(paceFair, false, j)), still)
}

func ms(d time.Duration) float64 { return d.Seconds() * 1e3 }

func simTime(now float64) time.Time { return time.Unix(0, int64(now*1e6)) }

// watch lets the copy stand still and looks at the writes (ReadPace.watch).
func (d *simDisk) watch() (off paceFlow) {
	d.now = math.Max(d.now, d.free) // the read under way ends
	for from := d.now; ; {
		d.now += ms(paceEvery.blink)
		d.other(d.now)
		off = d.flow(from, d.now)
		if t := d.now - from; t >= ms(paceEvery.watchMost) || t >= ms(paceEvery.watch) && (off.writes >= paceFewest || off.writes == 0 && !off.waiting) {
			break
		}
	}
	for i := range d.copies {
		d.copies[i] = math.Max(d.copies[i], d.now)
	}
	return off
}

// heed is what ReadPace.look and compare do about the writes.
func (d *simDisk) heed(began float64) {
	on := d.flow(d.now-1e3, d.now)
	off := d.watch()
	still := d.now - began
	room, _ := d.p.writeRoom(off)
	x, more := heldUp(on, off, room)
	for n := 1; askAgain(n, x, off); n++ {
		from := d.now
		d.run(from+math.Max(2*ms(paceEvery.watch), 3*ms(d.p.cycle)), &d.p.c, nil)
		on = d.flow(from, d.now)
		off = d.watch()
		y, m := heldUp(on, off, room)
		x, more = math.Min(x, y), m
	}
	d.p.heed(simTime(d.now), time.Duration(still*1e6), x, more, on, off)
}

type simView struct {
	bytes, busy, sum, squares float64
	reads                     int
	waits                     []time.Duration
}

// run lets the copy read as j says, up to `until`.
func (d *simDisk) run(until float64, j *paceJudge, v *simView) {
	for {
		s := paceSteps[j.step]
		for len(d.copies) < s.reads {
			d.copies = append(d.copies, d.now)
		}
		first := 0
		for i := 0; i < s.reads; i++ {
			if d.copies[i] < d.copies[first] {
				first = i
			}
		}
		at := math.Max(d.copies[first], d.now)
		probe := v != nil && d.probe <= at
		if probe {
			at = math.Max(d.probe, d.now)
		}
		if at >= until {
			d.now = until
			return
		}
		d.now = at
		d.other(at)
		if probe {
			took := d.serve(at, ProbeBytes) - at
			v.waits = append(v.waits, time.Duration(took*1e6))
			d.probe = at + took + math.Min(math.Max(100, 32*took), 1000)
			continue
		}
		if d.p != nil && d.p.g.level > 0 { // ReadPace.may
			if b := paceBreaks[d.p.g.level]; d.burst == 0 {
				d.burst = at
			} else if at-d.burst >= ms(d.p.stretch(b)) {
				at = d.ended + math.Min(b*(d.ended-d.burst), ms(paceBreakMost))
				for i := range d.copies {
					d.copies[i] = math.Max(d.copies[i], at)
				}
				d.burst = 0
				continue
			}
		} else {
			d.burst = 0
		}
		took := d.serve(at, s.bytes) - at
		d.ended = math.Max(d.ended, at+took)
		d.copies[first] = at + took*(1+paceRests[j.rest])
		d.bytes += float64(s.bytes)
		if v != nil {
			v.bytes, v.reads = v.bytes+float64(s.bytes), v.reads+1
			v.sum, v.squares, v.busy = v.sum+took, v.squares+took*took, v.busy+took/float64(s.reads)
		}
	}
}

// simmed is what came of a copy.
type simmed struct {
	mbps               float64
	typical, mean, p95 float64 // ms, of the programs' small reads
	flushes            float64 // a second (simDisk.flush)
}

func (d *simDisk) result(from float64) simmed {
	r := simmed{mbps: d.bytes / 1e3 / (d.now - from), flushes: float64(d.commits) * 1e3 / (d.now - from)}
	sort.Float64s(d.own)
	for _, x := range d.own {
		r.mean += x / float64(len(d.own))
	}
	if n := len(d.own); n > 0 {
		r.typical, r.p95 = d.own[n/2], d.own[n*95/100]
	}
	return r
}

// copy reads for secs, at the pace that one of the judges says after every view: it
// sets j.step and j.rest.
func (d *simDisk) copy(secs float64, j *paceJudge, usual func([]time.Duration) time.Duration, one func(v paceView)) {
	end, look := d.now+secs*1e3, d.now
	for d.now < end {
		if d.now >= look || d.p != nil && !simTime(d.now).Before(d.p.nextLook) {
			began := d.now
			d.look(paceProbes, false, j, usual)
			look = d.now + 30e3
			if d.p != nil {
				d.p.looks = append(d.p.looks[:0], d.quiet...)
				d.heed(began)
			}
		}
		var v simView
		from := d.now
		for d.now < from+1e3 || (len(v.waits) < paceProbes || v.reads < 2*paceSteps[j.step].reads) && d.now < from+5e3 {
			d.run(d.now+100, j, &v)
		}
		p := ReadPace{tm: paceEvery, looks: append([]paceLook(nil), d.quiet...)}
		secs := (d.now - from) / 1e3
		one(paceView{rate: v.bytes / secs, wanted: true, others: true, wait: usual(v.waits), quiet: p.quiet(time.Unix(0, int64(d.now*1e6))), mean: p.mean(),
			gives: v.bytes / v.busy * 1e3, part: math.Min(1, v.busy/secs/1e3), holds: time.Duration(v.squares / v.sum / 2 * 1e6), data: true})
	}
}

// slowNowAndThen: storage that other VMs use too. Most requests are quick, one in
// ten takes very long.
func slowNowAndThen(rnd *rand.Rand, _ float64) float64 {
	if rnd.Float64() < 0.1 {
		return 30 + 50*rnd.Float64()
	}
	return 2 * math.Exp(0.5*rnd.NormFloat64())
}

// What the first release did wrong: on an emulated disk that takes one request at a
// time, on storage that other machines use too, it copied 7 MB/s of 95 (2026-12-25).
// The copy is to have most of what such a disk gives and still leave the programs
// more than a copy that never gives way; a disk at its limit through its own programs
// gets less of it, but no copy crawls; and a quick disk with a ceiling is read as
// before. A program that flushes what it writes gets more done, too, but the copy does
// not give way twice, for its reads and for its writes. (The runs are random but always
// the same ones.)
func TestPaceOnADiskThatTakesOneAtATime(t *testing.T) {
	load := func(reads, writes float64) func(float64) (float64, float64) {
		return func(float64) (float64, float64) { return reads, writes }
	}
	for _, c := range []struct {
		name    string
		d       simDisk
		speed   float64 // at least this part of what one read of 1 MiB after the other gets
		typical float64 // a small read of the programs, in ms, at the most
		less    float64 // and at the most this part of what it takes beside that
		flushes float64 // the program that flushes gets so many times as much done as beside that; 0: there is none
	}{
		{"most answers quick, some very slow", simDisk{each: 1.5, mbps: 100, noise: slowNowAndThen, others: load(20, 10)}, 0.55, 18, 0.8, 0},
		{"the same disk without the others on its storage", simDisk{each: 1.5, mbps: 100, others: load(40, 200)}, 0.65, 9, 0.6, 0},
		{"and a program that flushes without a pause", simDisk{each: 1.5, mbps: 100, others: load(40, 200), flush: rests(0.01)}, 0.65, 14, 0.8, 1.4},
		{"a program that does nothing but write, one after the other", simDisk{each: 3, mbps: 130, others: load(4, 0), flush: rests(0.01)}, 0.45, 12, 0.9, 2},
		{"slow for everybody for a minute", simDisk{each: 1.5, mbps: 100, others: load(12, 12), flush: rests(100), noise: func(rnd *rand.Rand, now float64) float64 {
			if now > 200e3 && now < 260e3 {
				return 15 + slowNowAndThen(rnd, now)
			}
			return 0
		}}, 0.75, 9, 1, 1},
		{"a ceiling and a database", simDisk{each: 0.1, mbps: 200, others: load(300, 100), flush: rests(5)}, 0.8, 0.8, 0.3, 2},
		{"a head that moves, most of its time for the programs", simDisk{each: 8, mbps: 150, others: load(50, 25)}, 0.5, 36, 0.85, 0},
		{"nearly all of its time", simDisk{each: 8, mbps: 150, others: load(80, 26)}, 0.25, 70, 0.6, 0},
	} {
		const secs, runs = 600, 6
		run := func(seed int64, copy func(d *simDisk)) simmed {
			d := c.d
			d.rnd = rand.New(rand.NewSource(seed))
			copy(&d)
			return d.result(0)
		}
		var got, all simmed
		for seed := int64(1); seed <= runs; seed++ {
			a := run(seed, func(d *simDisk) { d.run(secs*1e3, &paceJudge{step: paceStepFor(1)}, nil) })
			g := run(seed, func(d *simDisk) {
				d.p = newReadPace(PaceConfig{Yield: true})
				d.p.g.since = simTime(0)
				j := &d.p.c
				d.copy(secs, j, usualOf, func(v paceView) {
					if j.judge(v) {
						d.compare(j)
					}
				})
			})
			if g.mbps < a.mbps/4 {
				t.Errorf("%s, run %d: %.1f MB/s of %.1f: it crawls", c.name, seed, g.mbps, a.mbps)
			}
			got.mbps, got.typical, got.flushes = got.mbps+g.mbps/runs, got.typical+g.typical/runs, got.flushes+g.flushes/runs
			all.mbps, all.typical, all.flushes = all.mbps+a.mbps/runs, all.typical+a.typical/runs, all.flushes+a.flushes/runs
		}
		t.Logf("%s: %.1f MB/s, %.1f ms, %.0f flushes a second; never giving way %.1f, %.1f and %.0f", c.name, got.mbps, got.typical, got.flushes, all.mbps, all.typical, all.flushes)
		if got.mbps < all.mbps*c.speed {
			t.Errorf("%s: %.1f MB/s, want at least %.0f %% of %.1f", c.name, got.mbps, c.speed*100, all.mbps)
		}
		if got.typical > c.typical || got.typical > all.typical*c.less {
			t.Errorf("%s: the programs' small reads take %.1f ms, want at most %.1f; they take %.1f beside a copy that never gives way", c.name, got.typical, c.typical, all.typical)
		}
		if got.flushes < all.flushes*c.flushes {
			t.Errorf("%s: %.1f flushes a second, want at least %.1f times the %.1f beside a copy that never gives way", c.name, got.flushes, c.flushes, all.flushes)
		}
	}
}

// The storage that other machines use too is very slow for a while, for everybody, and a
// program ends that was at work: the copy is back at its speed within seconds. The
// first release stayed at 5 to 8 MB/s of 25 until the program ended, and 55 s longer.
func TestPaceComesBackSoon(t *testing.T) {
	quick := func(rnd *rand.Rand, _ float64) float64 {
		if rnd.Float64() < 0.02 {
			return 35 + 35*rnd.Float64()
		}
		return 0.8 * math.Exp(0.6*rnd.NormFloat64())
	}
	const over = 130e3
	for _, c := range []struct {
		name string
		d    simDisk
		part float64 // of the speed of a copy that never gives way, from 20 s after it is over
	}{
		{"storage slow for everybody for a minute", simDisk{each: 1.2, mbps: 100, noise: func(rnd *rand.Rand, now float64) float64 {
			if now > 60e3 && now < over {
				return 60 + 200*rnd.Float64()
			}
			return quick(rnd, now)
		}, others: func(now float64) (float64, float64) {
			if now > 60e3 && now < over {
				return 2, 0.5
			}
			return 150, 5
		}}, 0.55},
		{"a program with 150 reads a second ends", simDisk{each: 1.2, mbps: 100, noise: quick, others: func(now float64) (float64, float64) {
			if now < over {
				return 150, 5
			}
			return 5, 5
		}}, 0.75},
	} {
		const runs, secs = 6, 40e3
		var got, all float64
		for seed := int64(1); seed <= runs; seed++ {
			d := c.d
			d.rnd = rand.New(rand.NewSource(seed))
			d.run(over+20e3, &paceJudge{step: paceStepFor(1)}, nil)
			b := d.bytes
			d.run(over+20e3+secs, &paceJudge{step: paceStepFor(1)}, nil)
			all += (d.bytes - b) / 1e3 / secs / runs

			d = c.d
			d.rnd = rand.New(rand.NewSource(seed))
			d.p = newReadPace(PaceConfig{Yield: true})
			d.p.g.since = simTime(0)
			from, b := 0.0, 0.0
			d.copy((over+20e3+secs)/1e3, &d.p.c, usualOf, func(v paceView) {
				if d.p.c.judge(v) {
					d.compare(&d.p.c)
				}
				if from == 0 && d.now >= over+20e3 {
					from, b = d.now, d.bytes
				}
			})
			got += (d.bytes - b) / 1e3 / (d.now - from) / runs
		}
		t.Logf("%s: %.1f MB/s from 20 s after it on, %.1f never giving way", c.name, got, all)
		if got < all*c.part {
			t.Errorf("%s: %.1f MB/s from 20 s after it on, want at least %.0f %% of %.1f", c.name, got, c.part*100, all)
		}
	}
}

// The program for which the copy stands still ends, or writes half as much by itself: after
// one or two looks the copy reads all the time again. It took up to 80 s, the minute for
// which it keeps to its breaks after tries that failed, and the time to the next look.
func TestPaceComesBackWhenLessIsWritten(t *testing.T) {
	for _, c := range []struct {
		name string
		then float64 // simDisk.flush from then on
	}{
		{"it ends", 1e12},
		{"half as much", 9}, // three writes of 3 ms, and so long something else
	} {
		const runs = 8
		stood, most := 0, 0.0
		for seed := int64(1); seed <= runs; seed++ {
			over := 100e3 + 7e3*float64(seed)
			d := simDisk{each: 3, mbps: 700, rnd: rand.New(rand.NewSource(seed)), p: newReadPace(PaceConfig{Yield: true}),
				others: func(float64) (float64, float64) { return 4, 0 }, flush: func(now float64) float64 {
					if now < over {
						return 0.01
					}
					return c.then
				}}
			d.p.g.since = simTime(0)
			level, back := 0, 0.0
			d.copy(over/1e3+100, &d.p.c, usualOf, func(v paceView) {
				if d.p.c.judge(v) {
					d.compare(&d.p.c)
				}
				if d.now < over {
					level = d.p.g.level
				} else if back == 0 && d.p.g.level == 0 {
					back = (d.now - over) / 1e3
				}
			})
			if level > 0 {
				stood++
				if back == 0 {
					back = math.Inf(1)
				}
				most = math.Max(most, back)
			}
		}
		t.Logf("%s: the copy stood still for it in %d of %d runs, and for %.0f s more at the most", c.name, stood, runs, most)
		if stood < runs/2 {
			t.Errorf("%s: the copy stood still for it in %d of %d runs only", c.name, stood, runs)
		}
		if limit := (paceEvery.look + 5*time.Second).Seconds(); most > limit {
			t.Errorf("%s: the copy stands still for %.0f s more, want at most %.0f", c.name, most, limit)
		}
	}
}

// A machine that has hardly anything to do and writes now and then: the copy never stands
// still for that, and the looks at it cost hardly anything.
func TestPaceLeavesAnIdleMachineAlone(t *testing.T) {
	for _, c := range []struct {
		name string
		d    simDisk
	}{
		{"one write a second", simDisk{each: 3, mbps: 130, others: func(float64) (float64, float64) { return 1, 1 }}},
		{"three in a row every five seconds", simDisk{each: 3, mbps: 130, others: func(float64) (float64, float64) { return 1, 0 }, flush: rests(5000)}},
		{"three in a row every five seconds, a quick disk", simDisk{each: 0.1, mbps: 200, others: func(float64) (float64, float64) { return 1, 0 }, flush: rests(5000)}},
	} {
		for seed := int64(1); seed <= 8; seed++ {
			d := c.d
			d.rnd, d.p = rand.New(rand.NewSource(seed)), newReadPace(PaceConfig{Yield: true})
			d.p.g.since = simTime(0)
			stood, looks, next := 0.0, 0, time.Time{}
			d.copy(600, &d.p.c, usualOf, func(v paceView) {
				if d.p.c.judge(v) {
					d.compare(&d.p.c)
				}
				if stood == 0 && d.p.g.level > 0 {
					stood = d.now / 1e3
				}
				if d.p.nextLook != next {
					looks, next = looks+1, d.p.nextLook
				}
			})
			if stood > 0 || looks > 30 {
				t.Errorf("%s, run %d: the copy stood still for it after %.0f s (0: never), and for %d looks", c.name, seed, stood, looks)
			}
		}
	}
}
