package iscsi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/iscsi/iscsitest"
)

const (
	testInitiator = "iqn.2010-06.com.example:initiator-1"
	testTarget    = "iqn.2010-06.com.example:volumegroup-6b1d0c2e-test"
)

// safeLog logs through t until the test ends; goroutines of the package may
// still log after that, which testing does not allow.
func safeLog(t *testing.T) func(string, ...interface{}) {
	var mu sync.Mutex
	done := false
	t.Cleanup(func() { mu.Lock(); done = true; mu.Unlock() })
	return func(format string, args ...interface{}) {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			t.Logf(format, args...)
		}
	}
}

func randData(size int, seed int64) []byte {
	b := make([]byte, size)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

// start runs a fake target with one LUN 0 of the given size (512-byte
// blocks) and returns it with the LUN's data.
func start(t *testing.T, size int, seed int64, cfg iscsitest.Config) (*iscsitest.Target, []byte) {
	t.Helper()
	data := randData(size, seed)
	if cfg.TargetName == "" {
		cfg.TargetName = testTarget
	}
	if cfg.LUNs == nil {
		cfg.LUNs = map[uint64][]byte{0: data}
	}
	return iscsitest.Start(t, cfg), data
}

func init() { reloginStep = 5 * time.Millisecond }

func baseConfig(t *testing.T, f *iscsitest.Target) Config {
	return Config{
		Portal:        f.Addr(),
		InitiatorName: testInitiator,
		Target:        f.Name(),
		Timeout:       5 * time.Second,
		Logf:          safeLog(t),
	}
}

// remap returns a Dial function that sends made-up addresses to the fake
// targets, the way a tunnel would.
func remap(m map[string]string) func(context.Context, string) (net.Conn, error) {
	return func(ctx context.Context, addr string) (net.Conn, error) {
		to, ok := m[addr]
		if !ok {
			return nil, fmt.Errorf("test dialer: unexpected address %s", addr)
		}
		var d net.Dialer
		return d.DialContext(ctx, "tcp", to)
	}
}

func mustDial(t *testing.T, cfg Config) *Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := Dial(ctx, cfg)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func mustOpen(t *testing.T, s *Session, lun uint64) *Disk {
	t.Helper()
	d, err := s.Open(context.Background(), lun)
	if err != nil {
		t.Fatalf("Open LUN %d: %v", lun, err)
	}
	return d
}

func checkRead(t *testing.T, d *Disk, data []byte, off int64, n int) {
	t.Helper()
	p := make([]byte, n)
	got, err := d.ReadAt(p, off)
	want := n
	if off+int64(n) > int64(len(data)) {
		want = len(data) - int(off)
	}
	if got != want {
		t.Fatalf("ReadAt(%d bytes at %d) = %d, %v; want %d bytes", n, off, got, err, want)
	}
	if want < n && err != io.EOF {
		t.Fatalf("ReadAt(%d bytes at %d) past the end: err %v, want io.EOF", n, off, err)
	}
	if want == n && err != nil {
		t.Fatalf("ReadAt(%d bytes at %d): %v", n, off, err)
	}
	if !bytes.Equal(p[:got], data[off:off+int64(got)]) {
		t.Fatalf("ReadAt(%d bytes at %d) returned wrong data", n, off)
	}
}

func TestDiscoverWithContinuation(t *testing.T) {
	targets := []iscsitest.TargetInfo{
		{Name: "iqn.2010-06.com.example:volumegroup-aaaa", Addresses: []string{"192.0.2.10:3260,1", "[2001:db8::10]:3260,1"}},
		{Name: "iqn.2010-06.com.example:volumegroup-bbbb", Addresses: []string{"192.0.2.11:3205,1"}},
		{Name: "iqn.2010-06.com.example:volumegroup-cccc"},
	}
	f, _ := start(t, 4096, 0, iscsitest.Config{
		TextChunk:      37, // many Text Response PDUs, keys split across them
		LoginTextChunk: 11,
		Targets:        targets,
	})
	ts, err := Discover(context.Background(), baseConfig(t, f))
	if err != nil {
		t.Fatal(err)
	}
	var want []Target
	for _, x := range targets {
		want = append(want, Target{Name: x.Name, Addresses: x.Addresses})
	}
	if !reflect.DeepEqual(ts, want) {
		t.Fatalf("Discover = %+v\nwant %+v", ts, want)
	}
	if n := f.Discoveries(); n != 1 {
		t.Fatalf("%d discovery requests, want 1", n)
	}
	if n := f.Logouts(); n != 1 {
		t.Fatalf("discovery logged out %d times, want 1", n)
	}
	if names := f.InitiatorNames(); !reflect.DeepEqual(names, []string{testInitiator}) {
		t.Fatalf("InitiatorNames = %v", names)
	}
}

func TestDialRedirectHintAndRead(t *testing.T) {
	data0, data1 := randData(1<<20, 1), randData(3<<20+4096, 2)
	f := iscsitest.Start(t, iscsitest.Config{
		TargetName:      testTarget,
		LUNs:            map[uint64][]byte{0: data0, 1: data1},
		BlockSizes:      map[uint64]int{1: 4096},
		Redirect:        true,
		RedirectAddress: "192.0.2.21:3205,1",
		Targets: []iscsitest.TargetInfo{
			{Name: "iqn.2010-06.com.example:volumegroup-other", Addresses: []string{"192.0.2.20:3260,1"}},
			{Name: testTarget, Addresses: []string{"192.0.2.20:3260,1"}},
		},
	})
	cfg := baseConfig(t, f)
	cfg.Portal = "192.0.2.20" // no port: 3260 is the default
	cfg.Target = ""
	cfg.TargetHint = "volumegroup-6b1d0c2e"
	cfg.Dial = remap(map[string]string{"192.0.2.20:3260": f.Addr(), "192.0.2.21:3205": f.TargetAddr()})
	s := mustDial(t, cfg)
	if s.TargetName() != testTarget {
		t.Fatalf("TargetName = %q", s.TargetName())
	}
	if s.Address() != "192.0.2.21:3205" {
		t.Fatalf("Address = %q, want the redirect address", s.Address())
	}
	if f.Redirects() != 1 || f.Logins() != 1 {
		t.Fatalf("%d redirects and %d logins, want 1 and 1", f.Redirects(), f.Logins())
	}
	luns, err := s.LUNs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(luns, []uint64{0, 1}) {
		t.Fatalf("LUNs = %v", luns)
	}
	d0, d1 := mustOpen(t, s, 0), mustOpen(t, s, 1)
	if d0.Size() != int64(len(data0)) || d0.BlockSize() != 512 {
		t.Fatalf("LUN 0: size %d block %d", d0.Size(), d0.BlockSize())
	}
	if d1.Size() != int64(len(data1)) || d1.BlockSize() != 4096 {
		t.Fatalf("LUN 1: size %d block %d", d1.Size(), d1.BlockSize())
	}
	checkRead(t, d0, data0, 0, 512)
	checkRead(t, d0, data0, 1, 1)
	checkRead(t, d0, data0, 511, 2)
	checkRead(t, d1, data1, 4095, 4098)
	checkRead(t, d1, data1, 12345, 1<<20+777)
	if _, err := s.Open(context.Background(), 7); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("Open of a missing LUN: %v", err)
	}
}

