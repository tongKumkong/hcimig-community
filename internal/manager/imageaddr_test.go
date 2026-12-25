package manager

import (
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// A machine started from the hcimig image reports the address the image
// holds, not its own. That address answering is no reason to hold the
// cutover, another machine at the machine's own address is, and the look
// after the start goes to its own. Until 2026-12-24 the default cutover of
// such a machine was held for the image's address, nobody asked for the real
// one, and a healthy new VM "needed a look".
func TestTheAddressOfTheImageIsNotTheMachines(t *testing.T) {
	const img, own = "192.0.2.77", "192.0.2.10"
	read := "[finalize] RESULT os=linux|Rocky Linux 8.10\n[finalize] RESULT addrs=" + own + "\n"
	dhcp := "[finalize] RESULT os=linux|Rocky Linux 8.10\n"
	c := newAddrCase(t)
	for _, x := range []struct {
		name, log, answers string
		keepMAC            bool
		held               bool
		target             string // where the look after the start goes
	}{
		{"image", read, img + "#0=" + srcMAC + "@eth0 " + own + "=-", false, false, own},
		{"third", read, img + "#0=" + srcMAC + "@eth0 " + own + "=" + otherMAC + "@eth0", false, true, own},
		{"dhcp", dhcp, img + "#0=" + srcMAC + "@eth0", false, false, ""},
		{"mackept", dhcp, img + "#0=" + srcMAC + "@eth0", true, true, ""}, // the DHCP server gives this card the same address
		{"notread", "", img + "#0=" + srcMAC + "@eth0", false, true, ""},  // its settings were not read: the image may have been given the machine's own
	} {
		j, src, _ := c.job(x.name, "linux", "clear "+own+"#0=-", nil)
		c.m.mu.Lock()
		src.Machine.BootImage = true
		src.Machine.NICs = []inventory.NIC{{Name: "eth0", MAC: srcMAC, Addrs: []string{img + "/24"}}}
		c.m.cutoverBegins(j)
		c.m.answerBeforeStart(j)
		j.SourceHold, j.State, j.KeepMAC = nil, "cutover", x.keepMAC
		p := &j.Passes[len(j.Passes)-1]
		p.Finalize = x.log + "[finalize] RESULT addr-probe=answered " + x.answers + "\n"
		p.Network = networkResult(p.Finalize)
		held, last := c.m.addrCheck(j, p, src), j.Log[len(j.Log)-1]
		if held != x.held || (!held && !strings.Contains(last, "no conflict: the hcimig image on the old machine")) {
			t.Errorf("%s: held %v, want %v (%q)", x.name, held, x.held, last)
		}
		if j.AnswerBefore != nil {
			t.Errorf("%s: the image was looked at before the cutover: %+v", x.name, j.AnswerBefore)
		}
		if got, _, _ := c.m.answerTargetFrom(j); got != x.target {
			t.Errorf("%s: the look after the start goes to %q, want %q", x.name, got, x.target)
		}
		if x.target != "" {
			if nics := c.m.reportOf(j).NICs; len(nics) != 1 || !strings.HasSuffix(nics[0], own) {
				t.Errorf("%s: the report's cards: %q", x.name, nics)
			}
			src.Machine.NICs = append(src.Machine.NICs, inventory.NIC{Name: "eth1", MAC: otherMAC})
			s := c.m.handoffOf(j).Source
			if len(s.Cards) != 2 || len(s.Cards[0].Addrs)+len(s.Cards[1].Addrs) != 0 || strings.Join(s.Addrs, ",") != own {
				t.Errorf("%s: the hand-off of a machine with two cards: %+v", x.name, s)
			}
		}
		c.m.mu.Unlock()
	}
}
