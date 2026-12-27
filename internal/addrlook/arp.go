// Package addrlook looks, from a machine's own network cards, whether an
// IPv4 address is already held by somebody on the networks those cards are
// on. hcimig's boot image does it in a new VM before that VM is started
// with the system of its source: the source's addresses must not answer
// there, or two machines end up on the network with one address.
//
// The look is the probe of RFC 5227 (IPv4 address conflict detection): an
// ARP request for the address with the sender's address left 0.0.0.0. A
// machine that holds the address answers with its MAC address; no machine's
// neighbour table is changed by the question, because it names no sender
// address. IPv6 is not looked for.
package addrlook

import (
	"bytes"
	"net"
)

const (
	etherARP  = 0x0806
	etherVLAN = 0x8100
	arpLen    = 28
)

var etherBroadcast = net.HardwareAddr{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}

// Probe is the Ethernet frame that asks who holds target, sent from the
// card with the MAC address src: a broadcast ARP request whose sender
// address is 0.0.0.0. nil when src is not a 6-byte address or target is
// not IPv4.
func Probe(src net.HardwareAddr, target net.IP) []byte {
	t4 := target.To4()
	if len(src) != 6 || t4 == nil {
		return nil
	}
	f := make([]byte, 60) // the least an Ethernet frame may be, without its check sum
	copy(f[0:6], etherBroadcast)
	copy(f[6:12], src)
	f[12], f[13] = etherARP>>8, etherARP&0xff
	a := f[14:]
	a[0], a[1] = 0, 1 // hardware: Ethernet
	a[2], a[3] = 0x08, 0x00
	a[4], a[5] = 6, 4
	a[6], a[7] = 0, 1 // request
	copy(a[8:14], src)
	// a[14:18]: the sender's address stays 0.0.0.0; a[18:24]: the target's
	// hardware address is what is asked for.
	copy(a[24:28], t4)
	return f
}

// inVLAN is the frame f with the number of a VLAN, or as it is for 0.
func inVLAN(f []byte, vlan int) []byte {
	if len(f) < 12 || vlan == 0 {
		return f
	}
	tag := []byte{etherVLAN >> 8, etherVLAN & 0xff, byte(vlan >> 8), byte(vlan)}
	return append(append(append([]byte(nil), f[:12]...), tag...), f[12:]...)
}

// Answer reads one received frame: when it is ARP said by a machine that
// holds one of the addresses in targets (its sender address is that
// address), the address and that machine's MAC address are returned. A
// frame of this card itself (self) and anything else gives ok false.
// Both an answer and a request count: a machine that defends or announces
// its address says it in a request.
func Answer(frame []byte, self net.HardwareAddr, targets []net.IP) (ip net.IP, mac net.HardwareAddr, ok bool) {
	_, sha, spa, _, ok := arp(frame, self)
	if !ok {
		return nil, nil, false
	}
	return among(spa, sha, targets)
}

// wantedBy reads one received frame: when it is a machine's question who holds one of the
// addresses in targets, asked as Probe asks it (the sender has no address), that machine is
// about to take the address.
func wantedBy(frame []byte, self net.HardwareAddr, targets []net.IP) (ip net.IP, mac net.HardwareAddr, ok bool) {
	op, sha, spa, tpa, ok := arp(frame, self)
	if !ok || op != 1 || !spa.IsUnspecified() {
		return nil, nil, false
	}
	return among(tpa, sha, targets)
}

// arp reads the ARP message in a frame: question (1) or answer (2), the sender's two
// addresses and the address it is about. ok false: none, or one of this card itself.
func arp(frame []byte, self net.HardwareAddr) (op int, sha net.HardwareAddr, spa, tpa net.IP, ok bool) {
	if len(frame) < 14 {
		return
	}
	off, et := 14, int(frame[12])<<8|int(frame[13])
	if et == etherVLAN && len(frame) >= 18 {
		off, et = 18, int(frame[16])<<8|int(frame[17])
	}
	if et != etherARP || len(frame) < off+arpLen {
		return
	}
	a := frame[off:]
	if a[0] != 0 || a[1] != 1 || a[2] != 0x08 || a[3] != 0x00 || a[4] != 6 || a[5] != 4 {
		return
	}
	if op = int(a[6])<<8 | int(a[7]); op != 1 && op != 2 {
		return
	}
	sha, spa, tpa = net.HardwareAddr(a[8:14]), net.IP(a[14:18]), net.IP(a[24:28])
	return op, sha, spa, tpa, !bytes.Equal(sha, self) && !bytes.Equal(sha, etherBroadcast) && !bytes.Equal(sha, make([]byte, 6))
}

// among: ip is one of targets (copies: the frame's buffer is used again).
func among(ip net.IP, mac net.HardwareAddr, targets []net.IP) (net.IP, net.HardwareAddr, bool) {
	for _, t := range targets {
		if t4 := t.To4(); t4 != nil && t4.Equal(ip) {
			return append(net.IP(nil), t4...), append(net.HardwareAddr(nil), mac...), true
		}
	}
	return nil, nil, false
}
