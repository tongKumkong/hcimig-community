package collector

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/trace"
)

type fakeProc struct {
	exit    chan error
	stopped chan struct{}
	once    sync.Once
	last    string
	tail    []string
	hold    bool // told to stop, it ends only when the test lets it (a reader that cleans up first)
}

func (p *fakeProc) Wait() error { return <-p.exit }
func (p *fakeProc) Stop() {
	p.once.Do(func() {
		close(p.stopped)
		if !p.hold {
			select {
			case p.exit <- errors.New("signal: interrupt"):
			default: // it had ended by itself already
			}
		}
	})
}
func (p *fakeProc) LastLine() string { return p.last }
func (p *fakeProc) Tail() []string   { return p.tail }

type fakeStarter struct {
	mu    sync.Mutex
	specs []ChildSpec
	procs []*fakeProc
	times []time.Time
	fail  bool
	hold  bool
	// last, when set, is the last line of every reader started from now on,
	// and such a reader ends by itself at once (a sign-in that fails).
	last string
	tail []string // the last lines of such a reader
}

func (f *fakeStarter) start(c ChildSpec) (Proc, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs = append(f.specs, c)
	f.times = append(f.times, time.Now())
	if f.fail {
		return nil, errors.New("exec format error")
	}
	p := &fakeProc{exit: make(chan error, 1), stopped: make(chan struct{}), last: "vSphere https://vc: login failed", hold: f.hold}
	if f.last != "" {
		p.last, p.tail = f.last, f.tail
		p.exit <- errors.New("exit status 1")
	}
	f.procs = append(f.procs, p)
	return p, nil
}

func (f *fakeStarter) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.specs)
}

func (f *fakeStarter) proc(i int) *fakeProc {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.procs[i]
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

const pw = "Sup3r-Secret-vSphere-pw!"

func newSup(t *testing.T, fs *fakeStarter) (*Supervisor, *syncBuf, *trace.Logger) {
	mirror := &syncBuf{b: &bytes.Buffer{}}
	tl := trace.New(trace.Options{Node: "hcimig-collector-ab12", Role: "collector", Stderr: mirror})
	s := &Supervisor{Exe: "/usr/bin/hcimig", Manager: "https://mgr:8443#sha256=ab", Enroll: "enroll-secret-xyz", Self: "hcimig-collector-ab12",
		Start: fs.start, Trace: tl, BackoffMin: 10 * time.Millisecond, BackoffMax: 40 * time.Millisecond, StableAfter: time.Hour,
		RefusedHold: 300 * time.Millisecond, RefusedProbe: 5 * time.Millisecond, HoldPoll: 2 * time.Millisecond}
	return s, mirror, tl
}

type syncBuf struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }

// String reads under the same lock: the logger still writes while the test looks.
func (s *syncBuf) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestAttachSuperviseDetach(t *testing.T) {
	t.Setenv("VSPHERE_PASS", "should-not-be-passed-on")
	fs := &fakeStarter{}
	s, mirror, tl := newSup(t, fs)
	a := Attach{Connection: "vc1", URL: "https://vc.lab", Thumbprint: "AB:CD", User: "administrator@vsphere.local", Password: pw, VM: "vm-42", Name: "web01", EnableCBT: true}
	if err := s.Attach(a); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "start", func() bool { st := s.Status(); return len(st.VMs) == 1 && st.VMs[0].Running })
	sp := fs.specs[0]
	want := []string{"agent", "--vsphere", "https://vc.lab", "--vm", "vm-42", "--vsphere-cred-stdin", "--manager", "https://mgr:8443#sha256=ab", "--no-log-spool",
		"--vsphere-thumbprint", "AB:CD", "--name", "web01", "--via-collector", "hcimig-collector-ab12", "--enable-cbt"}
	if strings.Join(sp.Args, " ") != strings.Join(want, " ") {
		t.Fatalf("args\n got %q\nwant %q", sp.Args, want)
	}
	if string(sp.Stdin) != a.User+"\n"+pw+"\n" {
		t.Fatalf("stdin %q", sp.Stdin)
	}
	enroll := false
	for _, kv := range sp.Env {
		if strings.HasPrefix(kv, "VSPHERE_PASS=") {
			t.Errorf("environment passes on %s", kv)
		}
		if kv == "HCIMIG_ENROLL=enroll-secret-xyz" {
			enroll = true
		}
	}
	if !enroll {
		t.Error("child gets no enrollment secret")
	}

	// Attaching again keeps the one child.
	if err := s.Attach(a); err != nil || fs.n() != 1 {
		t.Fatalf("second attach started another child (%d)", fs.n())
	}

	// The child ends by itself: it is started again after a pause and the
	// error is reported.
	fs.proc(0).exit <- errors.New("exit status 1")
	waitFor(t, "restart", func() bool { return fs.n() == 2 })
	waitFor(t, "running again", func() bool { st := s.Status(); return st.VMs[0].Running })
	st := s.Status()
	if st.VMs[0].Restarts != 1 || st.VMs[0].Error != "" || !strings.Contains(st.VMs[0].LastError, "exit status 1: vSphere https://vc: login failed") || !st.Collector {
		t.Fatalf("status after restart: %+v", st)
	}

	// Detach stops it and nothing restarts.
	s.Detach("vc1", "vm-42")
	select {
	case <-fs.proc(1).stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("child not stopped")
	}
	time.Sleep(60 * time.Millisecond)
	if fs.n() != 2 || len(s.Status().VMs) != 0 {
		t.Fatalf("after detach: %d starts, status %+v", fs.n(), s.Status())
	}

	// The password is nowhere: not in any argument, environment entry,
	// event or line of the stderr mirror.
	for _, sp := range fs.specs {
		for _, x := range append(append([]string{}, sp.Args...), sp.Env...) {
			if strings.Contains(x, pw) {
				t.Errorf("password in argv/env: %q", x)
			}
		}
	}
	for _, e := range tl.Recent(1000) {
		b, _ := json.Marshal(e)
		if strings.Contains(string(b), pw) {
			t.Errorf("password in event %s", b)
		}
	}
	if strings.Contains(mirror.String(), pw) {
		t.Errorf("password in stderr mirror")
	}
	if !strings.Contains(mirror.String(), "reading VM web01") {
		t.Errorf("mirror lacks the attach step:\n%s", mirror.String())
	}
}

