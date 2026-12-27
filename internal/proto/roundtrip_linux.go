//go:build linux

package proto

import (
	"encoding/binary"
	"net"
	"time"
)

// infoCall asks the kernel for struct tcp_info of a connection (linux/tcp.h).
// What the call needs lies in one piece that stays where it is: on 32-bit x86
// the kernel gets the addresses in a list, which Go does not know to be any.
type infoCall struct {
	args [5]uintptr
	size uint32
	b    [152]byte
}

// roundTrip returns what says how long the round trip of tc takes now, and the
// shortest one of the last minutes (0: a kernel before 4.6 does not say); nil:
// the system does not say it.
func roundTrip(tc *net.TCPConn) func() (now, least time.Duration, ok bool) {
	rc, err := tc.SyscallConn()
	if err != nil {
		return nil
	}
	k := &infoCall{}
	us := func(at int) time.Duration {
		return time.Duration(binary.LittleEndian.Uint32(k.b[at:])) * time.Microsecond
	}
	ask := func() (now, least time.Duration, ok bool) {
		if rc.Control(func(fd uintptr) { ok = k.ask(fd) }) != nil || !ok || k.size < 72 {
			return 0, 0, false
		}
		if k.size >= 152 {
			least = us(148)
		}
		return us(68), least, true
	}
	if _, _, ok := ask(); !ok {
		return nil
	}
	return ask
}
