package main

import (
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"unsafe"
)

// ownCards lists this machine's network cards: every interface that is a
// device of its own (not the loopback, and not what is built on top of
// cards: bridges, bonds, VLANs, tunnels), as linuxCardsOff picks them.
func ownCards() ([]string, error) {
	ents, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		n := e.Name()
		if n == "lo" {
			continue
		}
		if _, err := os.Stat(filepath.Join("/sys/class/net", n, "device")); err != nil {
			continue
		}
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}

// ifreqFlags is struct ifreq as SIOCGIFFLAGS and SIOCSIFFLAGS read it.
type ifreqFlags struct {
	name  [16]byte
	flags uint16
	_     [22]byte
}

// cardsDown takes the cards down through the kernel, here, with no program
// started and nothing written to a disk: it is called while every file
// system is frozen. left: the cards that are still up afterwards.
func cardsDown(cards []string) (left []string) {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return cards
	}
	defer syscall.Close(fd)
	ioctl := func(req uintptr, r *ifreqFlags) error {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(unsafe.Pointer(r))); e != 0 {
			return e
		}
		return nil
	}
	for _, n := range cards {
		var r ifreqFlags
		copy(r.name[:15], n)
		if err := ioctl(syscall.SIOCGIFFLAGS, &r); err != nil {
			left = append(left, n)
			continue
		}
		r.flags &^= syscall.IFF_UP
		if err := ioctl(syscall.SIOCSIFFLAGS, &r); err != nil {
			left = append(left, n)
			continue
		}
		if err := ioctl(syscall.SIOCGIFFLAGS, &r); err != nil || r.flags&syscall.IFF_UP != 0 {
			left = append(left, n)
		}
	}
	return left
}
