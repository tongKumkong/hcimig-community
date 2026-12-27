package transfer

import (
	"flag"
	"math"
	"math/rand"
	"sync"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// sideStore is storage in a time of its own (seconds), with the disks of one copy on
// it. They get their places from sideRun, and their reads at once from paceJudge, as
// in a copy that runs.
type sideStore struct {
	name    string
	gib     []float64                 // the disks, by number
	through bool                      // a platform hands them out (SharedStorage)
	opens   float64                   // ... and needs so long to have one more ready
	refuses func(now float64) bool    // ... or says that it does not
	each    float64                   // MB/s that one disk gives at the most (small reads wait behind the copy's for that, too); 0: all there is
	all     float64                   // MB/s of the storage
	apart   bool                      // of each disk: every one lies on storage of its own
	left    func(now float64) float64 // others leave this part of it
	late    float64                   // ms until a read is answered
	jump    float64                   // ms until the heads are at another disk or place; 0: there are none
	line    float64                   // MB/s to the new VM
	limit   func(now float64) float64 // MB/s that the copy is told to keep to; 0: none
	own     bool                      // the machine's programs are at work, on every disk
	most    func(now float64) int     // the manager's word
	back    float64                   // MB/s at which the new VM reads what it holds (a verify); 0: it need not
	noise   float64                   // one part in so many, from one look to the next
	tails   bool                      // one small read in ten takes 20 times as long
	writes  func(reads int) float64   // ms that a write of the programs takes while so many disks are read, on storage that they share or of its own; nil: nobody writes

	rnd   *rand.Rand
	now   float64
	ready map[int]float64 // the platform has a disk ready by then ...
	again float64         // ... and is not asked for another before, after it refused
	pause float64
	r     *sideRun
	secs  [sideMost + 1]float64 // with so many disks read
	waits float64               // ms, of the programs' small reads on the disks that are read ...
	small int                   // ... which are so many
	tries int                   // so often a disk was taken in
	told  map[int]int64         // bytes that the new VM has read of each disk
	watch *simWatch
}

type sideStoreDisk struct {
	inventory.Disk
	st *sideStore
}

func (d *sideStoreDisk) Info() inventory.Disk                    { return d.Disk }
func (d *sideStoreDisk) ReadAt(p []byte, off int64) (int, error) { return len(p), nil }
func (d *sideStoreDisk) Close() error                            { return nil }

type sideOwnDisk struct{ *sideStoreDisk }

func (sideOwnDisk) ProbeRead(int64) (time.Duration, error) { return time.Millisecond, nil }
func (sideOwnDisk) DiskLoad() (DiskLoad, bool)             { return DiskLoad{}, false }

type sidePortDisk struct{ *sideStoreDisk }

func (sidePortDisk) SharedStorage() {}
func (sidePortDisk) ComesAs(int)    {}
func (sidePortDisk) Rests(bool)     {}

// Ready: a platform that refuses is asked again after 10 s, and later each time, as
// internal/scp does.
func (d sidePortDisk) Ready(ask bool) (now, soon bool) {
	st := d.st
	at, ok := st.ready[d.Index]
	if !ok && ask && st.now >= st.again {
		if st.refuses != nil && st.refuses(st.now) {
			st.pause = math.Min(math.Max(10, st.pause*2), 900)
			st.again = st.now + st.pause
			return false, false
		}
		at, ok, st.pause = st.now+st.opens, true, 0
		st.ready[d.Index] = at
	}
	return ok && st.now >= at, ok
}

// copy copies all disks and returns how that went. one: one after another.
func (st sideStore) copy(t *testing.T, seed int64, one bool) *sideStore {
	t.Helper()
	st.rnd, st.ready, st.told = rand.New(rand.NewSource(seed)), map[int]float64{0: 0}, map[int]int64{}
	s := &sender{o: SendOptions{Workers: 8, Yield: st.own}, bs: 1 << 20, ahead: true, hands: make(chan *hand, 28)}
	if st.most != nil {
		s.o.DisksAtOnce = func() int { return st.most(st.now) }
	}
	for i, gib := range st.gib {
		size := int64(gib * (1 << 30))
		d := &sideStoreDisk{inventory.Disk{Index: i, Size: size}, &st}
		sd := &sendDisk{idx: i, size: size, bs: 1 << 20, n: (size + 1<<20 - 1) >> 20, plan: size, src: sideOwnDisk{d}, judged: make(chan struct{}), over: make(chan struct{})}
		o := PaceConfig{Start: 8, Yield: st.own}
		if st.through {
			sd.src, o.Through, o.Start = sidePortDisk{d}, true, 2
		}
		sd.cond, sd.pace = sync.NewCond(&sd.mu), newReadPace(o)
		s.disks.all, s.reads = append(s.disks.all, sd), append(s.reads, size)
	}
	most := sideMost
	if one {
		most = 1
	}
	st.r = s.newSideRun(most, func(sd *sendDisk, _ int) {
		sd.span = s.o.Trace.Step("disk.send", nil)
		s.take(sd)
	})
	st.r.watch, st.watch = nil, &simWatch{st: &st, now: make([]paceLoad, len(st.gib)), done: make([]float64, len(st.gib)), ms: make([]float64, len(st.gib)), busy: make([]bool, len(st.gib))}
	if st.writes != nil {
		st.r.watch = st.watch
	}
	const dt = 0.25 // sideEvery.tick
	for n, epoch := 0, time.Unix(1e9, 0); ; n++ {
		was := len(st.r.on)
		at := epoch.Add(time.Duration(st.now * 1e9))
		if st.limit != nil {
			s.now.next(Speed{Yield: st.own, BytesPerSec: int64(st.limit(st.now) * 1e6)})
		}
		st.r.places(at)
		if len(st.r.on) > was {
			st.tries++
		}
		if len(st.r.open) == 0 {
			return &st
		}
		if st.now > 40*sum(st.gib) { // 25 MB/s
			t.Fatalf("%s: the copy does not end: %d disks are read, %d are open", st.name, len(st.r.on), len(st.r.open))
		}
		if st.now >= st.watch.until {
			st.read(at, dt, n%4 == 3)
		}
		st.watch.goOn(at, dt)
		st.now += dt
	}
}

// simWatch is the sideWatch of a sideStore: a program writes to each disk, much for some
// seconds and little for some more.
type simWatch struct {
	st    *sideStore
	now   []paceLoad
	busy  []bool
	done  []float64
	ms    []float64
	under *sideLook // a look, which ends ...
	until float64   // ... then; the copy stands still
	stood float64
	looks int
}

// flow is what becomes of the writes to a disk in so many seconds while these are read.
func (w *simWatch) flow(disk int, secs float64, reads []*sendDisk) paceFlow {
	st, n := w.st, 0
	for _, sd := range reads {
		if sd.idx == disk || !st.apart {
			n++
		}
	}
	each, perSec := st.writes(n), 4.0
	if w.busy[disk] {
		perSec = 150
	}
	perSec = math.Min(perSec, 1e3/each)
	f := paceFlow{secs: secs, took: time.Duration(each * (0.9 + 0.2*st.rnd.Float64()) * 1e6), waiting: w.busy[disk]}
	for t := st.rnd.ExpFloat64() / perSec; t < secs; t += st.rnd.ExpFloat64() / perSec {
		f.writes++
	}
	return f
}

func (w *simWatch) goOn(at time.Time, dt float64) {
	if w.st.writes == nil {
		return
	}
	for d := range w.now {
		if p := dt / 5; w.st.rnd.Float64() < p { // five seconds on the average
			w.busy[d] = !w.busy[d]
		}
		reads := w.st.r.on
		if w.until > w.st.now {
			reads = nil
		}
		f := w.flow(d, dt, reads)
		w.done[d], w.ms[d] = w.done[d]+f.writes, w.ms[d]+f.writes*ms(f.took)
		w.now[d] = paceLoad{ok: true, timed: true, at: at.Add(time.Duration(dt * 1e9)), writes: uint64(w.done[d]), writeMS: uint32(w.ms[d])}
		if f.waiting {
			w.now[d].waiting = 1
		}
	}
}

func (w *simWatch) loads(time.Time) []paceLoad { return append([]paceLoad(nil), w.now...) }

func (w *simWatch) begin(paces []*ReadPace, disks int, _ time.Time) {
	flows := func(secs float64, reads []*sendDisk) (l []paceFlow) {
		for d := range w.now {
			l = append(l, w.flow(d, secs, reads))
		}
		return withAll(l)
	}
	still := 0.0
	watch := func(reads []*sendDisk) []paceFlow {
		for t := 0.25; ; t += 0.25 {
			if l := flows(t, reads); t >= 1 || enoughWrites(l, time.Duration(t*1e9), time.Second) {
				still += t
				return l
			}
		}
	}
	w.looks++
	l, on, secs := &sideLook{}, w.st.r.on, 1.5
	for more := true; more; secs = 0.5 {
		r := sideRound{on: flows(secs, on), off: watch(nil)}
		for i := 0; disks > 1 && i < disks && r.slower(); i++ {
			r.alone = append(r.alone, watch(on[i:i+1]))
		}
		more = l.add(r, func(off paceFlow) time.Duration { room, _ := paceRoom(off.took); return room }) && !l.sure(disks)
	}
	l.still, w.under, w.until = time.Duration(still*1e9), l, w.st.now+still
	w.stood += still
}

func (w *simWatch) found() (l *sideLook) {
	if w.st.now >= w.until {
		l, w.under = w.under, nil
	}
	return l
}

func (w *simWatch) close() {}

func sum(l []float64) (s float64) {
	for _, x := range l {
		s += x
	}
	return s
}

// readBack is what the new VM does in dt seconds: it reads the open disks as far as it was
// asked to, those that wait as well.
func (st *sideStore) readBack(at time.Time, dt float64) {
	asked := func(sd *sendDisk) int64 {
		if !st.r.s.disks.pieces || sd.askedAll {
			return sd.size
		}
		return sd.askedTo * sd.bs
	}
	var busy []*sendDisk
	for _, sd := range st.r.open {
		if need, _ := sd.state(); need == sideReads {
			st.r.s.piece(sd, sd.scan/sd.bs, at)
		}
		if st.told[sd.idx] < asked(sd) {
			busy = append(busy, sd)
		}
	}
	for _, sd := range busy {
		n := st.told[sd.idx] + int64(st.back*1e6*dt)/int64(len(busy))
		if n > asked(sd) {
			n = asked(sd)
		}
		st.told[sd.idx], sd.owed = n, (asked(sd)-n)/sd.bs
	}
}

// read is what the storage does in dt seconds. judge: the paces look at it.
func (st *sideStore) read(at time.Time, dt float64, judge bool) {
	if st.back > 0 {
		st.readBack(at, dt)
	}
	on := append([]*sendDisk(nil), st.r.on...)
	st.secs[len(on)] += dt
	all, line, queue, sum := st.all, st.line, 0.0, 0.0
	if st.left != nil {
		all *= st.left(st.now)
	}
	ask := make([]float64, len(on)) // MB that are asked for at once
	for i, sd := range on {
		step := paceSteps[sd.pace.c.step]
		ask[i] = float64(step.reads*step.bytes) / 1e6
		queue += ask[i]
	}
	turn := queue/all*1e3 + st.jump*float64(len(on)) // ms: the heads do one disk's reads after the other's
	gets := make([]float64, len(on))
	for i, sd := range on {
		one := float64(paceSteps[sd.pace.c.step].bytes) / 1e3 / all // ms
		gets[i] = math.Min(ask[i]/(st.late+one)*1e3/(1+paceRests[sd.pace.c.rest]), all)
		if st.each > 0 {
			gets[i] = math.Min(gets[i], st.each)
		}
		if st.jump > 0 && len(on) > 1 && !st.apart {
			gets[i] = math.Min(gets[i], ask[i]/turn*1e3)
		}
		if st.back > 0 {
			gets[i] = math.Min(gets[i], float64(st.told[sd.idx]-sd.scan)/1e6/dt)
		}
		sum += gets[i]
	}
	if !st.apart {
		line = math.Min(line, all)
	}
	if st.limit != nil && st.limit(st.now) > 0 {
		line = math.Min(line, st.limit(st.now))
	}
	k := math.Max(0.1, 1+st.noise*st.rnd.NormFloat64())
	if sum > line {
		k *= line / sum
	}
	for i, sd := range on {
		n := int64(gets[i] * k * dt * 1e6)
		if n >= sd.size-sd.scan {
			n, sd.at = sd.size-sd.scan, sideEnds
			defer st.r.ends(sd)
		}
		sd.scan, sd.readBytes = sd.scan+n, sd.readBytes+n
		if judge && !st.own {
			sd.pace.c.judge(paceView{rate: gets[i] * k * 1e6, wanted: true})
		}
	}
	if !st.own {
		return
	}
	// small is a small read of the machine's programs on disk sd: it stands in line behind
	// what the copy has asked for there and the storage has not done yet, but for what it asks
	// for on disk but.
	small := func(sd, but *sendDisk) time.Duration {
		before, busy, own := 0.0, 0.0, 0.0
		for i, o := range on {
			if o == but {
				continue
			}
			if o == sd || !st.apart {
				before, busy = before+ask[i], busy+gets[i]*k/all
			}
			if o == sd && st.each > 0 {
				own = ask[i] * 1e3 / st.each * math.Min(gets[i]*k/st.each, 1)
			}
		}
		ms := 0.2 + 0.2*st.rnd.ExpFloat64() + st.rnd.Float64()*(before*1e3/all*math.Min(busy, 1)+own+st.jump)
		if st.tails && st.rnd.Intn(10) == 0 {
			ms *= 20
		}
		return time.Duration(ms * 1e6)
	}
	for _, sd := range on {
		for i := 0; i < 2; i++ {
			st.waits, st.small = st.waits+ms(small(sd, nil)), st.small+1
		}
	}
	some := func(n int, sd, but *sendDisk) (w []time.Duration) {
		for i := 0; i < n; i++ {
			w = append(w, small(sd, but))
		}
		return w
	}
	for i, sd := range on { // as ReadPace.run does
		p := sd.pace
		w := some(2, sd, nil)
		p.waits, p.probed = append(p.waits, w...), append(p.probed, w...)
		if len(p.looks) == 0 || at.Sub(p.looks[len(p.looks)-1].at) >= p.tm.look {
			q := some(paceProbes, sd, sd)
			p.looks = append(p.looks, paceLook{at: at, quiet: usualOf(q), all: q})
		}
		if !judge {
			continue
		}
		if p.ask {
			p.stills = append(p.stills, some(paceProbes, sd, sd)...)
		}
		v := paceView{rate: gets[i] * k * 1e6, wanted: true, others: true, wait: usualOf(p.waits), quiet: p.quiet(at), mean: p.mean(), gives: gets[i] * k * 1e6, part: 1, data: true}
		v.holds = time.Duration(float64(paceSteps[p.c.step].bytes) / all / 2 * 1e3)
		p.waits = p.waits[:0]
		if p.c.judge(v) && p.c.compared(usualOf(some(paceFair, sd, nil)), usualOf(some(paceFair, sd, sd))) {
			p.gaveWay++
		}
	}
}

// With so many seeds the disks have the size of a real file server's (minutes).
var sideSeeds = flag.Int("side.seeds", 0, "seeds of TestDisksAtOnceOnStorageOfAllKinds, with disks of 1 TiB and more")

// How long a first copy takes on storage of different kinds, one disk after another
// and with as many at once as pay.
func TestDisksAtOnceOnStorageOfAllKinds(t *testing.T) {
	four := []float64{1024, 1024, 1024, 1024}
	part, seeds := 0.15, 1
	if *sideSeeds > 0 {
		part, seeds = 1, *sideSeeds
	}
	scp := func(s sideStore) sideStore {
		s.through, s.opens, s.each, s.line, s.late = true, 40, 100, 1100, 5
		return s
	}
	during := func(from, to, then, before float64) func(float64) float64 { // hours, with disks of 1 TiB
		return func(now float64) float64 {
			if now >= from*3600*part && now < to*3600*part {
				return then
			}
			return before
		}
	}
	allowed := during(1, 2, 1, 2)
	for _, c := range []struct {
		sideStore
		least, most float64 // so many times as fast
	}{
		{scp(sideStore{name: "SCP, 100 MB/s for each disk", gib: four, all: 2000}), 3.5, 4},
		{scp(sideStore{name: "SCP, a system disk beside a large one", gib: []float64{100, 3072, 512, 512}, all: 2000}), 1.33, 1.37},
		{scp(sideStore{name: "SCP, seven disks", gib: []float64{100, 600, 600, 600, 600, 600, 600}, all: 2000}), 2.8, 4},
		{scp(sideStore{name: "SCP, the storage has 130 MB/s", gib: four, all: 130}), 0.99, 1.02},
		{scp(sideStore{name: "SCP, the storage is busy for two hours", gib: four, all: 500, left: during(1, 3, 0.25, 1)}), 2, 2.6},
		{scp(sideStore{name: "SCP, no further port for two hours", gib: four, all: 2000, refuses: func(now float64) bool { return during(0, 2, 1, 0)(now) == 1 }}), 1.75, 2.6},
		{scp(sideStore{name: "SCP, the manager allows two, and one for an hour", gib: four, all: 2000, most: func(now float64) int { return int(allowed(now)) }}), 1.75, 1.9},
		{scp(sideStore{name: "SCP, a limit for two hours", gib: four, all: 2000, limit: during(0, 2, 5, 0)}), 2.6, 3.4},
		{sideStore{name: "10 Gbit/s, 400 MB/s for each disk", gib: four, each: 400, all: 5000, line: 1100, late: 5}, 2.2, 2.8},
		{sideStore{name: "1 Gbit/s", gib: four, each: 400, all: 5000, line: 112, late: 5}, 0.98, 1.01},
		{sideStore{name: "one storage of 400 MB/s", gib: four, all: 400, line: 1100, late: 5}, 0.98, 1.01},
		{sideStore{name: "spinning disks", gib: four, all: 150, line: 1100, late: 5, jump: 12}, 0.98, 1.01},
		{sideStore{name: "spinning disks, 10 GiB each", gib: []float64{10 / part, 10 / part, 10 / part, 10 / part}, all: 150, line: 1100, late: 5, jump: 12}, 0.97, 1.01},
		{scp(sideStore{name: "a verify, SCP", gib: four, all: 2000, back: 2000}), 3.5, 4},
		{sideStore{name: "a verify, both storages alike", gib: four, all: 200, back: 200, line: 1100, late: 5}, 0.98, 1.1},
		{sideStore{name: "a verify, the new VM's storage is faster", gib: four, all: 200, back: 800, line: 1100, late: 5}, 0.98, 1.03},
		{sideStore{name: "a verify, the new VM's storage is slower", gib: four, all: 400, back: 200, line: 1100, late: 5}, 0.98, 1.1},
		{sideStore{name: "programs at work, one storage", gib: four, all: 400, line: 1100, late: 5, own: true}, 0.93, 1.15},
		{sideStore{name: "programs at work, one storage that has more", gib: four, all: 3000, line: 1100, late: 5, own: true}, 0.97, 1.03},
		{sideStore{name: "programs at work, each disk on its own", gib: four, all: 400, apart: true, line: 1100, late: 5, own: true}, 2.7, 4},
		{sideStore{name: "programs at work, each on slower storage", gib: four, all: 200, apart: true, line: 1100, late: 5, own: true}, 3.2, 4},
		{sideStore{name: "programs at work, each on spinning disks", gib: four, all: 150, apart: true, line: 1100, late: 5, jump: 12, own: true}, 2, 4},
		{sideStore{name: "programs at work, each with some slow answers", gib: four, all: 200, apart: true, line: 1100, late: 5, own: true, tails: true}, 2.1, 4},
		{sideStore{name: "programs at work, a limit for each disk", gib: four, all: 1000, each: 100, line: 1100, late: 5, own: true}, 1.7, 4},
		{sideStore{name: "programs at work, spinning disks", gib: four, all: 150, line: 1100, late: 5, jump: 12, own: true}, 0.93, 1.07},
		{sideStore{name: "programs that write, held up beside two disks", gib: four, all: 1000, each: 100, line: 1100, late: 5, own: true, writes: func(n int) float64 { return []float64{4, 5, 40, 60, 80}[n] }}, 0.93, 1.05},
		{sideStore{name: "programs that write, held up beside three", gib: four, all: 1000, each: 100, line: 1100, late: 5, own: true, writes: func(n int) float64 { return []float64{4, 5, 6, 8, 12}[n] }}, 1.3, 2.1},
		{sideStore{name: "programs that write, not held up", gib: four, all: 1000, each: 100, line: 1100, late: 5, own: true, writes: func(n int) float64 { return []float64{4, 5, 5.2, 5.4, 5.6}[n] }}, 1.7, 4},
		{sideStore{name: "programs that write, each disk on its own", gib: four, all: 200, apart: true, line: 1100, late: 5, own: true, writes: func(n int) float64 { return []float64{4, 6}[n] }}, 2.7, 4},
	} { // (With programs at work each run ends otherwise: these hold for a hundred seeds.)
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.noise = 0.1
			c.gib = append([]float64(nil), c.gib...)
			for i := range c.gib {
				c.gib[i] *= part
			}
			worst, best := math.Inf(1), 0.0
			var was, now *sideStore
			for seed := 1; seed <= seeds; seed++ {
				was, now = c.copy(t, int64(seed), true), c.copy(t, int64(seed), false)
				worst, best = math.Min(worst, was.now/now.now), math.Max(best, was.now/now.now)
			}
			t.Logf("%-50s %6.2f h -> %5.2f h, %.3f to %.3f times as fast; %3d tries; %3.0f %3.0f %3.0f %3.0f %% of the time with 1 to 4", c.name, was.now/3600, now.now/3600,
				worst, best, now.tries, now.secs[1]/now.now*100, now.secs[2]/now.now*100, now.secs[3]/now.now*100, now.secs[4]/now.now*100)
			if worst < c.least || best > c.most {
				t.Errorf("%s: %.3f to %.3f times as fast as one after another, want %.2f to %.2f", c.name, worst, best, c.least, c.most)
			}
			if c.writes != nil {
				a, b := sum(was.watch.done)/was.now, sum(now.watch.done)/now.now
				if t.Logf("%-50s writes of the programs a second: %.0f -> %.0f; %d looks, %.1f %% of the time", "", a, b, now.watch.looks, now.watch.stood/now.now*100); b < a*0.9 {
					t.Errorf("%s: the programs write %.0f times a second, %.0f with one disk at a time", c.name, b, a)
				}
			}
			if c.own {
				before, beside := was.waits/float64(was.small), now.waits/float64(now.small)
				room, _ := paceRoom(time.Duration((0.4 + c.jump/2) * 1e6))
				if t.Logf("%-50s small reads of the programs: %.2f ms -> %.2f ms", "", before, beside); beside > before*1.1+ms(room)/2 {
					t.Errorf("%s: the programs' small reads take %.2f ms, %.2f with one disk at a time", c.name, beside, before)
				}
			}
		})
	}
}