func TestPermanentRedirect(t *testing.T) {
	f, data := start(t, 64<<10, 3, iscsitest.Config{
		Redirect:          true,
		RedirectAddress:   "[2001:db8::21]", // no port, no tag
		RedirectPermanent: true,
	})
	cfg := baseConfig(t, f)
	cfg.Portal = "192.0.2.20:3260"
	cfg.Dial = remap(map[string]string{"192.0.2.20:3260": f.Addr(), "[2001:db8::21]:3260": f.TargetAddr()})
	s := mustDial(t, cfg)
	checkRead(t, mustOpen(t, s, 0), data, 100, 5000)
}

func TestDefaultRedirect(t *testing.T) {
	f, data := start(t, 64<<10, 3, iscsitest.Config{TargetName: iscsitest.DefaultTargetName, Redirect: true})
	cfg := baseConfig(t, f)
	s := mustDial(t, cfg)
	if s.Address() != f.TargetAddr() || s.TargetName() != iscsitest.DefaultTargetName {
		t.Fatalf("Address %s, target %s", s.Address(), s.TargetName())
	}
	checkRead(t, mustOpen(t, s, 0), data, 0, 4096)
}

func TestRedirectLoopStops(t *testing.T) {
	f, _ := start(t, 4096, 0, iscsitest.Config{Redirect: true, RedirectAddress: "192.0.2.30:3260,1"})
	cfg := baseConfig(t, f)
	cfg.Portal = "192.0.2.30:3260"
	cfg.Dial = remap(map[string]string{"192.0.2.30:3260": f.Addr()}) // the redirect leads back to the portal
	_, err := Dial(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "redirect loop") {
		t.Fatalf("Dial = %v, want a redirect loop error", err)
	}
	if n := f.Redirects(); n != maxRedirects+1 {
		t.Fatalf("%d login attempts, want %d", n, maxRedirects+1)
	}
}

