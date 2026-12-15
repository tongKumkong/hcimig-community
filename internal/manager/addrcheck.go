package manager

// The address look before a new VM is started (2026-12-10).
//
// A cutover with the defaults leaves the source running and starts the new
// VM beside it: two machines with one name and, where the address is fixed
// or the card keeps its MAC address, one address. Until this file the only
// thing between that and production was a warning line. Now the boot image
// in the new VM asks, at the end of the final copy's adaptation and on the
// VM's own network cards, whether the source's IPv4 addresses answer there
// (internal/addrlook: ARP probes that change nothing), and says so in the
// adaptation's log ("RESULT addr-probe=..."). The manager reads that line
// before anything is switched:
//
//   - nobody answers: the cutover goes on, one quiet line in the record;
//   - it could not be seen (an image from before the look, a card without
//     a link, a source that named no address): the cutover goes on as it
//     always did, and the record says that nothing was seen and why;
//   - an address answers: the cutover stops here and waits for a person
//     (Job.SourceHold with Why "address"). The new VM is NOT switched to
//     its own disk and NOT started, and nothing is done to the source: the
//     boot image keeps running in the new VM, so that it can look again.
//     The person takes the other machine off the network and chooses
//     "Look again and start"; or starts the new VM on their own word; or,
//     where the platform can, starts it with its cards disconnected; or
//     cuts over again (a new final copy, which looks anew).
//
// One answer is expected and does not stop anything: the source's own card
// answering while the cutover is about to shut the source down or to take
// it off the network itself. The new VM is then started only when the
// source is confirmed off, as before (startDestination).
//
// A person's settings: address_check=warn for one machine (look and say,
// but start all the same: a network where every address answers, such as
// one with proxy ARP, or an address that is shared on purpose), =off (do
// not look), and the same switch for the whole manager in Settings.
// Nothing here can fail a cutover or hold one on what it could not see.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/dest"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// AddrLookWait: how long the boot image may take to answer the order to
// look again (it polls the manager every few seconds and the look itself
// takes about two): after that the look counts as not answered.
var AddrLookWait = 60 * time.Second

// addrMode is what the job does with the look: "hold" (the default: an
// address that answers stops the cutover), "warn" (it is said, and the new
// VM is started all the same) or "off" (no look). m.mu held.
func (m *Manager) addrMode(j *Job) string {
	switch v := j.Params["address_check"]; v {
	case "hold", "warn", "off":
		return v
	}
	if m.Options.NoAddressCheck {
		return "off"
	}
	return "hold"
}

// sourceMACs are the MAC addresses of the source's own cards, lower case.
func sourceMACs(src *Node) map[string]bool {
	out := map[string]bool{}
	if src == nil || src.Machine == nil {
		return out
	}
	for _, n := range src.Machine.NICs {
		if mac := strings.ToLower(strings.TrimSpace(n.MAC)); mac != "" {
			out[strings.ReplaceAll(mac, "-", ":")] = true
		}
	}
	return out
}

// addrAnswers are the addresses of a look that answered, each marked when
// it was one of the source's own cards that did.
func addrAnswers(r addrlook.Result, src *Node) []AddrAnswer {
	own := sourceMACs(src)
	var out []AddrAnswer
	for _, f := range r.Found {
		if f.MAC != "" {
			out = append(out, AddrAnswer{IP: f.IP, MAC: f.MAC, Card: f.Iface, Source: own[strings.ToLower(f.MAC)]})
		}
	}
	return out
}

// lookNets names what the look saw: the new VM's network, by name where
// the record has one. The look is made from the new VM's own cards; it
// sees nothing else (lab, 2026-12-11: rated "Checked" for a Hyper-V
// source on an internal switch the look could never see). m.mu held.
func (m *Manager) lookNets(j *Job) string {
	var nets []string
	add := func(id string) {
		if n := m.netName(j, id); n != "" && !contains(nets, n) {
			nets = append(nets, n)
		}
	}
	if mw := j.Made; mw != nil {
		for _, n := range mw.Networks {
			add(n)
		}
	}
	if d := m.Dests[j.Destination]; len(nets) == 0 && d != nil {
		add(d.Params["network"])
	}
	if len(nets) == 0 {
		return "the new VM's network"
	}
	return "the new VM's network (" + strings.Join(nets, ", ") + ")"
}

