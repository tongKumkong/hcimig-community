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
// network cards whether the source's IPv4 addresses answer there. It is made
// at the end of a final copy's adaptation, when the manager asked for it
// (option addr_probe=1), and again on the manager's order "addr-probe". What
// is known earlier is asked beside the adaptation (addrlook.Ahead).
// It only asks (ARP probes of RFC 5227); nothing on the network, the
// source or the new VM's disks is changed, and it can never fail a
// cutover: what it cannot see it reports as "not known".

// FinalizeT is the adaptation step as transfer.Receiver takes it.
type FinalizeT = func(tl *trace.Logger, m *inventory.Machine, targets []transfer.TargetInfo, opts map[string]string) (string, error)

// WithAddrLook wraps an adaptation step: after an adaptation that worked,
// and when the job's options ask for it, the look is made and its lines
// are added to the adaptation's log, the "RESULT addr-probe=" line last.
// f gives the step, which tells said each line of its log as it comes. own
// gives this machine's own addresses (not asked for). Options read:
//
//	addr_probe=1        make the look
//	addr_probe_addrs    more addresses to look for ("192.0.2.10#0 192.0.2.11";
//	                    #N: the source's card), beside those the source
//	                    reported and those the adaptation found in the
//	                    copied system's settings ("RESULT addrs=")
//	copy_mac            the card this VM has for the copy alone: nothing is
//	                    asked on it
//
// An address that a person replaced for the new VM ("RESULT new-addrs=") is
// not looked for: the new one is.
func WithAddrLook(f func(said func(line string)) FinalizeT, p addrlook.Prober, own func() []net.IP) FinalizeT {
	return func(tl *trace.Logger, m *inventory.Machine, targets []transfer.TargetInfo, opts map[string]string) (string, error) {
		if opts["addr_probe"] != "1" {
			return f(nil)(tl, m, targets, opts)
		}
		p, more := addrlook.Without(p, opts["copy_mac"]), addrlook.ParseItems(opts["addr_probe_addrs"])
		var said func(string)
		if p != nil {
			early := &addrlook.Ahead{Prober: p}
			p = early
			var mine []net.IP
			if own != nil {
				mine = own()
			}
			said = func(line string) { early.Begin(addrlook.Named(line), mine) }
			early.Begin(append(addrlook.ItemsOf(m, ""), more...), mine)
		}
		out, err := f(said)(tl, m, targets, opts)
		if err != nil {
			return out, err
		}
		items := addrlook.ItemsOf(m, out)
		for _, it := range more {
			items = mergeItem(items, it)
		}
		items = addrlook.Renew(items, out)
		cards := 0
		if m != nil {
			cards = len(m.NICs)
		}
		r := lookFor(tl, p, items, cards, own, false)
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

// lookFor makes one look and records it in the trail. asks: only to know which
// network this is, so that an answer is nothing to warn of.
func lookFor(tl *trace.Logger, p addrlook.Prober, items []addrlook.Item, srcCards int, own func() []net.IP, asks bool) addrlook.Result {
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
	switch {
	case asks && r.Verdict != addrlook.NotKnown:
		sp.EndMsg(nil, msg)
	case r.Verdict == addrlook.Answered:
		// Not a failure of the step: the look worked and found something.
		tl.Event(trace.Warn, "address.look", msg, trace.F{"result": r.String()})
		sp.EndMsg(nil, "an address of the source answers on the new VM's network")
	case r.Verdict == addrlook.NotKnown:
		sp.Skip(msg)
	default:
		sp.EndMsg(nil, msg)
	}
	return r
}

// LookAgain makes the look the manager ordered (order "addr-probe") with its
// options: addrs as addrlook.FormatItems writes them, cards the number of the
// source's network cards, copy_mac as above, for=network where it asks which
// network this is. The text returned is addrlook.Result's.
func LookAgain(tl *trace.Logger, p addrlook.Prober, opts map[string]string, own func() []net.IP) string {
	n, _ := strconv.Atoi(opts["cards"])
	return lookFor(tl, addrlook.Without(p, opts["copy_mac"]), addrlook.ParseItems(opts["addrs"]), n, own, opts["for"] == "network").String()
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
