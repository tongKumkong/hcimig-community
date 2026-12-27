package addrlook

import (
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// The question of a look goes past the kernel, its answers do not: for an address that the kernel
// knows on that card it takes over the MAC address that answers. A Linux machine with several cards
// on one network answers on each of them for all addresses it has, and drops what then comes to the
// wrong one (rp_filter). The source of a copy is asked for while it waits for the end of the
// adaptation: it would hear nothing more from here, and give up a minute later.

// The flags of an entry in the kernel's table (linux/if_arp.h).
const (
	atfCom  = 0x02 // the MAC address is known
	atfPerm = 0x04 // and stays, whoever answers
)

// arpEntry is struct arpreq.
type arpEntry struct {
	ip    syscall.RawSockaddrInet4
	mac   syscall.RawSockaddr
	flags int32
	mask  syscall.RawSockaddr
	dev   [16]byte
}

// hold keeps the MAC addresses that the kernel knows for ips on the card as they are, until the
// function it returns is called. Where that cannot be done the question is asked all the same.
func hold(card string, ips []net.IP) (release func()) {
	b, _ := os.ReadFile("/proc/net/arp")
	known := knownOn(string(b), card, ips)
	if len(known) == 0 {
		return func() {}
	}
	set := func(flags int32) {
		fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
		if err != nil {
			return
		}
		defer syscall.Close(fd)
		for ip, mac := range known {
			e := arpEntry{flags: flags}
			e.ip.Family, e.mac.Family = syscall.AF_INET, syscall.ARPHRD_ETHER
			copy(e.ip.Addr[:], net.ParseIP(ip).To4())
			for i, x := range mac {
				e.mac.Data[i] = int8(x)
			}
			copy(e.dev[:len(e.dev)-1], card)
			syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCSARP, uintptr(unsafe.Pointer(&e)))
		}
	}
	set(atfCom | atfPerm)
	return func() { set(atfCom) }
}

// knownOn: those of ips whose MAC address stands in the kernel's table (/proc/net/arp) for the
// card. Not one that a person fixed there.
func knownOn(table, card string, ips []net.IP) map[string]net.HardwareAddr {
	out := map[string]net.HardwareAddr{}
	for _, l := range strings.Split(table, "\n") {
		f := strings.Fields(l) // address, type, flags, MAC address, mask, card
		if len(f) != 6 || f[5] != card {
			continue
		}
		flags, err := strconv.ParseInt(f[2], 0, 32)
		mac, bad := net.ParseMAC(f[3])
		if err != nil || bad != nil || len(mac) != 6 || flags&atfCom == 0 || flags&atfPerm != 0 {
			continue
		}
		for _, ip := range ips {
			if ip.String() == f[0] {
				out[f[0]] = mac
			}
		}
	}
	return out
}