// lookUnseen: what a look that found nobody does not say. A source still
// running on its network that did not answer either is on a network the
// look cannot see; a source that was off for the look says nothing about
// that. m.mu held.
func (m *Manager) lookUnseen(j *Job, src *Node, seen bool) string {
	switch {
	case seen:
		return ". A card of the source itself answered an earlier look of this cutover, so the look sees the source's own network: the source is not on it now"
	case j.SrcOffFirst || j.SrcNetOffFirst:
		return ". The source was off its network for this look, so the look says only that no other machine there holds these addresses, not whether the source's own network is the same one"
	case j.SrcWasOff && j.SrcStarted == nil:
		// Off already before the final copy, not by hcimig (the lab,
		// release 145: "the source was still on its network").
		return ". The source was off for this look (it was off already before the final copy), so the look says only that no other machine there holds these addresses, not whether the source's own network is the same one"
	case src != nil && src.Machine != nil && src.Machine.BootImage:
		return "" // the source runs hcimig's boot image: its own system holds no address now
	case j.after() == "keep" || j.after() == "shutdown" || j.after() == "disconnect":
		return ". The source was still on its network and none of its cards answered: the source's own network was not visible to the look, which says only that nobody on the new VM's network holds these addresses"
	}
	return ""
}

// anySource: one of the answers is a card of the source itself.
func anySource(as []AddrAnswer) bool {
	for _, a := range as {
		if a.Source {
			return true
		}
	}
	return false
}

// addrLooked lists the addresses of a look, for the record.
func addrLooked(r addrlook.Result) string {
	var ips []string
	for _, f := range r.Found {
		ips = append(ips, f.IP)
	}
	return strings.Join(ips, ", ")
}

// addrWho names who answered, for people: "192.0.2.10 answers from
// 00:50:56:aa:bb:01, a network card of the source itself".
func addrWho(as []AddrAnswer) string {
	var b []string
	for _, a := range as {
		who := "which is not a card of the source: another machine holds this address"
		if a.Source {
			who = "a network card of the source itself"
		}
		b = append(b, fmt.Sprintf("%s answers from %s, %s", a.IP, a.MAC, who))
	}
	return strings.Join(b, "; ")
}

// awayWhy: why an answer on the copy's network does not stop a new VM that
// goes to a tenant's subnet (the lab, 2026-12-15: a Windows with
// 192.0.2.10 going to 198.51.100.24 was held for its own old address).
const awayWhy = ". That is no conflict: the new VM goes to a subnet of the SCP tenant that does not contain this address"

// addrStops reports which answers stop the cutover of j: every one but the
// source's own card answering while this cutover is still to take the
// source off itself (shut it down, or disconnect it, after the switch).
func addrStops(j *Job, as []AddrAnswer) (stop, expected []AddrAnswer) {
	takesOffLater := (j.after() == "shutdown" || j.after() == "disconnect") && !j.SrcOffFirst && !j.SrcNetOffFirst
	for _, a := range as {
		if a.Source && takesOffLater {
			expected = append(expected, a)
		} else {
			stop = append(stop, a)
		}
	}
	return
}

