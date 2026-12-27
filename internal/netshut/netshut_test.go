package netshut

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// store hands out addresses of its own, so that the 32-bit layout can be read
// back on a 64-bit machine.
type store struct{ at map[uint64][]byte }

func (s *store) put(b []byte) uint64 {
	if s.at == nil {
		s.at = map[uint64][]byte{}
	}
	a := uint64(0x1000 * (len(s.at) + 1))
	s.at[a] = append([]byte(nil), b...)
	return a
}

func addrAt(b []byte, off, ptr int) uint64 {
	if ptr == 4 {
		return uint64(binary.LittleEndian.Uint32(b[off:]))
	}
	return binary.LittleEndian.Uint64(b[off:])
}

// TestLayoutIsTheCCompilers holds the sizes and places against those of
// Windows' headers (fwpmtypes.h, fwptypes.h), for both kinds of program.
func TestLayoutIsTheCCompilers(t *testing.T) {
	r := rule{name: "x", layer: layerConnect4, permit: true, conds: []cond{
		{field: ifFlags, match: matchFlagsAllSet, kind: typeUint32, num: flagIsLoopback},
		{field: ifProgram, kind: typeByteBlob, bytes: []byte{'a', 0, 0, 0}},
	}}
	key := parseGUID("01020304-0506-0708-090a-0b0c0d0e0f10")
	for _, c := range []struct {
		ptr, session, sessionFlags, sublayer, sublayerWeight                int
		filter, layer, sub, weight, count, conds, action, filterID, condLen int
		condMatch, condValue, valueAt                                       int
	}{
		{ptr: 8, session: 72, sessionFlags: 32, sublayer: 72, sublayerWeight: 64,
			filter: 200, layer: 64, sub: 80, weight: 96, count: 112, conds: 120, action: 128, filterID: 176, condLen: 40, condMatch: 16, condValue: 24, valueAt: 8},
		{ptr: 4, session: 48, sessionFlags: 24, sublayer: 44, sublayerWeight: 40,
			filter: 152, layer: 40, sub: 56, weight: 72, count: 80, conds: 84, action: 88, filterID: 136, condLen: 28, condMatch: 16, condValue: 20, valueAt: 4},
	} {
		st := &store{}
		e := encoder{ptr: c.ptr, put: st.put}
		le := binary.LittleEndian
		for _, dynamic := range []bool{true, false} {
			s, want := e.session(dynamic), uint32(0)
			if dynamic {
				want = 1
			}
			if len(s) != c.session || le.Uint32(s[c.sessionFlags:]) != want {
				t.Errorf("%d bit: the session is %d bytes, flags %x, want %x", c.ptr*8, len(s), s[c.sessionFlags:c.sessionFlags+4], want)
			}
		}
		l := e.sublayer(key)
		if len(l) != c.sublayer || le.Uint16(l[c.sublayerWeight:]) != 0xffff || le.Uint32(l) != 0x01020304 || l[15] != 0x10 {
			t.Errorf("%d bit: the sublayer is %d bytes: % x", c.ptr*8, len(l), l)
		}
		if f := e.filter(r, stayRule(2), key); le.Uint32(f) != 0x6a2f7c21 || f[15] != 0x80 || le.Uint32(e.filter(r, guid{}, key)) != 0 {
			t.Errorf("%d bit: the name of a filter that is deleted by it: % x", c.ptr*8, f[:16])
		}
		f := e.filter(r, guid{}, key)
		if len(f) != c.filter {
			t.Fatalf("%d bit: the filter is %d bytes, want %d", c.ptr*8, len(f), c.filter)
		}
		if le.Uint32(f[c.layer:]) != 0xc38d57d1 || le.Uint32(f[c.sub:]) != 0x01020304 || le.Uint32(f[c.weight:]) != typeUint8 || f[c.weight+c.valueAt] != 12 ||
			le.Uint32(f[c.count:]) != 2 || le.Uint32(f[c.action:]) != actionPermit || le.Uint64(f[c.filterID:]) != 0 {
			t.Errorf("%d bit: the filter's members lie elsewhere: % x", c.ptr*8, f)
		}
		cs := st.at[addrAt(f, c.conds, c.ptr)]
		if len(cs) != 2*c.condLen {
			t.Fatalf("%d bit: two conditions are %d bytes", c.ptr*8, len(cs))
		}
		if le.Uint32(cs) != 0x632ce23b || le.Uint32(cs[c.condMatch:]) != matchFlagsAllSet || le.Uint32(cs[c.condValue:]) != typeUint32 || le.Uint32(cs[c.condValue+c.valueAt:]) != 1 {
			t.Errorf("%d bit: the first condition: % x", c.ptr*8, cs[:c.condLen])
		}
		second := cs[c.condLen:]
		blob := st.at[addrAt(second, c.condValue+c.valueAt, c.ptr)]
		if le.Uint32(second) != 0xd78e1e87 || le.Uint32(second[c.condValue:]) != typeByteBlob || len(blob) != 2*c.ptr || le.Uint32(blob) != 4 || string(st.at[addrAt(blob, c.ptr, c.ptr)]) != "a\x00\x00\x00" {
			t.Errorf("%d bit: the program's condition: % x, blob % x", c.ptr*8, second, blob)
		}
	}
}

