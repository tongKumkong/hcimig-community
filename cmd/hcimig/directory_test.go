package main

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// controller is a domain controller with a database: the services that depend
// on its directory service stop with it.
func controller(t *testing.T) *fakeSvc {
	t.Helper()
	svc := newFakeSvc("NTDS", "Kdc", "DNS", "DFSR", "db")
	svc.deps["NTDS"] = []string{"DFSR", "DNS", "Kdc"}
	svc.shown = map[string]string{"Active Directory Domain Services": "NTDS"}
	servicesOf(t, svc)
	return svc
}

// opened has atOpen called when the source is opened, where the shadow copies
// are made. Its error ends the opening.
func opened(t *testing.T, atOpen func(*passSource) error) *passSource {
	t.Helper()
	src := (&pausingSource{img: randImage(t, t.TempDir(), 1<<20)}).pass()
	open := src.open
	src.open = func(l *trace.Logger, q bool, d []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		if err := atOpen(src); err != nil {
			return nil, nil, nil, err
		}
		return open(l, q, d)
	}
	return src
}

// runs: which of the controller's services run, in this order.
func runs(svc *fakeSvc) string {
	var out []string
	for _, n := range []string{"NTDS", "Kdc", "DNS", "DFSR", "db"} {
		if svc.running[n] {
			out = append(out, n)
		}
	}
	return strings.Join(out, " ")
}

// While a domain controller's directory service is stopped, Windows makes no
// shadow copy set. With the network shut it runs until the copy has ended:
// nothing leaves the machine meanwhile. It is stopped then, and counts as every
// other service that was stopped for the copy. What depends on it is stopped
// before the copy, but for the two that this machine asks itself.
func TestADirectoryRunsBehindTheShutNetwork(t *testing.T) {
	for _, c := range []struct {
		named, first []string
		atOpen       string
	}{
		{[]string{"db", "ntds"}, []string{"db", "DFSR"}, "NTDS Kdc DNS"},
		{[]string{"NTDS"}, []string{"DFSR"}, "NTDS Kdc DNS db"},
		{[]string{"NTDS", "DNS"}, []string{"DNS", "DFSR"}, "NTDS Kdc db"},
		{[]string{"Active Directory Domain Services"}, []string{"DFSR"}, "NTDS Kdc DNS db"},
	} {
		svc, f := controller(t), &fakeNet{}
		netOf(t, f)
		fm, mc := newFakeMgr(t)
		src := opened(t, func(*passSource) error {
			if got := runs(svc); got != c.atOpen || !netIsShut("job1") {
				t.Errorf("%v: the shadow copies are made while these run: %s; network shut: %v", c.named, got, netIsShut("job1"))
			}
			return nil
		})
		if err := finalWith(t, mc, src, manager.Command{ShutNet: true, StopServices: c.named}); err != nil {
			t.Fatalf("%v: %v", c.named, err)
		}
		svcMu.Lock()
		if got := strings.Replace(runs(svc), "db", "", 1); got != "" || !netIsShut("job1") {
			t.Errorf("%v: after the copy these run: %s; network shut: %v", c.named, got, netIsShut("job1"))
		}
		if got := strings.Join(svc.calls, ", "); !strings.HasSuffix(got, "stop NTDS") || strings.Contains(got, "start") {
			t.Errorf("%v: %s", c.named, got)
		}
		if l := servicesStopped("job1").Stopped; !hasName(l, "NTDS") || !hasName(l, "Kdc") || !hasName(l, "DFSR") {
			t.Errorf("%v: on the record: %v", c.named, l)
		}
		svcMu.Unlock()
		fm.wait(t, func(r manager.Report) bool {
			return r.Services != nil && reflect.DeepEqual(r.Services.Stopped, c.first)
		})
	}
}

