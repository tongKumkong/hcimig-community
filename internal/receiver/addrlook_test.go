package receiver

import (
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

type lookProber struct {
	answers map[string]string // ip -> mac
	mu      sync.Mutex
	asked   []string
}

// quiet is an adaptation that says nothing before its end.
func quiet(f FinalizeT) func(func(string)) FinalizeT {
	return func(func(string)) FinalizeT { return f }
}

func (p *lookProber) Cards() ([]addrlook.Card, error) {
	return []addrlook.Card{{Name: "eth0", MAC: net.HardwareAddr{0xfe, 0xfc, 0xfe, 0, 0, 1}}}, nil
}
func (p *lookProber) Ask(c addrlook.Card, ips []net.IP, tries int, wait time.Duration) (map[string]net.HardwareAddr, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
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
	out, err := WithAddrLook(quiet(fin(nil)), p, nil)(nil, m, nil, map[string]string{})
	if err != nil || out != script || len(p.asked) != 0 {
		t.Fatalf("not asked for: %q %v %v", out, err, p.asked)
	}

	// An adaptation that failed: no look (the cutover does not go on), though it was
	// asked beside it.
	out, err = WithAddrLook(quiet(fin(errors.New("boom"))), p, nil)(nil, m, nil, map[string]string{"addr_probe": "1"})
	if err == nil || out != script {
		t.Fatalf("after a failed adaptation: %q %v", out, err)
	}

	// Asked for, nobody answers.
	p = &lookProber{}
	out, err = WithAddrLook(quiet(fin(nil)), p, nil)(nil, m, nil, map[string]string{"addr_probe": "1", "addr_probe_addrs": "203.0.113.5 192.0.2.10#0"})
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
	out, _ = WithAddrLook(quiet(fin(nil)), p, nil)(nil, bare, nil, map[string]string{"addr_probe": "1"})
	if strings.Join(p.asked, " ") != "192.0.2.10 198.51.100.7" || !strings.HasSuffix(out, "RESULT addr-probe=clear 192.0.2.10=- 198.51.100.7=-\n") {
		t.Fatalf("from the settings: %v\n%s", p.asked, out)
	}
	p = &lookProber{}
	if r, ok := addrlook.LastResult(out); !ok || r.Verdict != addrlook.Clear {
		t.Fatalf("the manager reads it back: %+v %v", r, ok)
	}

	// A person gave the new VM another address: that one is looked for, not the
	// source's, which may answer (the source is on) and is no conflict.
	p = &lookProber{answers: map[string]string{"192.0.2.10": "00:50:56:aa:bb:01"}}
	was := script
	script = "[finalize] RESULT addrs=203.0.113.20\n[finalize] RESULT new-addrs=192.0.2.10=203.0.113.20"
	out, _ = WithAddrLook(quiet(fin(nil)), p, nil)(nil, m, nil, map[string]string{"addr_probe": "1", "addr_probe_addrs": "192.0.2.10#0"})
	if !strings.HasSuffix(out, "RESULT addr-probe=clear 203.0.113.20#0=-\n") {
		t.Fatalf("another address:\n%s", out)
	}
	script = was

	// One answers: said with its MAC; the adaptation itself still worked.
	p = &lookProber{answers: map[string]string{"192.0.2.10": "00:50:56:aa:bb:01"}}
	out, err = WithAddrLook(quiet(fin(nil)), p, nil)(nil, m, nil, map[string]string{"addr_probe": "1"})
	if err != nil || !strings.Contains(out, "192.0.2.10 ANSWERS on the new VM's network (card eth0) from the MAC address 00:50:56:aa:bb:01") ||
		!strings.HasSuffix(out, "RESULT addr-probe=answered 192.0.2.10#0=00:50:56:aa:bb:01@eth0\n") {
		t.Fatalf("answered: %v\n%s", err, out)
	}

	// No prober on this system: not known, never an error.
	out, err = WithAddrLook(quiet(fin(nil)), nil, nil)(nil, m, nil, map[string]string{"addr_probe": "1"})
	if err != nil || !strings.Contains(out, "RESULT addr-probe=not-known") {
		t.Fatalf("no prober: %v\n%s", err, out)
	}

	// Nothing known of the source: said, nothing sent.
	p = &lookProber{}
	out, _ = WithAddrLook(quiet(func(*trace.Logger, *inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
		return "", nil
	}), p, nil)(nil, &inventory.Machine{}, nil, map[string]string{"addr_probe": "1"})
	if !strings.Contains(out, "RESULT addr-probe=none") || len(p.asked) != 0 {
		t.Fatalf("none: %s %v", out, p.asked)
	}
}

// slowProber answers when its time has passed, as a card does. It counts the addresses that are
// asked for once the adaptation is over.
type slowProber struct {
	lookProber
	over  bool
	after []string
}

func (p *slowProber) Ask(c addrlook.Card, ips []net.IP, tries int, wait time.Duration) (map[string]net.HardwareAddr, error) {
	p.mu.Lock()
	if p.over {
		for _, ip := range ips {
			p.after = append(p.after, ip.String())
		}
	}
	p.mu.Unlock()
	time.Sleep(wait)
	return p.lookProber.Ask(c, ips, tries, wait)
}

// With the source off its users wait for the end of the adaptation, and nobody has to wait for
// the look after it: what is known before is asked beside it. The look says the same.
func TestTheLookIsMadeBesideTheAdaptation(t *testing.T) {
	was := addrlook.Wait
	addrlook.Wait = 20 * time.Millisecond
	defer func() { addrlook.Wait = was }()
	mc := func(addrs ...string) *inventory.Machine {
		return &inventory.Machine{NICs: []inventory.NIC{{Name: "ens192", MAC: "00:50:56:aa:bb:01", Addrs: addrs}}}
	}
	for _, c := range []struct {
		what    string
		m       *inventory.Machine
		line    string // of the adaptation while it works
		last    string // its last one
		answers map[string]string
		after   string // asked for after it
		said    string
	}{
		{"the source said its address", mc("192.0.2.10/24"), "", "RESULT addrs=192.0.2.10", nil, "", "clear 192.0.2.10#0=-"},
		{"read through its platform", mc(), `network: fixed settings found: "Ethernet0": address 192.0.2.10/24, gateway 192.0.2.1`, "RESULT addrs=192.0.2.10", nil, "", "clear 192.0.2.10=-"},
		{"named at the end only", mc(), "network: a route to 198.51.100.0/24", "RESULT addrs=192.0.2.10", nil, "192.0.2.10", "clear 192.0.2.10=-"},
		{"another one is named at the end", mc(), "RESULT addrs=192.0.2.10", "RESULT addrs=192.0.2.10 192.0.2.11", nil, "192.0.2.11", "clear 192.0.2.10=- 192.0.2.11=-"},
		{"somebody has it", mc("192.0.2.10/24"), "", "", map[string]string{"192.0.2.10": "00:50:56:aa:bb:09"}, "192.0.2.10", "answered 192.0.2.10#0=00:50:56:aa:bb:09@eth0"},
	} {
		t.Run(c.what, func(t *testing.T) {
			p := &slowProber{lookProber: lookProber{answers: c.answers}}
			out, err := WithAddrLook(func(said func(string)) FinalizeT {
				return func(*trace.Logger, *inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
					said(c.line)
					time.Sleep(5 * addrlook.Wait)
					p.mu.Lock()
					p.over = true
					p.mu.Unlock()
					said(c.last)
					return c.line + "\n" + c.last, nil
				}
			}, p, nil)(nil, c.m, nil, map[string]string{"addr_probe": "1"})
			if err != nil || !strings.HasSuffix(out, "RESULT addr-probe="+c.said+"\n") {
				t.Errorf("%v, said:\n%s", err, out)
			}
			if got := strings.Join(p.after, " "); got != c.after {
				t.Errorf("after the adaptation it asked for %q, want %q", got, c.after)
			}
		})
	}
}

// The manager's order to look again: the addresses it names, the answer
// in the form its parser reads.
func TestLookAgain(t *testing.T) {
	p := &lookProber{answers: map[string]string{"198.51.100.7": "00:50:56:aa:bb:09"}}
	res := LookAgain(nil, p, map[string]string{"addrs": "192.0.2.10#0 198.51.100.7", "cards": "1"}, func() []net.IP { return nil })
	if res != "answered 192.0.2.10#0=- 198.51.100.7=00:50:56:aa:bb:09@eth0" {
		t.Fatalf("%q", res)
	}
	if res := LookAgain(nil, &lookProber{}, map[string]string{"addrs": "192.0.2.10#0", "cards": "1"}, nil); res != "clear 192.0.2.10#0=-" {
		t.Fatalf("%q", res)
	}
	if res := LookAgain(nil, &lookProber{}, nil, nil); res != "none" {
		t.Fatalf("%q", res)
	}
	// Somebody answers: a warning when the source's address is looked for, and none when
	// the manager only wants to know which network this is.
	for what, warns := range map[string]bool{"": true, "network": false} {
		tl := trace.New(trace.Options{Stderr: io.Discard})
		p := &lookProber{answers: map[string]string{"192.0.2.1": "00:50:56:aa:bb:01"}}
		if res := LookAgain(tl, p, map[string]string{"addrs": "192.0.2.1#0", "cards": "1", "for": what}, nil); !strings.HasPrefix(res, "answered 192.0.2.1#0=00:50:56:aa:bb:01") {
			t.Fatalf("for=%q: %q", what, res)
		}
		said := false
		for _, e := range tl.Recent(50) {
			said = said || e.Level == trace.Warn
		}
		if said != warns {
			t.Errorf("for=%q: a warning is in the record: %v", what, said)
		}
	}
}

// twoCards is a new VM with a card for the copy beside its own; asked says on which card.
type twoCards struct{ lookProber }

func (p *twoCards) Cards() ([]addrlook.Card, error) {
	return []addrlook.Card{{Name: "eth0", MAC: net.HardwareAddr{0xfe, 0xfc, 0xfe, 0, 0, 1}}, {Name: "eth1", MAC: net.HardwareAddr{0xfe, 0xfc, 0xfe, 0, 0, 9}}}, nil
}
func (p *twoCards) Ask(c addrlook.Card, ips []net.IP, tries int, wait time.Duration) (map[string]net.HardwareAddr, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, c.Name)
	return nil, nil
}

