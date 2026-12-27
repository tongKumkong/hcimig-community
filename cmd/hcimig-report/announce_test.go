package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// fakeCard is a card on a network with other machines, on a clock of its own.
type fakeCard struct {
	clock  time.Time
	others map[string]string // address -> the MAC address that answers for it
	sent   []string          // "12s who-has 192.0.2.1 tell 192.0.2.11"
	at     []time.Time
	queue  [][]byte
	broken bool
}

func (c *fakeCard) send(f []byte) error {
	if c.broken {
		return errors.New("network is down")
	}
	sender, target := net.IP(f[28:32]).String(), net.IP(f[38:42]).String()
	c.sent = append(c.sent, fmt.Sprintf("who-has %s tell %s", target, sender))
	c.at = append(c.at, c.clock)
	if mac := c.others[target]; mac != "" {
		c.answer(target, mac)
	}
	return nil
}

func (c *fakeCard) answer(ip, mac string) {
	hw, _ := net.ParseMAC(mac)
	f := arpFrame(hw, net.ParseIP(ip), net.ParseIP(ip))
	f[21] = 2
	c.queue = append(c.queue, f)
}

func (c *fakeCard) hear(d time.Duration) []byte {
	if len(c.queue) > 0 {
		f := c.queue[0]
		c.queue = c.queue[1:]
		return f
	}
	c.clock = c.clock.Add(d)
	return nil
}

func (c *fakeCard) close() {}

func (c *fakeCard) count(what string) (n int) {
	for _, s := range c.sent {
		if s == what {
			n++
		}
	}
	return n
}

var annMAC, _ = net.ParseMAC("fe:fc:fe:01:02:03")

func annRig(c *fakeCard, held func(at time.Duration) []heldAddr) (*announcer, *bytes.Buffer) {
	if c.clock.IsZero() {
		c.clock = time.Unix(1000, 0)
	}
	out, begun := new(bytes.Buffer), c.clock
	return &announcer{out: out,
		held:  func() []heldAddr { return held(c.clock.Sub(begun)) },
		own:   func() map[string]bool { return map[string]bool{annMAC.String(): true, "fe:fc:fe:01:02:04": true} },
		open:  func(int) (wire, error) { return c, nil },
		now:   func() time.Time { return c.clock },
		sleep: func(d time.Duration) { c.clock = c.clock.Add(d) },
	}, out
}

func annAddrs(ips ...string) (out []heldAddr) {
	for _, s := range ips {
		out = append(out, heldAddr{card: "eth0", index: 2, mac: annMAC, ip: net.ParseIP(s).To4(), routers: []net.IP{net.ParseIP("192.0.2.1").To4()}})
	}
	return out
}

// Every address is announced, and its router asked with it, three times
// within five minutes; it is asked for before each of them.
func TestEveryAddressIsAnnounced(t *testing.T) {
	var ips []string
	for i := 10; i < 30; i++ {
		ips = append(ips, fmt.Sprintf("192.0.2.%d", i))
	}
	c := &fakeCard{}
	a, out := annRig(c, func(time.Duration) []heldAddr { return annAddrs(ips...) })
	begun := c.clock
	a.run()
	for _, ip := range ips {
		if n := c.count("who-has " + ip + " tell " + ip); n != 3 {
			t.Errorf("%s was announced %d times", ip, n)
		}
		if n := c.count("who-has 192.0.2.1 tell " + ip); n != 3 {
			t.Errorf("the router was asked %d times with %s", n, ip)
		}
		if n := c.count("who-has " + ip + " tell 0.0.0.0"); n != 6 {
			t.Errorf("%s was looked for %d times", ip, n)
		}
	}
	for i := 10; i < len(c.at); i++ {
		if d := c.at[i].Sub(c.at[i-10]); d < 900*time.Millisecond {
			t.Fatalf("11 frames in %s", d)
		}
	}
	first := 0
	for c.sent[first] != "who-has 192.0.2.10 tell 192.0.2.10" {
		first++
	}
	if d := c.at[first].Sub(begun); d > 3*time.Second {
		t.Errorf("the first address was announced after %s only", d)
	}
	if d := c.clock.Sub(begun); d < annFor || d > annFor+30*time.Second {
		t.Errorf("it ran for %s", d)
	}
	if s := out.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, "192.0.2.21 and 8 more") {
		t.Errorf("the log:\n%s", s)
	}
}

