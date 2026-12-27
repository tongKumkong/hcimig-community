package main

import (
	"net"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func init() { annHeld, annOpen = heldNow, openCard }

// heldNow lists the IPv4 addresses on the cards that are up, have a link and
// speak ARP. A dummy card does not: it is where a system keeps the address
// of the load balancer in front of it.
func heldNow() (out []heldAddr) {
	routes, _ := readFile("/proc/net/route")
	routers := routersIn(string(routes))
	cards, _ := net.Interfaces()
	for _, c := range cards {
		if c.Flags&net.FlagUp == 0 || c.Flags&net.FlagBroadcast == 0 || c.Flags&net.FlagLoopback != 0 || len(c.HardwareAddr) != 6 {
			continue
		}
		flags, err := strconv.ParseUint(sysNet(c.Name, "flags"), 0, 32)
		if err != nil || flags&syscall.IFF_NOARP != 0 || sysNet(c.Name, "carrier") == "0" {
			continue
		}
		as, _ := c.Addrs()
		var nets []*net.IPNet
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
				nets = append(nets, n)
			}
		}
		for _, n := range nets {
			ip := n.IP.To4()
			out = append(out, heldAddr{card: c.Name, index: c.Index, mac: c.HardwareAddr, ip: ip, routers: routersOf(ip, nets, routers[c.Name])})
		}
	}
	return out
}

func sysNet(card, name string) string {
	b, _ := readFile("/sys/class/net/" + card + "/" + name)
	return strings.TrimSpace(string(b))
}

// routersIn reads /proc/net/route: the routers of each card, four at most.
func routersIn(text string) map[string][]net.IP {
	out := map[string][]net.IP{}
	for _, l := range strings.Split(text, "\n") {
		f := strings.Fields(l)
		if len(f) < 4 {
			continue
		}
		gw, err := strconv.ParseUint(f[2], 16, 32)
		flags, err2 := strconv.ParseUint(f[3], 16, 32)
		if err != nil || err2 != nil || gw == 0 || flags&syscall.RTF_GATEWAY == 0 {
			continue
		}
		ip := net.IPv4(byte(gw), byte(gw>>8), byte(gw>>16), byte(gw>>24)).To4()
		known := len(out[f[0]]) >= 4
		for _, o := range out[f[0]] {
			known = known || o.Equal(ip)
		}
		if !known {
			out[f[0]] = append(out[f[0]], ip)
		}
	}
	return out
}

type cardWire struct {
	fd int
	to syscall.SockaddrLinklayer
}

const arpProto = syscall.ETH_P_ARP<<8&0xff00 | syscall.ETH_P_ARP>>8 // in the network's order

func openCard(index int) (wire, error) {
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, arpProto)
	if err != nil {
		return nil, err
	}
	w := &cardWire{fd: fd, to: syscall.SockaddrLinklayer{Protocol: arpProto, Ifindex: index, Halen: 6}}
	copy(w.to.Addr[:], "\xff\xff\xff\xff\xff\xff")
	if err := syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: arpProto, Ifindex: index}); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return w, nil
}

func (w *cardWire) send(f []byte) error { return syscall.Sendto(w.fd, f, 0, &w.to) }

func (w *cardWire) hear(d time.Duration) []byte {
	if d < time.Millisecond {
		d = time.Millisecond
	}
	tv := syscall.NsecToTimeval(d.Nanoseconds())
	b := make([]byte, 1600)
	if syscall.SetsockoptTimeval(w.fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv) == nil {
		if n, _, err := syscall.Recvfrom(w.fd, b, 0); err == nil {
			return b[:n]
		} else if err == syscall.EAGAIN || err == syscall.EINTR {
			return nil
		}
	}
	time.Sleep(d) // the card is gone: the time passes all the same
	return nil
}

func (w *cardWire) close() { syscall.Close(w.fd) }
