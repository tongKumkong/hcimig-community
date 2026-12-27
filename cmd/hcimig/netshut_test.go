package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/netshut"
	"hcimig/internal/source"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// fakeDoor is a network that is shut in a test.
type fakeDoor struct {
	beats atomic.Int32
	once  sync.Once
	ended chan struct{}
	// stays: told that the machine goes off; dead: the process is gone, killed
	// by Windows, and open says whether the network was opened.
	stays, open atomic.Bool
	cannotStay  error
	lost        atomic.Bool // Windows does not have the block any more
	asked       atomic.Int32
}

func (d *fakeDoor) Beat() error { d.beats.Add(1); return nil }
func (d *fakeDoor) Holds(time.Duration) error {
	defer d.asked.Add(1)
	if d.isOpen() || d.lost.Load() {
		return netshut.ErrEnded
	}
	return nil
}
func (d *fakeDoor) Open()                  { d.open.Store(true); d.die() }
func (d *fakeDoor) die()                   { d.once.Do(func() { close(d.ended) }) }
func (d *fakeDoor) Ended() <-chan struct{} { return d.ended }
func (d *fakeDoor) isOpen() bool {
	select {
	case <-d.ended:
		return true
	default:
		return false
	}
}

// fakeNet is this test's machine: what its network is needed for, and what
// happened when it was to be shut.
type fakeNet struct {
	mu      sync.Mutex
	needs   source.NetNeeds
	fails   error
	onShut  func()
	plans   []netshut.Plan
	doors   []*fakeDoor
	helpers []*fakeHelper
	// starts: how the processes start, one after the other. "": ready at once;
	// "slow": not before the test says so; "dead": it ends without a word.
	starts []string
	// calls: connections of its programs to other machines. hangUps: when they
	// were closed (how often the network had been shut by then).
	calls   int
	hangUps []int
}

// fakeHelper is the process that shuts the network of a fakeNet.
type fakeHelper struct {
	f       *fakeNet
	ready   chan struct{}
	err     error
	dropped atomic.Bool
}

func (d *fakeDoor) Stay(time.Duration) error { d.stays.Store(d.cannotStay == nil); return d.cannotStay }

func (h *fakeHelper) Ready() <-chan struct{} { return h.ready }
func (h *fakeHelper) Err() error             { return h.err }
func (h *fakeHelper) Drop()                  { h.dropped.Store(true) }
func (h *fakeHelper) Shut(p netshut.Plan) (netDoor, error) {
	if h.err != nil {
		return nil, h.err
	}
	f := h.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plans = append(f.plans, p)
	if f.onShut != nil {
		f.onShut()
	}
	if f.fails != nil {
		return nil, f.fails
	}
	d := &fakeDoor{ended: make(chan struct{})}
	f.doors = append(f.doors, d)
	return d, nil
}

func (f *fakeNet) warm() netHelper {
	h := &fakeHelper{f: f, ready: make(chan struct{})}
	how := ""
	if n := len(f.helpers); n < len(f.starts) {
		how = f.starts[n]
	}
	f.helpers = append(f.helpers, h)
	if how == "dead" {
		h.err = netshut.ErrEnded
	}
	if how != "slow" {
		close(h.ready)
	}
	return h
}

func (f *fakeNet) last() *fakeDoor {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.doors) == 0 {
		return nil
	}
	return f.doors[len(f.doors)-1]
}

func netOf(t *testing.T, f *fakeNet) *safeBuf {
	t.Helper()
	old := netHere
	netHere.can = func() bool { return true }
	netHere.needs = func() source.NetNeeds { return f.needs }
	netHere.warm = f.warm
	netHere.hangUp = func() (int, func()) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hangUps = append(f.hangUps, len(f.doors))
		return f.calls, func() {}
	}
	netHere.clear = func() (bool, error) { return false, nil }
	said := &safeBuf{}
	trace.SetDefault(trace.New(trace.Options{Node: "db01", Role: "source", Stderr: said}))
	t.Cleanup(func() {
		openNet(nil, "the test is over", trace.Info)
		netKept.Lock()
		netKept.notFor = ""
		netKept.Unlock()
		netHere = old
	})
	return said
}