// packet is a first packet as the layers see one.
type packet struct {
	layer         guid
	self          bool
	program       string
	proto         int
	local, remote int
	from          string
}

// passes judges a packet as Windows does within a sublayer: the first of the
// matching filters by weight decides.
func passes(rs []rule, p packet) bool {
	for _, wantPermit := range []bool{true, false} {
		for _, r := range rs {
			if r.permit != wantPermit || r.layer != p.layer {
				continue
			}
			all := true
			for _, c := range r.conds {
				ok := false
				switch c.field {
				case ifFlags:
					ok = p.self
				case ifProgram:
					ok = string(c.bytes) == p.program
				case ifProtocol:
					ok = int(c.num) == p.proto
				case ifLocalPort:
					ok = int(c.num) == p.local
				case ifRemotePort:
					ok = int(c.num) == p.remote
				case ifRemoteAddr:
					ip := net.ParseIP(p.from)
					if c.kind == typeUint32 {
						v4 := ip.To4()
						ok = v4 != nil && binary.BigEndian.Uint32(v4) == c.num
					} else {
						ok = string(ip.To16()) == string(c.bytes)
					}
				}
				all = all && ok
			}
			if all {
				return r.permit
			}
		}
	}
	return true // no filter of ours
}

func TestOnlyHcimigGetsThroughAShutNetwork(t *testing.T) {
	const me, sql = "hcimig.exe", "sqlservr.exe"
	rs := Plan{LetIn: []string{"192.0.2.10", "2001:db8::10", "no address"}, Servers: []string{"192.0.2.5:445", "192.0.2.6"}}.rules([]byte(me))
	for _, c := range []struct {
		what string
		p    packet
		want bool
	}{
		{"a client of the database", packet{layer: layerAccept4, program: sql, proto: 6, local: 1433, remote: 50000, from: "192.0.2.77"}, false},
		{"a client over IPv6", packet{layer: layerAccept6, program: sql, proto: 6, local: 1433, remote: 50000, from: "2001:db8::77"}, false},
		{"remote control of the machine", packet{layer: layerAccept4, program: "svchost.exe", proto: 6, local: 3389, remote: 50000, from: "192.0.2.77"}, false},
		{"an application that writes elsewhere", packet{layer: layerConnect4, program: sql, proto: 6, local: 50000, remote: 1433, from: "192.0.2.78"}, false},
		{"a UDP service", packet{layer: layerAccept4, program: "dns.exe", proto: 17, local: 53, remote: 50000, from: "192.0.2.77"}, false},
		{"a client that has talked to it before", packet{layer: layerIn4, proto: 17, local: 514, remote: 50000, from: "192.0.2.77"}, false},
		{"... over IPv6", packet{layer: layerIn6, proto: 17, local: 514, remote: 50000, from: "2001:db8::77"}, false},
		{"the answer to it", packet{layer: layerOut4, proto: 17, local: 514, remote: 50000, from: "192.0.2.77"}, false},
		{"a client on the name service's port", packet{layer: layerIn4, proto: 17, local: 53, remote: 50000, from: "192.0.2.77"}, false},
		{"another program on DHCP's port", packet{layer: layerAccept4, program: sql, proto: 17, local: 67, remote: 68, from: "192.0.2.77"}, false},
		{"another file server", packet{layer: layerConnect4, program: "System", proto: 6, local: 50000, remote: 445, from: "192.0.2.7"}, false},
		{"another port of the file server", packet{layer: layerConnect4, program: "System", proto: 6, local: 50000, remote: 80, from: "192.0.2.5"}, false},
		{"a client of the database at the manager's address", packet{layer: layerAccept4, program: sql, proto: 6, local: 1433, remote: 50000, from: "192.0.2.10"}, false},
		{"a share used from there", packet{layer: layerAccept6, program: "System", proto: 6, local: 445, remote: 50000, from: "2001:db8::10"}, false},

		{"the machine to itself", packet{layer: layerConnect4, self: true, program: sql, proto: 6, local: 50000, remote: 1433, from: "127.0.0.1"}, true},
		{"the machine from itself", packet{layer: layerAccept6, self: true, program: sql, proto: 6, local: 1433, remote: 50000, from: "::1"}, true},
		{"hcimig to the new VM", packet{layer: layerConnect4, program: me, proto: 6, local: 50000, remote: 7443, from: "192.0.2.90"}, true},
		{"hcimig over IPv6", packet{layer: layerConnect6, program: me, proto: 6, local: 50000, remote: 8443, from: "2001:db8::10"}, true},
		{"a name lookup", packet{layer: layerConnect4, program: "svchost.exe", proto: 17, local: 50000, remote: 53, from: "192.0.2.53"}, true},
		{"the address renewed", packet{layer: layerConnect4, program: "svchost.exe", proto: 17, local: 68, remote: 67, from: "192.0.2.1"}, true},
		{"the answer to it", packet{layer: layerAccept4, program: "svchost.exe", proto: 17, local: 68, remote: 67, from: "192.0.2.1"}, true},
		{"the packets of a name lookup", packet{layer: layerOut4, proto: 17, local: 50000, remote: 53, from: "192.0.2.53"}, true},
		{"the answer to a name lookup", packet{layer: layerIn6, proto: 17, local: 50000, remote: 53, from: "2001:db8::53"}, true},
		{"the packets of the address", packet{layer: layerIn4, proto: 17, local: 68, remote: 67, from: "192.0.2.1"}, true},
		{"the packets of the IPv6 address", packet{layer: layerOut6, proto: 17, local: 546, remote: 547, from: "2001:db8::1"}, true},
		{"a program that talks UDP to itself", packet{layer: layerIn4, self: true, proto: 17, local: 1434, remote: 50000, from: "127.0.0.1"}, true},
		{"hcimig's packets", packet{layer: layerOut4, proto: 6, local: 50000, remote: 7443, from: "192.0.2.90"}, true},
		{"IPv6 neighbours", packet{layer: layerAccept6, proto: 58, from: "2001:db8::1"}, true},
		{"the manager's look", packet{layer: layerAccept4, program: "svchost.exe", proto: 6, local: 3389, remote: 50000, from: "192.0.2.10"}, true},
		{"the manager's look at a socket for both families", packet{layer: layerAccept6, program: "svchost.exe", proto: 6, local: 135, remote: 50000, from: "192.0.2.10"}, true},
		{"the manager's look over IPv6", packet{layer: layerAccept6, program: "System", proto: 6, local: 5985, remote: 50000, from: "2001:db8::10"}, true},
		{"the file server in use", packet{layer: layerConnect4, program: "System", proto: 6, local: 50000, remote: 445, from: "192.0.2.5"}, true},
	} {
		if got := passes(rs, c.p); got != c.want {
			t.Errorf("%s: goes through %v, want %v", c.what, got, c.want)
		}
	}
	seen := map[guid]int{}
	for _, r := range rs {
		if !r.permit {
			seen[r.layer]++
			udp := r.layer == layerIn4 || r.layer == layerIn6 || r.layer == layerOut4 || r.layer == layerOut6
			if udp != (len(r.conds) == 1) || len(r.conds) == 1 && r.conds[0].num != protoUDP {
				t.Errorf("the rule that shuts has other conditions: %+v", r)
			}
		}
		fields := map[guid]bool{}
		for _, c := range r.conds {
			if fields[c.field] {
				t.Errorf("%s names a field twice, which means \"or\"", r.name)
			}
			fields[c.field] = true
		}
	}
	if len(seen) != 8 {
		t.Errorf("shut at %d layers, want 8", len(seen))
	}
}