// An address that another machine answers for is never announced, and is as
// soon as that machine is gone. This system's own second card is no other
// machine.
func TestAnAddressOfAnotherMachineIsLeftAlone(t *testing.T) {
	c := &fakeCard{others: map[string]string{"192.0.2.11": "00:50:56:aa:bb:cc", "192.0.2.12": "00:50:56:aa:bb:cc", "192.0.2.10": "fe:fc:fe:01:02:04"}}
	a, out := annRig(c, func(at time.Duration) []heldAddr {
		if at > time.Minute {
			delete(c.others, "192.0.2.12")
		}
		return annAddrs("192.0.2.10", "192.0.2.11", "192.0.2.12")
	})
	a.run()
	if n := c.count("who-has 192.0.2.11 tell 192.0.2.11") + c.count("who-has 192.0.2.1 tell 192.0.2.11"); n != 0 {
		t.Errorf("the address of another machine was announced %d times", n)
	}
	if n := c.count("who-has 192.0.2.10 tell 192.0.2.10"); n != 3 {
		t.Errorf("the address on two cards of this system was announced %d times", n)
	}
	if n := c.count("who-has 192.0.2.12 tell 192.0.2.12"); n != 3 {
		t.Errorf("the address that became free was announced %d times", n)
	}
	s := out.String()
	if strings.Count(s, "192.0.2.11 is not announced: another machine on this network answers for it (00:50:56:aa:bb:cc)") != 1 || strings.Count(s, "\n") != 4 {
		t.Errorf("the log:\n%s", s)
	}
}

// Addresses that come later are announced when they come; the five minutes
// begin with the first one, also hours after the start.
func TestAddressesThatComeLater(t *testing.T) {
	c := &fakeCard{}
	on := 3 * time.Hour
	a, _ := annRig(c, func(at time.Duration) []heldAddr {
		switch {
		case at < on:
			return nil
		case at < on+time.Minute:
			return annAddrs("192.0.2.10")
		}
		return annAddrs("192.0.2.10", "192.0.2.11")
	})
	begun := c.clock
	a.run()
	if d := c.at[0].Sub(begun); d < on || d > on+20*time.Second {
		t.Errorf("the first look came after %s", d)
	}
	for i, s := range c.sent {
		if s == "who-has 192.0.2.11 tell 192.0.2.11" {
			if d := c.at[i].Sub(begun) - on - time.Minute; d > 5*time.Second {
				t.Errorf("the address that came later was announced %s after it came", d)
			}
			break
		}
	}
	if n := c.count("who-has 192.0.2.11 tell 192.0.2.11"); n != 3 {
		t.Errorf("the address that came later was announced %d times", n)
	}
	if d := c.clock.Sub(begun) - on; d > annFor+30*time.Second {
		t.Errorf("it ran for %s after the first address", d)
	}

	// Never a network: a day, and nothing was sent.
	c = &fakeCard{}
	a, _ = annRig(c, func(time.Duration) []heldAddr { return nil })
	begun = c.clock
	a.run()
	if d := c.clock.Sub(begun); d < laterFor || d > laterFor+time.Minute || len(c.sent) > 0 {
		t.Errorf("without a network it ran for %s and sent %d", d, len(c.sent))
	}
}

// A card that cannot send is said once, and tried again.
func TestAnnounceOnABrokenCard(t *testing.T) {
	c := &fakeCard{broken: true}
	a, out := annRig(c, func(at time.Duration) []heldAddr {
		c.broken = at < time.Minute
		return annAddrs("192.0.2.10")
	})
	a.run()
	if n := c.count("who-has 192.0.2.10 tell 192.0.2.10"); n != 3 {
		t.Errorf("announced %d times after the card worked again", n)
	}
	a, out = annRig(c, func(time.Duration) []heldAddr { return annAddrs("192.0.2.10") })
	a.open = func(int) (wire, error) { return nil, errors.New("operation not permitted") }
	a.run()
	if s := out.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, "nothing can be sent on eth0: operation not permitted") {
		t.Errorf("the log:\n%s", s)
	}
}

func TestRoutersOfAnAddress(t *testing.T) {
	cidr := func(s string) *net.IPNet {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		return n
	}
	nets := []*net.IPNet{cidr("192.0.2.10/24"), cidr("192.0.2.11/32"), cidr("198.51.100.5/29")}
	routers := []net.IP{net.ParseIP("192.0.2.1"), net.ParseIP("203.0.113.1")}
	for _, c := range []struct {
		ip   string
		want string
	}{{"192.0.2.10", "[192.0.2.1]"}, {"192.0.2.11", "[192.0.2.1]"}, {"198.51.100.5", "[]"}, {"192.0.2.1", "[]"}} {
		if got := fmt.Sprint(routersOf(net.ParseIP(c.ip), nets, routers)); got != c.want {
			t.Errorf("%s: %s, want %s", c.ip, got, c.want)
		}
	}
}