// The order around a final copy: the new VM has answered, the services are
// stopped, the network is shut, and only then the source is opened (its
// shadow copies are made there). It stays shut after a good copy.
func TestNetworkIsShutBeforeTheShadowCopies(t *testing.T) {
	svc := newFakeSvc("db")
	servicesOf(t, svc)
	f := &fakeNet{needs: source.NetNeeds{Servers: []string{"192.0.2.5:445"}}, calls: 12}
	said := netOf(t, f)
	fm, c := newFakeMgr(t)
	src := (&pausingSource{img: randImage(t, t.TempDir(), 1<<20)}).pass()
	open := src.open
	src.open = func(l *trace.Logger, q bool, d []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		if svc.running["db"] || !netIsShut("job1") {
			t.Errorf("the source is opened with its service running (%v) or its network open (%v)", svc.running["db"], !netIsShut("job1"))
		}
		return open(l, q, d)
	}
	if err := finalWith(t, c, src, manager.Command{ShutNet: true, LetIn: []string{"192.0.2.10"}, StopServices: []string{"db"}}); err != nil {
		t.Fatal(err)
	}
	fm.wait(t, func(r manager.Report) bool { return r.NetShutMS > 0 && !r.Done && r.Job == "job1" && r.Pass == 3 })
	if !netIsShut("job1") || f.last().isOpen() {
		t.Fatal("the network opened after a good final copy")
	}
	p := f.plans[0]
	if len(p.Servers) != 1 || p.Program == "" || !strings.Contains(strings.Join(p.LetIn, " "), "192.0.2.10") || !strings.Contains(strings.Join(p.LetIn, " "), "127.0.0.1") {
		t.Errorf("the plan: %+v", p)
	}
	// Its final copy once more: the network is shut still, and nothing is started.
	if err := finalWith(t, c, (&pausingSource{img: randImage(t, t.TempDir(), 1<<20)}).pass(), manager.Command{ShutNet: true}); err != nil || len(f.helpers) != 1 || f.last().isOpen() {
		t.Fatalf("once more: %v, %d processes started, open %v", err, len(f.helpers), f.last().isOpen())
	}
	// What its programs had opened to other machines was closed right before the
	// network was shut, and once more right after: some call again at once.
	if fmt.Sprint(f.hangUps) != "[0 1]" || !strings.Contains(said.String(), "The 12 connections that its programs had opened to other machines were closed first") {
		t.Errorf("connections closed at %v, said:\n%s", f.hangUps, said)
	}
	// "release-source", or another copy.
	if !openNet(nil, "the manager said so", trace.Info) || !f.last().isOpen() || netIsShut("job1") {
		t.Fatal("not open on the manager's word")
	}
}

// A final copy that fails opens the network at once, before the services are
// started again.
func TestNetworkOpensWhenTheFinalCopyFails(t *testing.T) {
	f := &fakeNet{}
	said := netOf(t, f)
	_, c := newFakeMgr(t)
	shutAtOpen := false
	src := &passSource{open: func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		shutAtOpen = netIsShut("job1")
		return nil, nil, nil, errors.New("no shadow copy")
	}}
	if err := finalWith(t, c, src, manager.Command{ShutNet: true}); err == nil || !shutAtOpen {
		t.Fatalf("error %v, network shut when the source was opened: %v", err, shutAtOpen)
	}
	if netIsShut("job1") || !f.last().isOpen() {
		t.Fatal("the network stays shut after a final copy that failed")
	}
	if !strings.Contains(said.String(), "back on its network") {
		t.Errorf("not said:\n%s", said)
	}
}

// Without an answer from the new VM, and for a source that is not to go off,
// the network is never touched.
func TestNetworkStaysOpen(t *testing.T) {
	defer func(a, b time.Duration) { retryStep, preDialFor = a, b }(retryStep, preDialFor)
	retryStep, preDialFor = 5*time.Millisecond, 200*time.Millisecond
	f := &fakeNet{}
	netOf(t, f)
	_, c := newFakeMgr(t)
	img := randImage(t, t.TempDir(), 1<<20)
	if err := finalWith(t, c, (&pausingSource{img: img}).pass(), manager.Command{}); err != nil {
		t.Fatal(err)
	}
	src := (&pausingSource{img: img}).pass()
	cmd := manager.Command{Job: "job1", Pass: 3, Token: "tok-net-0123456789", Targets: []string{closedPort(t)}, Final: true, ShutNet: true, Options: map[string]string{}}
	_, err := managedPass(c, &agentFlags{blockKB: 256, workers: 1, retries: 1}, src, cmd, newPassCtl("job1", 3))
	if err == nil || len(f.plans)+len(f.hangUps) != 0 {
		t.Fatalf("error %v, %d attempts to shut the network, connections closed at %v", err, len(f.plans), f.hangUps)
	}
	// The process for it was started with the order, and does not outlive it.
	if len(f.helpers) != 1 || !f.helpers[0].dropped.Load() {
		t.Fatalf("%d processes started, and what is left of them", len(f.helpers))
	}
}