func TestRestartBackoffGrows(t *testing.T) {
	fs := &fakeStarter{fail: true}
	s, _, _ := newSup(t, fs)
	s.Attach(Attach{Connection: "c", URL: "https://vc", User: "u", Password: pw, VM: "vm-1"})
	waitFor(t, "five attempts", func() bool { return fs.n() >= 5 })
	s.Detach("", "")
	fs.mu.Lock()
	ts := append([]time.Time(nil), fs.times...)
	fs.mu.Unlock()
	g1, g2, g4 := ts[1].Sub(ts[0]), ts[2].Sub(ts[1]), ts[4].Sub(ts[3])
	if g1 < 10*time.Millisecond || g2 < 19*time.Millisecond || g4 < 39*time.Millisecond || g4 > 400*time.Millisecond {
		t.Fatalf("pauses %v %v %v: want 10ms, 20ms, ... capped at 40ms", g1, g2, g4)
	}
	n := fs.n()
	time.Sleep(100 * time.Millisecond)
	if fs.n() != n {
		t.Fatal("restarted after detach")
	}
}

// The platform does not have the VM any more: its reader is started again less and
// less often. An order to read it does not wait for that, and a reader that ends for
// another reason comes back as before.
func TestAVMThatIsGoneIsTriedLessAndLess(t *testing.T) {
	fs := &fakeStarter{last: GoneMark + ": it has no VM with the id x"}
	s, _, _ := newSup(t, fs)
	s.GoneMax = time.Hour
	a := Attach{Connection: "c", URL: "https://vc", User: "u", Password: pw, VM: "vm-1"}
	s.Attach(a)
	gap := func(i int) time.Duration { fs.mu.Lock(); defer fs.mu.Unlock(); return fs.times[i].Sub(fs.times[i-1]) }
	waitFor(t, "six attempts", func() bool { return fs.n() >= 6 })
	if g := gap(5); g < 159*time.Millisecond {
		t.Fatalf("the fifth pause is %v, want 160ms: more than BackoffMax", g)
	}
	fs.mu.Lock()
	fs.last = "vSphere https://vc: connection refused"
	fs.mu.Unlock()
	time.Sleep(20 * time.Millisecond) // it waits: 320 ms
	s.Attach(a)
	waitFor(t, "a start for the order", func() bool { return fs.n() >= 7 })
	if g := gap(6); g > 250*time.Millisecond {
		t.Errorf("an order to read it waited %v", g)
	}
	waitFor(t, "one more", func() bool { return fs.n() >= 8 })
	if g := gap(7); g > 250*time.Millisecond {
		t.Errorf("a server that did not answer was tried again after %v, want 40ms", g)
	}
	s.Detach("", "")
}