// TestServeOpensWhenNobodyTellsItToGoOn: every way in which the agent can
// stop caring ends with an open network.
func TestServeOpensWhenNobodyTellsItToGoOn(t *testing.T) {
	var isWarm, stays atomic.Bool
	var stayErr error
	oldMax := stayMax
	stayMax = 300 * time.Millisecond
	defer func() { stayMax = oldMax }()
	run := func(quiet time.Duration, tell func(in io.WriteCloser, said *bufio.Reader)) (shut, open bool, took time.Duration) {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		var isShut, isOpen atomic.Bool
		isWarm.Store(false)
		done := make(chan struct{})
		at := time.Now()
		go func() {
			defer close(done)
			Serve(inR, outW, func(program string) error {
				if program != `C:\a b\me.exe` {
					return errors.New("no program")
				}
				isWarm.Store(true)
				return nil
			}, func(p Plan) (Block, error) {
				if p.Program != "me" {
					return nil, errors.New("no\nprogram")
				}
				isShut.Store(true)
				stays.Store(false)
				return testBlock{open: func() { isOpen.Store(true) }, stay: func() error { stays.Store(stayErr == nil); return stayErr }}, nil
			}, quiet)
			outW.Close()
		}()
		tell(inW, bufio.NewReader(outR))
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("it goes on for ever")
		}
		return isShut.Load(), isOpen.Load(), time.Since(at)
	}
	shut, open, _ := run(time.Minute, func(in io.WriteCloser, said *bufio.Reader) {
		io.WriteString(in, `{"program":"me"}`+"\n")
		said.ReadString('\n')
		in.Close() // the agent ended
	})
	if !shut || !open || isWarm.Load() {
		t.Errorf("the agent ended: shut %v, open again %v, made warm without being asked %v", shut, open, isWarm.Load())
	}
	shut, open, took := run(150*time.Millisecond, func(in io.WriteCloser, said *bufio.Reader) {
		io.WriteString(in, `{"program":"me"}`+"\n")
		said.ReadString('\n')
		for i := 0; i < 4; i++ {
			time.Sleep(60 * time.Millisecond)
			in.Write([]byte{'.'})
		}
	})
	if !shut || !open || took < 300*time.Millisecond {
		t.Errorf("the agent hangs after a while: shut %v, open again %v, after %s", shut, open, took)
	}
	// The machine is told to shut down. Windows ends the agent before the
	// services: the network stays shut without it.
	goesOff := func(in io.WriteCloser, said *bufio.Reader, want string) {
		io.WriteString(in, `{"program":"me"}`+"\n")
		said.ReadString('\n')
		in.Write([]byte{'.', 'S'})
		if s, _ := said.ReadString('\n'); s != want || stays.Load() != (want == "stays\n") {
			t.Errorf("told that the machine goes off it says %q, want %q; stays: %v", s, want, stays.Load())
		}
	}
	shut, open, took = run(20*time.Millisecond, func(in io.WriteCloser, said *bufio.Reader) {
		goesOff(in, said, "stays\n")
		in.Close()
	})
	if !shut || !open || took < stayMax {
		t.Errorf("the agent ended while Windows goes down: shut %v, open again %v after %s; want after %s, if this machine runs still", shut, open, took, stayMax)
	}
	shut, open, took = run(time.Minute, func(in io.WriteCloser, said *bufio.Reader) {
		goesOff(in, said, "stays\n")
		in.Write([]byte{'.', '.', 'O'})
	})
	if !shut || !open || took > stayMax {
		t.Errorf("somebody stopped the shutdown: shut %v, open again %v after %s", shut, open, took)
	}
	stayErr = errors.New("not on this Windows")
	shut, open, took = run(time.Minute, func(in io.WriteCloser, said *bufio.Reader) {
		goesOff(in, said, "not not on this Windows\n")
		in.Close()
	})
	if !shut || !open || took > stayMax {
		t.Errorf("it cannot stay shut without the process: shut %v, open again %v after %s", shut, open, took)
	}
	shut, open, _ = run(time.Minute, func(in io.WriteCloser, said *bufio.Reader) {
		io.WriteString(in, "{}\n")
		if s, _ := said.ReadString('\n'); s != "not no program\n" {
			t.Errorf("a refusal reads %q", s)
		}
	})
	if shut || open {
		t.Error("shut although it was refused")
	}
	// Started ahead: it says that it is ready, shuts nothing, and has no hurry.
	ready := func(in io.WriteCloser, said *bufio.Reader) {
		io.WriteString(in, `warm C:\a b\me.exe`+"\n")
		if s, _ := said.ReadString('\n'); s != "ready\n" || !isWarm.Load() {
			t.Errorf("asked to get ready it says %q", s)
		}
	}
	shut, open, _ = run(20*time.Millisecond, func(in io.WriteCloser, said *bufio.Reader) {
		ready(in, said)
		time.Sleep(100 * time.Millisecond)
		io.WriteString(in, `{"program":"me"}`+"\n")
		if s, _ := said.ReadString('\n'); s != "shut\n" {
			t.Errorf("ready, and then it says %q to the plan", s)
		}
	})
	if !shut || !open {
		t.Errorf("started ahead: shut %v, open again %v", shut, open)
	}
	shut, _, _ = run(time.Minute, func(in io.WriteCloser, said *bufio.Reader) {
		ready(in, said)
		in.Close() // the cutover did not come to it
	})
	if shut {
		t.Error("shut without a plan")
	}
	shut, _, _ = run(time.Minute, func(in io.WriteCloser, said *bufio.Reader) {
		io.WriteString(in, "warm x\n")
		if s, _ := said.ReadString('\n'); s != "not no program\n" {
			t.Errorf("a refusal reads %q", s)
		}
	})
	if shut {
		t.Error("shut although it could not get ready")
	}
}

