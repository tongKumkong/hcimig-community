package manager

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// speedWorld is a paceWorld whose copies move: each sends as fast as it can and may, and
// reports every three seconds, as a source does.
type speedWorld struct {
	*paceWorld
	flows []*flow
}

// flow is a copy that runs.
type flow struct {
	j     *Job
	can   float64   // the kbit/s that its source and its line give
	told  CopySpeed // the last word of the manager ...
	at    time.Time // ... which came then
	turn  int       // the seconds of its reports
	quiet bool      // no report of it arrives
	deaf  bool      // its reports arrive, the answers are lost on their way
	sent  float64   // kbit
	held  bool      // its limit held it up since its last report
	read  float64   // it reads so many times as much as it sends
	mute  bool      // the manager that ordered it knew no speeds: it says nothing of one, and hears nothing
	whole bool      // it has compared everything
}

func newSpeedWorld(t *testing.T) *speedWorld {
	w := &speedWorld{paceWorld: newPaceWorld(t)}
	w.now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	w.m.mu.Lock()
	w.m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "vsphere"}
	w.m.mu.Unlock()
	return w
}

// copyFrom begins the copy of a machine that is read through conn; old: by a program that
// does not know KnowsSpeed.
func (w *speedWorld) copyFrom(conn string, can float64, old bool) *flow {
	w.t.Helper()
	id := fmt.Sprintf("m%03d", len(w.m.Jobs))
	j := w.job(id, "esx-"+id)
	j.Origin = &Origin{Connection: conn}
	if !old {
		w.m.Nodes[j.SourceNode].Knows = []string{KnowsSpeed}
	}
	j.AheadOfLine = true // no other gate holds it
	return w.runs(j, can)
}

func (w *speedWorld) runs(j *Job, can float64) *flow {
	w.t.Helper()
	w.begun(j)
	f := &flow{j: j, can: can, told: j.speed.said, at: w.now, turn: len(w.flows) % 3, read: 1}
	w.flows = append(w.flows, f)
	return f
}

// goes: how fast it goes now, kbit/s.
func (w *speedWorld) goes(f *flow) float64 {
	if k := f.told.At(w.now.Sub(f.at)).Kbps; k > 0 && float64(k) < f.can {
		return float64(k)
	}
	return f.can
}

// all: how fast all go together.
func (w *speedWorld) all() (sum float64) {
	for _, f := range w.flows {
		sum += w.goes(f)
	}
	return sum
}

// pass lets so many seconds pass. each is called after each of them.
func (w *speedWorld) pass(seconds int, each func(s int)) {
	for s := 1; s <= seconds; s++ {
		for _, f := range w.flows {
			g := w.goes(f)
			f.sent += g
			f.held = f.held || g < f.can
		}
		w.now = w.now.Add(time.Second)
		for _, f := range w.flows {
			if int(w.now.Unix())%3 == f.turn && !f.quiet && f.j.PassNo > 0 && running(f.j) {
				w.tells(f)
			}
		}
		if each != nil {
			each(s)
		}
	}
}

// tells: its report arrives, and it does as the answer says.
func (w *speedWorld) tells(f *flow) {
	p := &transfer.Progress{Phase: "syncing", WireBytes: int64(f.sent * wirePart * 1000 / 8), Link: &transfer.LinkUse{}}
	if f.held {
		p.Link.Limited = 100
	}
	if f.whole {
		p.TotalDone, p.TotalSize, f.j.progPass = 100<<30, 100<<30, f.j.PassNo
	}
	r := &Report{Job: f.j.ID, Pass: f.j.PassNo, Progress: p}
	if contains(w.m.Nodes[f.j.SourceNode].Knows, KnowsSpeed) && !f.j.final && !f.mute {
		is := f.told.At(w.now.Sub(f.at))
		r.Speed = &is
	}
	f.j.Progress, f.j.paceBytes, f.held = p, int64(f.sent*wirePart*1000/8*f.read), false
	w.m.speedSeen(f.j, r)
	if a := w.m.speedSays(f.j); a != nil && !f.mute && !f.deaf {
		f.told, f.at = *a, w.now
	}
}

// ends: its copy is over.
func (w *speedWorld) ends(f *flow) {
	w.m.passDone(f.j, &transfer.SendResult{}, "")
	for i := range w.flows {
		if w.flows[i] == f {
			w.flows = append(w.flows[:i:i], w.flows[i+1:]...)
			return
		}
	}
}

func (w *speedWorld) rates() string {
	var s []string
	for _, f := range w.flows {
		s = append(s, fmt.Sprintf("%s %.1f", f.j.ID, w.goes(f)/1000))
	}
	return strings.Join(s, ", ")
}

// keeps: for so long the copies together never go faster than most Mbit/s (seconds after
// `from` are looked at), and at the end at least at least.
func (w *speedWorld) keeps(step string, seconds, from int, most, least float64) {
	w.t.Helper()
	bad := false
	w.pass(seconds, func(s int) {
		if sum := w.all() / 1000; s >= from && sum > most*1.0001 && !bad {
			bad = true
			w.t.Errorf("%s: after %d s all go at %.2f Mbit/s, the limit is %g (%s)", step, s, sum, most, w.rates())
		}
	})
	if sum := w.all() / 1000; sum < least {
		w.t.Errorf("%s: at the end all go at %.2f Mbit/s, %g are there for them (%s)", step, sum, least, w.rates())
	}
}