// Where the network cannot be shut, it is stopped before the copy reads, and no
// copy is made when that cannot be done either.
func TestADirectoryIsStoppedFirstOnAnOpenNetwork(t *testing.T) {
	svc := controller(t)
	netOf(t, &fakeNet{fails: errors.New("the filter engine does not run")})
	_, c := newFakeMgr(t)
	read := false
	src := func() *passSource {
		return opened(t, func(*passSource) error {
			read = true
			if got := runs(svc); got != "" {
				t.Errorf("the source is read on an open network while these run: %s", got)
			}
			return nil
		})
	}
	if err := finalWith(t, c, src(), manager.Command{ShutNet: true, StopServices: []string{"db", "NTDS"}}); err != nil || !read {
		t.Fatalf("%v, read: %v", err, read)
	}
	svc, read = controller(t), false
	svc.noStop["NTDS"] = true
	fm, c := newFakeMgr(t)
	if err := finalWith(t, c, src(), manager.Command{ShutNet: true, StopServices: []string{"db", "NTDS"}}); err == nil || read {
		t.Fatalf("neither can be done: %v, read: %v", err, read)
	}
	fm.wait(t, backSaid)
	svcMu.Lock()
	defer svcMu.Unlock()
	if got := runs(svc); got != "NTDS Kdc DNS DFSR db" {
		t.Fatalf("left behind: %s", got)
	}
}

// Its database and its logs may lie on two volumes. When Windows makes no set of
// all of them, it is stopped before any is read, although the network is shut.
func TestADirectoryIsStoppedForVolumesReadApart(t *testing.T) {
	svc := controller(t)
	netOf(t, &fakeNet{})
	_, c := newFakeMgr(t)
	order := manager.Command{ShutNet: true, StopServices: []string{"db", "NTDS"}}
	src := opened(t, func(src *passSource) error {
		if err := src.apart(); err != nil || runs(svc) != "" {
			t.Errorf("%v; the volumes are read apart while these run: %s", err, runs(svc))
		}
		return src.apart() // opened once more
	})
	if err := finalWith(t, c, src, order); err != nil {
		t.Fatal(err)
	}
	svcMu.Lock()
	if n := strings.Count(strings.Join(svc.calls, " "), "stop NTDS"); n != 1 || runs(svc) != "" {
		t.Errorf("stopped %d times; these run: %s", n, runs(svc))
	}
	svcMu.Unlock()

	openNet(nil, "the next one", trace.Info)
	svc = controller(t)
	svc.noStop["NTDS"] = true
	fm, c := newFakeMgr(t)
	if err := finalWith(t, c, opened(t, func(src *passSource) error { return src.apart() }), order); err == nil || !strings.Contains(err.Error(), "could not be stopped") {
		t.Fatalf("it cannot be stopped: %v", err)
	}
	fm.wait(t, backSaid)
	svcMu.Lock()
	defer svcMu.Unlock()
	if got := runs(svc); got != "NTDS Kdc DNS DFSR db" || netIsShut("job1") {
		t.Fatalf("left behind: %s, network shut: %v", got, netIsShut("job1"))
	}
}

// All of it hangs on the network that stayed shut until the directory service
// was stopped. When it opened meanwhile, by itself or because its process died,
// when Windows lost the block, or when that service cannot be stopped, nothing
// is cut over from the copy.
func TestADirectoryThatWasOnTheNetworkDuringTheCopy(t *testing.T) {
	for name, c := range map[string]struct {
		meanwhile func(*fakeNet, *fakeSvc)
		says      string
	}{
		"it opened by itself":     {func(*fakeNet, *fakeSvc) { openNet(nil, "the manager was not reached", trace.Warn) }, "not shut all the time"},
		"its process died":        {func(f *fakeNet, _ *fakeSvc) { f.last().Open() }, "not shut all the time"},
		"Windows lost the block":  {func(f *fakeNet, _ *fakeSvc) { f.last().lost.Store(true) }, "not shut all the time"},
		"the service stays on":    {func(_ *fakeNet, s *fakeSvc) { s.noStop["NTDS"] = true }, "could not be stopped"},
		"Windows does not answer": {func(_ *fakeNet, s *fakeSvc) { s.lookFail["NTDS"] = true }, "could not be looked up"},
	} {
		svc, f := controller(t), &fakeNet{}
		netOf(t, f)
		fm, mc := newFakeMgr(t)
		err := finalWith(t, mc, opened(t, func(*passSource) error { c.meanwhile(f, svc); return nil }), manager.Command{ShutNet: true, StopServices: []string{"db", "NTDS"}})
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
		fm.wait(t, backSaid)
		svcMu.Lock()
		if got := runs(svc); got != "NTDS Kdc DNS DFSR db" || netIsShut("job1") {
			t.Errorf("%s: left behind: %s, network shut: %v", name, got, netIsShut("job1"))
		}
		svcMu.Unlock()
	}
}

