package proto

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// The kernel says how long a round trip takes, and in one building nothing is held back:
// not a write that comes right after the start, when a link that is not known yet gets
// little.
func TestNothingIsHeldBackOnAConnectionInHere(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			io.Copy(io.Discard, c)
		}
	}()
	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c := NewConn(raw)
	c.ShareLine(GiveWay, 0)
	ask := c.dl.way.Load().rtt
	if _, err := c.Raw().Write(make([]byte, 16<<20)); err != nil {
		t.Fatal(err)
	}
	// Not by the time that it took: a machine with much else to do is slow without that.
	if s := c.LineShare(); s.Gives || s.Turn > time.Second || s.How != GiveWay {
		t.Fatalf("16 MiB: %+v", s)
	}
	if now, least, ok := ask(); !ok || now <= 0 || least >= lineFar || least > now {
		t.Fatalf("the kernel says %v, at least %v, %v", now, least, ok)
	}
	// How much it takes ahead is left to it here, and can be set where a copy gives way.
	ahead := func() (n int) {
		rc, err := raw.(*net.TCPConn).SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		rc.Control(func(fd uintptr) { n, _ = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpNotSentLowat) })
		return n
	}
	if n := ahead(); n != 0 {
		t.Fatalf("in here the kernel was told to take %d bytes ahead", n)
	}
	if setUnsent(raw.(*net.TCPConn), lineUnsent); ahead() != lineUnsent {
		t.Fatalf("the kernel takes %d bytes ahead, not %d", ahead(), lineUnsent)
	}
	c.Close()
	if _, _, ok := ask(); ok {
		t.Fatal("it says something of a closed connection")
	}
}

// The rule on real connections of this kernel. Between their two ends lies a network
// card that this program makes (TUN) and that holds the packets back as a line does
// that takes so much a second and has a queue in front of it. For that it needs a
// container of its own, which the card ends with:
//
//	scripts/go.sh test -c -o proto.test ./internal/proto/
//	docker run --rm --cap-add NET_ADMIN --device /dev/net/tun -e HCIMIG_LINE=1 -v "$PWD":/w -w /w alpine ./proto.test -test.v -test.run TestGiveWayOnARealLine
//
// Whoever connects to the second address of the card comes back to the first one: the
// card changes the two in every packet, which leaves the sums in it right.

const tunPort = 7000 // of the end that is written to

// tunCards: so many were made. Each has addresses of its own: what the connections over
// an earlier one still have to send is not to come here.
var tunCards int

// tunLine is the card, and the line in it, for each way the same.
type tunLine struct {
	f           *os.File
	here, there string
	rate        float64 // bytes a second
	trip        time.Duration
	queue       time.Duration
	lost        [2]int64
}

type tunPacket struct {
	at time.Time
	b  []byte
}

