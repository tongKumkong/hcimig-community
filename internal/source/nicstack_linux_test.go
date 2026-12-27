package source

import (
	"errors"
	"net"
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

// The cards of the machine the test runs on, asked for real: every one has
// an address, and asking a card that is not there says nothing.
func TestCardsOfThisMachine(t *testing.T) {
	nics, _, _ := localNICs()
	for _, n := range nics {
		if _, err := net.ParseMAC(n.MAC); err != nil {
			t.Errorf("%+v: %v", n, err)
		}
		if n.DHCP != "" && leasedNow(n.Addrs, n.DHCP) == "" {
			t.Errorf("%+v: an address from DHCP that it does not have", n)
		}
		if m := permMAC(n.Name); m != "" {
			if _, err := net.ParseMAC(m); err != nil {
				t.Errorf("%s: built-in address %q", n.Name, m)
			}
		}
	}
	if m := permMAC("hcimig-none0"); m != "" {
		t.Errorf("a card that is not there: %q", m)
	}
}

// An address with the time of a lease, as a DHCP client sets it, and one without, on a card of
// a network of this test's own: which of them the kernel tells apart.
func TestAddressesWithALease(t *testing.T) {
	type result struct {
		leased map[int]string
		err    error
	}
	got := make(chan result, 1)
	go func() {
		runtime.LockOSThread() // never unlocked: the thread ends with the network it is in
		r := result{err: syscall.Unshare(syscall.CLONE_NEWNET)}
		for _, a := range []struct {
			ip     byte
			lasts  uint32
			prefix byte
		}{{10, 1<<32 - 1, 32}, {20, 86400, 24}, {30, 600, 32}} {
			if r.err == nil {
				r.err = giveAddr(1, net.IPv4(192, 0, 2, a.ip).To4(), a.prefix, a.lasts)
			}
		}
		if r.err == nil {
			r.leased = leasedAddrs()
		}
		got <- r
	}()
	r := <-got
	if errors.Is(r.err, syscall.EPERM) {
		t.Skip("no right to make a network")
	}
	if r.err != nil || len(r.leased) != 1 || r.leased[1] != "192.0.2.20" {
		t.Errorf("%v %v", r.leased, r.err)
	}
}

// giveAddr sets ip on the interface index, for so many seconds (all ones: for good).
func giveAddr(index int, ip net.IP, prefix byte, lasts uint32) error {
	attr := func(kind uint16, v []byte) []byte {
		b := make([]byte, 4, 4+len(v))
		*(*uint16)(unsafe.Pointer(&b[0])), *(*uint16)(unsafe.Pointer(&b[2])) = uint16(4+len(v)), kind
		return append(b, v...)
	}
	const cacheinfo = 6 // IFA_CACHEINFO: preferred, valid, two times that the kernel sets
	life := make([]byte, 16)
	*(*uint32)(unsafe.Pointer(&life[0])), *(*uint32)(unsafe.Pointer(&life[4])) = lasts, lasts
	msg := make([]byte, syscall.SizeofNlMsghdr+syscall.SizeofIfAddrmsg)
	*(*syscall.IfAddrmsg)(unsafe.Pointer(&msg[syscall.SizeofNlMsghdr])) = syscall.IfAddrmsg{Family: syscall.AF_INET, Prefixlen: prefix, Index: uint32(index)}
	msg = append(append(append(msg, attr(syscall.IFA_LOCAL, ip)...), attr(syscall.IFA_ADDRESS, ip)...), attr(cacheinfo, life)...)
	*(*syscall.NlMsghdr)(unsafe.Pointer(&msg[0])) = syscall.NlMsghdr{Len: uint32(len(msg)), Type: syscall.RTM_NEWADDR,
		Flags: syscall.NLM_F_REQUEST | syscall.NLM_F_ACK | syscall.NLM_F_CREATE | syscall.NLM_F_EXCL, Seq: 1}
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	if err := syscall.Sendto(fd, msg, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	b := make([]byte, 4096)
	n, _, err := syscall.Recvfrom(fd, b, 0)
	if err != nil {
		return err
	}
	if n < syscall.SizeofNlMsghdr+4 {
		return errors.New("a short answer")
	}
	if e := *(*int32)(unsafe.Pointer(&b[syscall.SizeofNlMsghdr])); e != 0 {
		return syscall.Errno(-e)
	}
	return nil
}