// addrCheck reads what the boot image saw of the source's addresses on the
// new VM's network at the end of the final copy p, records it, and reports
// whether the cutover stops here to wait for a person. m.mu held.
func (m *Manager) addrCheck(j *Job, p *Pass, src *Node) (held bool) {
	mode := m.addrMode(j)
	j.AddrSrcSeen = false
	if mode == "off" {
		return false
	}
	r, ok := addrlook.LastResult(p.Finalize)
	if !ok {
		// An image from before the look, or an adaptation that left the
		// system as it is on hardware where nothing was asked.
		j.logStep(trace.Info, "address.look", trace.PhSkip, "it was not looked whether the source's address answers on the new VM's network: the boot image in the new VM is from before this look (create the new VM anew, or reimage it, to get it)", nil)
		return false
	}
	f := trace.F{"verdict": r.Verdict, "result": r.String()}
	switch r.Verdict {
	case addrlook.None:
		j.logStep(trace.Info, "address.look", trace.PhSkip, "it was not looked whether the source's address answers on the new VM's network: no IPv4 address of the source is known (it reported none, and none is fixed in the copied system's settings; an address from DHCP on a machine read without hcimig on it cannot be known)", f)
		return false
	case addrlook.NotKnown:
		j.logStep(trace.Info, "address.look", trace.PhSkip, "it could not be seen whether the source's address ("+addrLooked(r)+") answers on the new VM's network: "+orText(r.Why, "the boot image gave no reason")+". The cutover goes on as without the look", f)
		return false
	case addrlook.Clear:
		j.logStep(trace.Info, "address.look", trace.PhOK, "looked for "+addrLooked(r)+" on "+m.lookNets(j)+" before the start: nobody answered there"+m.lookUnseen(j, src, false), f)
		return false
	}
	var as, free, away []AddrAnswer
	for _, a := range addrAnswers(r, src) {
		switch {
		case m.tenantAway(j, a.IP):
			away = append(away, a)
		case leaseEnds(j, a.IP):
			free = append(free, a)
		default:
			as = append(as, a)
		}
	}
	if len(away) > 0 {
		j.logStep(trace.Info, "address.look", trace.PhOK, "looked for "+addrLooked(r)+" on the network the copy runs on: "+addrWho(away)+awayWhy, f)
	}
	if len(free) > 0 {
		// The lab, 2026-12-15: a Vista with DHCP, read by the boot image,
		// was held because that image still had the address.
		j.logStep(trace.Info, "address.look", trace.PhOK, "looked for "+addrLooked(r)+" on "+m.lookNets(j)+" before the start: "+addrWho(free)+". That is no conflict: the copied system has no fixed address (DHCP), and the new VM's card, which has a MAC address of its own, gets another one", f)
	}
	stop, expected := addrStops(j, as)
	if len(expected) > 0 {
		j.AddrSrcSeen = true // the start rests on the source's word (addrOnWordLine)
		order, state, _, _ := j.offWords()
		j.logStep(trace.Info, "address.look", trace.PhOK, fmt.Sprintf("looked for %s on the new VM's network before the start: %s. That is expected: the source is still on the network, and this cutover is to %s next. The new VM is started only when the source is confirmed %s",
			addrLooked(r), addrWho(expected), order, state), f)
	}
	if len(stop) == 0 {
		return false
	}
	st := m.starterFor(j)
	switch {
	case mode == "warn":
		j.logStep(trace.Warn, "address.look", trace.PhOK, "AN ADDRESS OF THE SOURCE ANSWERS on the new VM's network: "+addrWho(stop)+". The cutover goes on all the same, as set for this machine (address_check=warn): unless that machine goes off the network, two machines hold one address", f)
		return false
	case !j.StartDest || st == nil:
		// hcimig does not start this VM itself: said, for whoever does.
		j.logStep(trace.Warn, "address.look", trace.PhOK, "AN ADDRESS OF THE SOURCE ANSWERS on the new VM's network: "+addrWho(stop)+". hcimig does not start this new VM (as chosen, or a person operates the destination): do not start it while that machine is on the network", f)
		j.addLog("DO NOT START THE NEW VM YET: " + addrWho(stop) + " on the new VM's network. Take that machine off the network first")
		return false
	}
	now := time.Now().UTC()
	h := &SourceHold{At: now, Why: "address", After: j.after(), Addrs: stop, Look: lookItems(r), SrcSeen: anySource(as)}
	if end := p.Start.Add(time.Duration(p.Seconds * float64(time.Second))).UTC(); !p.Start.IsZero() {
		h.Final = &end
	}
	h.CardsOff = m.canCardsOff(j)
	j.SourceHold = h
	j.State = "failed"
	j.Detail = "the final copy is complete and the system is adapted, but the new VM was NOT switched to its own disk and NOT started: " + addrWho(stop) + " on the new VM's network, and two machines must not hold one address. " +
		srcHeldText(j, "Nothing was done to the source") + ". Take that machine off the network, then choose Look again and start"
	j.logStep(trace.Warn, "address.look", trace.PhFail, "AN ADDRESS OF THE SOURCE ANSWERS on the new VM's network: "+addrWho(stop)+". The cutover waits here for a person: the new VM is not switched to its own disk and not started (its boot image keeps running, to look again). "+
		srcHeldText(j, "Nothing was done to the source: it still runs, on the network, with hcimig on it")+". Then: take that machine off the network and choose Look again and start; or start the new VM on your own word; or cut over again", f)
	j.addLog(j.Detail)
	j.failStep("address.look")
	m.save()
	return true
}