// On a machine whose storage is loaded the start of any program takes minutes.
// The process that shuts the network is started with the order; when it is not
// ready at its moment the machine serves on, with its services, until it is.
func TestFinalCopyWaitsForTheProcessThatShutsTheNetwork(t *testing.T) {
	defer func(a, b time.Duration) { netWarmMax, netWarmSay = a, b }(netWarmMax, netWarmSay)
	netWarmMax, netWarmSay = 20*time.Second, 40*time.Millisecond
	svc := newFakeSvc("db")
	servicesOf(t, svc)
	f := &fakeNet{starts: []string{"slow"}}
	said := netOf(t, f)
	fm, c := newFakeMgr(t)
	looks := 0
	netHere.needs = func() source.NetNeeds {
		if looks++; looks == 1 { // it is not ready, and the copy begins to wait
			if !svc.running["db"] {
				t.Error("the services were stopped for a wait")
			}
			go func() {
				fm.wait(t, func(r manager.Report) bool {
					return r.Progress != nil && strings.Contains(r.Progress.Opening, "waiting for the process that shuts this machine's network")
				})
				close(f.helpers[0].ready)
			}()
		}
		return source.NetNeeds{}
	}
	src := (&pausingSource{img: randImage(t, t.TempDir(), 1<<20)}).pass()
	open := src.open
	src.open = func(l *trace.Logger, q bool, d []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		if svc.running["db"] || !netIsShut("job1") {
			t.Errorf("the source is opened with its service running (%v) or its network open (%v)", svc.running["db"], !netIsShut("job1"))
		}
		return open(l, q, d)
	}
	if err := finalWith(t, c, src, manager.Command{ShutNet: true, StopServices: []string{"db"}}); err != nil {
		t.Fatal(err)
	}
	if !netIsShut("job1") || len(f.helpers) != 1 || !strings.Contains(said.String(), "This machine serves on meanwhile") {
		t.Fatalf("shut %v, %d processes, said:\n%s", netIsShut("job1"), len(f.helpers), said)
	}
}

// What becomes of a process that does not come, or ends before its moment.
func TestProcessThatShutsTheNetworkDoesNotCome(t *testing.T) {
	defer func(a, b time.Duration) { netWarmMax, netWarmSay = a, b }(netWarmMax, netWarmSay)
	netWarmSay = 40 * time.Millisecond
	img := randImage(t, t.TempDir(), 1<<20)
	for _, c := range []struct {
		what   string
		starts []string
		max    time.Duration
		needs  source.NetNeeds
		shut   bool
		n      int
		says   string
	}{
		{"it never comes", []string{"slow"}, 60 * time.Millisecond, source.NetNeeds{}, false, 1, "was not ready"},
		{"it ended before its moment", []string{"dead"}, time.Minute, source.NetNeeds{}, true, 2, "it is started again"},
		{"so did the next one", []string{"dead", "dead"}, time.Minute, source.NetNeeds{}, false, 2, "ended without a word. It serves on until it goes off"},
		{"a machine that is not shut waits for nothing", []string{"slow"}, time.Minute, source.NetNeeds{Not: "its cluster needs it"}, false, 1, "its cluster needs it"},
	} {
		t.Run(c.what, func(t *testing.T) {
			netWarmMax = c.max
			f := &fakeNet{starts: c.starts, needs: c.needs}
			said := netOf(t, f)
			_, mc := newFakeMgr(t)
			if err := finalWith(t, mc, (&pausingSource{img: img}).pass(), manager.Command{ShutNet: true}); err != nil {
				t.Fatal(err)
			}
			if netIsShut("job1") != c.shut || len(f.helpers) != c.n || !strings.Contains(said.String(), c.says) || strings.Contains(said.String(), "is not shut") == c.shut {
				t.Fatalf("shut %v, %d processes, said:\n%s", netIsShut("job1"), len(f.helpers), said)
			}
			if h := f.helpers[len(f.helpers)-1]; !h.dropped.Load() {
				t.Error("the process outlives the copy that it was started for")
			}
		})
	}
}

