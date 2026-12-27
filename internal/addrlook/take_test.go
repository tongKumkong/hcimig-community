package addrlook

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseRange(t *testing.T) {
	for in, want := range map[string]string{
		"198.51.100.200-198.51.100.220/24":            "198.51.100.200-198.51.100.220/24 21",
		" 198.51.100.200 - 198.51.100.220 / 24 ":      "198.51.100.200-198.51.100.220/24 21",
		"198.51.100.200-220/24":                       "198.51.100.200-198.51.100.220/24 21",
		"198.51.100.200\u2013198.51.100.220/24":       "198.51.100.200-198.51.100.220/24 21", // as a word processor writes it
		"198.51.100.200/24":                           "198.51.100.200-198.51.100.200/24 1",
		"10.1.0.250-10.1.1.9/16":                      "10.1.0.250-10.1.1.9/16 16",
		"198.51.100.200-198.51.100.220/255.255.255.0": "198.51.100.200-198.51.100.220/24 21",
	} {
		r, err := ParseRange(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		f := strings.Fields(want)
		if r.String() != f[0] || strconv.Itoa(r.Len()) != f[1] {
			t.Errorf("%q: %s with %d addresses, want %s", in, r, r.Len(), want)
		}
		if again, err := ParseRange(r.String()); err != nil || again.String() != r.String() {
			t.Errorf("%q: what it writes is not read back: %v %v", in, again, err)
		}
	}
	for in, want := range map[string]string{
		"":                                 "such as",
		"198.51.100.200-198.51.100.220":    "such as", // without the length
		"198.51.100.220-198.51.100.200/24": "such as", // the wrong way round
		"198.51.100.200-198.51.100.300/24": "such as",
		"198.51.100.200-300/24":            "such as",
		"198.51.100.200-198.51.100.220/33": "such as",
		"198.51.100.200-198.51.100.220/0":  "such as",
		"2001:db8::1-2001:db8::9/64":       "such as",
		"127.0.0.1-127.0.0.9/8":            "such as",
		"198.51.100.200-198.51.101.20/24":  "198.51.101.20 is not in the network of 198.51.100.200/24",
	} {
		if r, err := ParseRange(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v %v, want an error with %q", in, r, err, want)
		}
	}
}

// lan is a network with machines on it; hears is what a machine that asks hears of others
// that ask for the same address at that moment.
type lan struct {
	fakeProber
	held  map[string]string
	hears map[string]string
	asked []string
	times int // questions
	most  int // addresses in one of them
	err   error
}

func (l *lan) Listen(c Card, ips []net.IP, tries int, wait time.Duration) (held, wanted map[string]net.HardwareAddr, err error) {
	held, wanted = map[string]net.HardwareAddr{}, map[string]net.HardwareAddr{}
	if l.times++; l.times > 1000 {
		return nil, nil, errors.New("it asks for ever")
	}
	if len(ips) > l.most {
		l.most = len(ips)
	}
	for _, ip := range ips {
		l.asked = append(l.asked, ip.String())
		if m := l.held[ip.String()]; m != "" {
			held[ip.String()] = mac(m)
		}
		if m := l.hears[ip.String()]; m != "" {
			wanted[ip.String()] = mac(m)
		}
	}
	return held, wanted, l.err
}

func TestTakeAFreeAddress(t *testing.T) {
	r, _ := ParseRange("198.51.100.200-198.51.100.219/24")
	c := Card{Name: "ens19", MAC: mac("fe:fc:fe:00:00:20")}
	l := &lan{held: map[string]string{}, hears: map[string]string{}}
	first, err := Take(l, c, r, 0)
	if err != nil || !r.Has(first) {
		t.Fatalf("%v %v", first, err)
	}
	if again, _ := Take(&lan{}, c, r, 0); !again.Equal(first) {
		t.Errorf("the same card in an empty network: first %s, then %s", first, again)
	}
	// Somebody has it: another one.
	l.held[first.String()] = "00:50:56:00:00:01"
	second, err := Take(l, c, r, 0)
	if err != nil || second.Equal(first) || !r.Has(second) {
		t.Fatalf("%s is taken: %v %v", first, second, err)
	}
	// All but one are taken: that one, wherever it is.
	for i := 0; i < r.Len(); i++ {
		l.held[r.At(i).String()] = "00:50:56:00:00:01"
	}
	delete(l.held, "198.51.100.207")
	if got, err := Take(l, c, r, 0); err != nil || got.String() != "198.51.100.207" {
		t.Fatalf("one is free: %v %v", got, err)
	}
	// The gateway does not answer at this moment: its address is not taken all the same.
	if got, err := Take(l, c, r, 0, net.ParseIP("198.51.100.207")); !errors.Is(err, ErrNoneFree) {
		t.Fatalf("the gateway's address: %v %v", got, err)
	}
	// Two new VMs do not begin at the same place, and one that has to choose again does not either.
	other, _ := Take(&lan{}, Card{MAC: mac("fe:fc:fe:00:00:21")}, r, 0)
	next, _ := Take(&lan{}, c, r, 1)
	if other.Equal(first) || next.Equal(first) {
		t.Errorf("first %s, another VM %s, the next try %s", first, other, next)
	}
	// A question that could not be asked is no free address.
	if got, err := Take(&lan{err: errors.New("no raw socket")}, c, r, 0); err == nil || errors.Is(err, ErrNoneFree) {
		t.Errorf("not asked: %v %v", got, err)
	}
}

// Every question takes a second: a large range is searched with few of them. Each is for no
// more addresses than others can do without for that time.
func TestTakeFromALargeRange(t *testing.T) {
	r, _ := ParseRange("198.51.100.20-198.51.100.219/24")
	c := Card{MAC: mac("fe:fc:fe:00:00:20")}
	l, wanted := &lan{held: map[string]string{}}, &lan{hears: map[string]string{}}
	for i := 0; i < r.Len(); i++ {
		l.held[r.At(i).String()], wanted.hears[r.At(i).String()] = "00:50:56:00:00:01", "00:50:56:00:00:01"
	}
	const once = 4 + 12 // 1, 2, 4 and 8 addresses, then 16 at a time
	if got, err := Take(l, c, r, 0); !errors.Is(err, ErrNoneFree) || l.times != once || l.most != takeAtOnce {
		t.Errorf("all are in use: %v %v after %d questions, for up to %d", got, err, l.times, l.most)
	}
	// Others want every one of them, again and again: it gives up for this time.
	if got, err := Take(wanted, c, r, 0); !errors.Is(err, ErrNoneFree) || wanted.times != once*takeRounds {
		t.Errorf("all are wanted by others: %v %v after %d questions", got, err, wanted.times)
	}
}

// The first and the last address of a network belong to nobody.
func TestTakeNoNetworkAddress(t *testing.T) {
	r, err := ParseRange("192.0.2.0-192.0.2.3/30")
	if err != nil {
		t.Fatal(err)
	}
	l := &lan{held: map[string]string{"192.0.2.1": "00:50:56:00:00:01"}}
	if got, err := Take(l, Card{MAC: mac("fe:fc:fe:00:00:20")}, r, 0); err != nil || got.String() != "192.0.2.2" {
		t.Fatalf("%v %v", got, err)
	}
	for _, a := range l.asked {
		if a == "192.0.2.0" || a == "192.0.2.3" {
			t.Errorf("asked for %s", a)
		}
	}
	if got, err := Take(l, Card{MAC: mac("fe:fc:fe:00:00:20")}, r, 0, net.ParseIP("192.0.2.2")); !errors.Is(err, ErrNoneFree) {
		t.Fatalf("%v %v", got, err)
	}
}

// Two new VMs start together and ask for the same address at the same moment: nobody has
// it, and only one of the two takes it.
func TestTwoMachinesTakeTwoAddresses(t *testing.T) {
	r, _ := ParseRange("198.51.100.200-198.51.100.219/24")
	low, high := "fe:fc:fe:00:00:20", "fe:fc:fe:00:00:21"
	a, _ := Take(&lan{}, Card{MAC: mac(low)}, r, 0)
	b, _ := Take(&lan{}, Card{MAC: mac(high)}, r, 0)
	if got, err := Take(&lan{hears: map[string]string{a.String(): high}}, Card{MAC: mac(low)}, r, 0); err != nil || !got.Equal(a) {
		t.Errorf("the lower one keeps %s: %v %v", a, got, err)
	}
	if got, err := Take(&lan{hears: map[string]string{b.String(): low}}, Card{MAC: mac(high)}, r, 0); err != nil || got.Equal(b) {
		t.Errorf("the higher one leaves %s to the other: %v %v", b, got, err)
	}
}

// street is a network whose machines all start at the same moment: while one asks, the others
// ask as well, and what one took answers from then on.
type street struct {
	mu   sync.Mutex
	next *sync.Cond
	in   int // machines that still look for an address
	asks map[string][]net.IP
	hear map[string][2]map[string]net.HardwareAddr
	has  map[string]net.HardwareAddr
	n    int // questions asked so far
}

type inStreet struct {
	*street
	Prober
}

func (s *street) round() { // s.mu held
	if len(s.asks) < s.in || s.in == 0 {
		return
	}
	for me, ips := range s.asks {
		held, wanted := map[string]net.HardwareAddr{}, map[string]net.HardwareAddr{}
		for _, ip := range ips {
			if m := s.has[ip.String()]; m != nil {
				held[ip.String()] = m
			}
			for other, theirs := range s.asks {
				for _, x := range theirs {
					if other != me && x.Equal(ip) {
						lowest(wanted, ip, mac(other))
					}
				}
			}
		}
		s.hear[me] = [2]map[string]net.HardwareAddr{held, wanted}
	}
	s.asks, s.n = map[string][]net.IP{}, s.n+1
	s.next.Broadcast()
}

func (s inStreet) Listen(c Card, ips []net.IP, tries int, wait time.Duration) (held, wanted map[string]net.HardwareAddr, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asks[c.MAC.String()] = ips
	n := s.n
	for s.round(); s.n == n; {
		s.next.Wait()
	}
	h := s.hear[c.MAC.String()]
	return h[0], h[1], nil
}

// A whole wave of new VMs starts at the same moment, with as many addresses as VMs: each has
// one of its own after one search. A minute's wait for each that lost to another would keep
// the last of them waiting for a quarter of an hour.
func TestAWaveOfMachinesTakesAddressesTogether(t *testing.T) {
	for wave := 0; wave < 30; wave++ {
		for _, c := range []struct{ vms, addrs int }{{3, 2}, {20, 20}, {20, 40}, {40, 41}} {
			r := Range{From: net.IPv4(198, 51, 100, 10).To4(), To: net.IPv4(198, 51, 100, byte(9+c.addrs)).To4(), Bits: 24}
			s := &street{in: c.vms, asks: map[string][]net.IP{}, hear: map[string][2]map[string]net.HardwareAddr{}, has: map[string]net.HardwareAddr{}}
			s.next = sync.NewCond(&s.mu)
			var wg sync.WaitGroup
			none, twice := 0, ""
			for i := 0; i < c.vms; i++ {
				wg.Add(1)
				go func(m net.HardwareAddr) {
					defer wg.Done()
					ip, err := Take(inStreet{street: s}, Card{MAC: m}, r, 0)
					s.mu.Lock()
					defer s.mu.Unlock()
					if s.in--; err != nil {
						none++
					} else if s.has[ip.String()] != nil {
						twice = ip.String()
					} else {
						s.has[ip.String()] = m
					}
					s.round()
				}(net.HardwareAddr{0xfe, 0xfc, 0xfe, byte(wave), byte(i * 7), byte(i)})
			}
			wg.Wait()
			want := 0
			if c.vms > c.addrs {
				want = c.vms - c.addrs
			}
			if none != want || twice != "" {
				t.Errorf("wave %d: %d machines, %d addresses: %d without one, want %d; taken twice: %q", wave, c.vms, c.addrs, none, want, twice)
			}
		}
	}
}

// Of three that want it, the one in the middle has to hear of the lowest, whoever spoke last.
func TestLowest(t *testing.T) {
	w, ip := map[string]net.HardwareAddr{}, net.ParseIP("198.51.100.200")
	for _, m := range []string{"fe:fc:fe:00:00:22", "fe:fc:fe:00:00:20", "fe:fc:fe:00:00:23"} {
		lowest(w, ip, mac(m))
	}
	if got := w["198.51.100.200"].String(); got != "fe:fc:fe:00:00:20" {
		t.Errorf("%s", got)
	}
}

// What another machine's question looks like on the wire, and what is none.
func TestWanted(t *testing.T) {
	self, other := mac("fe:fc:fe:00:00:20"), mac("fe:fc:fe:00:00:21")
	ip := net.ParseIP("198.51.100.200")
	targets := []net.IP{ip}
	if got, m, ok := wantedBy(Probe(other, ip), self, targets); !ok || !got.Equal(ip) || m.String() != other.String() {
		t.Errorf("another machine's: %v %v %v", got, m, ok)
	}
	if _, _, ok := wantedBy(Probe(self, ip), self, targets); ok {
		t.Error("one's own question")
	}
	if _, _, ok := wantedBy(Probe(other, net.ParseIP("198.51.100.201")), self, targets); ok {
		t.Error("for another address")
	}
	// A machine that has an address and looks for its neighbour does not take it.
	f := Probe(other, ip)
	copy(f[14+14:14+18], net.ParseIP("198.51.100.9").To4())
	if _, _, ok := wantedBy(f, self, targets); ok {
		t.Error("an ordinary question for the address")
	}
	if _, _, ok := Answer(Probe(other, ip), self, targets); ok {
		t.Error("a question is no answer")
	}
}