// addrOnWord is in the record's line for a start whose look before it
// found the source itself answering: nothing looked again after the source
// was told to go off (the boot image stops at the switch to the new VM's
// own disk, before that), so that the addresses were free rests on the
// source's word. The report shows it as done, not checked.
const addrOnWord = "rests on the source's word"

// addrOnWordLine says so in the record, when the new VM was started.
// m.mu held.
func (m *Manager) addrOnWordLine(j *Job) {
	if !j.AddrSrcSeen {
		return
	}
	j.AddrSrcSeen = false
	_, state, _, _ := j.offWords()
	j.logStep(trace.Info, "address.look", trace.PhSkip, "the look before the start found the source itself still answering, and nothing looked again after it was told to go off: the new VM's boot image stops at the switch to its own disk, before that. That the source's addresses were free when the new VM started "+addrOnWord+" that it is "+state+
		". The check after the cutover looks at the address from the manager", nil)
}

// lookItems: the addresses of a look, as the boot image is told them again.
func lookItems(r addrlook.Result) string {
	var its []addrlook.Item
	for _, f := range r.Found {
		its = append(its, f.Item)
	}
	return addrlook.FormatItems(its)
}

// canCardsOff reports whether the new VM of j can be started with its
// network cards disconnected: its platform's driver can (dest.CardDisconnecter),
// and the VM is not handed to SCP, whose own edit of the cards follows the
// switch. m.mu held.
func (m *Manager) canCardsOff(j *Job) bool {
	if j.Target != nil && j.Target.Pool != "" {
		return false
	}
	drv, err := m.driverFor(j)
	if err != nil || drv.Manual() {
		return false
	}
	c, ok := drv.(dest.CardDisconnecter)
	return ok && c.DisconnectsCards()
}