// One that an earlier try of the cutover left stopped is not started for this
// copy: it goes with the others.
func TestADirectoryStoppedBeforeStaysStopped(t *testing.T) {
	svc := controller(t)
	netOf(t, &fakeNet{})
	_, c := newFakeMgr(t)
	for _, n := range []string{"NTDS", "Kdc", "DNS", "DFSR"} {
		svc.running[n] = false
	}
	if err := finalWith(t, c, opened(t, func(src *passSource) error {
		if src.apart != nil {
			t.Error("it is to be stopped, and is")
		}
		return nil
	}), manager.Command{ShutNet: true, StopServices: []string{"NTDS"}}); err != nil {
		t.Fatal(err)
	}
	svcMu.Lock()
	defer svcMu.Unlock()
	if len(svc.calls) != 0 || svc.running["NTDS"] {
		t.Fatalf("%v, running: %s", svc.calls, runs(svc))
	}
}

// The new VM may hold a finished copy of an earlier try. On a domain controller
// it is taken over only when the directory service has been stopped since that
// one ended well: it may have run on an open network else.
func TestADirectoryCopyThatNobodyConfirmed(t *testing.T) {
	for _, r := range []struct {
		stage, stopped string
		again          bool
	}{{svcCopied, "NTDS", false}, {svcInFinal, "NTDS", true}, {svcCopied, "DFSR", true}} {
		svc := controller(t)
		for n := range svc.running {
			svc.running[n] = false
		}
		said := netOf(t, &fakeNet{})
		fm, c := newFakeMgr(t)
		svcMu.Lock()
		svcStoreHere().save(&svcRecord{Job: "job1", Stopped: []string{r.stopped}, Stage: r.stage})
		svcMu.Unlock()
		src := opened(t, func(*passSource) error { return errors.New("the disk does not open") })
		if err := finalWith(t, c, src, manager.Command{StopServices: []string{"NTDS"}, Resume: true, FinalID: "f1"}); err == nil {
			t.Fatal("no error")
		}
		if got := strings.Contains(said.String(), "made again from the start"); got != r.again {
			t.Errorf("%+v: made again from the start: %v", r, got)
		}
		fm.wait(t, backSaid) // it failed: started again beside this test
	}
}

// Its stop can take a while on a busy controller. The new VM adapts the system
// meanwhile, so nobody waits for it. Once it is stopped, it does no harm to the
// copy when the network opens.
func TestADirectoryStopsWhileTheNewVMAdapts(t *testing.T) {
	svc, f := controller(t), &fakeNet{}
	netOf(t, f)
	_, c := newFakeMgr(t)
	var beside atomic.Bool
	adapt := func(*inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
		for i := 0; i < 500 && !beside.Load(); i++ {
			time.Sleep(10 * time.Millisecond)
			svcMu.Lock()
			beside.Store(!svc.running["NTDS"] && f.last().asked.Load() == 2) // when it began, and after the stop
			svcMu.Unlock()
		}
		f.last().Open()
		return "", nil
	}
	err := finalThat(t, c, opened(t, func(*passSource) error { return nil }), manager.Command{ShutNet: true, StopServices: []string{"db", "NTDS"}}, adapt)
	if !beside.Load() || err != nil {
		t.Errorf("stopped while the new VM adapts: %v; the copy ends with: %v", beside.Load(), err)
	}
	svcMu.Lock()
	defer svcMu.Unlock()
	if n := strings.Count(strings.Join(svc.calls, " "), "stop NTDS"); n != 1 || runs(svc) != "" {
		t.Errorf("stopped %d times; these run: %s", n, runs(svc))
	}
}

// slowStop takes its time to stop a service, and says when it has begun.
type slowStop struct {
	*fakeSvc
	begun chan struct{}
}