// A limit of a source is one for all its copies together: what is on the wire is never more, a
// copy that cannot use its part leaves it to the others, one that begins or ends changes what
// the others get, and a change reaches the copies that run within seconds.
func TestCopiesShareTheLimitOfTheirSource(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	other := w.copyFrom("vc-b", 900000, false) // of another source: not concerned
	other.j.Origin = nil
	w.flows = nil
	a := w.copyFrom("vc-a", 900000, false)
	b := w.copyFrom("vc-a", 900000, false)
	w.pass(6, nil)
	if w.all() != 1800000 {
		t.Fatalf("nobody holds them: %s", w.rates())
	}
	w.set(timesSource, "vc-a", say("limit 50"))
	w.keeps("a limit for two that run", 30, 4, 50, 49.9)
	if x, y := w.goes(a), w.goes(b); math.Abs(x-y) > 1 {
		t.Errorf("both alike: %s", w.rates())
	}
	c := w.copyFrom("vc-a", 900000, false)
	if got := w.goes(c); got != speedLeast {
		t.Errorf("one that begins finds nothing free: %.0f kbit/s", got)
	}
	if q := m.Nodes[c.j.SourceNode].queue; q[len(q)-1].LimitMbps != 1 { // 0 is no limit
		t.Errorf("in whole Mbit/s: %d", q[len(q)-1].LimitMbps)
	}
	w.keeps("a third one", 30, 1, 50+speedLeast/1000.0, 49.9)
	w.keeps("a third one, later", 3, 1, 50, 49.9)
	c.can = 4000 // its source is slow
	w.keeps("one that is slow", 40, 1, 50, 48)
	if got := w.goes(a) / 1000; got < 21 {
		t.Errorf("the others have what it leaves: %s", w.rates())
	}
	c.can = 900000
	w.keeps("it is fast again", 60, 1, 50, 49.9)
	if x, y := w.goes(a), w.goes(c); math.Abs(x-y) > 1 {
		t.Errorf("all alike: %s", w.rates())
	}
	w.set(timesSource, "vc-a", say("limit 20"))
	w.keeps("a lower limit", 7, 4, 20, 19)
	if v := m.timesView(time.UTC)["times"].([]TimesOf)[0]; v.UsesMbps > 20.1 || v.UsesMbps < 18 {
		t.Errorf("who looks right after it is told what they send now, not what they sent before: %v Mbit/s", v.UsesMbps)
	}
	w.keeps("a lower limit, later", 13, 1, 20, 19.9)
	w.set(timesSource, "vc-a", say("limit 200"))
	w.keeps("a higher one", 20, 1, 200, 199.9)
	w.ends(b)
	w.keeps("one has ended", 20, 1, 200, 199.9)
	w.set(timesSource, "vc-a", nil)
	w.pass(4, nil)
	if w.all() != 1800000 {
		t.Errorf("the limit is taken away: %s", w.rates())
	}
	if other.told.Kbps != 0 || len(other.told.Next) != 0 {
		t.Errorf("of another source: %+v", other.told)
	}
}

// All limits that a copy is under hold together, each for those that it is for.
func TestEachOfSeveralLimitsHolds(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Conns["vc-b"] = &Connection{Name: "vc-b", Kind: "vsphere"}
	m.Dests["d1"] = &Destination{Name: "d1", Driver: "manual"}
	w.set(timesSource, "vc-a", say("limit 100"))
	w.set(timesDest, "d1", say("limit 60"))
	w.set(timesAll, "", say("limit 120"))
	var a, b []*flow
	for i := 0; i < 3; i++ {
		a, b = append(a, w.copyFrom("vc-a", 900000, false)), append(b, w.copyFrom("vc-b", 900000, false))
	}
	for _, f := range []*flow{a[0], a[1], b[0]} {
		f.j.Destination = "d1"
	}
	b[1].j.LimitMbps = 5
	sum := func(of ...*flow) (s float64) {
		for _, f := range of {
			s += w.goes(f) / 1000
		}
		return s
	}
	w.pass(60, func(s int) {
		if s < 12 {
			return
		}
		if sum(a...) > 100.01 || sum(a[0], a[1], b[0]) > 60.01 || sum(append(a, b...)...) > 120.01 || sum(b[1]) > 5.001 {
			t.Fatalf("after %d s: %s", s, w.rates())
		}
	})
	if got := sum(append(a, b...)...); got < 119.9 {
		t.Errorf("120 are there: %s", w.rates())
	}
}

// A cutover's final copy is not held to a limit that others share. They have what it leaves,
// and have it back when it is over.
func TestAFinalCopyTakesWhatItNeedsOfALimit(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesSource, "vc-a", say("limit 50"))
	a, b := w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, false)
	w.keeps("two copies", 20, 3, 50, 49.9)
	j := w.job("cut", "esx-cut")
	j.Origin, j.State = &Origin{Connection: "vc-a"}, "synced"
	m.Nodes[j.SourceNode].Knows = []string{KnowsSpeed}
	if err := m.startPass(j, true); err != nil || !j.final || j.State != "cutover" {
		t.Fatalf("%s %v", j.State, err)
	}
	c := &flow{j: j, can: 30000, told: j.speed.said, at: w.now}
	w.flows = append(w.flows, c)
	if c.told.Kbps != 0 {
		t.Errorf("the final copy is told to keep to %d kbit/s", c.told.Kbps)
	}
	w.keeps("a final copy beside them", 60, 40, 51, 45)
	if got := w.goes(c); got != 30000 {
		t.Errorf("it goes at %.0f kbit/s", got)
	}
	c.can = 100000 // more than the whole limit
	w.pass(60, nil)
	if w.goes(c) != 100000 || w.goes(a) != speedLeast || w.goes(b) != speedLeast {
		t.Errorf("one that takes it all: %s", w.rates())
	}
	w.flows = w.flows[:2]
	j.State = "done"
	w.keeps("it is over", 20, 1, 50, 49.9)
}

// The copies that a cutover needs before its final one are first where a limit is shared.
func TestACopyBeforeACutoverIsFirstInALimit(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesSource, "vc-a", say("limit 50"))
	w.copyFrom("vc-a", 900000, false)
	b := w.copyFrom("vc-a", 900000, false)
	w.keeps("two copies", 20, 3, 50, 49.9)
	b.j.ThenCutover = true
	w.keeps("one of them for a cutover", 20, 1, 50, 49.5)
	if got := w.goes(b) / 1000; got < 49 {
		t.Errorf("it has all but the least: %s", w.rates())
	}
}

// A source whose program is older keeps to its end the part with which it began. Such a program
// counts its own data alone, so it is told less, and what it puts on the wire counts. The others
// have the rest.
func TestAnOlderProgramKeepsThePartItBeganWith(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesSource, "vc-a", say("limit 50"))
	w.job("later", "esx09").Origin = &Origin{Connection: "vc-a"}
	old := w.copyFrom("vc-a", 900000, true)
	if c := m.Nodes[old.j.SourceNode].queue; len(c) == 0 || c[len(c)-1].LimitMbps != 23 || c[len(c)-1].Speed != nil {
		t.Fatalf("the order of the older one: %+v", c)
	}
	a := w.copyFrom("vc-a", 900000, false)
	w.keeps("beside a newer one", 20, 4, 50, 49.9)
	const wire = 24210 // of 23 Mbit/s
	if w.goes(old) != wire || math.Abs(w.goes(a)-(50000-wire)) > 1 {
		t.Errorf("%s", w.rates())
	}
	w.set(timesSource, "vc-a", say("limit 100"))
	w.keeps("a higher limit", 20, 1, 100, 99.9)
	if w.goes(old) != wire {
		t.Errorf("the older one does not hear of it: %s", w.rates())
	}
	if v := m.speedNow(old.j); v == nil || !v.Later || v.Part != 0 {
		t.Errorf("the page of the older one: %+v", v)
	}
	if v := m.speedNow(a.j); v == nil || v.Later || v.Mbps != 100 || v.Part != 75.8 || v.With != 2 || v.whose() != "vc-a" {
		t.Errorf("the page of the newer one: %+v", v)
	}
	// The manager is started again: what the older one keeps to stands in the record of its copy.
	old.j.speed, a.j.speed, m.speeds = nil, nil, nil
	w.keeps("after a start of the manager", 30, 1, 100, 99.9)
	if s := m.speedOf(old.j); s.takes || s.said.Kbps != wire {
		t.Errorf("of the older one is known: %+v", s)
	}
	// One that began without a limit cannot be held at all: what it uses is not there for the others.
	w.set(timesSource, "vc-a", nil)
	free := w.copyFrom("vc-a", 60000, true)
	w.pass(30, nil)
	w.set(timesSource, "vc-a", say("limit 100"))
	w.pass(30, nil)
	if got := w.goes(a) / 1000; w.goes(free) != 60000 || got > 15.1 || got < 5 {
		t.Errorf("one without a limit: %s", w.rates())
	}
}

