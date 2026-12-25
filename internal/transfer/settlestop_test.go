package transfer

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// stopFast lets the rounds beside a stop follow each other closely.
func stopFast(t *testing.T) {
	settleFast(t)
	settleFollow, settleStopping = 5*time.Millisecond, 5*time.Millisecond
}

// Services are stopped when the disks have been read and little is left, after
// the copy's turn, and once. What they write while they end arrives, and the
// moment of the copy lies after the last of them; a pause comes after that.
func TestServicesAreStoppedAtTheEndOfTheCopy(t *testing.T) {
	stopFast(t)
	for _, x := range []struct {
		name  string
		ahead int
		pause bool
		older bool
	}{{"plain", 0, false, false}, {"after its turn", 6, false, false}, {"with a pause", 0, true, false}, {"all, an older new VM", 4, true, true}} {
		m := newBusyMachine(24<<20, 8<<20+3*busySlot)
		m.ahead, m.pause = x.ahead, x.pause
		m.disks[0].slow = 300 * time.Microsecond
		tg, r := m.targets()
		r.older = x.older
		disks := m.opened()
		places := 100
		if x.older { // each place costs a whole block
			places, m.room = 5, 16<<20
		}
		others := m.programs(2, 5, 3, 400*time.Microsecond, 50*time.Microsecond)
		quit := make(chan struct{})
		served := make(chan struct{})
		go func() { // the services: they write to the end of the first disk
			defer close(served)
			for i := 0; ; i++ {
				select {
				case <-quit:
					return
				case <-time.After(200 * time.Microsecond):
					m.write(0, 24<<20/busySlot-1-i%places, 50*time.Microsecond)
				}
			}
		}()
		var early string
		m.stop = func() error {
			if m.ahead > 0 || x.ahead > 0 && m.turn.IsZero() {
				early = "before its turn"
			}
			if atomic.LoadInt32(&m.paused) != 0 || m.pauses != 0 {
				early = "after the pause"
			}
			close(quit)
			<-served
			for i := 0; i < 200; i++ { // what they had in memory
				m.write(0, 24<<20/busySlot-1-i, 100*time.Microsecond)
			}
			return nil
		}
		res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 3, Final: true, Settle: m, RefuseMixed: true})
		others()
		if err != nil {
			t.Fatalf("%s: %v", x.name, err)
		}
		if early != "" || m.stops != 1 || m.left > 0 {
			t.Fatalf("%s: stopped %s; %d time(s), %d bytes not read yet", x.name, early, m.stops, m.left)
		}
		if mo := res.Moment; !mo.Exact || !mo.At.After(m.stopEnd) || m.pauses != map[bool]int{true: 1}[x.pause] {
			t.Fatalf("%s: moment %+v, the services had ended at %v, paused %d times", x.name, mo, m.stopEnd, m.pauses)
		}
		if bad := m.torn(tg) + m.missing(tg); bad != "" {
			t.Fatalf("%s: %s", x.name, bad)
		}
	}
}

// While they are being stopped, which takes its time, the copy goes on
// sending: what is written then is on the new VM before they have ended.
func TestCopyGoesOnWhileServicesStop(t *testing.T) {
	stopFast(t)
	m := newBusyMachine(8 << 20)
	tg, r := m.targets()
	disks := m.opened()
	there := false
	m.stop = func() error {
		m.write(0, 77, 0)
		for i := 0; i < 4000 && !there; i++ {
			time.Sleep(5 * time.Millisecond)
			there = bytes.Equal(tg[0].snapshot()[77*busySlot:78*busySlot], m.disks[0].data[77*busySlot:78*busySlot])
		}
		return nil
	}
	res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
	if err != nil || !res.Moment.Exact || !there {
		t.Fatalf("%v, moment %+v, sent before the end of the stop: %v", err, res.Moment, there)
	}
	if !bytes.Equal(tg[0].data, m.disks[0].data) {
		t.Fatal("the copy differs")
	}
}

