//go:build linux

package addrlook

import (
	"encoding/binary"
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

// packetAuxdata: PACKET_AUXDATA, which says of each frame what was taken out of it.
const packetAuxdata = 8

// inVLANs makes a socket on the card take the ARP frames of all VLANs and say of each which one
// it is from. A socket for ARP alone gets them too, without that: it has to be one for all
// frames, of which a filter leaves the ARP.
func inVLANs(fd, card int) error {
	arp := []syscall.SockFilter{
		*syscall.LsfStmt(syscall.BPF_LD|syscall.BPF_H|syscall.BPF_ABS, 12),
		*syscall.LsfJump(syscall.BPF_JMP|syscall.BPF_JEQ|syscall.BPF_K, etherARP, 0, 1),
		*syscall.LsfStmt(syscall.BPF_RET|syscall.BPF_K, 1600),
		*syscall.LsfStmt(syscall.BPF_RET|syscall.BPF_K, 0),
	}
	if err := syscall.AttachLsf(fd, arp); err != nil {
		return err
	}
	if err := syscall.SetsockoptInt(fd, syscall.SOL_PACKET, packetAuxdata, 1); err != nil {
		return err
	}
	// A card drops the frames of a VLAN that nobody told it of; this lets them in for as long as
	// the socket is open. struct packet_mreq: the card, what is asked, no address.
	mr := make([]byte, 16)
	binary.LittleEndian.PutUint32(mr, uint32(card))
	binary.LittleEndian.PutUint16(mr[4:], syscall.PACKET_MR_PROMISC)
	return syscall.SetsockoptString(fd, syscall.SOL_PACKET, syscall.PACKET_ADD_MEMBERSHIP, string(mr))
}

// vlanIn: the VLAN whose number a received frame had. The kernel takes it out of the frame and
// says it beside it (struct tpacket_auxdata). 0: none.
func vlanIn(aux []byte) int {
	l, _ := syscall.ParseSocketControlMessage(aux)
	for _, m := range l {
		if d := m.Data; m.Header.Level == syscall.SOL_PACKET && m.Header.Type == packetAuxdata && len(d) >= 18 && d[0]&0x10 != 0 { // TP_STATUS_VLAN_VALID
			return int(binary.LittleEndian.Uint16(d[16:])) & 0xfff
		}
	}
	return 0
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
func (p sysProber) Ask(c Card, ips []net.IP, tries int, wait time.Duration) (map[string]net.HardwareAddr, error) {
	out, _, err := p.Listen(c, ips, tries, wait)
	return out, err
}

// Listen (Listener).
func (sysProber) Listen(c Card, ips []net.IP, tries int, wait time.Duration) (out, wanted map[string]net.HardwareAddr, err error) {
	ifi, err := net.InterfaceByName(c.Name)
	if err != nil {
		return nil, nil, err
	}
	proto := htons(syscall.ETH_P_ARP)
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, 0) // it receives from Bind on
	if err != nil {
		return nil, nil, errors.New("no raw socket for ARP: " + err.Error())
	}
	defer syscall.Close(fd)
	takes := proto
	if len(c.Tags) > 0 {
		takes = htons(syscall.ETH_P_ALL)
		if err := inVLANs(fd, ifi.Index); err != nil {
			return nil, nil, errors.New("cannot ask in a VLAN: " + err.Error())
		}
	}
	if err := syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: takes, Ifindex: ifi.Index}); err != nil {
		return nil, nil, errors.New("cannot use the card for ARP: " + err.Error())
	}
	defer hold(c.Name, ips)()
	to := &syscall.SockaddrLinklayer{Protocol: proto, Ifindex: ifi.Index, Halen: 6}
	copy(to.Addr[:], etherBroadcast)
	if tries < 1 {
		tries = 1
	}
	gap := wait / time.Duration(tries+1)
	end := time.Now().Add(wait)
	next, sent := time.Now(), 0
	out, wanted = map[string]net.HardwareAddr{}, map[string]net.HardwareAddr{}
	buf, aux := make([]byte, 1600), make([]byte, 128)
	var sendErr error
	for time.Now().Before(end) && len(out) < len(ips) {
		if sent < tries && !time.Now().Before(next) {
			for _, ip := range ips {
				if _, ok := out[ip.To4().String()]; ok {
					continue
				}
				if f := inVLAN(Probe(c.MAC, ip), c.Tags[ip.To4().String()]); f != nil {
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
			return out, wanted, err
		}
		n, auxn, _, _, err := syscall.Recvmsg(fd, buf, aux, 0)
		if err != nil {
			if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK || err == syscall.EINTR {
				continue
			}
			return out, wanted, err
		}
		// The same address can be on a machine of another VLAN, which is not the one meant.
		vlan := vlanIn(aux[:auxn])
		if ip, mac, ok := Answer(buf[:n], c.MAC, ips); ok && vlan == c.Tags[ip.String()] {
			out[ip.String()] = mac
		} else if ip, mac, ok := wantedBy(buf[:n], c.MAC, ips); ok && vlan == c.Tags[ip.String()] {
			lowest(wanted, ip, mac)
		}
	}
	if len(out) == 0 && sendErr != nil {
		return out, wanted, errors.New("the question could not be sent: " + sendErr.Error())
	}
	return out, wanted, nil
}
