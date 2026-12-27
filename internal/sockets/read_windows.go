package sockets

import (
	"context"
	"os/exec"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	iphlpapi             = syscall.NewLazyDLL("iphlpapi.dll")
	advapi32             = syscall.NewLazyDLL("advapi32.dll")
	procTCPTable         = iphlpapi.NewProc("GetExtendedTcpTable")
	procUDPTable         = iphlpapi.NewProc("GetExtendedUdpTable")
	procModuleOfUDPEntry = iphlpapi.NewProc("GetOwnerModuleFromUdpEntry")
	procModuleOfUDP6     = iphlpapi.NewProc("GetOwnerModuleFromUdp6Entry")
)

const (
	inet, inet6 = 2, 23
	// TCP_TABLE_CLASS: what listens, and what is connected, with the process.
	tcpListeners, tcpConnections = 3, 4
	udpModules                   = 2 // UDP_TABLE_CLASS: with the module
)

// Ports: those that this system has open to other machines.
func Ports() (out []Port) {
	out = winPorts(out, winRows(winTable(procTCPTable, inet, tcpListeners), 4, tcp4Row), false)
	out = winPorts(out, winRows(winTable(procTCPTable, inet6, tcpListeners), 4, tcp6Row), false)
	out = winPorts(out, winRows(winTable(procUDPTable, inet, udpModules), 8, udp4Row), true)
	return winPorts(out, winRows(winTable(procUDPTable, inet6, udpModules), 8, udp6Row), true)
}

// Conns calls each for every TCP connection with another machine.
func Conns(each func(Conn)) {
	winConns(winRows(winTable(procTCPTable, inet, tcpConnections), 4, tcp4Row), each)
	winConns(winRows(winTable(procTCPTable, inet6, tcpConnections), 4, tcp6Row), each)
}

// winTable asks for one table. nil: the call failed.
func winTable(p *syscall.LazyProc, family, class uintptr) []byte {
	if p.Find() != nil {
		return nil
	}
	n := uint32(16 << 10)
	for i := 0; i < 5; i++ {
		buf := make([]uint64, n/8+1) // the rows hold numbers of eight bytes
		r, _, _ := p.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)), 0, family, class, 0)
		if r == uintptr(syscall.ERROR_INSUFFICIENT_BUFFER) {
			n += n / 8 // it says what it takes now; a busy server has more a moment later
			continue
		}
		if r != 0 {
			return nil
		}
		return unsafe.Slice((*byte)(unsafe.Pointer(&buf[0])), len(buf)*8)
	}
	return nil
}

// Service: the service that opened a UDP port, where its process is one in which many
// run (svchost); "" where Windows does not say.
func (p Port) Service() string {
	call := procModuleOfUDPEntry
	if len(p.row) == udp6Row {
		call = procModuleOfUDP6
	}
	if len(p.row) == 0 || call.Find() != nil {
		return ""
	}
	// Windows asks its service manager through this one, and does not load it for that:
	// "module not found" (126) for every service in a program that has not used it yet
	// (seen on Server 2025, where netstat -b names them).
	advapi32.Load()
	buf := make([]uint64, 512)
	n := uint32(len(buf) * 8)
	if r, _, _ := call.Call(uintptr(unsafe.Pointer(&p.row[0])), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); r != 0 {
		return ""
	}
	name := *(**uint16)(unsafe.Pointer(&buf[0])) // it points into buf
	if name == nil {
		return ""
	}
	var s []uint16
	for ; *name != 0 && len(s) < 256; name = (*uint16)(unsafe.Add(unsafe.Pointer(name), 2)) {
		s = append(s, *name)
	}
	return syscall.UTF16ToString(s)
}

var handOut [2]struct {
	once     sync.Once
	from, to int
}

// HandOut: the range from which Windows gives out TCP or UDP ports by itself. A program
// that asked for "any port" has another one after the next start. 49152 to 65535 unless
// somebody changed it (Exchange's setup makes it start at 6005). Asked once: netsh only
// shows it.
func HandOut(udp bool) (from, to int) {
	h, proto := &handOut[0], "tcp"
	if udp {
		h, proto = &handOut[1], "udp"
	}
	h.once.Do(func() {
		h.from, h.to = 49152, 65535
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "netsh", "int", "ipv4", "show", "dynamicport", proto)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		b, err := cmd.Output()
		if err != nil {
			return
		}
		// The words are in the system's language, the two numbers are not:
		// the first port and how many.
		var n []int
		for _, s := range regexp.MustCompile(`:\s*([0-9]+)\s`).FindAllStringSubmatch(string(b)+"\n", -1) {
			v, _ := strconv.Atoi(s[1])
			n = append(n, v)
		}
		if len(n) == 2 && n[0] > 0 && n[1] > 0 && n[0]+n[1] <= 65536 {
			h.from, h.to = n[0], n[0]+n[1]-1
		}
	})
	return h.from, h.to
}
