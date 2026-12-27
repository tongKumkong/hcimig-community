package proto

import (
	"net"
	"syscall"
	"time"
	"unsafe"
)

var (
	iphlpapi            = syscall.NewLazyDLL("iphlpapi.dll")
	procSetPerTCPEStats = iphlpapi.NewProc("SetPerTcpConnectionEStats")
	procGetPerTCPEStats = iphlpapi.NewProc("GetPerTcpConnectionEStats")
)

// roundTrip returns what says how long the round trip of tc takes now, and the
// shortest one it has had; nil: the system does not say it. Windows 10 and
// Server 2016 say it of any connection (SIO_TCP_INFO); before, the system has to
// be told to count for this one connection (as administrator).
func roundTrip(tc *net.TCPConn) func() (now, least time.Duration, ok bool) {
	if f := socketInfo(tc); f != nil {
		return f
	}
	return pathStats(tc)
}

func socketInfo(tc *net.TCPConn) func() (now, least time.Duration, ok bool) {
	const sioTCPInfo = 0xD8000027 // mstcpip.h
	rc, err := tc.SyscallConn()
	if err != nil {
		return nil
	}
	ask := func() (now, least time.Duration, ok bool) {
		var version, n uint32
		var b [11]uint64 // TCP_INFO_v0
		var err error
		cerr := rc.Control(func(fd uintptr) {
			err = syscall.WSAIoctl(syscall.Handle(fd), sioTCPInfo, (*byte)(unsafe.Pointer(&version)), uint32(unsafe.Sizeof(version)),
				(*byte)(unsafe.Pointer(&b[0])), uint32(unsafe.Sizeof(b)), &n, nil, 0)
		})
		if cerr != nil || err != nil || n < 28 {
			return 0, 0, false
		}
		v := (*[22]uint32)(unsafe.Pointer(&b[0]))
		return time.Duration(v[5]) * time.Microsecond, time.Duration(v[6]) * time.Microsecond, true
	}
	if _, _, ok := ask(); !ok {
		return nil
	}
	return ask
}

func pathStats(tc *net.TCPConn) func() (now, least time.Duration, ok bool) {
	const path = 3 // TcpConnectionEstatsPath (tcpestats.h)
	row, ok := tcpRow(tc.LocalAddr(), tc.RemoteAddr())
	if !ok || procSetPerTCPEStats.Find() != nil || procGetPerTCPEStats.Find() != nil {
		return nil
	}
	on := byte(1)
	if r, _, _ := procSetPerTCPEStats.Call(uintptr(unsafe.Pointer(&row[0])), path, uintptr(unsafe.Pointer(&on)), 0, 1, 0); r != 0 {
		return nil
	}
	return func() (now, least time.Duration, ok bool) {
		var b [40]uint32 // TCP_ESTATS_PATH_ROD_v0
		r, _, _ := procGetPerTCPEStats.Call(uintptr(unsafe.Pointer(&row[0])), path, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&b[0])), 0, unsafe.Sizeof(b))
		return time.Duration(b[27]) * time.Millisecond, time.Duration(b[30]) * time.Millisecond, r == 0
	}
}

// tcpRow is MIB_TCPROW of a connection (tcpmib.h); false: not over IPv4.
func tcpRow(local, remote net.Addr) (row [5]uint32, ok bool) {
	const established = 5
	row[0] = established
	for i, a := range []net.Addr{local, remote} {
		t, _ := a.(*net.TCPAddr)
		if t == nil || t.IP.To4() == nil {
			return row, false
		}
		ip, port := t.IP.To4(), t.Port
		// Both as they go over the network.
		row[1+2*i] = uint32(ip[0]) | uint32(ip[1])<<8 | uint32(ip[2])<<16 | uint32(ip[3])<<24
		row[2+2*i] = uint32(port>>8) | uint32(port&0xff)<<8
	}
	return row, true
}