// A manager that is started again in the middle knows nothing of what it said. The copies go on
// as they were told, and nobody is told more before all have said what they keep to.
func TestAManagerThatIsStartedAgainKeepsALimit(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesSource, "vc-a", say("limit 50"))
	a, b, c := w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, false)
	w.keeps("before", 20, 5, 50.6, 49.9)
	for _, f := range w.flows {
		f.j.speed = nil
	}
	m.speeds = nil
	c.quiet, c.can = true, 900000
	was := w.goes(a)
	w.pass(40, func(s int) {
		if w.goes(a) > was || w.goes(b) > was || w.all() > 50000 {
			t.Fatalf("after %d s, with one that has not said anything: %s", s, w.rates())
		}
	})
	if v := m.speedSays(c.j); v != nil {
		t.Errorf("it is told %+v before it has said anything", v)
	}
	c.quiet = false
	w.ends(b)
	w.keeps("all have said it", 20, 1, 50, 49.9)
}

// A copy that runs while its manager is updated from a release that knew no speeds says nothing
// of one, although its program could. It goes on as it began, and the others have what it leaves.
func TestACopyThatAnOlderManagerOrdered(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	before := w.copyFrom("vc-a", 30000, false)
	before.mute, before.j.speed, m.speeds = true, nil, nil
	w.set(timesSource, "vc-a", say("limit 100"))
	a, b := w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, false)
	w.keeps("the others have the rest", 30, 4, 100, 96)
	if w.goes(a) != w.goes(b) || w.goes(before) != 30000 {
		t.Errorf("%s", w.rates())
	}
	if v := m.speedNow(before.j); v == nil || !v.Later {
		t.Errorf("its page does not say that it goes on as it began: %+v", v)
	}
	w.ends(a)
	w.keeps("one of the others ends", 20, 1, 100, 96)
}

// The answers of a source that is away for a while do not arrive. Its part stays its own.
func TestACopyThatIsSilentKeepsItsPartOfALimit(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesSource, "vc-a", say("limit 60"))
	a, _, c := w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, false)
	w.pass(20, nil)
	a.quiet = true
	w.set(timesSource, "vc-a", say("limit 30"))
	w.pass(10, nil)
	if w.goes(a) != 20000 || w.goes(c) > 10001 {
		t.Errorf("one does not hear that the limit is lower now: %s", w.rates())
	}
	w.ends(c)
	w.keeps("another one ends", 20, 1, 40, 29)
	a.quiet = false
	w.keeps("it is back", 20, 4, 30, 29.9)
}

// The answer to a report is lost: the copy goes on as before, although the manager told it to go
// slower. Its reports say so, and nobody gets what it still takes.
func TestACopyThatDidNotHearKeepsItsPartOfALimit(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesSource, "vc-a", say("limit 60"))
	a, b, c := w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, false)
	w.pass(20, nil)
	a.deaf = true
	w.set(timesSource, "vc-a", say("limit 30"))
	w.pass(10, nil)
	if w.goes(a) != 20000 || a.j.speed.said.Kbps != 10000 {
		t.Fatalf("it was told %d kbit/s and goes at %.0f", a.j.speed.said.Kbps, w.goes(a))
	}
	w.ends(c)
	w.keeps("another one ends", 20, 1, 30, 29.9)
	a.deaf = false
	w.keeps("it hears again", 20, 1, 30, 29.9)
	if w.goes(a) != 15000 || w.goes(b) != 15000 {
		t.Errorf("both alike: %s", w.rates())
	}
}

// Two copies report in the same second, when a third one has left something of the limit: what is
// free is given once.
func TestWhatIsFreeOfALimitIsGivenOnce(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesSource, "vc-a", say("limit 80"))
	a, d := w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, false)
	w.keeps("two copies", 20, 4, 80, 79.9)
	b, c := w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, false)
	b.turn = (int(w.now.Unix()) + 1) % 3
	c.turn, a.turn = b.turn, (b.turn+1)%3 // the one that is to go slower reports last
	w.ends(d)
	w.keeps("one of them ends as two more begin", 20, 1, 80, 79.9)
}

// Three hundred copies under one limit, with their own speeds, coming and going: the limit
// holds, it is used, and an answer takes no time worth speaking of.
func TestThreeHundredCopiesShareALimit(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Options.CopiesTotalMax = 1000
	rnd := rand.New(rand.NewSource(1))
	w.set(timesAll, "", say("limit 4000"))
	for i := 0; i < 300; i++ {
		w.copyFrom("vc-a", float64(1000+rnd.Intn(60000)), i%25 == 0)
	}
	w.pass(60, func(s int) {
		if s > 5 && w.all() > 4000000*1.0001 {
			t.Fatalf("after %d s: %.1f Mbit/s", s, w.all()/1000)
		}
	})
	if w.all() < 3800000 {
		t.Errorf("4000 Mbit/s are there, they use %.1f", w.all()/1000)
	}
	at := time.Now()
	for i := 0; i < 5; i++ {
		w.pass(3, nil)
		w.ends(w.flows[rnd.Intn(len(w.flows))])
	}
	if took := time.Since(at) / 1500; took > 3*time.Millisecond {
		t.Errorf("a report takes %s", took)
	}
	most := 0.0
	for _, f := range w.flows {
		if f.j.speed.takes {
			most = math.Max(most, float64(f.told.Kbps))
		}
	}
	for _, f := range w.flows {
		if k := float64(f.told.Kbps); k < f.can && k < most*0.9 && f.j.speed.takes {
			t.Errorf("%s could do %.0f and is told %.0f, others %.0f", f.j.ID, f.can, k, most)
		}
	}
}