// A disk that comes to its end gives its place up, and needs one again when its record is
// not relied on any more. Both can happen from one look to the next.
func TestADiskThatNeedsAPlaceAgainGetsOne(t *testing.T) {
	for name, is := range map[string]func(s *sender, sd *sendDisk){
		"at its end, and again":        func(s *sender, sd *sendDisk) { s.ends(sd); s.waits(sd) },
		"it got one meanwhile":         func(s *sender, sd *sendDisk) { s.waits(sd) },
		"it had none, and is compared": func(s *sender, sd *sendDisk) { sd.at = sideFree; s.waits(sd) },
	} {
		st := &sideStore{gib: []float64{1, 1, 1}, ready: map[int]float64{}, rnd: rand.New(rand.NewSource(1))}
		s := &sender{o: SendOptions{Workers: 2}, bs: 1 << 20, hands: make(chan *hand, 28)}
		for i := range st.gib {
			d := &sideStoreDisk{inventory.Disk{Index: i, Size: 1 << 30}, st}
			sd := &sendDisk{idx: i, size: 1 << 30, plan: 1 << 30, src: sideOwnDisk{d}, judged: make(chan struct{}), over: make(chan struct{})}
			sd.cond, sd.pace = sync.NewCond(&sd.mu), newReadPace(PaceConfig{})
			s.disks.all, s.reads = append(s.disks.all, sd), append(s.reads, 1<<30)
		}
		s.disks.wake = make(chan struct{}, 1)
		r := s.newSideRun(sideMost, func(sd *sendDisk, _ int) { s.take(sd) })
		now := time.Unix(1e9, 0)
		r.places(now)
		is(s, s.disks.all[0])
		r.places(now)
		reads := 0
		for _, sd := range s.disks.all {
			if at, _ := sd.needs(); at == sideReads {
				reads++
			}
		}
		if at, _ := s.disks.all[0].needs(); reads != 1 || len(r.on) != 1 || at != sideReads {
			t.Errorf("%s: %d disks are read, %d have a place, the first is at %d", name, reads, len(r.on), at)
		}
	}
}