// What was read into memory is on the new VM before the services are stopped:
// over a slow line that takes longer than their stop.
func TestAllThereIsGoesBeforeTheStop(t *testing.T) {
	stopFast(t)
	m := newBusyMachine(16 << 20)
	tg, r := m.targets()
	var once sync.Once
	m.disks[0].fail = func(off, n int64) error {
		if off+n == 16<<20 { // the end of the disk: what is written now is read again
			once.Do(func() {
				for i := 0; i < 1500; i++ {
					m.write(0, i, 0)
				}
			})
		}
		return nil
	}
	lacks := -1
	m.stop = func() error {
		lacks = 0
		got := tg[0].snapshot()
		for o := 0; o < len(got); o += busySlot {
			if !bytes.Equal(got[o:o+busySlot], m.disks[0].data[o:o+busySlot]) {
				lacks++
			}
		}
		return nil
	}
	res, err := memPass(t, r, m.opened(), SendOptions{BlockSize: 256 << 10, Workers: 1, Final: true, Settle: m, RefuseMixed: true})
	if err != nil || !res.Moment.Exact || res.Moment.Again < 1500*busySlot || lacks != 0 {
		t.Fatalf("%v, moment %+v; %d places were not there yet when the stop began", err, res.Moment, lacks)
	}
}

// Programs that write faster than the copy can follow, and are what is
// stopped: the rest does not get less, so they are stopped, and it does.
func TestServicesThatWriteFasterThanTheCopy(t *testing.T) {
	stopFast(t)
	m := newBusyMachine(32 << 20)
	m.room = 1 << 20
	m.disks[0].slow = 2 * time.Millisecond
	tg, r := m.targets()
	disks := m.opened()
	end := m.programs(8, 512, 0, 50*time.Microsecond, 20*time.Microsecond)
	m.stop = func() error { end(); return nil }
	res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 1, Final: true, Settle: m, RefuseMixed: true})
	if err != nil || !res.Moment.Exact || m.stops != 1 || m.left > 0 {
		t.Fatalf("%v, %+v, stopped %d times with %d bytes not read yet", err, res, m.stops, m.left)
	}
	if !bytes.Equal(tg[0].data, m.disks[0].data) {
		t.Fatal("the copy differs")
	}
}