func TestCHAPRequired(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("answerReject=%v", reject), func(t *testing.T) {
			f, _ := start(t, 4096, 0, iscsitest.Config{RequireCHAP: true, CHAPAnswerReject: reject})
			_, err := Dial(context.Background(), baseConfig(t, f))
			if !errors.Is(err, ErrCHAPRequired) {
				t.Fatalf("Dial = %v, want ErrCHAPRequired", err)
			}
			if !strings.Contains(err.Error(), "CHAP") {
				t.Fatalf("the error does not mention CHAP: %v", err)
			}
		})
	}
}

func TestUnknownTarget(t *testing.T) {
	f, _ := start(t, 4096, 0, iscsitest.Config{})
	cfg := baseConfig(t, f)
	cfg.Target = "iqn.2010-06.com.example:volumegroup-missing"
	_, err := Dial(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("Dial = %v", err)
	}
}

func TestHintMustPickOne(t *testing.T) {
	f, _ := start(t, 4096, 0, iscsitest.Config{Targets: []iscsitest.TargetInfo{
		{Name: "iqn.2010-06.com.example:vg-a-tgt0"}, {Name: "iqn.2010-06.com.example:vg-a-tgt1"},
	}})
	cfg := baseConfig(t, f)
	cfg.Target, cfg.TargetHint = "", "vg-a"
	if _, err := Dial(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "2 targets") {
		t.Fatalf("Dial with an ambiguous hint = %v", err)
	}
	cfg.TargetHint = "vg-b"
	if _, err := Dial(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "no target") {
		t.Fatalf("Dial with a hint that matches nothing = %v", err)
	}
}

func TestLoginContinuationAndVendorKey(t *testing.T) {
	f, data := start(t, 1<<20, 4, iscsitest.Config{LoginTextChunk: 16, ProposeVendorKey: true})
	s := mustDial(t, baseConfig(t, f))
	checkRead(t, mustOpen(t, s, 0), data, 777, 70000)
	if v := f.VendorKeyAnswer(); v != "NotUnderstood" {
		t.Fatalf("the initiator answered the unknown key with %q, want NotUnderstood", v)
	}
}

func TestReadCapacity10Fallback(t *testing.T) {
	f, data := start(t, 2<<20, 5, iscsitest.Config{NoReadCapacity16: true})
	s := mustDial(t, baseConfig(t, f))
	d := mustOpen(t, s, 0)
	if d.Size() != int64(len(data)) {
		t.Fatalf("size %d, want %d", d.Size(), len(data))
	}
	if n := f.ReadCapacity10s(); n != 1 {
		t.Fatalf("READ CAPACITY(10) used %d times, want 1", n)
	}
	checkRead(t, d, data, int64(len(data))-1000, 1000)
}

func TestDataInSplitAndStatusPlacement(t *testing.T) {
	for _, inData := range []bool{false, true} {
		for _, size := range []int{1022, 4096, 8192} {
			t.Run(fmt.Sprintf("statusInDataIn=%v/pdu=%d", inData, size), func(t *testing.T) {
				f, data := start(t, 4<<20, 6, iscsitest.Config{
					StatusInDataIn:           inData,
					MaxRecvDataSegmentLength: size, // 1022 is not a multiple of 4: padding
				})
				s := mustDial(t, baseConfig(t, f))
				d := mustOpen(t, s, 0)
				checkRead(t, d, data, 3, 65536)
				checkRead(t, d, data, 1<<20, 1<<20)
				checkRead(t, d, data, int64(len(data))-513, 513)
				if _, err := s.LUNs(context.Background()); err != nil {
					t.Fatal(err) // REPORT LUNS has an underflow residual
				}
			})
		}
	}
}