// A reader told to stop still runs until its process has ended (it gives
// back its checkpoint or snapshot first): Running counts it until then, so
// a host agent that stops or removes itself really waits for its readers.
func TestReadersToldToStopCountUntilTheyEnded(t *testing.T) {
	fs := &fakeStarter{hold: true}
	s, _, _ := newSup(t, fs)
	for _, vm := range []string{"vm-1", "vm-2"} {
		s.Attach(Attach{Connection: "c", URL: "https://vc", User: "u", Password: pw, VM: vm})
	}
	waitFor(t, "two running", func() bool { return s.Running() == 2 })
	s.Detach("", "")
	for i := 0; i < 2; i++ {
		<-fs.proc(i).stopped
	}
	if len(s.Status().VMs) != 0 {
		t.Fatal("detached VMs are still listed")
	}
	if n := s.Running(); n != 2 {
		t.Fatalf("Running() = %d right after the readers were told to stop; both still clean up", n)
	}
	fs.proc(0).exit <- errors.New("signal: interrupt")
	waitFor(t, "one left", func() bool { return s.Running() == 1 })
	fs.proc(1).exit <- errors.New("signal: interrupt")
	waitFor(t, "none left", func() bool { return s.Running() == 0 })
	if fs.n() != 2 {
		t.Fatalf("%d starts; a reader told to stop was started again", fs.n())
	}
}

func TestDetachAllAndBadAttach(t *testing.T) {
	fs := &fakeStarter{}
	s, _, _ := newSup(t, fs)
	if err := s.Attach(Attach{URL: "https://vc", User: "u", VM: "vm-1"}); err == nil {
		t.Fatal("attach without a password accepted")
	}
	for _, vm := range []string{"vm-1", "vm-2", "vm-3"} {
		s.Attach(Attach{Connection: "c", URL: "https://vc", User: "u", Password: pw, VM: vm})
	}
	waitFor(t, "three running", func() bool {
		n := 0
		for _, v := range s.Status().VMs {
			if v.Running {
				n++
			}
		}
		return n == 3
	})
	s.Detach("", "")
	for i := 0; i < 3; i++ {
		select {
		case <-fs.proc(i).stopped:
		case <-time.After(time.Second):
			t.Fatalf("child %d not stopped", i)
		}
	}
	if len(s.Status().VMs) != 0 {
		t.Fatal("status not empty")
	}
}