// Nothing is written at all: the services are stopped all the same before the
// copy has its moment, and what the system still held of theirs goes to the
// disks before it.
func TestServicesOfAQuietMachine(t *testing.T) {
	stopFast(t)
	m := newBusyMachine(4 << 20)
	_, r := m.targets()
	m.stop = func() error { return nil }
	res, err := memPass(t, r, m.opened(), SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
	if err != nil || !res.Moment.Exact || m.stops != 1 || !m.flushed.After(m.stopEnd) || !res.Moment.At.After(m.flushed) {
		t.Fatalf("%v, moment %+v, stopped %d times until %v, last flush %v", err, res.Moment, m.stops, m.stopEnd, m.flushed)
	}
}

// What the services wrote last is still in the system's memory when they have
// ended. The copy waits until the disks have it: longer on slow storage, but not
// for ever, and when that is given up or fails the copy says so. An attempt whose
// connection is gone does not wait, the next one does.
func TestWhatTheServicesLeftInMemoryIsCopied(t *testing.T) {
	stopFast(t)
	defer func(d time.Duration) { settleClosed = d }(settleClosed)
	for _, x := range []struct {
		name   string
		longer bool // than settleClosed
		fails  error
		cut    bool
	}{{name: "slow storage"}, {name: "far too slow", longer: true}, {name: "an error", fails: errors.New("input/output error")}, {name: "the connection is gone", longer: true, cut: true}} {
		if settleClosed = time.Minute; x.longer && !x.cut {
			settleClosed = 100 * time.Millisecond
		}
		x := x
		m := newBusyMachine(4 << 20)
		tg, r := m.targets()
		disks := m.opened()
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		done, over := make(chan struct{}), make(chan struct{})
		go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
		m.stop = func() error { return nil }
		m.flush = func() bool { return atomic.LoadInt32(&m.stopped) == 0 } // of everything: one of before still runs
		var there atomic.Int64                                             // when the disks had it
		m.whole = func() error {
			if x.cut {
				rcv.Close()
			}
			if x.longer {
				<-over
				return nil
			}
			time.Sleep(300 * time.Millisecond)
			m.write(0, 7, 0)
			there.Store(time.Now().UnixNano())
			return x.fails
		}
		t0 := time.Now()
		res, err := Send(snd, &inventory.Machine{Hostname: "busy", OS: "linux", Firmware: "bios"}, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
		took := time.Since(t0)
		snd.Close()
		<-done
		close(over)
		if (err != nil) != x.cut || m.stops != 1 || took > 20*time.Second {
			t.Fatalf("%s: %v after %s, stopped %d times", x.name, err, took, m.stops)
		}
		if x.cut {
			continue
		}
		if mm := res.Moment; !mm.Exact || !mm.At.After(m.stopEnd) || mm.Unwritten != (x.longer || x.fails != nil) {
			t.Fatalf("%s: moment %+v", x.name, mm)
		}
		if at := there.Load(); !x.longer && (at == 0 || res.Moment.At.UnixNano() < at || !bytes.Equal(tg[0].data[7*busySlot:8*busySlot], m.disks[0].data[7*busySlot:8*busySlot])) {
			t.Fatalf("%s: what the services left in memory is not on the new VM", x.name)
		}
	}
}

// The connection is lost while they end. The next attempt finds them stopped and
// waits for what they left in memory, as the first one would have.
func TestNextAttemptWaitsForWhatTheServicesLeft(t *testing.T) {
	stopFast(t)
	m := newBusyMachine(4 << 20)
	tg, r := m.targets()
	disks := m.opened()
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
	m.stop = func() error {
		rcv.Close()
		time.Sleep(20 * time.Millisecond)
		return nil
	}
	var next atomic.Bool
	var there atomic.Int64 // when the disks had it
	over := make(chan struct{})
	defer close(over)
	m.whole = func() error {
		if !next.Load() {
			<-over
			return nil
		}
		time.Sleep(300 * time.Millisecond)
		m.write(0, 7, 0)
		there.Store(time.Now().UnixNano())
		return nil
	}
	o := SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true, Seen: NewSeen()}
	_, err = Send(snd, &inventory.Machine{Hostname: "busy", OS: "linux", Firmware: "bios"}, disks, o)
	snd.Close()
	<-done
	if err == nil || m.WillStop() {
		t.Fatalf("%v; still to stop: %v", err, m.WillStop())
	}
	next.Store(true)
	res, err := memPass(t, r, disks, o)
	if err != nil || !res.Moment.Exact || m.stops != 1 {
		t.Fatalf("%v, moment %+v, stopped %d times", err, res.Moment, m.stops)
	}
	if at := there.Load(); at == 0 || res.Moment.At.UnixNano() < at || !bytes.Equal(tg[0].data[7*busySlot:8*busySlot], m.disks[0].data[7*busySlot:8*busySlot]) {
		t.Fatal("what the services left in memory is not on the new VM")
	}
}

// One that cannot be stopped ends the copy with its own words, also when the
// connection went away at the same time.
func TestServiceThatCannotBeStoppedEndsTheCopy(t *testing.T) {
	stopFast(t)
	no := errors.New("the service db could not be stopped: it does not answer")
	for _, cut := range []bool{false, true} {
		m := newBusyMachine(4 << 20)
		_, r := m.targets()
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
		m.stop = func() error {
			if cut {
				rcv.Close()
				m.write(0, 3, 30*time.Millisecond)
			}
			return no
		}
		_, err = Send(snd, &inventory.Machine{Hostname: "busy", OS: "linux", Firmware: "bios"}, m.opened(), SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
		snd.Close()
		<-done
		if err != no || m.stops != 1 || !m.WillStop() {
			t.Fatalf("connection lost %v: %v, asked %d times", cut, err, m.stops)
		}
	}
}

// A record that fails before the services are stopped leaves them alone, also
// where the machine's own count says that nothing was written (the next copy
// stops them first); one that fails while they are being stopped ends the
// copy when that is over.
func TestRecordLostAroundTheStop(t *testing.T) {
	stopFast(t)
	lost := errors.New("the kernel lost 7 trace event(s) during it")
	for _, x := range []struct {
		name        string
		at          int // the step that fails (0: the first one while they are being stopped)
		none, quiet bool
		stops       int
	}{{"first step", 1, false, false, 0}, {"first step, nothing written", 1, false, true, 0}, {"no record", 0, true, false, 0}, {"while they stop", 0, false, false, 1}} {
		m := newBusyMachine(4 << 20)
		if x.none {
			m.noRecord = "this kernel has no block trace"
		}
		began, ended := false, false
		m.stop = func() error {
			began = true
			time.Sleep(60 * time.Millisecond)
			ended = true
			return nil
		}
		m.stepErr = func(n int) error {
			if n == x.at || x.at == 0 && atomic.LoadInt32(&m.stopping) == 1 {
				return lost
			}
			return nil
		}
		_, r := m.targets()
		disks := m.opened()
		if !x.quiet {
			m.write(0, 9, 0)
		}
		_, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
		if !IsRecordLost(err) || IsFinal(err) || m.stops != x.stops || began != ended {
			t.Fatalf("%s: %v; stopped %d times, begun %v, over %v", x.name, err, m.stops, began, ended)
		}
	}
}

// The connection breaks right before the services would be stopped: they are
// not. Or while they are being stopped, or right after: the copy ends when they
// have ended, and the next attempt finds them stopped. Its moment lies after
// their end.
func TestConnectionLostAroundTheStop(t *testing.T) {
	stopFast(t)
	for _, when := range []string{"before", "while", "after"} {
		m := newBusyMachine(16<<20, 4<<20)
		tg, r := m.targets()
		disks := m.opened()
		services := m.programsOn(even, 3, 60, 0, 100*time.Microsecond, 20*time.Microsecond)
		others := m.programsOn(odd, 1, 5, 0, 300*time.Microsecond, 20*time.Microsecond)
		seen := NewSeen()
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
		m.stop = func() error {
			if when == "while" {
				rcv.Close()
				time.Sleep(20 * time.Millisecond)
			}
			services()
			return nil
		}
		m.stepErr = func(n int) error {
			if when == "before" && n == 1 {
				rcv.Close()
			}
			if when == "after" && atomic.LoadInt32(&m.stopped) == 1 {
				rcv.Close()
				time.Sleep(20 * time.Millisecond)
			}
			return nil
		}
		o := SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true, Seen: seen}
		_, err = Send(snd, &inventory.Machine{Hostname: "busy", OS: "linux", Firmware: "bios"}, disks, o)
		snd.Close()
		<-done
		if err == nil || IsFinal(err) || IsRecordLost(err) || m.stops != map[bool]int{false: 1}[when == "before"] || m.WillStop() != (when == "before") {
			t.Fatalf("%s: %v; stopped %d times, still to stop %v", when, err, m.stops, m.WillStop())
		}
		m.stepErr = nil
		res, err := memPass(t, r, disks, o)
		others()
		if err != nil {
			t.Fatal(err)
		}
		if bad := m.torn(tg) + m.missing(tg); bad != "" || !res.Moment.Exact || !res.Moment.At.After(m.stopEnd) || m.stops != 1 {
			t.Fatalf("%s: moment %+v, they had ended at %v, stopped %d times: %s", when, *res.Moment, m.stopEnd, m.stops, bad)
		}
	}
}

// Whatever the machine does and whenever its services end: each copy that
// ends well shows one moment, after the last service, and holds all they
// wrote; one that does not leaves no stop behind that still runs.
func TestStopsAtRandomMoments(t *testing.T) {
	stopFast(t)
	settleFlushed = 15 * time.Millisecond
	seed := time.Now().UnixNano()
	rnd := rand.New(rand.NewSource(seed))
	good := 0
	for round := 0; round < 14; round++ {
		m := newBusyMachine(int64(4+rnd.Intn(12))<<20, int64(4+rnd.Intn(6))<<20+int64(rnd.Intn(3))*512)
		m.room = int64(1+rnd.Intn(8)) << 20
		m.ahead, m.pause = rnd.Intn(4), rnd.Intn(3) == 0
		m.disks[0].slow = time.Duration(rnd.Intn(400)) * time.Microsecond
		tg, r := m.targets()
		disks := m.opened()
		services := m.programsOn(even, 1+rnd.Intn(3), 10+rnd.Intn(120), rnd.Intn(6), time.Duration(50+rnd.Intn(500))*time.Microsecond, time.Duration(rnd.Intn(200))*time.Microsecond)
		others := m.programsOn(odd, 1, 5, 0, time.Duration(200+rnd.Intn(500))*time.Microsecond, time.Duration(rnd.Intn(100))*time.Microsecond)
		takes, tail := time.Duration(rnd.Intn(40))*time.Millisecond, rnd.Intn(300)
		m.stop = func() error {
			time.Sleep(takes)
			services()
			for i := 0; i < tail; i++ {
				m.write(i%2, i*6%400, time.Duration(i%3)*20*time.Microsecond)
			}
			return nil
		}
		// Some attempts lose their connection at any step.
		breaks := rnd.Intn(3)
		o := SendOptions{BlockSize: 256 << 10, Workers: 1 + rnd.Intn(3), Final: true, Settle: m, RefuseMixed: true, Seen: NewSeen()}
		what := fmt.Sprintf("seed %d, round %d (ahead %d, pause %v, room %d, the stop takes %v and writes %d, %d attempts break off)", seed, round, m.ahead, m.pause, m.room, takes, tail, breaks)
		var res *SendResult
		var err error
		for try := 0; ; try++ {
			snd, rcv, e := pair(t, "secret", "secret")
			if e != nil {
				t.Fatal(e)
			}
			done := make(chan struct{})
			go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
			m.stepErr = nil
			if at := m.steps + 1 + rnd.Intn(12); try < breaks {
				m.stepErr = func(n int) error {
					if n == at {
						rcv.Close()
					}
					return nil
				}
			}
			res, err = Send(snd, &inventory.Machine{Hostname: "busy", OS: "linux", Firmware: "bios"}, disks, o)
			snd.Close()
			<-done
			if atomic.LoadInt32(&m.stopping) != 0 {
				t.Fatalf("%s: the attempt ended while the services were being stopped", what)
			}
			if err == nil || try >= breaks {
				break
			}
		}
		others()
		if m.WillStop() {
			services()
		}
		if err != nil {
			if !IsMixed(err) || strings.Contains(err.Error(), "not known") {
				t.Fatalf("%s: %v", what, err)
			}
			continue // too busy a machine for this one: it says so
		}
		good++
		if bad := m.torn(tg) + m.missing(tg); bad != "" || m.stops != 1 || !res.Moment.At.After(m.stopEnd) {
			t.Fatalf("%s: moment %+v, the services had ended at %v after %d stop(s): %s", what, *res.Moment, m.stopEnd, m.stops, bad)
		}
	}
	if good < 7 {
		t.Fatalf("seed %d: only %d copies ended well: this test sees too little", seed, good)
	}
}