func TestUnitAttentionIsRetried(t *testing.T) {
	f, data := start(t, 1<<20, 7, iscsitest.Config{UnitAttentions: 2})
	s := mustDial(t, baseConfig(t, f))
	checkRead(t, mustOpen(t, s, 0), data, 4096, 8192)
	if f.UnitAttentionsLeft() != 0 {
		t.Fatalf("UNIT ATTENTION was not consumed")
	}
}

func TestMediumErrorIsReported(t *testing.T) {
	f, data := start(t, 1<<20, 8, iscsitest.Config{BadBlocks: map[uint64]int64{0: 100}})
	s := mustDial(t, baseConfig(t, f))
	d := mustOpen(t, s, 0)
	checkRead(t, d, data, 0, 100*512)
	_, err := d.ReadAt(make([]byte, 1024), 99*512)
	var se *SenseError
	if !errors.As(err, &se) || se.Key != senseMediumError || se.ASC != 0x11 || se.ASCQ != 0 {
		t.Fatalf("ReadAt over a bad block = %v, want MEDIUM ERROR 0x11/0x00", err)
	}
	if !strings.Contains(err.Error(), "MEDIUM ERROR") || !strings.Contains(err.Error(), "unrecovered read error") {
		t.Fatalf("the error does not explain itself: %v", err)
	}
	checkRead(t, d, data, 101*512, 512) // the session still works
}

func TestTargetPingsAreAnswered(t *testing.T) {
	f, data := start(t, 1<<20, 9, iscsitest.Config{NOPInterval: 20 * time.Millisecond})
	cfg := baseConfig(t, f)
	cfg.KeepAlive = -1
	s := mustDial(t, cfg)
	d := mustOpen(t, s, 0)
	deadline := time.Now().Add(5 * time.Second)
	for f.NOPReplies() < 5 && time.Now().Before(deadline) {
		checkRead(t, d, data, 512, 4096)
		time.Sleep(10 * time.Millisecond)
	}
	if n := f.NOPReplies(); n < 5 {
		t.Fatalf("%d pings answered, want at least 5", n)
	}
}

func TestKeepAlivePings(t *testing.T) {
	f, data := start(t, 1<<20, 10, iscsitest.Config{})
	cfg := baseConfig(t, f)
	cfg.KeepAlive = 30 * time.Millisecond
	s := mustDial(t, cfg)
	d := mustOpen(t, s, 0)
	deadline := time.Now().Add(5 * time.Second)
	for f.NOPOuts() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := f.NOPOuts(); n < 3 {
		t.Fatalf("%d keep-alive pings, want at least 3", n)
	}
	checkRead(t, d, data, 0, 4096)
}

// readMany reads random ranges from many goroutines and compares every byte.
func readMany(t *testing.T, d *Disk, data []byte, goroutines, reads, maxLen int, seed int64) {
	t.Helper()
	var wg sync.WaitGroup
	errc := make(chan error, goroutines)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(seed + int64(g)))
			for i := 0; i < reads; i++ {
				off := r.Int63n(int64(len(data)))
				n := 1 + r.Intn(maxLen)
				if r.Intn(10) == 0 {
					off = int64(len(data)) - int64(r.Intn(4096)) // across the end
					if off < 0 {
						off = 0
					}
				}
				p := make([]byte, n)
				got, err := d.ReadAt(p, off)
				want := n
				if rest := int64(len(data)) - off; int64(n) > rest {
					want = int(rest)
				}
				if got != want || (want < n && err != io.EOF) || (want == n && err != nil) {
					errc <- fmt.Errorf("ReadAt(%d at %d) = %d, %v; want %d", n, off, got, err, want)
					return
				}
				if !bytes.Equal(p[:got], data[off:off+int64(got)]) {
					errc <- fmt.Errorf("ReadAt(%d at %d) returned wrong data", n, off)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errc)
	for err := range errc {
		t.Fatal(err)
	}
}