// testBlock is a network that is shut in a test.
type testBlock struct {
	open        func()
	holds, stay func() error
}

func (b testBlock) Holds() error { return b.holds() }
func (b testBlock) Stay() error  { return b.stay() }
func (b testBlock) Open() error  { b.open(); return nil }

// TestMain: started with this in its environment the test program is the
// process that keeps the network shut.
func TestMain(m *testing.M) {
	warm := func(string) error { return nil }
	var asked atomic.Int32
	holds := func() error { return nil }
	shut := func(Plan) (Block, error) {
		return testBlock{open: func() {}, holds: holds, stay: func() error { return nil }}, nil
	}
	switch os.Getenv("NETSHUT_TEST_CHILD") {
	case "shut":
	case "lost":
		holds = func() error {
			if asked.Add(1) > 1 {
				return errors.New("no\nsublayer")
			}
			return nil
		}
	case "slow":
		holds = func() error { time.Sleep(200 * time.Millisecond); return nil }
	case "deaf":
		holds = func() error { time.Sleep(time.Minute); return nil }
	case "cannot":
		warm = func(string) error { return errors.New("no filtering platform") }
	case "hangs":
		shut = func(Plan) (Block, error) { time.Sleep(time.Minute); return nil, nil }
	case "crash":
		os.Exit(3)
	case "silent":
		time.Sleep(time.Minute)
		os.Exit(0)
	default:
		os.Exit(m.Run())
	}
	Serve(os.Stdin, os.Stdout, warm, shut, 400*time.Millisecond)
	os.Exit(0)
}

