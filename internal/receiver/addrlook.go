package receiver

import (
	"net"
	"strconv"
	"strings"

	"hcimig/internal/addrlook"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// The address look (internal/addrlook): before a new VM is started with
// the system of its source, the boot image in it asks on the VM's own
// network cards whether the source's IPv4 addresses answer there. It runs
// at the end of a final copy's adaptation, when the manager asked for it
// (option addr_probe=1), and again on the manager's order "addr-probe".
// It only asks (ARP probes of RFC 5227); nothing on the network, the
// source or the new VM's disks is changed, and it can never fail a
// cutover: what it cannot see it reports as "not known".

// FinalizeT is the adaptation step as transfer.Receiver takes it.
type FinalizeT = func(tl *trace.Logger, m *inventory.Machine, targets []transfer.TargetInfo, opts map[string]string) (string, error)

// WithAddrLook wraps an adaptation step: after an adaptation that worked,
// and when the job's options ask for it, the look is made and its lines
// are added to the adaptation's log, the "RESULT addr-probe=" line last.
// own gives this machine's own addresses (not asked for). Options read:
//
//	addr_probe=1        make the look
//	addr_probe_addrs    more addresses to look for ("192.0.2.10#0 192.0.2.11";
//	                    #N: the source's card), beside those the source
//	                    reported and those the adaptation found in the
//	                    copied system's settings ("RESULT addrs=")
func WithAddrLook(f FinalizeT, p addrlook.Prober, own func() []net.IP) FinalizeT {
	return func(tl *trace.Logger, m *inventory.Machine, targets []transfer.TargetInfo, opts map[string]string) (string, error) {
		out, err := f(tl, m, targets, opts)
		if err != nil || opts["addr_probe"] != "1" {
			return out, err
		}
		items := addrlook.ItemsOf(m, out)
		for _, it := range addrlook.ParseItems(opts["addr_probe_addrs"]) {
			items = mergeItem(items, it)
		}
		cards := 0
		if m != nil {
			cards = len(m.NICs)
		}
		r := lookFor(tl, p, items, cards, own)
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		for _, l := range r.Lines() {
			out += "[finalize] " + l + "\n"
		}
		return out, nil
	}
}

func mergeItem(items []addrlook.Item, it addrlook.Item) []addrlook.Item {
	for i := range items {
		if items[i].IP == it.IP {
			if items[i].Card < 0 {
				items[i].Card = it.Card
			}
			return items
		}
	}
	return append(items, it)
}

// lookFor makes one look and records it in the trail.
func lookFor(tl *trace.Logger, p addrlook.Prober, items []addrlook.Item, srcCards int, own func() []net.IP) addrlook.Result {
	sp := tl.Step("address.look", trace.F{"addresses": addrlook.FormatItems(items), "source_cards": srcCards})
	var mine []net.IP
	if own != nil {
		mine = own()
	}
	r := addrlook.Look(p, items, srcCards, mine)
	sp.Set("verdict", r.Verdict)
	sp.Set("result", r.String())
	lines := r.Lines()
	msg := strings.Join(lines[:len(lines)-1], "; ")
	switch r.Verdict {
	case addrlook.Answered:
		// Not a failure of the step: the look worked and found something.
		tl.Event(trace.Warn, "address.look", msg, trace.F{"result": r.String()})
		sp.EndMsg(nil, "an address of the source answers on the new VM's network")
	case addrlook.NotKnown:
		sp.Skip(msg)
	default:
		sp.EndMsg(nil, msg)
	}
	return r
}

// LookAgain makes the look the manager ordered (order "addr-probe"):
// addrs as addrlook.FormatItems writes them, cards the number of the
// source's network cards. The text returned is addrlook.Result's.
func LookAgain(tl *trace.Logger, p addrlook.Prober, addrs, cards string, own func() []net.IP) string {
	n, _ := strconv.Atoi(cards)
	return lookFor(tl, p, addrlook.ParseItems(addrs), n, own).String()
}

// OwnIPs are this machine's own IPv4 addresses.
func OwnIPs() []net.IP {
	var out []net.IP
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			out = append(out, n.IP)
		}
	}
	return out
}