// addrHoldAction is a person's (or the manager's own) word on a cutover
// that waits because an address of the source answered. arg:
//
//	look            ask the boot image again; the cutover goes on by itself
//	                when nobody answers any more
//	""              start the new VM although the address answered
//	cards-off       the same, with the new VM's network cards disconnected
//	address-clear   (the manager's own) the look that was ordered found
//	                nobody: go on
//
// m.mu held.
func (m *Manager) addrHoldAction(j *Job, arg string) error {
	h := j.SourceHold
	if j.VM == nil || len(j.Passes) == 0 {
		return errors.New("this machine has no new VM and no final copy to go on from")
	}
	p := &j.Passes[len(j.Passes)-1]
	if !p.Final || !p.OK || !p.Finalized {
		return errors.New("the last copy of this machine is not a finished final copy: cut over again")
	}
	switch arg {
	case "look":
		rcv := m.Nodes[j.Receiver]
		if rcv == nil || !rcv.online() {
			return errors.New("the new VM's boot image is not reporting, so it cannot look again. Check that the new VM still runs from the hcimig image; or start the new VM on your own word, or cut over again")
		}
		if h.Looking != "" && h.LookAt != nil && time.Since(*h.LookAt) < AddrLookWait {
			return errors.New("the new VM is already looking again: its answer comes within a minute")
		}
		id, now := proto.NewToken()[:12], time.Now().UTC()
		h.Looking, h.LookAt = id, &now
		cards := 0
		if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil {
			cards = len(src.Machine.NICs)
		}
		m.enqueue(rcv, Command{Cmd: "addr-probe", Job: j.ID, Pass: j.PassNo, Options: map[string]string{"id": id, "addrs": h.Look, "cards": strconv.Itoa(cards)}})
		j.logStep(trace.Info, "address.look", trace.PhStart, "the new VM's boot image is asked to look again whether "+strings.ReplaceAll(addrPlain(h.Look), " ", ", ")+" answers on its network; the cutover goes on by itself when nobody does", trace.F{"look": id})
		go m.addrLookExpire(j.ID, id, AddrLookWait)
		m.save()
		return nil
	case "address-clear":
		if !j.addrClear {
			arg = "" // not the manager's own word: a person's, and recorded as theirs
		}
	case "", "cards-off":
	default:
		return fmt.Errorf("start the new VM of a cutover that waits for its address: look (look again and start when nobody answers), cards-off (start with the network cards disconnected) or nothing (start it), not %q", arg)
	}
	if ok, err := m.releaseAfterRun(j, arg != "address-clear"); !ok {
		j.addrClear = false
		m.save()
		return err
	}
	if arg == "cards-off" && !m.canCardsOff(j) {
		return errors.New("this destination cannot start a VM with its network cards disconnected through hcimig: disconnect them on the platform after you chose not to start, or take the other machine off the network")
	}
	src := m.Nodes[j.SourceNode]
	waited := time.Since(h.At)
	since := ""
	if h.Final != nil && !j.SrcOffFirst { // a source kept off since the final copy wrote nothing
		since = fmt.Sprintf(" The new VM holds the source as it was at the end of the final copy, %s ago: what the source wrote since then is not on it", time.Since(*h.Final).Round(time.Second))
	}
	switch arg {
	case "address-clear":
		j.logStep(trace.Info, "address.look", trace.PhOK, "the cutover that waited for this goes on: the new VM is switched to its own disk and started."+since, nil)
	case "cards-off":
		j.logStep(trace.Warn, "address.look", trace.PhOK, "a person started the new VM with its network cards disconnected, because "+addrWho(h.Addrs)+" on its network. Connect the cards on the platform when that machine is off the network."+since, nil)
		j.cardsOff, j.StartedAnyway = true, "cards-off"
	default:
		j.logStep(trace.Warn, "address.look", trace.PhOK, "a person started the new VM although "+addrWho(h.Addrs)+" on its network: theirs to have checked."+since, nil)
		j.StartedAnyway = "start:" + addrWho(h.Addrs)
	}
	// The time it waited for a person: not part of the cutover's time,
	// said apart (Pass.Held).
	p.Held += waited.Seconds()
	j.SourceHold, j.addrClear = nil, false
	j.State, j.Detail, j.FailedStep = "cutover", "switching the new VM to its own disk", ""
	m.cutoverRest(j, &j.Passes[len(j.Passes)-1], src, waited)
	// cardsOff stays set when the cutover did not get to its end (the switch
	// failed): the action that goes on from there disconnects the cards too.
	if j.cardsOff && j.State == "done" {
		j.cardsOff = false
		j.Detail += "; started with its network cards DISCONNECTED (the source's address answered on its network): connect them on the platform when that machine is off the network"
	}
	m.save()
	if j.State == "failed" {
		return errors.New(j.Detail)
	}
	return nil
}

// addrPlain: the addresses of a look order without the card marks.
func addrPlain(look string) string {
	var ips []string
	for _, it := range addrlook.ParseItems(look) {
		ips = append(ips, it.IP)
	}
	return strings.Join(ips, " ")
}

// addrLookExpire ends the wait for a look that was ordered again and never
// answered (a boot image from before the order knows no such word). Not
// under m.mu.
func (m *Manager) addrLookExpire(id, look string, wait time.Duration) {
	time.Sleep(wait)
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	if j == nil || j.SourceHold == nil || j.SourceHold.Why != "address" || j.SourceHold.Looking != look {
		return
	}
	j.SourceHold.Looking, j.SourceHold.LookAt = "", nil
	j.logStep(trace.Warn, "address.look", trace.PhFail, fmt.Sprintf("the new VM's boot image did not answer the order to look again within %s (it does not report, or it is from before this order): nothing new is known. Start the new VM on your own word once the other machine is off the network, or cut over again",
		AddrLookWait.Round(time.Second)), trace.F{"look": look})
	m.save()
}