// The order is taken back while the copy waits for the process: nothing was
// stopped, nothing is shut, and the process goes.
func TestStopWhileTheProcessForTheNetworkStarts(t *testing.T) {
	defer func(a, b time.Duration) { netWarmMax, netWarmSay = a, b }(netWarmMax, netWarmSay)
	netWarmMax, netWarmSay = time.Minute, 40*time.Millisecond
	svc := newFakeSvc("db")
	servicesOf(t, svc)
	f := &fakeNet{starts: []string{"slow"}}
	said := netOf(t, f)
	_, c := newFakeMgr(t)
	ctl := newPassCtl("job1", 3)
	netHere.needs = func() source.NetNeeds { go ctl.abort(); return source.NetNeeds{} }
	const tok = "tok-net-0123456789"
	addr := e2eReceiver(t, filepath.Join(t.TempDir(), "out.img"), 1<<20, "job1", tok)
	src := (&pausingSource{img: randImage(t, t.TempDir(), 1<<20)}).pass()
	src.open = func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		t.Error("the source was opened")
		return nil, nil, nil, errors.New("not to be opened")
	}
	cmd := manager.Command{Job: "job1", Pass: 3, Token: tok, Targets: []string{addr}, Final: true, ShutNet: true, StopServices: []string{"db"}, ServicesAlone: 900, Options: map[string]string{}}
	if _, err := managedPass(c, &agentFlags{blockKB: 256, workers: 1, retries: 1}, src, cmd, ctl); err != errStopped {
		t.Fatalf("the pass ended with %v", err)
	}
	if !svc.running["db"] || len(f.plans) != 0 || netIsShut("job1") || !f.helpers[0].dropped.Load() || strings.Contains(said.String(), "is not shut") {
		t.Fatalf("service running %v, %d attempts to shut the network, process gone %v, said:\n%s", svc.running["db"], len(f.plans), f.helpers[0].dropped.Load(), said)
	}
}

// Where it cannot be shut the final copy is made all the same, and the record
// says why; where hcimig itself does not get through, it is opened at once.
func TestFinalCopyGoesOnWithAnOpenNetwork(t *testing.T) {
	img := randImage(t, t.TempDir(), 1<<20)
	for _, c := range []struct {
		what string
		f    *fakeNet
		says string
	}{
		{"iSCSI", &fakeNet{needs: source.NetNeeds{Not: "its disk PhysicalDrive1 is reached over the network (iSCSI)"}}, "PhysicalDrive1 is reached over the network"},
		{"no filtering platform", &fakeNet{fails: errors.New(`Windows' service "Base Filtering Engine" does not run`)}, "Base Filtering Engine"},
	} {
		t.Run(c.what, func(t *testing.T) {
			said := netOf(t, c.f)
			_, mc := newFakeMgr(t)
			if err := finalWith(t, mc, (&pausingSource{img: img}).pass(), manager.Command{ShutNet: true}); err != nil {
				t.Fatal(err)
			}
			if netIsShut("job1") || !netSameSince("job1") || !strings.Contains(said.String(), c.says) || !strings.Contains(said.String(), "is not shut") {
				t.Fatalf("shut %v, said:\n%s", netIsShut("job1"), said)
			}
		})
	}
	t.Run("the manager is cut off", func(t *testing.T) {
		f := &fakeNet{}
		said := netOf(t, f)
		_, mc := newFakeMgr(t)
		f.onShut = func() { mc.base = "https://" + closedPort(t) }
		if err := finalWith(t, mc, (&pausingSource{img: img}).pass(), manager.Command{ShutNet: true}); err != nil {
			t.Fatal(err)
		}
		if f.last() == nil || !f.last().isOpen() || netIsShut("job1") || !strings.Contains(said.String(), "the manager was not reached through it") {
			t.Fatalf("said:\n%s", said)
		}
	})
}