// What a limit lets run at once: so many that each has a useful part; the others stand in the
// line of that limit. A final copy and what a person has start now do not.
func TestALimitLetsAFewCopiesRunAtOnce(t *testing.T) {
	for mbps, want := range map[int]int{1: 2, 20: 2, 29: 2, 50: 5, 1000: 100} {
		if n := speedCopies(mbps); n != want {
			t.Errorf("%d Mbit/s: %d", mbps, n)
		}
	}
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesSource, "vc-a", say("limit 30"))
	for i := 0; i < 3; i++ {
		w.copyFrom("vc-a", 900000, false)
	}
	j := w.job("fourth", "esx09")
	j.Origin = &Origin{Connection: "vc-a"}
	w.start(j)
	if j.State == "syncing" || j.QueueFor != "the limit of 30 Mbit/s for vc-a" || !strings.Contains(logOf(j), "the limit of 30 Mbit/s for vc-a takes 3 copies at once (so that each has a useful part of it), and 3 run there now. It starts by itself") {
		t.Fatalf("%s, waits for %q: %v", j.State, j.QueueFor, j.Log)
	}
	m.queueTick()
	if j.Detail != "waits its turn: the limit of 30 Mbit/s for vc-a takes 3 at once; place 1 of 1 in its line" {
		t.Error(j.Detail)
	}
	other := w.job("other", "esx10")
	w.start(other)
	if other.State != "syncing" {
		t.Errorf("of another source: %s", other.Detail)
	}
	now := w.job("now", "esx11")
	now.Origin, now.AheadOfLine = j.Origin, true
	w.start(now)
	if now.State != "syncing" {
		t.Errorf("a person has it start now: %s", now.Detail)
	}
	w.ends(w.flows[0])
	w.ends(w.flows[0])
	m.passDone(other, &transfer.SendResult{}, "")
	m.queueTick()
	if j.State != "syncing" {
		t.Errorf("two have ended: %s %q for %q", j.State, j.Detail, j.QueueFor)
	}
	if v := m.paceView(); fmt.Sprint(v) != fmt.Sprint(m.paceView()) || strings.Contains(fmt.Sprint(v), "@limit") {
		t.Errorf("nothing is measured there: %v", v)
	}
}

// Where a limit becomes too small for all that run, those that began last are paused, and go on
// when there is room.
func TestALimitThatIsTooSmallForAllPausesTheYoungest(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	var fs []*flow
	for i := 0; i < 6; i++ {
		fs = append(fs, w.copyFrom("vc-a", 900000, false))
		w.now = w.now.Add(time.Minute)
	}
	fs[5].j.ThenCutover = true
	w.set(timesSource, "vc-a", say("limit 1"))
	round := func() {
		m.mu.Unlock()
		m.schedulerTick()
		m.mu.Lock()
	}
	round()
	var paused []string
	for _, f := range fs {
		if f.j.Stopping != nil {
			paused = append(paused, f.j.ID)
		}
	}
	if fmt.Sprint(paused) != "[m002 m003 m004]" { // not the one for a cutover
		t.Fatalf("paused: %v", paused)
	}
	round()
	if fs[0].j.Stopping != nil || fs[1].j.Stopping != nil {
		t.Error("the first ones stay")
	}
	j := fs[2].j
	for _, f := range fs[2:5] {
		m.passStopped(f.j, true, "")
	}
	const line = "this copy was paused: the limit of 1 Mbit/s for vc-a is too small for the 6 copies that run. Fewer run at once now; this one waits its turn"
	if j.QueuedAt == nil || !strings.Contains(logOf(j), line) || !j.Passes[0].Paused {
		t.Errorf("queued %v: %v", j.QueuedAt, j.Log)
	}
	w.set(timesSource, "vc-a", say("limit 100"))
	m.queueTick()
	if j.State != "syncing" {
		t.Errorf("there is room again: %s %q for %q", j.State, j.Detail, j.QueueFor)
	}
}

// A copy is told what the clock changes later. It follows the clock to the second, also while
// the manager is away.
func TestACopyFollowsTheClockByItself(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesSource, "vc-a", say("auto; 13:00-14:00 limit 40; 14:00-15:00 full; 22:00-23:00 none"))
	a, b := w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, false)
	w.pass(4, nil)
	a.quiet, b.quiet = true, true // from here on nothing comes through
	var got []string
	at := time.Date(2026, 12, 10, 12, 30, 0, 0, time.UTC)
	for _, clock := range []string{"12:59:59", "13:00:00", "13:59:59", "14:00:00", "15:00:00", "22:00:00", "23:00:00"} {
		c, _ := time.Parse("15:04:05", clock)
		w.now = time.Date(at.Year(), at.Month(), at.Day(), c.Hour(), c.Minute(), c.Second(), 0, time.UTC)
		way := a.told.At(w.now.Sub(a.at))
		got = append(got, fmt.Sprintf("%s %d %v %v %v", clock, way.Kbps, way.Reads, way.Full, way.Stands))
	}
	want := []string{"12:59:59 0 false false false", "13:00:00 20000 true false false", "13:59:59 20000 true false false", "14:00:00 0 false true false",
		"15:00:00 0 false false false", "22:00:00 256 true false true", "23:00:00 0 false false false"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("\n got %s\nwant %s", strings.Join(got, "\n     "), strings.Join(want, "\n     "))
	}
	if n := len(a.told.Next); n != stepsMost {
		t.Errorf("%d steps", n)
	}
	// One that a cutover needs does not stand then.
	b.j.ThenCutover = true
	for _, s := range m.stepsOf(b.j, w.now, b.told.SpeedWay) {
		if s.Stands {
			t.Errorf("a copy before a cutover stands in %d s", s.InS)
		}
	}
}

// The clock ends what held some copies alone, a limit of their own. What they left of a limit for
// all the others have by then: they go faster when those have made room, not at the stroke of the
// clock. Nobody has to hear the manager for that.
func TestTheClockGivesNoCopyWhatOthersHave(t *testing.T) {
	for _, silent := range []bool{false, true} {
		w := newSpeedWorld(t)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			w.set(timesAll, "", say("limit 60"))
			m.Waves = map[string]*Wave{"night": {Name: "night"}}
			w.set(timesWave, "night", say("auto; 08:00-13:00 limit 2; 15:00-16:00 limit 1"))
			var fs []*flow
			for i := 0; i < 5; i++ {
				fs = append(fs, w.copyFrom("vc-a", 900000, false))
			}
			fs[0].j.Wave, fs[1].j.Wave = "night", "night"
			w.now = time.Date(2026, 12, 10, 12, 59, 20, 0, time.UTC)
			w.keeps("until then", 39, 10, 60, 59.9)
			if a, c := w.goes(fs[0]), w.goes(fs[2]); a != 2000 || c < 18600 {
				t.Errorf("two of them have a limit of their own: %s", w.rates())
			}
			if silent {
				for _, f := range fs {
					f.quiet = true
				}
				w.keeps("nobody hears the manager", 90, 1, 60, 59)
				return
			}
			w.keeps("at 13:00", 20, 1, 60, 57)
			w.keeps("later", 9, 1, 60, 59.9)
			if a, c := w.goes(fs[0]), w.goes(fs[2]); math.Abs(a-c) > 1 {
				t.Errorf("all alike: %s", w.rates())
			}
		}()
	}
}

