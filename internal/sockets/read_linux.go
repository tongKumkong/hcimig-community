package sockets

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Ports: those that this system has open to other machines.
func Ports() []Port { return PortsProc("/proc") }

// Conns calls each for every TCP connection with another machine.
func Conns(each func(Conn)) { ConnsProc("/proc", each) }

// HandOut: the range from which this system gives out ports by itself. A program that
// asked for "any port" has another one after the next start.
func HandOut(bool) (from, to int) { return HandOutProc("/proc") }

// HandOutProc: as the system below proc has it set.
func HandOutProc(proc string) (from, to int) {
	from, to = 32768, 60999
	b, err := os.ReadFile(filepath.Join(proc, "sys/net/ipv4/ip_local_port_range"))
	if f := strings.Fields(string(b)); err == nil && len(f) == 2 {
		a, err1 := strconv.Atoi(f[0])
		z, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil {
			from, to = a, z
		}
	}
	return from, to
}
