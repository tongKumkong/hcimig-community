package addrlook

import (
	"bytes"
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"strconv"
	"strings"
	"time"
)

// Range is a range of IPv4 addresses of one network, for machines on a network that has
// no DHCP: "198.51.100.200-198.51.100.220/24".
type Range struct {
	From, To net.IP
	Bits     int
}

// ParseRange reads a range as a person types it: also with only the last number of the
// second address, with one address alone, and with a mask instead of the length.
func ParseRange(s string) (Range, error) {
	bad := errors.New("enter the addresses as first-last/length of the network, such as 198.51.100.200-198.51.100.220/24")
	s = strings.NewReplacer(" ", "", "\u2013", "-").Replace(s)
	i := strings.IndexByte(s, '/')
	if i < 0 {
		return Range{}, bad
	}
	bits, err := strconv.Atoi(s[i+1:])
	if m := net.ParseIP(s[i+1:]).To4(); m != nil {
		bits, _ = net.IPMask(m).Size()
		err = nil
	}
	if err != nil || bits < 1 || bits > 32 {
		return Range{}, bad
	}
	first, last := s[:i], s[:i]
	if k := strings.IndexByte(first, '-'); k >= 0 {
		first, last = first[:k], first[k+1:]
		if d := strings.LastIndexByte(first, '.'); d >= 0 && !strings.Contains(last, ".") {
			last = first[:d+1] + last
		}
	}
	r := Range{From: net.ParseIP(first).To4(), To: net.ParseIP(last).To4(), Bits: bits}
	if !usable(r.From) || !usable(r.To) || num(r.To) < num(r.From) {
		return Range{}, bad
	}
	if !r.InNet(r.To) {
		return Range{}, fmt.Errorf("%s is not in the network of %s/%d", r.To, r.From, bits)
	}
	return r, nil
}

func num(ip net.IP) uint32 {
	ip = ip.To4()
	return uint32(ip[0])<<24 | uint32(ip[1])<<16 | uint32(ip[2])<<8 | uint32(ip[3])
}

func (r Range) String() string { return fmt.Sprintf("%s-%s/%d", r.From, r.To, r.Bits) }

// Len is how many addresses the range has, At the one at place i.
func (r Range) Len() int { return int(num(r.To)-num(r.From)) + 1 }

func (r Range) At(i int) net.IP {
	n := num(r.From) + uint32(i)
	return net.IPv4(byte(n>>24), byte(n>>16), byte(n>>8), byte(n)).To4()
}

// Has: ip is one of the range. InNet: it is in the range's network.
func (r Range) Has(ip net.IP) bool {
	return ip.To4() != nil && num(ip) >= num(r.From) && num(ip) <= num(r.To)
}

func (r Range) InNet(ip net.IP) bool {
	return (&net.IPNet{IP: r.From.Mask(net.CIDRMask(r.Bits, 32)), Mask: net.CIDRMask(r.Bits, 32)}).Contains(ip)
}

// Listener is a prober that also hears, while it asks, which other machines ask for one of
// the same addresses in the same way: they are about to take it (RFC 5227, 2.1.1).
type Listener interface {
	Prober
	Listen(c Card, ips []net.IP, tries int, wait time.Duration) (held, wanted map[string]net.HardwareAddr, err error)
}

// lowest notes that mac wants ip. Of several that do, only the one that gets it counts.
func lowest(wanted map[string]net.HardwareAddr, ip net.IP, mac net.HardwareAddr) {
	if had := wanted[ip.String()]; had == nil || bytes.Compare(mac, had) < 0 {
		wanted[ip.String()] = mac
	}
}

// ErrNoneFree: every address of the range is in use.
var ErrNoneFree = errors.New("every address of the range is in use")

const (
	// takeAtOnce: so many addresses are asked for with one question, at most. The first is
	// for one: whoever asks for many keeps those that start at the same moment from all of
	// them, and takes one.
	takeAtOnce = 16
	// takeRounds: so often the range is gone through while others are about to take some.
	takeRounds = 5
)

// Take finds an address of r for the card c: one that no machine on its network has, and
// that no other is about to take. Of two that want the same one at the same moment, the one
// with the lower MAC address gets it. Where the search begins depends on the card, so that
// new VMs that start together do not all want the first, and on try: how often an address
// was taken here before and turned out to be in use. not: addresses that are never taken
// (the gateway's, which may be off at this moment).
func Take(p Listener, c Card, r Range, try int, not ...net.IP) (net.IP, error) {
	never := map[string]bool{}
	for _, ip := range not {
		never[ip.String()] = true
	}
	if r.Bits < 31 { // the network's own address, and the one for everybody in it
		whole := Range{From: r.From.Mask(net.CIDRMask(r.Bits, 32))}
		never[whole.From.String()] = true
		never[whole.At(1<<(32-uint(r.Bits))-1).String()] = true
	}
	h := fnv.New32a()
	h.Write(c.MAC)
	h.Write([]byte{byte(try)})
	n, start := r.Len(), int(h.Sum32()%uint32(r.Len()))
	for round, left := 0, true; left && round < takeRounds; round++ {
		left = false // some was left to another machine, which takes one of those it asks for
		for i, many := 0, 1; i < n; many *= 2 {
			if many > takeAtOnce {
				many = takeAtOnce
			}
			var ips []net.IP
			for ; i < n && len(ips) < many; i++ {
				if ip := r.At((start + i) % n); !never[ip.String()] {
					ips = append(ips, ip)
				}
			}
			if len(ips) == 0 {
				continue
			}
			held, wanted, err := p.Listen(c, ips, Tries, Wait)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if held[ip.String()] != nil {
					continue
				}
				if m := wanted[ip.String()]; m != nil && bytes.Compare(m, c.MAC) < 0 {
					left = true
					continue
				}
				return ip, nil
			}
		}
	}
	return nil, ErrNoneFree
}