// When the network opens by itself.
func TestNetworkIsNotShutForLong(t *testing.T) {
	t0 := time.Now()
	n := &shutNet{since: t0}
	if why := n.overdue(t0.Add(pauseNoContact-time.Second), t0.Add(-time.Hour)); why != "" {
		t.Errorf("a manager that was last heard before the network was shut: %s", why)
	}
	if why := n.overdue(t0.Add(pauseNoContact+time.Second), t0); !strings.Contains(why, "the manager was not reached for 2m0s") {
		t.Errorf("no contact: %q", why)
	}
	n.copied = t0
	if why := n.overdue(t0.Add(pauseHoldMax-time.Second), t0.Add(pauseHoldMax-2*time.Second)); why != "" {
		t.Errorf("waiting for the order: %s", why)
	}
	if why := n.overdue(t0.Add(pauseHoldMax+time.Second), t0.Add(pauseHoldMax)); !strings.Contains(why, "no order to go off") {
		t.Errorf("no order: %q", why)
	}
	// The machine goes down: the manager is not reached any more, and that
	// is right. One that stays on is served again.
	n.off = t0
	if why := n.overdue(t0.Add(netOffMax-time.Second), t0); why != "" {
		t.Errorf("going down: %s", why)
	}
	if why := n.overdue(t0.Add(netOffMax+time.Second), t0); !strings.Contains(why, "still runs") {
		t.Errorf("did not go down: %q", why)
	}
}

// While a machine goes off, Windows asks its programs to end one after the
// other and gives each its time, and the new VM waits until nobody answers at
// the machine's address. The agent holds the network shut for as long as a
// service may still run. One that is told only after them has nothing left to
// hold, and goes at once.
func TestTheAgentDoesNotKeepWindowsFromGoingOff(t *testing.T) {
	for _, last := range []bool{true, false} {
		netOf(t, &fakeNet{})
		netHere.outlast = func(level int) bool { return last && level > levelLast }
		ended := make(chan int, 1)
		old := readerExit
		readerExit = func(code int) { ended <- code }
		d := &fakeDoor{ended: make(chan struct{})}
		n := &shutNet{job: "job1", pass: 3, since: time.Now(), door: d, gone: make(chan struct{}), unhook: func() {}}
		netKept.Lock()
		netKept.n = n
		netKept.Unlock()
		netGoesOff()
		exitHooks.Lock()
		told := *exitHooks.fs[len(exitHooks.fs)-1] // what runs first when Windows tells it to end
		exitHooks.Unlock()
		let := make(chan struct{})
		go func() { told(); close(let) }()
		if last {
			select {
			case <-ended:
			case <-time.After(5 * time.Second):
				t.Error("told after every service, the agent stays, and Windows waits for it")
			}
			if d.isOpen() {
				t.Error("the network is opened, and the record would say that the machine is back on it")
			}
		} else {
			select {
			case <-ended:
				t.Error("the agent went, and the network with it, while services may still run")
			case <-let:
				t.Error("the agent goes on to end while services may still run")
			case <-time.After(100 * time.Millisecond):
			}
		}
		openNet(nil, "the machine did not go off", trace.Info)
		<-let
		readerExit = old
	}
}

// Windows took the order to shut down. It ends the process that keeps the
// network shut before it ends the services: the network is shut without that
// process then, and nothing here opens it. The lab, 2026-12-25: 52 writes were
// confirmed in those seconds, and the record said that nobody was served.
func TestNetworkStaysShutWhileWindowsGoesDown(t *testing.T) {
	for _, c := range []struct {
		name   string
		cannot error
		off    time.Duration // told to shut down this long ago, when the process ends
		opens  string
	}{
		{"on its way down", nil, 0, ""},
		{"it did not go down", nil, netOffMax + time.Second, "it was told to shut down 15m0s ago and still runs"},
		{"this Windows cannot", errors.New("no such call"), 0, "the process that kept it shut ended"},
	} {
		t.Run(c.name, func(t *testing.T) {
			said := netOf(t, &fakeNet{})
			d := &fakeDoor{ended: make(chan struct{}), cannotStay: c.cannot}
			n := &shutNet{job: "job1", pass: 3, since: time.Now(), door: d, gone: make(chan struct{}), unhook: func() {}}
			netKept.Lock()
			netKept.n = n
			netKept.Unlock()
			if stays := netGoesOff(); stays != (c.cannot == nil) || n.staysShut() != stays {
				t.Fatalf("it stays shut: %v", stays)
			}
			want := map[bool]string{true: "stays shut until Windows is down", false: "opens when Windows ends hcimig on its way down"}[c.cannot == nil]
			if !strings.Contains(said.String(), want) {
				t.Errorf("the record does not say %q: %s", want, said)
			}
			n.mu.Lock()
			n.off = n.off.Add(-c.off)
			n.mu.Unlock()
			go n.watch(5 * time.Millisecond)
			d.die()
			wait, opened := 100*time.Millisecond, false
			if c.opens != "" {
				wait = 5 * time.Second
			}
			select {
			case <-n.gone:
				opened = true
			case <-time.After(wait):
			}
			if opened != (c.opens != "") {
				t.Fatalf("the network is open again: %v; %s", opened, said)
			}
			if c.opens != "" && (!d.open.Load() || !strings.Contains(said.String(), c.opens)) {
				t.Errorf("not opened, or without saying %q: %s", c.opens, said)
			}
		})
	}
}

