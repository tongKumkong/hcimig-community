//go:build linux

package addrlook

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// System is the prober of this system: raw ARP on its wired cards.
func System() Prober { return sysProber{} }

type sysProber struct{}

func htons(v uint16) uint16 { return v<<8 | v>>8 }

// Cards: the wired cards (those with a device behind them, as the guest
// adaptation lists them), sorted by where the device sits in the machine.
func (sysProber) Cards() ([]Card, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	type entry struct {
		path string
		c    Card
	}
	var es []entry
	for _, i := range ifs {
		dev := "/sys/class/net/" + i.Name + "/device"
		if _, err := os.Stat(dev); err != nil || len(i.HardwareAddr) != 6 {
			continue
		}
		p, err := filepath.EvalSymlinks(dev)
		if err != nil {
			p = dev
		}
		c := Card{Name: i.Name, MAC: i.HardwareAddr}
		switch {
		case i.Flags&net.FlagUp == 0:
			c.Down = "the card is not switched on in the boot image"
		case carrier(i.Name) == "0":
			c.Down = "the card has no link"
		}
		es = append(es, entry{p, c})
	}
	sort.Slice(es, func(a, b int) bool { return es[a].path < es[b].path })
	var out []Card
	for _, e := range es {
		out = append(out, e.c)
	}
	return out, nil
}

func carrier(name string) string {
	b, err := os.ReadFile("/sys/class/net/" + name + "/carrier")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Ask sends the probe for every address tries times, spread over wait, and
// collects the answers until wait has passed.
func (sysProber) Ask(c Card, ips []net.IP, tries int, wait time.Duration) (map[string]net.HardwareAddr, error) {
	ifi, err := net.InterfaceByName(c.Name)
	if err != nil {
		return nil, err
	}
	proto := htons(syscall.ETH_P_ARP)
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, int(proto))
	if err != nil {
		return nil, errors.New("no raw socket for ARP: " + err.Error())
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: proto, Ifindex: ifi.Index}); err != nil {
		return nil, errors.New("cannot use the card for ARP: " + err.Error())
	}
	to := &syscall.SockaddrLinklayer{Protocol: proto, Ifindex: ifi.Index, Halen: 6}
	copy(to.Addr[:], etherBroadcast)
	if tries < 1 {
		tries = 1
	}
	gap := wait / time.Duration(tries+1)
	end := time.Now().Add(wait)
	next, sent := time.Now(), 0
	out := map[string]net.HardwareAddr{}
	buf := make([]byte, 1600)
	var sendErr error
	for time.Now().Before(end) && len(out) < len(ips) {
		if sent < tries && !time.Now().Before(next) {
			for _, ip := range ips {
				if _, ok := out[ip.To4().String()]; ok {
					continue
				}
				if f := Probe(c.MAC, ip); f != nil {
					if err := syscall.Sendto(fd, f, 0, to); err != nil {
						sendErr = err
					}
				}
			}
			sent++
			next = time.Now().Add(gap)
		}
		till := end
		if sent < tries && next.Before(till) {
			till = next
		}
		d := time.Until(till)
		if d < time.Millisecond {
			d = time.Millisecond
		}
		tv := syscall.NsecToTimeval(d.Nanoseconds())
		if err := syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv); err != nil {
			return out, err
		}
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK || err == syscall.EINTR {
				continue
			}
			return out, err
		}
		if ip, mac, ok := Answer(buf[:n], c.MAC, ips); ok {
			out[ip.String()] = mac
		}
	}
	if len(out) == 0 && sendErr != nil {
		return out, errors.New("the question could not be sent: " + sendErr.Error())
	}
	return out, nil
}