func openTunLine(mbit float64, trip, queue time.Duration) (*tunLine, error) {
	fd, err := syscall.Open("/dev/net/tun", syscall.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	tunCards++
	name, net := fmt.Sprintf("hcline%d", tunCards), fmt.Sprintf("198.18.%d.", tunCards)
	const setIff, tun, noInfo = 0x400454ca, 0x1, 0x1000
	var req [40]byte
	copy(req[:], name)
	binary.LittleEndian.PutUint16(req[16:], tun|noInfo)
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), setIff, uintptr(unsafe.Pointer(&req[0]))); e != 0 {
		return nil, e
	}
	for _, a := range [][]string{{"addr", "add", net + "1/24", "dev", name}, {"link", "set", name, "mtu", "1500", "qlen", "10000", "up"}} {
		if out, err := exec.Command("ip", a...).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("ip %v: %v %s", a, err, out)
		}
	}
	if err := syscall.SetNonblock(fd, true); err != nil { // else it stays open as long as somebody reads
		return nil, err
	}
	l := &tunLine{f: os.NewFile(uintptr(fd), "tun"), here: net + "1", there: net + "2", rate: mbit * 1e6 / 8, trip: trip, queue: queue}
	var way [2]chan tunPacket
	for i := range way {
		way[i] = make(chan tunPacket, 1<<16)
		go func(c chan tunPacket) {
			for p := range c {
				time.Sleep(time.Until(p.at))
				l.f.Write(p.b)
			}
		}(way[i])
	}
	go func() {
		defer close(way[0])
		defer close(way[1])
		var free [2]time.Time
		buf := make([]byte, 2048)
		for {
			n, err := l.f.Read(buf)
			if err != nil {
				return
			}
			p := append([]byte(nil), buf[:n]...)
			head := int(p[0]&15) * 4
			if p[0]>>4 != 4 || p[9] != syscall.IPPROTO_TCP || n < head+4 {
				continue
			}
			var from [4]byte
			copy(from[:], p[12:16])
			copy(p[12:16], p[16:20])
			copy(p[16:20], from[:])
			d := 0
			if binary.BigEndian.Uint16(p[head+2:]) != tunPort {
				d = 1
			}
			now := time.Now()
			if free[d].Before(now) {
				free[d] = now
			}
			if free[d].Sub(now) > l.queue {
				atomic.AddInt64(&l.lost[d], 1)
				continue
			}
			free[d] = free[d].Add(time.Duration(float64(n) / l.rate * float64(time.Second)))
			way[d] <- tunPacket{free[d].Add(l.trip / 2), p}
		}
	}()
	return l, nil
}

// lineFlow: what arrived of a connection over the line.
type lineFlow struct{ got int64 }

// realLine is the line with a listener behind it, and a till that asks over it.
type realLine struct {
	t     *testing.T
	l     *tunLine
	mu    sync.Mutex
	flows map[byte]*lineFlow
	asked []time.Duration
	talks bool // the other end of a copy answers now and then, as a new VM does
}

func (r *realLine) flow(k byte) *lineFlow {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.flows[k] == nil {
		r.flows[k] = &lineFlow{}
	}
	return r.flows[k]
}

// serve: the first byte says what the connection is. A question gets an answer, all
// else is counted.
func (r *realLine) serve(c net.Conn) {
	defer c.Close()
	b := make([]byte, 256<<10)
	if _, err := io.ReadFull(c, b[:1]); err != nil {
		return
	}
	k := b[0]
	for k == '<' { // a download
		if _, err := c.Write(b); err != nil {
			return
		}
	}
	for k == '?' {
		if _, err := io.ReadFull(c, b[:200]); err != nil {
			return
		}
		c.Write(b[:200])
	}
	f := r.flow(k)
	for {
		n, err := c.Read(b)
		atomic.AddInt64(&f.got, int64(n))
		if err != nil {
			return
		}
		if r.talks {
			c.Write(b[:40])
		}
	}
}

func (r *realLine) dial(k byte) net.Conn {
	c, err := net.Dial("tcp", net.JoinHostPort(r.l.there, strconv.Itoa(tunPort)))
	if err != nil {
		r.t.Fatal(err)
	}
	c.Write([]byte{k})
	go io.Copy(io.Discard, c)
	return c
}

// load is a download until stop is closed: it fills the line in the other direction.
func (r *realLine) load(stop chan struct{}) {
	c := r.dial('<')
	go func() { <-stop; c.Close() }()
}

// send writes until stop is closed.
func (r *realLine) send(k byte, how Manner, stop chan struct{}) *Conn {
	c, data := NewConn(r.dial(k)), make([]byte, 1<<20)
	c.ShareLine(how, 0)
	go func() {
		for c.WriteFrame(FrameData, data) == nil {
			select {
			case <-stop:
				c.Close()
			default:
			}
		}
	}()
	return c
}

