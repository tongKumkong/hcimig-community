package addrlook

import (
	"bytes"
	"encoding/hex"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

func mac(s string) net.HardwareAddr {
	m, err := net.ParseMAC(s)
	if err != nil {
		panic(err)
	}
	return m
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The probe is the frame of RFC 5227: broadcast, ARP request, sender
// address 0.0.0.0, target hardware address zero.
func TestProbeFrame(t *testing.T) {
	got := Probe(mac("fe:fc:fe:11:22:33"), net.ParseIP("192.0.2.10"))
	want := unhex(t, `ffffffffffff fefcfe112233 0806
		0001 0800 06 04 0001
		fefcfe112233 00000000
		000000000000 c000020a`)
	if len(got) != 60 || !bytes.Equal(got[:42], want) || !bytes.Equal(got[42:], make([]byte, 18)) {
		t.Fatalf("probe frame:\n got %x\nwant %x + padding to 60", got, want)
	}
	if Probe(mac("fe:fc:fe:11:22:33"), net.ParseIP("2001:db8::1")) != nil || Probe(net.HardwareAddr{1, 2}, net.ParseIP("192.0.2.10")) != nil {
		t.Fatal("no frame for IPv6 or for a card without a 6-byte address")
	}
}

// Frames as they come off a wire (captured shapes): the answer of the
// holder, a gratuitous request of the holder, and what must not count.
func TestAnswerFrames(t *testing.T) {
	self := mac("fe:fc:fe:11:22:33")
	targets := []net.IP{net.ParseIP("192.0.2.10"), net.ParseIP("192.0.2.11")}
	cases := []struct {
		name, frame, ip, mac string
	}{
		{"an ARP reply sent to this card", `fefcfe112233 005056aabb01 0806 0001 0800 06 04 0002 005056aabb01 c000020a fefcfe112233 00000000 000000000000000000000000000000000000`, "192.0.2.10", "00:50:56:aa:bb:01"},
		{"a broadcast reply (some systems answer a probe so)", `ffffffffffff 005056aabb02 0806 0001 0800 06 04 0002 005056aabb02 c000020b ffffffffffff c000020b`, "192.0.2.11", "00:50:56:aa:bb:02"},
		{"the holder announcing its address in a request", `ffffffffffff 005056aabb01 0806 0001 0800 06 04 0001 005056aabb01 c000020a 000000000000 c000020a`, "192.0.2.10", "00:50:56:aa:bb:01"},
		{"a reply inside a VLAN tag", `fefcfe112233 005056aabb01 8100 0064 0806 0001 0800 06 04 0002 005056aabb01 c000020a fefcfe112233 00000000`, "192.0.2.10", "00:50:56:aa:bb:01"},
		{"another machine's probe for the same address (sender 0.0.0.0)", `ffffffffffff 005056aabb09 0806 0001 0800 06 04 0001 005056aabb09 00000000 000000000000 c000020a`, "", ""},
		{"an answer about another address", `fefcfe112233 005056aabb03 0806 0001 0800 06 04 0002 005056aabb03 c0000263 fefcfe112233 00000000`, "", ""},
		{"this card's own frame", `ffffffffffff fefcfe112233 0806 0001 0800 06 04 0001 fefcfe112233 c000020a 000000000000 c000020a`, "", ""},
		{"not ARP", `fefcfe112233 005056aabb01 0800 4500 0054 0000 4000 4001 0000 c000020a c0000201 0000000000000000000000000000`, "", ""},
		{"ARP for another kind of hardware", `fefcfe112233 005056aabb01 0806 0006 0800 06 04 0002 005056aabb01 c000020a fefcfe112233 00000000`, "", ""},
		{"cut short", `fefcfe112233 005056aabb01 0806 0001 0800 06 04 0002 005056aabb01 c000`, "", ""},
		{"a sender of all zeros", `fefcfe112233 000000000000 0806 0001 0800 06 04 0002 000000000000 c000020a fefcfe112233 00000000`, "", ""},
	}
	for _, c := range cases {
		ip, m, ok := Answer(unhex(t, c.frame), self, targets)
		if c.ip == "" {
			if ok {
				t.Errorf("%s: counted as an answer (%s from %s)", c.name, ip, m)
			}
			continue
		}
		if !ok || ip.String() != c.ip || m.String() != c.mac {
			t.Errorf("%s: got %v %v %v, want %s from %s", c.name, ip, m, ok, c.ip, c.mac)
		}
	}
}

// fakeProber: cards and who answers on which.
type fakeProber struct {
	cards   []Card
	cardErr error
	answers map[string]map[string]string // card -> ip -> mac
	askErr  map[string]error
	mu      sync.Mutex
	asked   map[string][]string
}

func (f *fakeProber) Cards() ([]Card, error) { return f.cards, f.cardErr }
func (f *fakeProber) Ask(c Card, ips []net.IP, tries int, wait time.Duration) (map[string]net.HardwareAddr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asked == nil {
		f.asked = map[string][]string{}
	}
	out := map[string]net.HardwareAddr{}
	for _, ip := range ips {
		w := ip.String()
		if v := c.Tags[w]; v != 0 {
			w += " in " + strconv.Itoa(v)
		}
		f.asked[c.Name] = append(f.asked[c.Name], w)
		if m := f.answers[c.Name][ip.String()]; m != "" {
			out[ip.String()] = mac(m)
		}
	}
	return out, f.askErr[c.Name]
}

func twoCards() []Card {
	return []Card{{Name: "eth0", MAC: mac("fe:fc:fe:00:00:01")}, {Name: "eth1", MAC: mac("fe:fc:fe:00:00:02")}}
}

func TestItemsOf(t *testing.T) {
	m := &inventory.Machine{NICs: []inventory.NIC{
		{Name: "ens192", MAC: "00:50:56:aa:bb:01", Addrs: []string{"192.0.2.10/24", "fe80::250:56ff:feaa:bb01/64", "169.254.3.4/16"}},
		{Name: "ens224", MAC: "00:50:56:aa:bb:02", Addrs: []string{"198.51.100.7/24", "127.0.0.1/8"}},
	}}
	log := "[finalize] network: something\n[finalize] RESULT addrs=192.0.2.10 203.0.113.5 0.0.0.0 not-an-address 224.0.0.1\n"
	// The source said what it holds: that list is complete, the settings
	// (which also keep a removed card's address) add nothing.
	got := FormatItems(ItemsOf(m, log))
	if want := "192.0.2.10#0 198.51.100.7#1"; got != want {
		t.Fatalf("items: %q, want %q", got, want)
	}
	// A VM read through its platform reports cards without addresses: the
	// copied system's settings are all there is.
	bare := &inventory.Machine{NICs: []inventory.NIC{{Name: "Network adapter 1", MAC: "00:50:56:aa:bb:01"}}}
	if got, want := FormatItems(ItemsOf(bare, log)), "192.0.2.10 203.0.113.5"; got != want {
		t.Fatalf("items from the settings: %q, want %q", got, want)
	}
	// Started from the hcimig image: what it reports is the image's, its own
	// addresses are in the settings and come first.
	img := &inventory.Machine{BootImage: true, NICs: []inventory.NIC{{Name: "eth0", Addrs: []string{"192.0.2.77/24"}}}}
	if got, want := FormatItems(ItemsOf(img, log)), "192.0.2.10 203.0.113.5 192.0.2.77#0"; got != want {
		t.Fatalf("items of a machine on the image: %q, want %q", got, want)
	}
	if got := FormatItems(ItemsOf(nil, "")); got != "" {
		t.Fatalf("nothing known: %q", got)
	}
	// An address the settings name first keeps the card the source reports.
	if got := FormatItems(ParseItems("192.0.2.10#1 bogus 198.51.100.7 192.0.2.300 10.0.0.1#x")); got != "192.0.2.10#1 198.51.100.7 10.0.0.1" {
		t.Fatalf("parse: %q", got)
	}
}

// A card with an address of its own and others in VLANs: each is asked for with the number
// that its frames carry, the first time and again.
func TestAddressesInVLANs(t *testing.T) {
	m := &inventory.Machine{NICs: []inventory.NIC{{Name: "eth0", Addrs: []string{"192.0.2.20/24", "198.51.100.1/24", "203.0.113.1/24", "203.0.113.200/25"},
		Within: &inventory.Within{Tagged: "10,20", On: map[string]int{"198.51.100.1": 10, "203.0.113.1": 20, "203.0.113.200": 0}}}}}
	items := ItemsOf(m, "")
	const want = "192.0.2.20#0 198.51.100.1#0.10 203.0.113.1#0.20" // the fourth has two numbers
	if got := FormatItems(items); got != want {
		t.Fatalf("items: %q, want %q", got, want)
	}
	p := &fakeProber{cards: twoCards()[:1], answers: map[string]map[string]string{"eth0": {"203.0.113.1": "00:50:56:aa:bb:09"}}}
	for i := 0; i < 2; i++ {
		p.asked = nil
		r := Look(p, items, 1, nil)
		if got := strings.Join(p.asked["eth0"], ", "); got != "192.0.2.20, 198.51.100.1 in 10, 203.0.113.1 in 20" {
			t.Fatalf("asked: %s", got)
		}
		back, ok := ParseResult(r.String())
		if !ok || back.Verdict != Answered || len(back.Found) != 3 || back.Found[2].VLAN != 20 || back.Found[2].MAC == "" {
			t.Fatalf("read back: %+v", back)
		}
		items = nil
		for _, f := range back.Found {
			items = append(items, f.Item)
		}
	}
	if got := FormatItems(Renew(items, ResultNew+"198.51.100.1=198.51.100.9\n"+ResultAddrs+"192.0.2.20 198.51.100.9 203.0.113.1")); got != "198.51.100.9#0.10 192.0.2.20#0 203.0.113.1#0.20" {
		t.Errorf("a new address takes the VLAN of the old one: %q", got)
	}
	q := Probe(mac("fe:fc:fe:11:22:33"), net.ParseIP("192.0.2.10"))
	if got := inVLAN(q, 300); len(got) != 64 || !bytes.Equal(got[:18], unhex(t, `ffffffffffff fefcfe112233 8100 012c 0806`)) || !bytes.Equal(got[16:], q[12:]) || !bytes.Equal(inVLAN(q, 0), q) {
		t.Errorf("the frame: %x", got)
	}
}

func TestLook(t *testing.T) {
	items := ParseItems("192.0.2.10#0 198.51.100.7#1 203.0.113.5")

	// Nobody answers: clear; an address with a known card is asked for on
	// that card only, one without on every card.
	p := &fakeProber{cards: twoCards()}
	r := Look(p, items, 2, nil)
	if r.Verdict != Clear || r.String() != "clear 192.0.2.10#0=- 198.51.100.7#1=- 203.0.113.5=-" {
		t.Fatalf("clear: %q", r.String())
	}
	if strings.Join(p.asked["eth0"], " ") != "192.0.2.10 203.0.113.5" || strings.Join(p.asked["eth1"], " ") != "198.51.100.7 203.0.113.5" {
		t.Fatalf("which card was asked for what: %v", p.asked)
	}
	if l := r.Lines(); len(l) != 2 || !strings.Contains(l[0], "nobody answered for 192.0.2.10, 198.51.100.7, 203.0.113.5") || l[1] != ResultKey+r.String() {
		t.Fatalf("lines: %q", l)
	}

	// The source has another number of cards than the new VM: positions
	// do not correspond, every card is asked.
	p = &fakeProber{cards: twoCards()}
	Look(p, items, 3, nil)
	if len(p.asked["eth0"]) != 3 || len(p.asked["eth1"]) != 3 {
		t.Fatalf("positions do not correspond: %v", p.asked)
	}

	// One answers: answered, with the MAC and the card.
	p = &fakeProber{cards: twoCards(), answers: map[string]map[string]string{"eth1": {"203.0.113.5": "00:50:56:aa:bb:09"}}}
	r = Look(p, items, 2, nil)
	if r.Verdict != Answered || r.String() != "answered 192.0.2.10#0=- 198.51.100.7#1=- 203.0.113.5=00:50:56:aa:bb:09@eth1" {
		t.Fatalf("answered: %q", r.String())
	}
	if l := strings.Join(r.Lines(), "\n"); !strings.Contains(l, "203.0.113.5 ANSWERS on the new VM's network (card eth1) from the MAC address 00:50:56:aa:bb:09") {
		t.Fatalf("lines: %s", l)
	}
	back, ok := ParseResult(r.String())
	if !ok || back.Verdict != Answered || len(back.Found) != 3 || back.Found[2].MAC != "00:50:56:aa:bb:09" || back.Found[2].Iface != "eth1" || back.Found[0].Card != 0 || back.Found[2].Card != -1 {
		t.Fatalf("read back: %+v %v", back, ok)
	}

	// A card that cannot ask: "nobody answered" is not said; an answer on
	// the other card still counts.
	down := twoCards()
	down[1].Down = "the card has no link"
	p = &fakeProber{cards: down}
	r = Look(p, items, 2, nil)
	if r.Verdict != NotKnown || !strings.Contains(r.Why, "the card has no link") || r.String() != "not-known 192.0.2.10#0=- 198.51.100.7#1=? 203.0.113.5=? (203.0.113.5: eth1: the card has no link)" {
		t.Fatalf("one card down: %q", r.String())
	}
	if len(p.asked["eth1"]) != 0 {
		t.Fatal("nothing is sent on a card that is down")
	}
	p = &fakeProber{cards: down, answers: map[string]map[string]string{"eth0": {"192.0.2.10": "00:50:56:aa:bb:01"}}}
	if r = Look(p, items, 2, nil); r.Verdict != Answered {
		t.Fatalf("an answer counts beside a card that is down: %q", r.String())
	}
	p = &fakeProber{cards: twoCards(), askErr: map[string]error{"eth0": errors.New("no raw socket for ARP: operation not permitted")}}
	if r = Look(p, items, 2, nil); r.Verdict != NotKnown || !strings.Contains(r.Why, "operation not permitted") {
		t.Fatalf("a card that failed: %q", r.String())
	}

	// Nothing to ask with, nothing to ask for.
	if r = Look(nil, items, 2, nil); r.Verdict != NotKnown {
		t.Fatalf("no prober: %q", r.String())
	}
	if r = Look(&fakeProber{}, items, 2, nil); r.Verdict != NotKnown || !strings.Contains(r.Why, "no network card") {
		t.Fatalf("no cards: %q", r.String())
	}
	if r = Look(&fakeProber{cardErr: errors.New("boom")}, items, 2, nil); r.Verdict != NotKnown || !strings.Contains(r.Why, "boom") {
		t.Fatalf("cards not listed: %q", r.String())
	}
	if r = Look(&fakeProber{cards: twoCards()}, nil, 2, nil); r.Verdict != None || r.String() != "none" {
		t.Fatalf("none: %q", r.String())
	}

	// The boot image's own address is not asked for.
	p = &fakeProber{cards: twoCards()}
	r = Look(p, ParseItems("192.0.2.10"), 1, []net.IP{net.ParseIP("192.0.2.10")})
	if r.Verdict != NotKnown || len(p.asked) != 0 || !strings.Contains(r.Why, "the boot image itself uses this address") {
		t.Fatalf("own address: %q %v", r.String(), p.asked)
	}
}

func TestParseResult(t *testing.T) {
	if _, ok := ParseResult("scheduled (Ethernet0: 192.0.2.10/24)"); ok {
		t.Fatal("another RESULT line is not a look")
	}
	r, ok := ParseResult("not-known 192.0.2.10=? (192.0.2.10: eth1: the card has no link)")
	if !ok || r.Verdict != NotKnown || r.Why != "192.0.2.10: eth1: the card has no link" || len(r.Found) != 1 || r.Found[0].NotLooked == "" {
		t.Fatalf("%+v %v", r, ok)
	}
	// Text from a guest is never trusted: a word that is no MAC is dropped.
	r, _ = ParseResult("answered 192.0.2.10=<script>@eth0 192.0.2.11=00:50:56:AA:BB:01@eth0;rm 999.1.1.1=-")
	if len(r.Found) != 1 || r.Found[0].MAC != "00:50:56:aa:bb:01" || r.Found[0].Iface != "eth0rm" {
		t.Fatalf("cleaned: %+v", r.Found)
	}
	log := "x\n[finalize] RESULT addr-probe=answered 192.0.2.10=00:50:56:aa:bb:01@eth0\n[finalize] RESULT addr-probe=clear 192.0.2.10=-\n"
	if r, ok := LastResult(log); !ok || r.Verdict != Clear {
		t.Fatalf("the last line counts: %+v", r)
	}
	if _, ok := LastResult("[finalize] RESULT virtio=yes\n"); ok {
		t.Fatal("no look in this log")
	}
}
