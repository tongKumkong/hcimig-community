package source

import (
	"context"
	"encoding/binary"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"hcimig/internal/inventory"
)

var procGetExtendedTCPTable = syscall.NewLazyDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

// localListens: the TCP ports this Windows serves to others, from its own
// table of listeners. Nothing is connected to.
func localListens() []inventory.Listen {
	procs := processes()
	serviceOf := serviceFinder(procs, servicePIDs(), startedAt)
	var all []inventory.Listen
	add := func(loopback bool, port, pid uint32) {
		if loopback {
			return
		}
		// The port stands in network byte order in the low 16 bits.
		l := inventory.Listen{Port: int(port&0xff)<<8 | int(port>>8&0xff), By: procs[pid].name}
		if !strings.EqualFold(l.By, "svchost") { // Windows' own services
			// The service first: one may have its program in a person's
			// session.
			if l.Unit = serviceOf(pid); l.Unit == "" {
				if s := sessionOf(pid); s != 0 {
					l.Unit = "session-" + strconv.Itoa(int(s))
				}
			}
		}
		all = append(all, l)
	}
	for _, r := range tcpRows(inet, ownerPIDListener, 24) { // state, address, port, remote address, remote port, pid
		add(r[4] == 127, binary.LittleEndian.Uint32(r[8:]), binary.LittleEndian.Uint32(r[20:]))
	}
	for _, r := range tcpRows(inet6, ownerPIDListener, 56) { // address (16), scope, port, remote address (16), scope, port, state, pid
		lo := r[15] == 1
		for _, b := range r[:15] {
			lo = lo && b == 0
		}
		add(lo, binary.LittleEndian.Uint32(r[20:]), binary.LittleEndian.Uint32(r[52:]))
	}
	from, to := dynamicPorts()
	return inventory.FixedListens(all, from, to)
}

const (
	inet, inet6 = 2, 23
	// TCP_TABLE_CLASS: what listens, and what is connected.
	ownerPIDListener, ownerPIDConnections = 3, 4
)

// tcpRows asks for the listeners or the connections of one address family:
// rows of size bytes each. nil: the call failed, or there are none.
func tcpRows(family, class, size uintptr) (rows [][]byte) {
	if procGetExtendedTCPTable.Find() != nil {
		return nil
	}
	n := uint32(16 << 10)
	for i := 0; i < 5; i++ {
		buf := make([]byte, n)
		r, _, _ := procGetExtendedTCPTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)), 0, family, class, 0)
		if r == uintptr(syscall.ERROR_INSUFFICIENT_BUFFER) {
			continue // n is what it takes now
		}
		if r != 0 {
			return nil
		}
		b := buf[4:]
		for c := binary.LittleEndian.Uint32(buf); c > 0 && uintptr(len(b)) >= size; c-- {
			rows = append(rows, b[:size])
			b = b[size:]
		}
		return rows
	}
	return nil
}

// processes: the running programs by process id, all from one snapshot.
func processes() map[uint32]proc {
	out := map[uint32]proc{}
	h, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return out
	}
	defer syscall.CloseHandle(h)
	var e syscall.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = syscall.Process32First(h, &e); err == nil; err = syscall.Process32Next(h, &e) {
		n := syscall.UTF16ToString(e.ExeFile[:])
		if strings.HasSuffix(strings.ToLower(n), ".exe") {
			n = n[:len(n)-4]
		}
		out[e.ProcessID] = proc{name: n, parent: e.ParentProcessID}
	}
	return out
}

// startedAt: when a process was created, in units of 100 ns; false where
// Windows does not say it.
func startedAt(pid uint32) (int64, bool) {
	const queryLimited = 0x1000 // PROCESS_QUERY_LIMITED_INFORMATION, from Windows Vista on
	h, err := syscall.OpenProcess(queryLimited, false, pid)
	if err != nil {
		return 0, false
	}
	defer syscall.CloseHandle(h)
	var created, ended, kernel, user syscall.Filetime
	if syscall.GetProcessTimes(h, &created, &ended, &kernel, &user) != nil {
		return 0, false
	}
	return int64(created.HighDateTime)<<32 | int64(created.LowDateTime), true
}

var (
	dynamicOnce sync.Once
	dynamicFrom = 49152
	dynamicTo   = 65535
)

// dynamicPorts: the range from which Windows hands out ports by itself.
// 49152 to 65535 unless somebody changed it (Exchange's setup makes it start
// at 6005). Asked once: netsh only shows it.
func dynamicPorts() (from, to int) {
	dynamicOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "netsh", "int", "ipv4", "show", "dynamicport", "tcp")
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
			dynamicFrom, dynamicTo = n[0], n[0]+n[1]-1
		}
	})
	return dynamicFrom, dynamicTo
}
