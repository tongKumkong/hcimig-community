//go:build linux && (amd64 || arm64)

package proto

import (
	"encoding/binary"
	"net"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// Options of a TCP connection that package syscall does not name
// (linux/tcp.h, asm-generic/socket.h).
const (
	tcpInfo        = 11
	tcpCongestion  = 13
	soSndBufForce  = 32
	tcpInfoEnough  = 192 // struct tcp_info up to tcpi_sndbuf_limited: Linux 4.10
	controlNameMax = 16
)

// tcpKernel asks the kernel about one connection.
type tcpKernel struct{ rc syscall.RawConn }

func newLinkKernel(tc *net.TCPConn) linkKernel {
	if tc == nil {
		return nil
	}
	rc, err := tc.SyscallConn()
	if err != nil {
		return nil
	}
	k := &tcpKernel{rc: rc}
	if _, ok := k.info(); !ok {
		return nil
	}
	return k
}

func (k *tcpKernel) get(level, opt int, b []byte) (n int, err error) {
	size := uint32(len(b))
	cerr := k.rc.Control(func(fd uintptr) {
		if _, _, e := syscall.Syscall6(syscall.SYS_GETSOCKOPT, fd, uintptr(level), uintptr(opt), uintptr(unsafe.Pointer(&b[0])), uintptr(unsafe.Pointer(&size)), 0); e != 0 {
			err = e
		}
	})
	if cerr != nil {
		err = cerr
	}
	return int(size), err
}

func (k *tcpKernel) set(f func(fd int) error) (err error) {
	if cerr := k.rc.Control(func(fd uintptr) { err = f(int(fd)) }); cerr != nil {
		return cerr
	}
	return err
}

// info reads struct tcp_info (linux/tcp.h); its fields only ever got more.
func (k *tcpKernel) info() (in linkInfo, ok bool) {
	b := make([]byte, 256)
	if n, err := k.get(syscall.IPPROTO_TCP, tcpInfo, b); err != nil || n < tcpInfoEnough {
		return in, false
	}
	u32 := func(at int) int64 { return int64(binary.LittleEndian.Uint32(b[at:])) }
	u64 := func(at int) int64 { return int64(binary.LittleEndian.Uint64(b[at:])) }
	us := func(n int64) time.Duration { return time.Duration(n) * time.Microsecond }
	in = linkInfo{acked: u64(120), segs: u32(136), lost: u32(100), rtt: us(u32(68)), best: us(u32(148)), busy: us(u64(168)), short: us(u64(184))}
	var v [4]byte
	if _, err := k.get(syscall.SOL_SOCKET, syscall.SO_SNDBUF, v[:]); err == nil {
		in.buf = int(binary.LittleEndian.Uint32(v[:]))
	}
	return in, true
}

func (k *tcpKernel) control() string {
	b := make([]byte, controlNameMax)
	n, err := k.get(syscall.IPPROTO_TCP, tcpCongestion, b)
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(b[:n]), "\x00")
}

func (k *tcpKernel) setControl(name string) error {
	return k.set(func(fd int) error { return syscall.SetsockoptString(fd, syscall.IPPROTO_TCP, tcpCongestion, name) })
}

func (k *tcpKernel) offers(name string) bool { return systemOffers(name) }

// setBuffer: the kernel keeps twice the number it is given, for its own
// needs, and says it so.
func (k *tcpKernel) setBuffer(n int) error {
	return k.set(func(fd int) error { return syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, soSndBufForce, n/2) })
}