// Whoever takes a limit away, or the full speed, has it taken away from the copy that runs, also when
// the answer that says so is lost on its way, or the manager is started again before it is given.
func TestACopyHearsThatALimitIsGone(t *testing.T) {
	for _, set := range []string{"limit 1", "full", "auto; 11:00-14:00 none", "auto; 13:00-14:00 limit 1"} {
		for _, how := range []string{"heard", "lost", "started again"} {
			w := newSpeedWorld(t)
			m := w.m
			func() {
				m.mu.Lock()
				defer m.mu.Unlock()
				f := w.copyFrom("vc-a", 400000, false)
				f.j.AheadOfLine = false
				w.pass(6, nil)
				w.set(timesSource, "vc-a", say(set))
				w.pass(9, nil)
				if f.told.SpeedWay == (SpeedWay{}) && len(f.told.Next) == 0 || f.told.Stands != strings.HasSuffix(set, "none") {
					t.Errorf("%q: it was told %+v", set, f.told)
				}
				w.set(timesSource, "vc-a", nil)
				switch how {
				case "lost":
					f.deaf = true
					w.pass(3, nil)
					f.deaf = false
				case "started again":
					f.j.speed, m.speeds = nil, nil
				}
				w.pass(3, nil)
				w.now = time.Date(2026, 12, 10, 13, 30, 0, 0, time.UTC)
				w.pass(6, nil)
				if way := f.told.At(w.now.Sub(f.at)); way != (SpeedWay{}) || w.goes(f) != f.can {
					t.Errorf("%q is taken away, and that is %s: the copy still goes %+v", set, how, way)
				}
				told := f.at
				w.pass(9, nil)
				if f.at != told {
					t.Errorf("%q, %s: it is told again and again", set, how)
				}
			}()
		}
	}
}

// What runs at a time without copies all the same goes no faster than it might until then: a copy
// that is nearly over, one that a person starts, one before a cutover. A limit that several share
// is one for them, too. Full speed was for the time before: who says "no copies" wants nobody to
// wait for them.
func TestWhatRunsAtATimeWithoutCopiesKeepsItsLimit(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesSource, "vc-a", say("limit 40; 13:00-15:00 none"))
	near, other := w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, false)
	w.now = time.Date(2026, 12, 10, 12, 59, 0, 0, time.UTC)
	w.keeps("before it", 50, 10, 40, 39.9)
	w.pass(10, nil)
	m.hoursTick()
	if near.j.Stopping == nil || other.j.Stopping == nil {
		t.Fatal("two that have long to go are paused")
	}
	near.j.Stopping, near.whole = nil, true
	m.passStopped(other.j, true, "")
	w.flows = w.flows[:1]
	said := func(step, want string) {
		t.Helper()
		got := "-"
		if v := m.speedNow(near.j); v != nil {
			got = fmt.Sprintf("%s %d %s until %v", v.Do, v.Mbps, v.Name, v.Until != nil)
		}
		if got != want {
			t.Errorf("%s, it is said: %s, want %s", step, got, want)
		}
	}
	for _, c := range []struct {
		set, step string
		most      float64 // Mbit/s
		full      bool
		said      string
	}{
		{"limit 40; 13:00-15:00 none", "its limit from before", 40, false, "limit 40 vc-a until false"},
		{"limit 40; 12:30-13:00 limit 25; 13:00-15:00 none", "the last one of them", 25, false, "limit 25 vc-a until false"},
		{"full; 13:00-15:00 none", "full speed until then", 900, false, "-"},
	} {
		w.set(timesSource, "vc-a", say(c.set))
		w.pass(12, nil)
		m.hoursTick()
		if g := w.goes(near) / 1000; near.j.Stopping != nil || g > c.most || g < c.most-0.1 || near.told.Full != c.full || near.told.Stands {
			t.Errorf("%s: %.1f Mbit/s, %+v, paused %v", c.step, g, near.told.SpeedWay, near.j.Stopping != nil)
		}
		said(c.step, c.said)
	}
	// Another one begins, because a person wants it now: both share it.
	w.set(timesSource, "vc-a", say("limit 40; 13:00-15:00 none"))
	by := w.copyFrom("vc-a", 900000, false)
	w.keeps("a person starts another one", 30, 4, 40, 39.9)
	if m.hoursTick(); by.j.Stopping != nil || w.goes(by) < 10000 {
		t.Errorf("the one that a person started: %.0f kbit/s, paused %v", w.goes(by), by.j.Stopping != nil)
	}
	// A copy that a person wants before all others does not stand at the next such time.
	by.j.AheadOfLine = true
	for _, s := range m.stepsOf(by.j, w.now, by.told.SpeedWay) {
		if s.Stands {
			t.Errorf("it is told to stand in %d s", s.InS)
		}
	}
}

// The answer to the report of a copy is what brings it its speed, on the way that its source reads.
func TestTheAnswerToAReportSaysHowFast(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	f := w.copyFrom("vc-a", 900000, false)
	w.set(timesSource, "vc-a", say("limit 50"))
	pass := f.j.PassNo
	m.mu.Unlock()
	answer := func(pass int) string {
		b, err := json.Marshal(m.reportAnswer(&Report{Job: f.j.ID, Pass: pass, Progress: &transfer.Progress{Phase: "syncing"}}))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := answer(pass); !strings.Contains(got, `"speed":{"kbps":50000,"reads":true}`) {
		t.Error(got)
	}
	if got := answer(pass - 1); strings.Contains(got, "speed") {
		t.Errorf("a report of the copy before: %s", got)
	}
}

// The clock of the manager is set back or on while copies run: the limit of the time that it
// shows holds from then on, and nobody is told the times of before.
func TestTheClockIsChangedWhileCopiesShareALimit(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesSource, "vc-a", say("limit 100; 08:00-12:00 limit 40; 13:00-14:00 limit 60"))
	w.copyFrom("vc-a", 900000, false)
	w.copyFrom("vc-a", 900000, false)
	w.keeps("at noon", 20, 4, 100, 99.9)
	jump := func(d time.Duration) {
		w.now = w.now.Add(d)
		for _, f := range w.flows {
			f.at = f.at.Add(d) // a source counts the seconds, not the clock of the manager
			f.turn = (int(w.now.Unix()) + 1) % 3
		}
	}
	jump(-2 * time.Hour)
	w.keeps("two hours back", 20, 4, 40, 39.9)
	jump(3*time.Hour + 10*time.Minute)
	w.keeps("three on", 20, 4, 60, 59.9)
	jump(24 * 400 * time.Hour)
	w.keeps("a year on", 20, 4, 60, 59.9)
}