func TestHypervAttachNeedsNoLogin(t *testing.T) {
	fs := &fakeStarter{}
	s, _, _ := newSup(t, fs)
	s.Self = "HV-BKK-01"
	if err := s.Attach(Attach{Kind: "hyperv", Connection: "HV-BKK-01", VM: "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a", Name: "erp-hv"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Attach(Attach{Kind: "nope", VM: "x"}); err == nil {
		t.Fatal("unknown kind accepted")
	}
	waitFor(t, "start", func() bool { st := s.Status(); return len(st.VMs) == 1 && st.VMs[0].Running })
	sp := fs.specs[0]
	want := "agent --hyperv --vm 6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a --manager https://mgr:8443#sha256=ab --stop-on-stdin --name erp-hv --via-collector HV-BKK-01"
	if strings.Join(sp.Args, " ") != want {
		t.Fatalf("args %q", sp.Args)
	}
	if !sp.StopViaStdin || len(sp.Stdin) != 0 {
		t.Fatalf("hyperv child: stop via stdin %v, stdin %q", sp.StopViaStdin, sp.Stdin)
	}
	s.Detach("", "")
}

// A collector on a Nutanix cluster starts the Nutanix reader with the
// Prism login on its standard input, never on its command line.
func TestNutanixAttachStartsNutanixReader(t *testing.T) {
	fs := &fakeStarter{}
	s, _, _ := newSup(t, fs)
	s.Self = "hcimig-collector-ab12"
	const nxPW = "Prism-Secret-pw-77"
	if err := s.Attach(Attach{Kind: "nutanix", Connection: "ntnx", URL: "https://192.0.2.50:9440", User: "admin", VM: "uuid-1"}); err == nil {
		t.Fatal("attach without a password accepted")
	}
	a := Attach{Kind: "nutanix", Connection: "ntnx", URL: "https://192.0.2.50:9440", Thumbprint: "ab12", User: "admin", Password: nxPW, VM: "0a1b2c3d-0000-4000-8000-000000000001", Name: "db01"}
	if err := s.Attach(a); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "start", func() bool { st := s.Status(); return len(st.VMs) == 1 && st.VMs[0].Running })
	sp := fs.specs[0]
	want := "agent --nutanix https://192.0.2.50:9440 --vm 0a1b2c3d-0000-4000-8000-000000000001 --nutanix-cred-stdin --manager https://mgr:8443#sha256=ab --no-log-spool --nutanix-thumbprint ab12 --name db01 --via-collector hcimig-collector-ab12"
	if strings.Join(sp.Args, " ") != want {
		t.Fatalf("args %q", sp.Args)
	}
	if string(sp.Stdin) != "admin\n"+nxPW+"\n" || sp.StopViaStdin {
		t.Fatalf("stdin %q stop-via-stdin %v", sp.Stdin, sp.StopViaStdin)
	}
	for _, x := range append(sp.Args, sp.Env...) {
		if strings.Contains(x, nxPW) {
			t.Fatalf("password in %q", x)
		}
	}
	// No pin: the certificate is taken as the manager takes it.
	a.Thumbprint, a.VM = "", "0a1b2c3d-0000-4000-8000-000000000002"
	s.Attach(a)
	waitFor(t, "second", func() bool { return fs.n() == 2 })
	if strings.Contains(strings.Join(fs.specs[1].Args, " "), "thumbprint") {
		t.Fatalf("args %q", fs.specs[1].Args)
	}
	s.Detach("", "")
}

func TestSCPAttachStartsSCPReader(t *testing.T) {
	fs := &fakeStarter{}
	s, _, _ := newSup(t, fs)
	s.Self = "hcimig-collector-cd34"
	const sk = "SCP-Secret-key-91"
	if err := s.Attach(Attach{Kind: "scp", Connection: "scp", URL: "https://192.0.2.60", User: "AK1", VM: "srv-1"}); err == nil {
		t.Fatal("attach without the secret key accepted")
	}
	if err := s.Attach(Attach{Kind: "scp", Connection: "scp", URL: "https://192.0.2.60", User: "AK1", Password: sk, VM: "srv-1", Auth: "token"}); err == nil {
		t.Fatal("unknown sign-in accepted")
	}
	a := Attach{Kind: "scp", Connection: "scp", URL: "https://192.0.2.60", Thumbprint: "cd34", ServerName: "scp.example.com", Auth: "keys",
		User: "AK1", Password: sk, VM: "6f1d2c7e-8a44-4f0b-9c1e-2b7a5d0e9f31", Name: "web01", EnableCBT: true}
	if err := s.Attach(a); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "start", func() bool { st := s.Status(); return len(st.VMs) == 1 && st.VMs[0].Running })
	sp := fs.specs[0]
	want := "agent --scp https://192.0.2.60 --vm 6f1d2c7e-8a44-4f0b-9c1e-2b7a5d0e9f31 --scp-cred-stdin --manager https://mgr:8443#sha256=ab --no-log-spool --scp-fingerprint cd34 --scp-server-name scp.example.com --name web01 --via-collector hcimig-collector-cd34 --enable-cbt"
	if strings.Join(sp.Args, " ") != want {
		t.Fatalf("args %q", sp.Args)
	}
	if string(sp.Stdin) != "keys\nAK1\n"+sk+"\n" || sp.StopViaStdin {
		t.Fatalf("stdin %q stop-via-stdin %v", sp.Stdin, sp.StopViaStdin)
	}
	for _, x := range append(sp.Args, sp.Env...) {
		if strings.Contains(x, sk) {
			t.Fatalf("secret key in %q", x)
		}
	}
	// A user name and password; no pin, no server name, no change tracking.
	b := Attach{Kind: "scp", Connection: "scp", URL: "https://192.0.2.60", Auth: "password", User: "admin", Password: sk, VM: "srv-2"}
	s.Attach(b)
	waitFor(t, "second", func() bool { return fs.n() == 2 })
	got := strings.Join(fs.specs[1].Args, " ")
	if strings.Contains(got, "fingerprint") || strings.Contains(got, "server-name") || strings.Contains(got, "cbt") {
		t.Fatalf("args %q", got)
	}
	if string(fs.specs[1].Stdin) != "password\nadmin\n"+sk+"\n" {
		t.Fatalf("stdin %q", fs.specs[1].Stdin)
	}
	s.Detach("", "")
}

// A collector that reaches its manager at another address than the one it was started with
// starts its readers there; they are told both.
func TestReadersStartWhereTheManagerIsNow(t *testing.T) {
	s := &Supervisor{Manager: "https://192.0.2.1:8443#sha256=ab"}
	at := func() string {
		for _, e := range s.childEnv("code") {
			if strings.HasPrefix(e, "HCIMIG_MANAGER_AT=") {
				return e[len("HCIMIG_MANAGER_AT="):]
			}
		}
		return ""
	}
	if at() != "" {
		t.Fatalf("at the start: %s", at())
	}
	s.ManagerAt("https://198.51.100.7:443#sha256=ab")
	if at() != "https://198.51.100.7:443#sha256=ab" || !strings.Contains(strings.Join(s.Args(Attach{Kind: "hyperv", VM: "x"}), " "), "--manager "+s.Manager) {
		t.Fatalf("elsewhere: %s, %v", at(), s.Args(Attach{Kind: "hyperv", VM: "x"}))
	}
	if s.ManagerAt(s.Manager); at() != "" {
		t.Fatalf("back: %s", at())
	}
}
