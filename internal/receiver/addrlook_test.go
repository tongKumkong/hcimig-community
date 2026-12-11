package receiver

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

type lookProber struct {
	answers map[string]string // ip -> mac
	asked   []string
}

func (p *lookProber) Cards() ([]addrlook.Card, error) {
	return []addrlook.Card{{Name: "eth0", MAC: net.HardwareAddr{0xfe, 0xfc, 0xfe, 0, 0, 1}}}, nil
}
func (p *lookProber) Ask(c addrlook.Card, ips []net.IP, tries int, wait time.Duration) (map[string]net.HardwareAddr, error) {
	out := map[string]net.HardwareAddr{}
	for _, ip := range ips {
		p.asked = append(p.asked, ip.String())
		if m := p.answers[ip.String()]; m != "" {
			hw, _ := net.ParseMAC(m)
			out[ip.String()] = hw
		}
	}
	return out, nil
}

// The look runs after an adaptation that worked, only when the job asks,
// over the addresses the source reported, those the adaptation found in
// the copied system and those the manager adds; its lines end the log.
func TestWithAddrLook(t *testing.T) {
	m := &inventory.Machine{NICs: []inventory.NIC{{Name: "ens192", MAC: "00:50:56:aa:bb:01", Addrs: []string{"192.0.2.10/24"}}}}
	script := "[finalize] RESULT virtio=yes\n[finalize] RESULT addrs=192.0.2.10 198.51.100.7\n[finalize] RESULT warnings=0"
	fin := func(err error) FinalizeT {
		return func(tl *trace.Logger, m *inventory.Machine, targets []transfer.TargetInfo, opts map[string]string) (string, error) {
			return script, err
		}
	}

	// Not asked for: the log is the script's, nothing is sent.
	p := &lookProber{}
	out, err := WithAddrLook(fin(nil), p, nil)(nil, m, nil, map[string]string{})
	if err != nil || out != script || len(p.asked) != 0 {
		t.Fatalf("not asked for: %q %v %v", out, err, p.asked)
	}

	// An adaptation that failed: no look (the cutover does not go on).
	out, err = WithAddrLook(fin(errors.New("boom")), p, nil)(nil, m, nil, map[string]string{"addr_probe": "1"})
	if err == nil || out != script || len(p.asked) != 0 {
		t.Fatalf("after a failed adaptation: %q %v %v", out, err, p.asked)
	}

	// Asked for, nobody answers.
	out, err = WithAddrLook(fin(nil), p, nil)(nil, m, nil, map[string]string{"addr_probe": "1", "addr_probe_addrs": "203.0.113.5 192.0.2.10#0"})
	if err != nil || strings.Join(p.asked, " ") != "192.0.2.10 203.0.113.5" {
		t.Fatalf("asked: %v %v", p.asked, err)
	}
	if !strings.HasPrefix(out, script+"\n") || !strings.HasSuffix(out, "[finalize] RESULT addr-probe=clear 192.0.2.10#0=- 203.0.113.5=-\n") ||
		!strings.Contains(out, "[finalize] address look: nobody answered for 192.0.2.10, 203.0.113.5 on the new VM's network\n") {
		t.Fatalf("log:\n%s", out)
	}
	// A source that reported no address (read through its platform): the
	// addresses the adaptation found in the copied system are looked for.
	p = &lookProber{}
	bare := &inventory.Machine{NICs: []inventory.NIC{{Name: "Network adapter 1", MAC: "00:50:56:aa:bb:01"}}}
	out, _ = WithAddrLook(fin(nil), p, nil)(nil, bare, nil, map[string]string{"addr_probe": "1"})
	if strings.Join(p.asked, " ") != "192.0.2.10 198.51.100.7" || !strings.HasSuffix(out, "RESULT addr-probe=clear 192.0.2.10=- 198.51.100.7=-\n") {
		t.Fatalf("from the settings: %v\n%s", p.asked, out)
	}
	p = &lookProber{}
	if r, ok := addrlook.LastResult(out); !ok || r.Verdict != addrlook.Clear {
		t.Fatalf("the manager reads it back: %+v %v", r, ok)
	}

	// One answers: said with its MAC; the adaptation itself still worked.
	p = &lookProber{answers: map[string]string{"192.0.2.10": "00:50:56:aa:bb:01"}}
	out, err = WithAddrLook(fin(nil), p, nil)(nil, m, nil, map[string]string{"addr_probe": "1"})
	if err != nil || !strings.Contains(out, "192.0.2.10 ANSWERS on the new VM's network (card eth0) from the MAC address 00:50:56:aa:bb:01") ||
		!strings.HasSuffix(out, "RESULT addr-probe=answered 192.0.2.10#0=00:50:56:aa:bb:01@eth0\n") {
		t.Fatalf("answered: %v\n%s", err, out)
	}

	// No prober on this system: not known, never an error.
	out, err = WithAddrLook(fin(nil), nil, nil)(nil, m, nil, map[string]string{"addr_probe": "1"})
	if err != nil || !strings.Contains(out, "RESULT addr-probe=not-known") {
		t.Fatalf("no prober: %v\n%s", err, out)
	}

	// Nothing known of the source: said, nothing sent.
	p = &lookProber{}
	out, _ = WithAddrLook(func(*trace.Logger, *inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
		return "", nil
	}, p, nil)(nil, &inventory.Machine{}, nil, map[string]string{"addr_probe": "1"})
	if !strings.Contains(out, "RESULT addr-probe=none") || len(p.asked) != 0 {
		t.Fatalf("none: %s %v", out, p.asked)
	}
}

// The manager's order to look again: the addresses it names, the answer
// in the form its parser reads.
func TestLookAgain(t *testing.T) {
	p := &lookProber{answers: map[string]string{"198.51.100.7": "00:50:56:aa:bb:09"}}
	res := LookAgain(nil, p, "192.0.2.10#0 198.51.100.7", "1", func() []net.IP { return nil })
	if res != "answered 192.0.2.10#0=- 198.51.100.7=00:50:56:aa:bb:09@eth0" {
		t.Fatalf("%q", res)
	}
	if res := LookAgain(nil, &lookProber{}, "192.0.2.10#0", "1", nil); res != "clear 192.0.2.10#0=-" {
		t.Fatalf("%q", res)
	}
	if res := LookAgain(nil, &lookProber{}, "", "", nil); res != "none" {
		t.Fatalf("%q", res)
	}
}