func TestConcurrentRandomReads(t *testing.T) {
	data0, data1 := randData(8<<20, 11), randData(8<<20, 12)
	f := iscsitest.Start(t, iscsitest.Config{
		TargetName:               testTarget,
		LUNs:                     map[uint64][]byte{0: data0, 1: data1},
		BlockSizes:               map[uint64]int{1: 4096},
		CommandWindow:            4,
		MaxRecvDataSegmentLength: 3000,
		MaxBurstLength:           64 << 10,
		ReadDelay:                2 * time.Millisecond,
	})
	cfg := baseConfig(t, f)
	cfg.QueueDepth = 8
	s := mustDial(t, cfg)
	d0, d1 := mustOpen(t, s, 0), mustOpen(t, s, 1)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); readMany(t, d0, data0, 12, 60, 300<<10, 100) }()
	go func() { defer wg.Done(); readMany(t, d1, data1, 12, 60, 300<<10, 200) }()
	wg.Wait()
	if n := f.MaxReadBytes(); n > 64<<10 {
		t.Fatalf("largest READ was %d bytes, more than MaxBurstLength", n)
	}
	if n := f.MaxInFlight(); n > 4 {
		t.Fatalf("%d commands in flight, more than the window of 4", n)
	} else if n < 2 {
		t.Fatalf("only %d command in flight at a time: no pipelining", n)
	}
}

func TestMaxBurstSplitting(t *testing.T) {
	f, data := start(t, 4<<20, 13, iscsitest.Config{MaxBurstLength: 16 << 10})
	s := mustDial(t, baseConfig(t, f))
	d := mustOpen(t, s, 0)
	before := f.Reads()
	checkRead(t, d, data, 7, 1<<20+333)
	if n := f.MaxReadBytes(); n != 16<<10 {
		t.Fatalf("largest READ was %d bytes, want %d", n, 16<<10)
	}
	if n := f.Reads() - before; n < 65 {
		t.Fatalf("%d READ commands for 1 MiB at 16 KiB each, want at least 65", n)
	}
}

func TestReadAtEdges(t *testing.T) {
	f, data := start(t, 1<<20, 14, iscsitest.Config{})
	s := mustDial(t, baseConfig(t, f))
	d := mustOpen(t, s, 0)
	size := int64(len(data))

	if n, err := d.ReadAt(make([]byte, 10), size); n != 0 || err != io.EOF {
		t.Fatalf("ReadAt at the end = %d, %v", n, err)
	}
	if n, err := d.ReadAt(make([]byte, 10), size+5000); n != 0 || err != io.EOF {
		t.Fatalf("ReadAt past the end = %d, %v", n, err)
	}
	if _, err := d.ReadAt(make([]byte, 10), -1); err == nil {
		t.Fatal("ReadAt at a negative offset worked")
	}
	if n, err := d.ReadAt(nil, 100); n != 0 || err != nil {
		t.Fatalf("empty ReadAt = %d, %v", n, err)
	}
	checkRead(t, d, data, size-100, 4096)    // crosses the end
	checkRead(t, d, data, size-4096, 4096)   // ends exactly at the end
	checkRead(t, d, data, size-1, 1)         // the last byte
	checkRead(t, d, data, 0, int(size))      // all of it
	checkRead(t, d, data, 1, int(size)+1000) // all but one byte, then EOF
	var _ io.ReaderAt = d
}

func TestReconnectAfterDropMidRead(t *testing.T) {
	f, data := start(t, 4<<20, 15, iscsitest.Config{
		DropAtRead:               20,
		MaxRecvDataSegmentLength: 1024,
		ReadDelay:                time.Millisecond,
	})
	s := mustDial(t, baseConfig(t, f))
	d := mustOpen(t, s, 0)
	readMany(t, d, data, 8, 30, 64<<10, 300)
	if n := f.Logins(); n != 2 {
		t.Fatalf("%d logins, want 2: one at the start and one after the drop", n)
	}
}

func TestDropConnectionsWhileIdle(t *testing.T) {
	f, data := start(t, 1<<20, 22, iscsitest.Config{})
	cfg := baseConfig(t, f)
	cfg.KeepAlive = -1
	s := mustDial(t, cfg)
	d := mustOpen(t, s, 0)
	f.DropConnections()
	checkRead(t, d, data, 1000, 70000) // finds the connection gone, logs in again
	if n := f.Logins(); n != 2 {
		t.Fatalf("%d logins, want 2", n)
	}
}