// addrLookStatus takes the boot image's answer to a look that was ordered
// again, from the status a new VM reports. m.mu held.
func (m *Manager) addrLookStatus(n *Node) {
	j := m.Jobs[n.JobID]
	if j == nil || j.Receiver != n.ID || j.SourceHold == nil || j.SourceHold.Why != "address" || j.SourceHold.Looking == "" {
		return
	}
	var st transfer.Status
	if json.Unmarshal(n.Status, &st) != nil || st.AddrLook == nil || st.AddrLook.ID != j.SourceHold.Looking {
		return
	}
	h := j.SourceHold
	look := h.Looking
	h.Looking, h.LookAt = "", nil
	r, ok := addrlook.ParseResult(st.AddrLook.Result)
	f := trace.F{"look": look, "result": st.AddrLook.Result}
	switch {
	case !ok || r.Verdict == addrlook.NotKnown || r.Verdict == addrlook.None:
		why := r.Why
		if !ok {
			why = "its answer could not be read"
		}
		j.logStep(trace.Warn, "address.look", trace.PhFail, "the new VM looked again and could not see whether the address answers: "+orText(why, "no reason given")+". The cutover keeps waiting: start the new VM on your own word once the other machine is off the network, or cut over again", f)
	case r.Verdict == addrlook.Clear:
		j.logStep(trace.Info, "address.look", trace.PhOK, "the new VM looked again for "+addrLooked(r)+" on "+m.lookNets(j)+": nobody answers there any more"+m.lookUnseen(j, m.Nodes[j.SourceNode], h.SrcSeen), f)
		j.addrClear, j.AddrSrcSeen = true, false
		go m.addrGoOn(j.ID)
	default:
		var as, away []AddrAnswer
		for _, a := range addrAnswers(r, m.Nodes[j.SourceNode]) {
			if m.tenantAway(j, a.IP) {
				away = append(away, a)
			} else {
				as = append(as, a)
			}
		}
		if len(as) == 0 && len(away) > 0 {
			// A cutover held by a release that did not know this yet.
			j.logStep(trace.Info, "address.look", trace.PhOK, "the new VM looked again: "+addrWho(away)+awayWhy, f)
			j.addrClear, j.AddrSrcSeen = true, false
			go m.addrGoOn(j.ID)
			break
		}
		h.SrcSeen = h.SrcSeen || anySource(as)
		stop, _ := addrStops(j, as)
		if len(stop) == 0 {
			// Only the source's own card, which this cutover takes off itself.
			j.logStep(trace.Info, "address.look", trace.PhOK, "the new VM looked again: only the source itself still answers ("+addrWho(as)+"), and this cutover takes it off the network next", f)
			j.addrClear, j.AddrSrcSeen = true, true
			go m.addrGoOn(j.ID)
			break
		}
		h.Addrs = stop
		j.Detail = "the new VM looked again and the address still answers: " + addrWho(stop) + " on the new VM's network. The new VM is not switched to its own disk and not started. Take that machine off the network, then choose Look again and start"
		j.logStep(trace.Warn, "address.look", trace.PhFail, "the new VM looked again and THE ADDRESS STILL ANSWERS: "+addrWho(stop)+". The cutover keeps waiting", f)
	}
	m.save()
}

// addrGoOn lets a cutover go on whose repeated look found nobody. Not
// under m.mu.
func (m *Manager) addrGoOn(id string) {
	for i := 0; i < 40; i++ {
		err := m.Action(id, "boot", "address-clear")
		if err == nil || !strings.Contains(err.Error(), "the job is busy") {
			if err != nil {
				m.logf("job %s: the cutover that waited for its address could not go on: %v", id, err)
			}
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}