// The network for the copies is not the system's: nobody is looked for there.
func TestNothingIsAskedOnTheCardForTheCopy(t *testing.T) {
	m := &inventory.Machine{NICs: []inventory.NIC{{Name: "ens192", MAC: "00:50:56:aa:bb:01", Addrs: []string{"192.0.2.10/24"}}, {Name: "ens224", MAC: "00:50:56:aa:bb:02"}}}
	fin := func(*trace.Logger, *inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
		return "", nil
	}
	for mac, want := range map[string]string{"": "eth0", "FE:FC:FE:00:00:01": "eth1", "fe:fc:fe:00:00:09": "eth0"} {
		p := &twoCards{}
		WithAddrLook(quiet(fin), p, nil)(nil, m, nil, map[string]string{"addr_probe": "1", "copy_mac": mac})
		// Beside the adaptation every card but the one for the copy is asked, in no order.
		p.mu.Lock()
		got := " " + strings.Join(p.asked, " ") + " "
		p.mu.Unlock()
		for _, card := range []string{"eth0", "eth1"} {
			if asked := strings.Contains(got, " "+card+" "); !asked && card == want || asked && card != want && mac != "" {
				t.Errorf("beside the adaptation, copy card %q: asked on%s, want %q", mac, got, want)
			}
		}
		p = &twoCards{}
		LookAgain(nil, p, map[string]string{"addrs": "192.0.2.10#0", "cards": "2", "copy_mac": mac}, nil)
		if got := strings.Join(p.asked, " "); got != want {
			t.Errorf("on the manager's order, copy card %q: asked on %q, want %q", mac, got, want)
		}
	}
}