func TestReconnectAfterSilentTarget(t *testing.T) {
	f, data := start(t, 2<<20, 16, iscsitest.Config{SilentAtRead: 5})
	cfg := baseConfig(t, f)
	cfg.Timeout = 300 * time.Millisecond
	cfg.KeepAlive = -1
	s := mustDial(t, cfg)
	d := mustOpen(t, s, 0)
	readMany(t, d, data, 4, 10, 32<<10, 400)
	if n := f.Logins(); n != 2 {
		t.Fatalf("%d logins, want 2", n)
	}
}

func TestKeepAliveFindsDeadConnection(t *testing.T) {
	f, data := start(t, 1<<20, 17, iscsitest.Config{})
	cfg := baseConfig(t, f)
	cfg.Timeout = 200 * time.Millisecond
	cfg.KeepAlive = 50 * time.Millisecond
	s := mustDial(t, cfg)
	d := mustOpen(t, s, 0)
	s.mu.Lock()
	c := s.c
	s.mu.Unlock()
	// The target stops answering while no command runs: only the
	// keep-alive ping can notice.
	f.Silence()
	deadline := time.Now().Add(5 * time.Second)
	for c.failed() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := c.failed(); err == nil || !strings.Contains(err.Error(), "NOP-Out ping") {
		t.Fatalf("the dead connection was not noticed: %v", err)
	}
	checkRead(t, d, data, 0, 4096) // runs on a new login
	if n := f.Logins(); n != 2 {
		t.Fatalf("%d logins, want 2", n)
	}
}

func TestAsyncLogoutRequest(t *testing.T) {
	f, data := start(t, 2<<20, 18, iscsitest.Config{AsyncLogoutAtRead: 10, ReadDelay: time.Millisecond})
	s := mustDial(t, baseConfig(t, f))
	d := mustOpen(t, s, 0)
	readMany(t, d, data, 6, 30, 32<<10, 500)
	if n := f.Logouts(); n != 1 {
		t.Fatalf("%d logouts, want 1 (asked for by the target)", n)
	}
	if n := f.Logins(); n != 2 {
		t.Fatalf("%d logins, want 2", n)
	}
}

// A controller restarts: its sessions are cut and for a while no login is
// possible. The read that stands in it goes on when the target is back.
func TestControllerAwayThenBack(t *testing.T) {
	f, data := start(t, 4<<20, 77, iscsitest.Config{})
	cfg := baseConfig(t, f)
	var away, dials int32
	cfg.Dial = func(ctx context.Context, addr string) (net.Conn, error) {
		if atomic.LoadInt32(&away) > 0 {
			atomic.AddInt32(&dials, 1)
			atomic.AddInt32(&away, -1)
			return nil, errors.New("connect: connection refused")
		}
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}
	s := mustDial(t, cfg)
	d := mustOpen(t, s, 0)
	checkRead(t, d, data, 0, 1<<20)
	atomic.StoreInt32(&away, 5)
	f.DropConnections()
	checkRead(t, d, data, 1<<20, 1<<20)
	if n := atomic.LoadInt32(&dials); n != 5 {
		t.Fatalf("%d logins refused, want 5", n)
	}
}

// A session that is closed while it tries to log in again ends at once.
func TestCloseEndsLoginAgain(t *testing.T) {
	f, _ := start(t, 1<<20, 78, iscsitest.Config{LoginsAllowed: 1})
	cfg := baseConfig(t, f)
	cfg.Relogin = time.Hour
	s := mustDial(t, cfg)
	d := mustOpen(t, s, 0)
	f.DropConnections()
	got := make(chan error, 1)
	go func() {
		_, err := d.ReadAt(make([]byte, 512), 0)
		got <- err
	}()
	time.Sleep(30 * time.Millisecond)
	s.Close()
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("a read on a closed session worked")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the read still waits after Close")
	}
}