func child(t *testing.T, how string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "NETSHUT_TEST_CHILD="+how)
	return cmd
}

func within(c <-chan struct{}, d time.Duration) bool {
	select {
	case <-c:
		return true
	default:
	}
	select {
	case <-c:
		return true
	case <-time.After(d):
		return false
	}
}

// warmed starts one and waits until it has answered.
func warmed(t *testing.T, how string) *Helper {
	t.Helper()
	h := Warm(child(t, how), "me")
	if !within(h.Ready(), 10*time.Second) {
		t.Fatalf("%s: no answer", how)
	}
	return h
}

func TestDoorIsAProcessThatEnds(t *testing.T) {
	h := warmed(t, "shut")
	time.Sleep(600 * time.Millisecond) // longer than it goes on without a word once the network is shut
	d, err := h.Shut(Plan{Program: "me"}, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	h.Drop() // the network is shut: this is not what opens it
	for i := 0; i < 4; i++ {
		time.Sleep(150 * time.Millisecond)
		if err := d.Beat(); err != nil {
			t.Fatalf("told to go on: %v", err)
		}
	}
	if within(d.Ended(), 0) {
		t.Fatal("it ended although it was told to go on")
	}
	d.Open()
	if !within(d.Ended(), 0) {
		t.Error("open, and the process is still there")
	}
	d.Open() // harmless

	if d, err = warmed(t, "shut").Shut(Plan{Program: "me"}, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if !within(d.Ended(), 5*time.Second) {
		t.Error("nobody told it to go on, and the network stays shut")
	}
}

// Asked, the process says whether Windows still has the block. Only a yes is
// one, and a Windows that does not answer does not keep the process from ending.
func TestDoorSaysWhetherItIsStillShut(t *testing.T) {
	shut := func(how string) *Door {
		t.Helper()
		d, err := warmed(t, how).Shut(Plan{Program: "me"}, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := shut("shut")
	for i := 0; i < 3; i++ {
		if err := d.Beat(); err != nil {
			t.Fatal(err)
		}
		if err := d.Holds(10 * time.Second); err != nil {
			t.Fatalf("it is shut: %v", err)
		}
	}
	d.Open()
	if err := d.Holds(10 * time.Second); err != ErrEnded {
		t.Errorf("open: %v", err)
	}
	d = shut("lost")
	defer d.Open()
	if err := d.Holds(10 * time.Second); err != nil {
		t.Errorf("not lost yet: %v", err)
	}
	if err := d.Holds(10 * time.Second); err == nil || err.Error() != "no sublayer" {
		t.Errorf("Windows has it no more: %v", err)
	}
	d = shut("slow")
	defer d.Open()
	if err := d.Holds(20 * time.Millisecond); err == nil {
		t.Error("an answer that did not come yet is a yes")
	}
	if err := d.Stay(10 * time.Second); err != nil {
		t.Errorf("the late answer is taken for the one to the next question: %v", err)
	}
	d = shut("deaf")
	if err := d.Holds(50 * time.Millisecond); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("no answer: %v", err)
	}
	if !within(d.Ended(), 5*time.Second) {
		t.Error("nobody tells it to go on, and it waits for Windows")
	}
}

// The process is started long before the network is shut. Whatever becomes of
// it until then, nothing is shut, and nothing of it is left.
func TestProcessThatIsStartedAhead(t *testing.T) {
	defer func(d time.Duration) { openWait = d }(openWait)
	openWait = 50 * time.Millisecond
	if err := warmed(t, "crash").Err(); err != ErrEnded {
		t.Errorf("a process that crashed: %v", err)
	}
	if err := warmed(t, "cannot").Err(); err == nil || err.Error() != "no filtering platform" {
		t.Errorf("a Windows that cannot: %v", err)
	}
	if _, err := warmed(t, "hangs").Shut(Plan{}, 100*time.Millisecond); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("a process that says nothing to the plan: %v", err)
	}
	if h := Warm(exec.Command(os.Args[0]+".gone"), "me"); !within(h.Ready(), 10*time.Second) || h.Err() == nil {
		t.Error("a program that cannot be started")
	}

	h := warmed(t, "shut")
	h.d.cmd.Process.Kill()
	if !within(h.d.Ended(), 5*time.Second) || h.Err() != ErrEnded {
		t.Errorf("killed when it was ready: %v", h.Err())
	}
	if _, err := h.Shut(Plan{}, time.Second); err != ErrEnded {
		t.Errorf("killed, and asked to shut the network: %v", err)
	}

	h = warmed(t, "shut")
	h.Drop()
	h.Drop() // harmless
	if !within(h.d.Ended(), 5*time.Second) {
		t.Error("not needed any more, and it is still there")
	}
	if _, err := h.Shut(Plan{}, time.Second); err == nil {
		t.Error("the network is shut by a process that was sent away")
	}

	h = Warm(child(t, "silent"), "me")
	if within(h.Ready(), 50*time.Millisecond) {
		t.Fatalf("ready without a word: %v", h.Err())
	}
	h.Drop() // before it was ready
	if !within(h.Ready(), 5*time.Second) || h.Err() == nil || !within(h.d.Ended(), 5*time.Second) {
		t.Error("a process that says nothing outlives the cutover")
	}
}
