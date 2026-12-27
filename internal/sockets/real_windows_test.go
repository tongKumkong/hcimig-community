package sockets

import (
	"errors"
	"net"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// On a real Windows (go test -c, and started there as an administrator): the ports that
// are open are those that Windows' own Get-NetUDPEndpoint and Get-NetTCPConnection name.
func TestTheOpenPortsOfARealWindows(t *testing.T) {
	ask := func(cmd string) []string {
		out, err := exec.Command("powershell", "-NoProfile", "-Command", cmd).Output()
		if err != nil {
			t.Skipf("Windows does not say: %v", err)
		}
		return strings.Fields(string(out))
	}
	ports := func() (tcp, udp map[string]bool, l []Port) {
		tcp, udp, l = map[string]bool{}, map[string]bool{}, Ports()
		for _, p := range l {
			if p.UDP {
				udp[strconv.Itoa(p.Port)] = true
			} else {
				tcp[strconv.Itoa(p.Port)] = true
			}
		}
		return tcp, udp, l
	}
	tcp, udp, all := ports()
	for _, c := range []struct {
		what, cmd string
		have      map[string]bool
	}{
		{"UDP", "(Get-NetUDPEndpoint | ? { $_.LocalAddress -notlike '127.*' -and $_.LocalAddress -ne '::1' }).LocalPort | sort -Unique", udp},
		{"TCP", "(Get-NetTCPConnection -State Listen | ? { $_.LocalAddress -notlike '127.*' -and $_.LocalAddress -ne '::1' }).LocalPort | sort -Unique", tcp},
	} {
		var missing, more []string
		says := map[string]bool{}
		for _, p := range ask(c.cmd) {
			if says[p] = true; !c.have[p] {
				missing = append(missing, p)
			}
		}
		for p := range c.have {
			if !says[p] {
				more = append(more, p)
			}
		}
		sort.Strings(more)
		t.Logf("%s: %d open by Windows' own list, %d by ours; only Windows: %v; only ours: %v", c.what, len(says), len(c.have), missing, more)
		if len(missing) > 0 {
			t.Errorf("%s: not found: %v", c.what, missing)
		}
	}
	for _, p := range all {
		if p.UDP {
			t.Logf("UDP %d: %s %v", p.Port, p.Service(), Names([]Port{p}))
			if p.Service() == "" && len(Names([]Port{p})) > 0 && strings.EqualFold(Names([]Port{p})[0], "svchost") {
				t.Errorf("UDP %d: the service is not named, only its host", p.Port)
			}
		}
	}
}

// On a real Windows, as an administrator: a connection that is closed by its row is over
// for the other end at once, and its program hears of it too.
func TestAConnectionOfARealWindowsIsClosed(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("tcp4", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	device, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	closed := false
	for _, r := range winRows(winTable(procTCPTable, inet, tcpConnections), 4, tcp4Row) {
		if _, w := winTCP(r); w.Own.String() == c.LocalAddr().String() && w.Far.String() == l.Addr().String() {
			closed = closeRow(r)
		}
	}
	if !closed {
		t.Fatal("Windows did not close it (is this an administrator?)")
	}
	for who, end := range map[string]net.Conn{"the other end": device, "the program": c} {
		end.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, err := end.Read(make([]byte, 1))
		var late net.Error
		if err == nil || errors.As(err, &late) && late.Timeout() {
			t.Errorf("%s does not hear that it is over: %v", who, err)
		}
		t.Logf("%s: %v", who, err)
	}
}