// What a reader reads over a network that a limit is for counts with it; not where only the
// destination has one, and not at a site of its own, whence only the copy's data come.
func TestWhereReadingCountsWithALimit(t *testing.T) {
	for _, c := range []struct {
		name string
		kind string // platform of the source
		via  string // the collector that reads it
		by   string
		want bool
	}{
		{"a VM of a vCenter", "vmware", "", timesSource, true},
		{"its own limit", "vmware", "", timesMachine, true},
		{"everything", "nutanix", "", timesAll, true},
		{"only its destination", "vmware", "", timesDest, false},
		{"read at its site", "vmware", "branch", timesSource, false},
		{"an agent in it", "linux", "", timesSource, false},
		{"the agent of its host", "hyperv", "", timesSource, false},
		{"a disk image file", "image", "", timesSource, false},
	} {
		w := newSpeedWorld(t)
		m := w.m
		m.mu.Lock()
		m.Dests["d1"] = &Destination{Name: "d1", Driver: "manual"}
		j := w.job("db", "esx01")
		j.Origin, j.Destination = &Origin{Connection: "vc-a"}, "d1"
		n := m.Nodes[j.SourceNode]
		n.Machine, n.Knows, n.Via = &inventory.Machine{Platform: c.kind, Hostname: "db", Host: "esx01"}, []string{KnowsSpeed}, c.via
		if c.via != "" {
			m.Nodes["coll"] = &Node{ID: "coll", Kind: "collector", Name: c.via, LastSeen: time.Now()}
		}
		switch c.by {
		case timesMachine:
			j.LimitMbps = 40
		case timesSource:
			w.set(c.by, "vc-a", say("limit 40"))
		case timesDest:
			w.set(c.by, "d1", say("limit 40"))
		default:
			w.set(c.by, "", say("limit 40"))
		}
		f := w.runs(j, 900000)
		if f.told.Reads != c.want || f.told.Kbps != 40000 {
			t.Errorf("%s: %+v, want reads %v", c.name, f.told, c.want)
		}
		if readsOverNetwork(n) { // it reads four times as much as it sends
			f.read = 4
			w.pass(60, nil)
			want := map[bool]float64{true: 160000, false: 40000}[c.want]
			if got := m.speedOf(j).uses(m.countsReads(j, m.timesAt(j, w.now))); math.Abs(got-want) > want/50 {
				t.Errorf("%s: %.0f kbit/s are counted", c.name, got)
			}
		}
		m.mu.Unlock()
	}
}

// Copies that a limit holds say nothing of what their host takes: nothing is measured or tried
// there, and what was found before stays.
func TestNothingIsMeasuredWhereALimitHoldsCopies(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	a, b := w.job("a", "esx01"), w.job("b", "esx01")
	for _, j := range []*Job{a, b} {
		m.Nodes[j.SourceNode].Knows = []string{KnowsSpeed}
	}
	w.start(a)
	w.start(b)
	const key = "vmware/esx01"
	w.measure(key, 50, 10)
	m.queueTick()
	if b.State != "syncing" || m.pace[key].probe == nil {
		t.Fatalf("one more is tried: %s", b.State)
	}
	fa := &flow{j: a, can: 900000, told: a.speed.said, at: w.now}
	w.flows = []*flow{fa}
	w.set(timesAll, "", say("limit 50"))
	w.pass(10, nil)
	if k := fa.told.Kbps; k == 0 || k > 50000 || !m.heldBySpeed([]*Job{a, b}) {
		t.Fatalf("%+v", fa.told)
	}
	m.paceTick()
	hp := m.pace[key]
	if hp.probe != nil || b.Stopping == nil || !strings.Contains(logOf(b), "ended without a result (a speed limit holds the copies); the number at once stays 1") {
		t.Errorf("the try ends without a word on the host: %+v %v", hp.probe, b.Log)
	}
	limit := m.hostLimit(key)
	w.now = w.now.Add(paceSettle)
	m.paceTick()
	w.now = w.now.Add(paceWindow)
	a.paceBytes, a.paceMS = 1<<30, 1e6 // a thousand times as slow as before
	m.paceTick()
	m.paceTick()
	if m.hostLimit(key) != limit || hp.base != nil || hp.slow != 0 {
		t.Errorf("measured: %+v", hp)
	}
	w.set(timesAll, "", nil)
	w.pass(10, nil)
	if m.heldBySpeed([]*Job{a, b}) {
		t.Error("nothing holds them any more")
	}
}

// A copy that gets a limit of its own while one more is tried beside it: the try says nothing,
// and the next one comes soon.
func TestATrySaysNothingWhereASpeedChangedMeanwhile(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	a, b := w.job("a", "esx01"), w.job("b", "esx01")
	w.start(a)
	w.start(b)
	const key = "vmware/esx01"
	w.measure(key, 50, 10)
	m.queueTick()
	hp := m.pace[key]
	if b.State != "syncing" || hp.probe == nil {
		t.Fatalf("one more is tried: %s", b.State)
	}
	m.paceTick()
	a.LimitMbps = 50
	m.paceTick()
	if hp.probe != nil || !strings.Contains(logOf(b), "ended without a result (the speed of a copy was changed meanwhile); the number at once stays 1") || hp.backoff != 0 || hp.next.After(w.now.Add(paceAgain)) {
		t.Errorf("%+v %v", hp, b.Log)
	}
}