// watch says what a copy had of the line for d, and how much longer than on the quiet
// line a question waited, usually and at the most.
func (r *realLine) watch(what string, d time.Duration, ks ...byte) (share float64, mid, most time.Duration) {
	var was []int64
	for _, k := range ks {
		was = append(was, atomic.LoadInt64(&r.flow(k).got))
	}
	r.mu.Lock()
	r.asked = r.asked[:0]
	r.mu.Unlock()
	time.Sleep(d)
	parts := ""
	for i, k := range ks {
		p := float64(atomic.LoadInt64(&r.flow(k).got)-was[i]) / d.Seconds() / r.l.rate
		share += p
		parts += fmt.Sprintf(" %.0f", p*100)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	sort.Slice(r.asked, func(i, j int) bool { return r.asked[i] < r.asked[j] })
	if n := len(r.asked); n > 0 {
		mid, most = r.asked[n/2], r.asked[n-1]
	}
	r.t.Logf("%-44s %3.0f %% of the line (%s), a question waits %3d ms more, at most %3d", what, share*100, parts, mid.Milliseconds(), most.Milliseconds())
	return share, mid, most
}

func newRealLine(t *testing.T, mbit float64, trip, queue time.Duration) *realLine {
	if os.Getenv("HCIMIG_LINE") == "" {
		t.Skip("set HCIMIG_LINE=1 in a container that may make a network card")
	}
	l, err := openTunLine(mbit, trip, queue)
	if err != nil {
		t.Fatal(err)
	}
	r := &realLine{t: t, l: l, flows: map[byte]*lineFlow{}}
	ln, err := net.Listen("tcp", net.JoinHostPort(l.here, strconv.Itoa(tunPort)))
	if err != nil {
		t.Fatal(err)
	}
	till := make(chan struct{})
	t.Cleanup(func() { close(till); ln.Close(); l.f.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go r.serve(c)
		}
	}()
	c, err := net.Dial("tcp", net.JoinHostPort(l.there, strconv.Itoa(tunPort)))
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte{'?'})
	go func() {
		defer c.Close()
		for b := make([]byte, 200); ; time.Sleep(200 * time.Millisecond) {
			select {
			case <-till:
				return
			default:
			}
			at := time.Now()
			c.Write(b)
			if _, err := io.ReadFull(c, b); err != nil {
				return
			}
			r.mu.Lock()
			r.asked = append(r.asked, time.Since(at)-trip)
			r.mu.Unlock()
		}
	}()
	return r
}

func TestGiveWayOnARealLine(t *testing.T) {
	r := newRealLine(t, 20, 15*time.Millisecond, 250*time.Millisecond)
	r.watch("nothing", 4*time.Second)
	for i, how := range []Manner{TakeAll, GiveWay, GiveHalf} {
		name, k := []string{"as TCP does", "gives way", "gives half"}[i], byte('a'+i)
		stop, others := make(chan struct{}), make(chan struct{})
		c := r.send(k, how, stop)
		r.watch(name+": begins", 5*time.Second, k)
		share, mid, _ := r.watch(name+": alone", 50*time.Second, k)
		if how == GiveWay && (share < 0.9 || mid > 50*time.Millisecond) {
			t.Errorf("alone it takes %.0f %% of the line, and a question waits %v", share*100, mid)
		}
		r.send('o', TakeAll, others)
		r.watch(name+": others come", 3*time.Second, k)
		if share, _, _ = r.watch(name+": others stay", 27*time.Second, k); how == GiveWay && share > 0.3 {
			t.Errorf("beside others it takes %.0f %%", share*100)
		}
		close(others)
		r.watch(name+": others gone", 5*time.Second, k)
		if share, mid, _ = r.watch(name+": alone again", 20*time.Second, k); how == GiveWay && (share < 0.9 || mid > 50*time.Millisecond) {
			t.Errorf("alone again it takes %.0f %% of the line, and a question waits %v", share*100, mid)
		}
		t.Logf("%-34s %+v", name, c.LineShare())
		close(stop)
		time.Sleep(3 * time.Second)
	}
}