// An agent that starts finds what an earlier one has left for a shutdown that
// did not come, and opens the network.
func TestAnAgentOpensWhatAnEarlierOneLeftShut(t *testing.T) {
	said := netOf(t, &fakeNet{})
	netHere.clear = func() (bool, error) { return false, nil }
	if netClear(); said.String() != "" {
		t.Errorf("nothing was there, and it says %s", said)
	}
	netHere.clear = func() (bool, error) { return true, nil }
	if netClear(); !strings.Contains(said.String(), "it is open again") {
		t.Errorf("it does not say that it opened the network: %s", said)
	}
	netHere.clear = func() (bool, error) { return false, errors.New("no answer") }
	if netClear(); !strings.Contains(said.String(), "A restart of Windows opens it") {
		t.Errorf("it does not say what to do: %s", said)
	}
}

// The watch tells the process to go on, and opens when that process ends or
// the time is over.
func TestNetworkWatch(t *testing.T) {
	said := netOf(t, &fakeNet{})
	start := func() (*shutNet, *fakeDoor) {
		d := &fakeDoor{ended: make(chan struct{})}
		n := &shutNet{job: "job1", pass: 3, since: time.Now(), door: d, gone: make(chan struct{}), unhook: func() {}}
		netKept.Lock()
		netKept.n = n
		netKept.Unlock()
		go n.watch(2 * time.Millisecond)
		return n, d
	}
	wait := func(n *shutNet, what string) {
		t.Helper()
		select {
		case <-n.gone:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the network stays shut", what)
		}
	}
	n, d := start()
	for i := 0; d.beats.Load() < 3 && i < 500; i++ {
		time.Sleep(2 * time.Millisecond)
	}
	if d.beats.Load() < 3 || !netIsShut("job1") {
		t.Fatalf("%d beats, shut %v", d.beats.Load(), netIsShut("job1"))
	}
	d.Open() // it died
	wait(n, "its process ended")
	if !strings.Contains(said.String(), "the process that kept it shut ended") {
		t.Errorf("not said:\n%s", said)
	}
	n, _ = start()
	n.mu.Lock()
	n.off = time.Now().Add(-netOffMax - time.Second)
	n.mu.Unlock()
	wait(n, "the machine did not go down")
}

// A try after one whose end the manager did not hear: with the network open in
// between nothing of the earlier copy is taken over.
func TestFinalCopyIsMadeAgainWhenTheNetworkWasOpen(t *testing.T) {
	f := &fakeNet{}
	said := netOf(t, f)
	_, c := newFakeMgr(t)
	const tok = "tok-services-0123456789"
	addr := e2eReceiver(t, filepath.Join(t.TempDir(), "out.img"), 1<<20, "job1", tok)
	cmd := manager.Command{Job: "job1", Pass: 4, Token: tok, Targets: []string{addr}, Final: true, FinalID: "cut1", Resume: true, ShutNet: true, Options: map[string]string{}}
	src := (&pausingSource{img: randImage(t, t.TempDir(), 1<<20)}).pass()
	if _, err := managedPass(c, &agentFlags{blockKB: 256, workers: 1, retries: 1}, src, cmd, newPassCtl("job1", 4)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(said.String(), "made again from the start") || !netIsShut("job1") {
		t.Fatalf("said:\n%s", said)
	}
}