// A copy that is slow because somebody wants it so says nothing against another one beside it:
// the machines that wait for its host, or for the datastore that it fills, do not wait for days.
func TestASlowCopyDoesNotKeepTheOthersWaiting(t *testing.T) {
	for _, c := range []struct {
		name string
		slow func(w *speedWorld, js []*Job)
		of   int // so many slow copies, each on a host of its own if there are several
	}{
		{"a limit of its own", func(w *speedWorld, js []*Job) { js[0].LimitMbps = 50 }, 1},
		{"it all but stands still, by its own times", func(w *speedWorld, js []*Job) {
			js[0].Times = say("auto; 12:01-20:00 none")
			js[0].Passes[0].Start = w.now.Add(-11 * time.Hour)
		}, 1},
		{"a limit of their source", func(w *speedWorld, js []*Job) { w.set(timesSource, "vc-a", say("limit 60")) }, 4},
	} {
		w := newSpeedWorld(t)
		m := w.m
		m.mu.Lock()
		var slow []*Job
		for i := 0; i < c.of; i++ {
			j := w.job(fmt.Sprintf("slow%d", i), fmt.Sprintf("esx%02d", i+1))
			j.Origin = &Origin{Connection: "vc-a"}
			m.Nodes[j.SourceNode].Knows = []string{KnowsSpeed}
			w.runs(j, 900000)
			slow = append(slow, j)
		}
		next := w.job("next", map[bool]string{true: "esx01", false: "esx99"}[c.of == 1])
		m.Nodes[next.SourceNode].Knows = []string{KnowsSpeed}
		w.start(next)
		if next.State != "ready" || next.QueuedAt == nil {
			t.Fatalf("%s: it does not wait: %s %q", c.name, next.State, next.Detail)
		}
		c.slow(w, slow)
		m.speedAnew()
		took := 0
		for ; took < 900 && next.State == "ready"; took += 10 {
			w.pass(10, nil)
			for _, f := range w.flows {
				f.j.paceMS, f.j.paceScan = f.j.paceBytes/(1<<20)*10, f.j.paceBytes
			}
			m.paceTick()
			m.queueTick()
		}
		if next.State != "syncing" {
			t.Errorf("%s: the next one still waits after %d s: %q", c.name, took, next.Detail)
		}
		m.mu.Unlock()
	}
}

func TestTheMostThatACopySentInAMinute(t *testing.T) {
	s, j, began := &copySpeed{}, &Job{}, time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for _, x := range []struct {
		at, mb int64
		want   float64
	}{
		{0, 0, 0}, {30, 90, 0}, // the first data only fill the buffers on their way
		{60, 100, 14.0},
		{90, 20, 14.0}, // it connected anew and counts from nothing
		{149, 1000, 14.0}, {150, 320, 42.1}, {210, 330, 42.1},
	} {
		if s.fastest(j, x.mb*1e6, began.Add(time.Duration(x.at)*time.Second)); math.Abs(j.FastestMbps-x.want) > 0.1 {
			t.Errorf("after %d s: %.1f Mbit/s, want %.1f", x.at, j.FastestMbps, x.want)
		}
	}
}

// The final copy waits for no limit that it would share and for no hours. So what these take of the
// copies before it is not said to be the time of the cutover: a machine of 1 TiB behind a limit of
// 50 Mbit/s was given two days of downtime. What the disk and the line need stays in it: a copy of
// a line of 150 that kept to 40 was then said to need a fifth of the time that it did need.
func TestWhatALimitTakesIsNoTimeOfTheCutover(t *testing.T) {
	for _, c := range []struct {
		name  string
		set   func(w *speedWorld, j *Job)
		agent bool
		p     transfer.Progress // what each second of a copy of 1000 s adds
		lim   int               // -1: it all but stands still in the second half
		line  float64           // Mbit/s: the fastest that the copy before it went
		want  float64           // the seconds of the cutover, with those that it takes besides
	}{
		{"nobody said anything", func(*speedWorld, *Job) {}, true, transfer.Progress{ReadMS: 3000, WaitMS: 1000}, 0, 0, 1060},
		{"its source's limit holds what it sends", func(w *speedWorld, j *Job) { w.set(timesSource, "vc-a", say("limit 50")) }, true,
			transfer.Progress{ReadMS: 50, WaitMS: 350, SendMS: 3600, Link: &transfer.LinkUse{HeldMS: 3600}}, 100, 0, 160},
		{"one reader alone would need longer", func(w *speedWorld, j *Job) { w.set(timesSource, "vc-a", say("limit 50")) }, true,
			transfer.Progress{ReadMS: 300, WaitMS: 100, SendMS: 3600, Link: &transfer.LinkUse{HeldMS: 3600}}, 100, 0, 360},
		{"it reads three disks at once", func(w *speedWorld, j *Job) { w.set(timesSource, "vc-a", say("limit 50")) }, true,
			transfer.Progress{ReadMS: 900, WaitMS: 300, SendMS: 10800, AtOnce: 3, Link: &transfer.LinkUse{HeldMS: 10800}}, 100, 0, 360},
		{"the line carries twice as much", func(w *speedWorld, j *Job) { w.set(timesSource, "vc-a", say("limit 50")) }, true,
			transfer.Progress{ReadMS: 50, WaitMS: 350, SendMS: 3600, WireBytes: 5937500, Link: &transfer.LinkUse{HeldMS: 3600}}, 100, 100, 610},
		{"and one reader needs longer than the line", func(w *speedWorld, j *Job) { w.set(timesSource, "vc-a", say("limit 50")) }, true,
			transfer.Progress{ReadMS: 700, WaitMS: 100, SendMS: 3200, WireBytes: 5937500, Link: &transfer.LinkUse{HeldMS: 3200}}, 100, 100, 910},
		{"nobody knows what the line carries: no copy went over it without the limit", func(w *speedWorld, j *Job) { w.set(timesSource, "vc-a", say("limit 50")) }, true,
			transfer.Progress{ReadMS: 50, WaitMS: 350, SendMS: 3600, WireBytes: 5937500, Link: &transfer.LinkUse{HeldMS: 3600}}, 100, 0, 1060},
		{"and what it reads over the network", func(w *speedWorld, j *Job) { w.set(timesSource, "vc-a", say("limit 50")) }, false,
			transfer.Progress{ReadMS: 100, WaitMS: 300, TurnMS: 3600}, 100, 0, 160},
		{"hours without copies of its own", func(w *speedWorld, j *Job) { j.Times = say("auto; 13:00-18:00 none") }, true, transfer.Progress{ReadMS: 3000}, -1, 0, 560},
		{"in them it sends nothing: the line is as fast as before", func(w *speedWorld, j *Job) { j.Times = say("auto; 13:00-18:00 none") }, true,
			transfer.Progress{ReadMS: 3000, WireBytes: 5937500}, -1, 0, 560},
		{"it gives way to others on the link, and to its own machine's programs", func(w *speedWorld, j *Job) { w.set(timesSource, "vc-a", say("limit 50")) }, true,
			transfer.Progress{ReadMS: 400, TurnMS: 1600, SendMS: 2000, Link: &transfer.LinkUse{HeldMS: 1800}}, 5, 0, 1060},
		{"a limit of its own by day", func(w *speedWorld, j *Job) { j.Times = say("auto; 08:00-18:00 limit 50") }, true,
			transfer.Progress{ReadMS: 50, WaitMS: 350, SendMS: 3600, Link: &transfer.LinkUse{HeldMS: 3600}}, 100, 0, 160},
		{"a limit of its own, for the final copy too", func(w *speedWorld, j *Job) { j.LimitMbps = 50 }, true,
			transfer.Progress{ReadMS: 50, WaitMS: 350, SendMS: 3600, Link: &transfer.LinkUse{HeldMS: 3600}}, 100, 0, 1060},
	} {
		w := newSpeedWorld(t)
		m := w.m
		m.mu.Lock()
		j := w.job("db", "esx01")
		j.Origin = &Origin{Connection: "vc-a"}
		n := m.Nodes[j.SourceNode]
		n.Knows = []string{KnowsSpeed}
		if c.agent {
			n.Machine.Platform = "windows"
		}
		c.set(w, j)
		w.begun(j)
		for s := int64(3); s <= 1002; s += 3 {
			w.now = w.now.Add(3 * time.Second)
			p := c.p
			p.Phase, p.ReadBytes, p.TotalDone, p.TotalSize = "syncing", s<<20, s<<20, 1<<40
			for _, sum := range []*int64{&p.ReadMS, &p.TurnMS, &p.WaitMS, &p.SendMS, &p.WireBytes} {
				*sum *= s
			}
			is := j.speed.said.SpeedWay
			if c.lim < 0 && s > 500 {
				p.WireBytes = c.p.WireBytes * 500
			}
			if c.lim < 0 && s > 500 {
				is = SpeedWay{Kbps: speedLeast, Reads: true, Stands: true}
			}
			if l := c.p.Link; l != nil || c.lim > 0 {
				p.Link = &transfer.LinkUse{Limited: c.lim}
				if l != nil {
					p.Link.HeldMS = l.HeldMS * s
				}
			}
			m.speedSeen(j, &Report{Pass: j.PassNo, Progress: &p, Speed: &is})
		}
		last := j.Passes[len(j.Passes)-1]
		last.OK, last.Seconds, last.Compared, last.Wire = true, 1000, 1<<40, j.speed.sent
		if mbps := wireMbit(c.p.WireBytes); math.Abs(j.FastestMbps-mbps) > mbps/50 {
			t.Errorf("%s: it sent %.1f Mbit/s in a minute, want %.1f", c.name, j.FastestMbps, mbps)
		}
		j.FastestMbps = math.Max(j.FastestMbps, c.line)
		j.State, j.NoMemo, j.Passes = "synced", true, []Pass{{OK: true, Seconds: 2000, Compared: 1 << 40}, last}
		if f := forecast(j); f == nil || math.Abs(f.Seconds-c.want) > 7 {
			t.Errorf("%s: %+v, want %.0f s", c.name, f, c.want)
		}
		if c.line > 0 { // the copy before it was over in less than a minute: then its mean says it
			j.FastestMbps, j.Passes = 0, []Pass{{OK: true, Seconds: 50, Compared: 1 << 40, Wire: int64(c.line * 50 * 1e6 / 8 * wirePart)}, last}
			if f := forecast(j); f == nil || math.Abs(f.Seconds-c.want) > 7 {
				t.Errorf("%s, after a short copy: %+v, want %.0f s", c.name, f, c.want)
			}
		}
		// Of a first copy, which sent everything, only the waiting and the reading say anything.
		if j.Passes = []Pass{last}; math.Abs(finalAll(j)-(last.Seconds-last.Slowed)) > 1 {
			t.Errorf("%s: after the first copy %.0f s, want %.0f", c.name, finalAll(j), last.Seconds-last.Slowed)
		}
		m.mu.Unlock()
	}
	// Of a line that no copy went over for a minute only the mean of the copies is known, which is
	// less than it carries. No copy is said to take longer without the limit than it took with it.
	j := &Job{Passes: []Pass{{OK: true, Seconds: 1}, {OK: true, Seconds: 30, Slowed: 18, SlowedSent: 118750000, Wire: 118750000}}}
	if s := j.unslowed(&j.Passes[1]); s != 30 {
		t.Errorf("a short copy: %.0f s, want 30", s)
	}
}