// Other lines, and another end that answers all the time, so that its system waits with
// what it acknowledges.
func TestGiveWayOnOtherRealLines(t *testing.T) {
	for _, c := range []struct {
		mbit        float64
		trip, queue time.Duration
	}{
		{2, 30 * time.Millisecond, 500 * time.Millisecond}, {5, 25 * time.Millisecond, 300 * time.Millisecond}, {100, 8 * time.Millisecond, 100 * time.Millisecond},
		{300, 10 * time.Millisecond, 50 * time.Millisecond}, {50, 150 * time.Millisecond, 200 * time.Millisecond},
	} {
		for _, talks := range []bool{false, true} {
			t.Run(fmt.Sprintf("%.0f Mbit, %v, answers %v", c.mbit, c.trip, talks), func(t *testing.T) {
				linesKnown.at = nil
				r := newRealLine(t, c.mbit, c.trip, c.queue)
				r.talks = talks
				stop := make(chan struct{})
				k := r.send('a', GiveWay, stop)
				r.watch("first 3 s", 3*time.Second, 'a')
				r.watch("to 10 s", 7*time.Second, 'a')
				if share, mid, _ := r.watch("to 40 s", 30*time.Second, 'a'); share < 0.85 || mid > 80*time.Millisecond {
					t.Errorf("%.0f %% of the line, and a question waits %v", share*100, mid)
				}
				t.Logf("%+v", k.LineShare())
				close(stop)
				time.Sleep(2 * time.Second)
			})
		}
	}
}

// Four copies on one line, one after another.
func TestSeveralCopiesOnARealLine(t *testing.T) {
	for _, mbit := range []float64{20, 200} {
		t.Run(fmt.Sprintf("%.0f Mbit", mbit), func(t *testing.T) {
			r := newRealLine(t, mbit, 15*time.Millisecond, 150*time.Millisecond)
			stop := make(chan struct{})
			ks := []byte("abcd")
			for _, k := range ks {
				linesKnown.at = nil
				r.send(k, GiveWay, stop)
				r.watch("one more", 5*time.Second, ks...)
			}
			for i := 0; i < 5; i++ {
				share, mid, _ := r.watch(fmt.Sprintf("%d s later", 30*(i+1)), 30*time.Second, ks...)
				if i == 4 && (share < 0.9 || mid > 60*time.Millisecond) {
					t.Errorf("%.0f %% of the line, and a question waits %v", share*100, mid)
				}
			}
			close(stop)
			time.Sleep(2 * time.Second)
		})
	}
}

// Copies beside a transfer of others that lasts for minutes, and beside a download into the
// site, which fills the other direction.
func TestCopiesBesideOthersOnARealLine(t *testing.T) {
	for _, c := range []struct {
		mbit        float64
		trip, queue time.Duration
		copies      int
		down        bool
	}{
		{50, 20 * time.Millisecond, 100 * time.Millisecond, 1, false}, {50, 20 * time.Millisecond, 100 * time.Millisecond, 3, false},
		{20, 15 * time.Millisecond, 250 * time.Millisecond, 3, false}, {50, 20 * time.Millisecond, 100 * time.Millisecond, 3, true},
	} {
		t.Run(fmt.Sprintf("%.0f Mbit, %d copies, download %v", c.mbit, c.copies, c.down), func(t *testing.T) {
			r := newRealLine(t, c.mbit, c.trip, c.queue)
			stop, others := make(chan struct{}), make(chan struct{})
			ks := []byte("abc")[:c.copies]
			for _, k := range ks {
				linesKnown.at = nil
				r.send(k, GiveWay, stop)
				time.Sleep(3 * time.Second)
			}
			r.watch("alone", 60*time.Second, ks...)
			if c.down {
				r.load(others)
			} else {
				r.send('o', TakeAll, others)
			}
			r.watch("others come", 20*time.Second, ks...)
			sum := 0.0
			for i := 0; i < 8; i++ {
				share, _, _ := r.watch(fmt.Sprintf("%d s later", 20+30*(i+1)), 30*time.Second, ks...)
				if i >= 4 {
					sum += share / 4
				}
			}
			if c.down && sum < 0.8 || !c.down && sum > 0.25 {
				t.Errorf("%.0f %% of the line", sum*100)
			}
			close(others)
			r.watch("others gone", 10*time.Second, ks...)
			if share, _, _ := r.watch("after that", 50*time.Second, ks...); share < 0.9 {
				t.Errorf("%.0f %% of the line when they are gone", share*100)
			}
			close(stop)
			time.Sleep(2 * time.Second)
		})
	}
}