func TestReconnectFailureIsClear(t *testing.T) {
	f, data := start(t, 1<<20, 19, iscsitest.Config{DropAtRead: 2, LoginsAllowed: 1})
	cfg := baseConfig(t, f)
	cfg.Relogin = 50 * time.Millisecond
	s := mustDial(t, cfg)
	d := mustOpen(t, s, 0)
	checkRead(t, d, data, 0, 512)
	_, err := d.ReadAt(make([]byte, 512), 512)
	var lost *LostError
	if !errors.As(err, &lost) {
		t.Fatalf("not a LostError: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "logging in again failed") || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("ReadAt after a drop with no new login possible = %v", err)
	}
	start := time.Now()
	_, err2 := d.ReadAt(make([]byte, 512), 0)
	if err2 == nil || err2.Error() != err.Error() || time.Since(start) > time.Second {
		t.Fatalf("the next ReadAt = %v; want the same error at once", err2)
	}
}

func TestContextCancelAbandonsCommand(t *testing.T) {
	f, data := start(t, 1<<20, 20, iscsitest.Config{FixedReadDelay: 300 * time.Millisecond})
	s := mustDial(t, baseConfig(t, f))
	d := mustOpen(t, s, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	p := make([]byte, 4096)
	begin := time.Now()
	if _, err := d.ReadAtContext(ctx, p, 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ReadAtContext = %v, want the context's error", err)
	}
	if time.Since(begin) > 200*time.Millisecond {
		t.Fatal("the cancelled read did not return promptly")
	}
	for i := range p {
		p[i] = 0xee // the late answer must not land here
	}
	checkRead(t, d, data, 8192, 4096)
	time.Sleep(400 * time.Millisecond)
	for _, b := range p {
		if b != 0xee {
			t.Fatal("the answer to the abandoned READ was written into the caller's buffer")
		}
	}
	if n := f.Logins(); n != 1 {
		t.Fatalf("%d logins: cancelling a read must not end the connection", n)
	}
}

func TestCloseLogsOut(t *testing.T) {
	f, _ := start(t, 1<<20, 21, iscsitest.Config{})
	s := mustDial(t, baseConfig(t, f))
	d := mustOpen(t, s, 0)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if n := f.Logouts(); n != 1 {
		t.Fatalf("%d logouts, want 1", n)
	}
	if _, err := d.ReadAt(make([]byte, 512), 0); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("ReadAt after Close = %v", err)
	}
}

func TestOnlyReadCommandsLeave(t *testing.T) {
	ok := [][]byte{cdbTestUnitReady(), cdbReadCap10(), cdbReadCap16(32), cdbReportLUNs(4096), cdbRead16(0, 1)}
	for _, cdb := range ok {
		if err := checkCDB(cdb); err != nil {
			t.Errorf("%s refused: %v", opName(cdb), err)
		}
	}
	writes := map[string][]byte{
		"WRITE(6)":           {0x0a, 0, 0, 0, 1, 0},
		"WRITE(10)":          {0x2a, 0, 0, 0, 0, 0, 0, 0, 1, 0},
		"WRITE(12)":          {0xaa, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0},
		"WRITE(16)":          {0x8a, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0},
		"WRITE AND VERIFY":   {0x2e, 0, 0, 0, 0, 0, 0, 0, 1, 0},
		"WRITE SAME(10)":     {0x41, 0, 0, 0, 0, 0, 0, 0, 1, 0},
		"WRITE SAME(16)":     {0x93, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0},
		"UNMAP":              {0x42, 0, 0, 0, 0, 0, 0, 0, 24, 0},
		"SYNCHRONIZE CACHE":  {0x35, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		"FORMAT UNIT":        {0x04, 0, 0, 0, 0, 0},
		"PERSISTENT RESERVE": {0x5f, 0, 0, 0, 0, 0, 0, 0, 24, 0},
		"RESERVE(6)":         {0x16, 0, 0, 0, 0, 0},
		"MODE SELECT(10)":    {0x55, 0, 0, 0, 0, 0, 0, 0, 24, 0},
		"COMPARE AND WRITE":  {0x89, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0},
		"SERVICE IN other":   {0x9e, 0x12, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 32, 0, 0},
		"XCOPY":              {0x83, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
	}
	for name, cdb := range writes {
		if err := checkCDB(cdb); err == nil {
			t.Errorf("%s was allowed", name)
		}
	}
	// The connection refuses them before anything is sent.
	c := &conn{}
	if _, err := c.scsi(context.Background(), 0, writes["WRITE(10)"], nil); err == nil || !strings.Contains(err.Error(), "only reads") {
		t.Fatalf("conn.scsi(WRITE(10)) = %v", err)
	}
}

func TestTextCodec(t *testing.T) {
	in := []kv{{"TargetName", "iqn.2010-06.com.example:a"}, {"TargetAddress", "192.0.2.1:3260,1"}, {"Empty", ""}}
	out, err := decodeText(append(encodeText(in), 0, 0, 0))
	if err != nil || !reflect.DeepEqual(out, in) {
		t.Fatalf("round trip: %v %v", out, err)
	}
	if _, err := decodeText([]byte("novalue\x00")); err == nil {
		t.Fatal("malformed text accepted")
	}
}

func TestAddresses(t *testing.T) {
	cases := map[string]string{
		"192.0.2.5":                "192.0.2.5:3260",
		"192.0.2.5:3205":           "192.0.2.5:3205",
		"192.0.2.5:3205,1":         "192.0.2.5:3205",
		"192.0.2.5,1":              "192.0.2.5:3260",
		"[2001:db8::5]:3260,2":     "[2001:db8::5]:3260",
		"[2001:db8::5]":            "[2001:db8::5]:3260",
		"2001:db8::5":              "[2001:db8::5]:3260",
		"portal.example.com":       "portal.example.com:3260",
		"portal.example.com:3261,": "portal.example.com:3261",
	}
	for in, want := range cases {
		got, err := parseTargetAddress(in)
		if err != nil || got != want {
			t.Errorf("parseTargetAddress(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := parseTargetAddress(",1"); err == nil {
		t.Error("an empty address was accepted")
	}
}

func TestLUNCodec(t *testing.T) {
	for _, n := range []uint64{0, 1, 255, 256, 1000, 16383} {
		var b [8]byte
		encodeLUN(b[:], n)
		if got := decodeLUN(b[:]); got != n {
			t.Errorf("LUN %d came back as %d", n, got)
		}
	}
	raw := []byte{0x81, 0x02, 0, 0, 0, 0, 0, 0} // logical unit addressing: kept raw
	v := decodeLUN(raw)
	var b [8]byte
	encodeLUN(b[:], v)
	if !bytes.Equal(b[:], raw) {
		t.Errorf("raw LUN % x came back as % x", raw, b)
	}
}

func TestSenseParsing(t *testing.T) {
	fixed := make([]byte, 18)
	fixed[0], fixed[2], fixed[12], fixed[13] = 0x70, 0x03, 0x11, 0x00
	if e := parseSense("READ(16)", 2, fixed); !e.HasSense || e.Key != 3 || e.ASC != 0x11 {
		t.Errorf("fixed: %+v", e)
	}
	if e := parseSense("READ(16)", 2, []byte{0x72, 0x06, 0x29, 0x01}); !e.HasSense || e.Key != 6 || e.ASC != 0x29 || e.ASCQ != 1 {
		t.Errorf("descriptor: %+v", e)
	}
	if e := parseSense("READ(16)", 2, nil); e.HasSense || !strings.Contains(e.Error(), "no sense data") {
		t.Errorf("empty: %+v %v", e, e)
	}
}

func TestSerialNumbers(t *testing.T) {
	if !snLess(0xfffffffe, 1) || snLess(1, 0xfffffffe) || snLess(5, 5) || !snLess(4, 5) {
		t.Fatal("serial number comparison is wrong around the wrap")
	}
}

func TestConfigChecks(t *testing.T) {
	if _, err := Dial(context.Background(), Config{InitiatorName: testInitiator}); err == nil {
		t.Error("no portal accepted")
	}
	if _, err := Dial(context.Background(), Config{Portal: "192.0.2.1"}); err == nil {
		t.Error("no initiator name accepted")
	}
	cfg := Config{Portal: "192.0.2.1", InitiatorName: testInitiator, Target: testTarget, Timeout: 200 * time.Millisecond,
		Dial: func(context.Context, string) (net.Conn, error) { return nil, errors.New("unreachable") }}
	if _, err := Dial(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "could not connect to 192.0.2.1:3260") {
		t.Errorf("Dial to an unreachable portal = %v", err)
	}
}