func (s slowStop) Stop(name string, wait time.Duration) error {
	if name == "NTDS" {
		close(s.begun)
		time.Sleep(100 * time.Millisecond)
	}
	return s.fakeSvc.Stop(name, wait)
}

// A copy that fails while the service is being stopped starts everything again.
// It waits for that stop: one that came after the start would leave the service
// stopped, and nobody would know. One that has not begun yet does not begin.
func TestAFailedCopyDoesNotLeaveTheDirectoryStopped(t *testing.T) {
	lost := errors.New("the connection was lost")
	for _, begins := range []bool{true, false} {
		svc := controller(t)
		slow := slowStop{svc, make(chan struct{})}
		servicesHere = func(*trace.Logger) svcControl { return slow }
		d := &runningDirectory{lt: svcLog(), ctl: newPassCtl("job1", 3), net: &shutNet{}, cmd: manager.Command{Job: "job1", StopServices: []string{"NTDS"}}}
		if begins {
			go d.ahead()
			<-slow.begun
		}
		if err := d.end(lost); err != lost {
			t.Fatal(err)
		}
		d.ahead()
		svcMu.Lock()
		if n := strings.Count(strings.Join(svc.calls, " "), "stop NTDS"); svc.running["NTDS"] == begins || (n == 1) != begins {
			t.Errorf("the stop had begun: %v; when the copy is over it runs: %v, stopped %d times", begins, svc.running["NTDS"], n)
		}
		svcMu.Unlock()
	}
}

// slowDisk takes a quarter of a second for 64 KB.
type slowDisk struct {
	transfer.SourceDisk
	mu    *sync.Mutex
	begun func()
	read  *atomic.Int64
}

func (d slowDisk) ReadAt(p []byte, off int64) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.begun()
	time.Sleep(time.Duration(len(p)>>16) * time.Second / 4)
	d.read.Add(int64(len(p)))
	return d.SourceDisk.ReadAt(p, off)
}

// A copy that nothing may be cut over from ends at once, and not when all of it
// has been read: until then nobody is served, for nothing.
func TestAVoidCopyOfADirectoryEndsEarly(t *testing.T) {
	defer func(d time.Duration) { directoryEvery = d }(directoryEvery)
	directoryEvery = 10 * time.Millisecond
	for name, c := range map[string]struct {
		net  *fakeNet
		says string
	}{
		"something starts the stopped service": {&fakeNet{fails: errors.New("the filter engine does not run")}, "ran again before the final copy was over"},
		"the network opens while it runs":      {&fakeNet{}, "not shut all the time"},
	} {
		svc := controller(t)
		said := netOf(t, c.net)
		fm, mc := newFakeMgr(t)
		src := opened(t, func(*passSource) error { return nil })
		var once sync.Once
		var read atomic.Int64
		begun := func() {
			once.Do(func() {
				if c.net.fails == nil {
					c.net.last().Open()
				}
			})
		}
		if c.net.fails != nil {
			svc.atRuns = func() { svc.running["NTDS"] = true }
		}
		open := src.open
		src.open = func(l *trace.Logger, q bool, d []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			m, disks, closeFn, err := open(l, q, d)
			for i := range disks {
				disks[i] = slowDisk{disks[i], &sync.Mutex{}, begun, &read}
			}
			return m, disks, closeFn, err
		}
		err := finalWith(t, mc, src, manager.Command{ShutNet: true, StopServices: []string{"db", "NTDS"}})
		if err == nil || !strings.Contains(err.Error(), c.says) || read.Load() >= 1<<20 {
			t.Errorf("%s: %d bytes were read, and then: %v", name, read.Load(), err)
		}
		if s := said.String(); strings.Contains(s, "retrying in") || strings.Contains(s, "short of free space") {
			t.Errorf("%s: %s", name, s)
		}
		fm.wait(t, backSaid)
		svcMu.Lock()
		if got := runs(svc); got != "NTDS Kdc DNS DFSR db" || netIsShut("job1") {
			t.Errorf("%s: left behind: %s, network shut: %v", name, got, netIsShut("job1"))
		}
		svcMu.Unlock()
	}
}