// divide: whatever the limits, the wishes and the order, no pool gives more than it has beyond
// the least of each, and nothing is left while somebody could take it.
func TestPartsOfAnyLimits(t *testing.T) {
	rnd := rand.New(rand.NewSource(7))
	for round := 0; round < 400; round++ {
		var pools []*speedPool
		has := map[*speedPool]float64{}
		for i := 0; i < 1+rnd.Intn(4); i++ {
			p := &speedPool{left: float64(rnd.Intn(200000)) - 5000}
			pools = append(pools, p)
			has[p] = p.left
		}
		var cs []*sharer
		for i := 0; i < 1+rnd.Intn(20); i++ {
			c := &sharer{want: float64(rnd.Intn(80000)), first: rnd.Intn(8) == 0}
			if rnd.Intn(3) == 0 {
				c.want = math.Inf(1)
			}
			if rnd.Intn(4) == 0 {
				c.own = float64(1000 + rnd.Intn(50000))
			}
			for _, p := range pools {
				if rnd.Intn(2) == 0 {
					c.in = append(c.in, p)
				}
			}
			if len(c.in) == 0 {
				c.in = pools[:1]
			}
			cs = append(cs, c)
		}
		divide(cs, pools)
		used := map[*speedPool]float64{}
		n := map[*speedPool]float64{}
		for _, c := range cs {
			if c.got < speedLeast || c.own > 0 && c.got > c.own+0.01 {
				t.Fatalf("round %d: %+v", round, c)
			}
			for _, p := range c.in {
				used[p] += c.got
				n[p]++
			}
		}
		for _, p := range pools {
			if used[p] > math.Max(has[p], n[p]*speedLeast)+0.1 {
				t.Fatalf("round %d: a pool of %.0f gives %.0f", round, has[p], used[p])
			}
		}
		for _, c := range cs {
			full := c.own > 0 && c.got > c.own-0.01
			for _, p := range c.in {
				full = full || used[p] > has[p]-1
			}
			if !full {
				t.Fatalf("round %d: something is left for %+v", round, c)
			}
		}
	}
	// Max-min: one that wants little has it, the others divide the rest alike.
	p := &speedPool{left: 100000}
	cs := []*sharer{{want: 5000, in: []*speedPool{p}}, {want: math.Inf(1), in: []*speedPool{p}}, {want: math.Inf(1), in: []*speedPool{p}}, {want: 20000, in: []*speedPool{p}}}
	divide(cs, []*speedPool{p})
	var got []string
	for _, c := range cs {
		got = append(got, fmt.Sprintf("%.0f", c.got))
	}
	sort.Strings(got)
	if strings.Join(got, " ") != "20000 37500 37500 5000" {
		t.Errorf("%v", got)
	}
}
