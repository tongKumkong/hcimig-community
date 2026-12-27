package addrlook

import (
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// countProber answers for nobody and keeps what it was asked, in the order of the questions.
type countProber struct {
	mu    sync.Mutex
	cards []Card
	asked []string
	fails error
}

func (p *countProber) Cards() ([]Card, error) { return append([]Card(nil), p.cards...), nil }
func (p *countProber) Ask(c Card, ips []net.IP, tries int, wait time.Duration) (map[string]net.HardwareAddr, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ip := range ips {
		p.asked = append(p.asked, askedAs(c, ip.String(), c.Tags[ip.String()]))
	}
	return nil, p.fails
}

func (p *countProber) took() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := strings.Join(p.asked, ", ")
	p.asked = nil
	return s
}

// What was asked before the look spares it a question only where it is the same one, it was
// asked a short time ago, and it could be asked.
func TestWhenAnEarlierSilenceCounts(t *testing.T) {
	was := aheadFor
	defer func() { aheadFor = was }()
	items := ParseItems("192.0.2.10#0 192.0.2.11#0.20 192.0.2.12")
	for _, c := range []struct {
		what  string
		down  string // why the card could not ask before
		fails error
		items string // what the look asks for
		late  bool
		asks  string
	}{
		{"the same", "", nil, "192.0.2.10#0 192.0.2.11#0.20", false, ""},
		{"an address more", "", nil, "192.0.2.10#0 192.0.2.13", false, "eth0 192.0.2.10 0, eth0 192.0.2.13 0"},
		{"in another VLAN", "", nil, "192.0.2.10#0.30", false, "eth0 192.0.2.10 30"},
		{"this machine's own then", "", nil, "192.0.2.12", false, "eth0 192.0.2.12 0"},
		{"long ago", "", nil, "192.0.2.10#0", true, "eth0 192.0.2.10 0"},
		{"the card had no link", "the card has no link", nil, "192.0.2.10#0", false, "eth0 192.0.2.10 0"},
		{"the card could not send", "", net.ErrClosed, "192.0.2.10#0", false, "eth0 192.0.2.10 0"},
	} {
		t.Run(c.what, func(t *testing.T) {
			p := &countProber{cards: []Card{{Name: "eth0", Down: c.down}}, fails: c.fails}
			a := &Ahead{Prober: p}
			a.Begin(items, []net.IP{net.ParseIP("192.0.2.12")})
			a.Begin(items, []net.IP{net.ParseIP("192.0.2.12")}) // the same once more: nothing
			for _, e := range a.asked {
				<-e.done
			}
			if got, want := p.took(), "eth0 192.0.2.10 0, eth0 192.0.2.11 20"; (got != want) == (c.down == "") {
				t.Fatalf("before: %q", got)
			}
			p.cards[0].Down, p.fails = "", nil
			if aheadFor = was; c.late {
				aheadFor = 0
			}
			r := Look(a, ParseItems(c.items), 1, nil)
			if got := p.took(); r.Verdict != Clear || got != c.asks {
				t.Errorf("%s, asked %q, want %q", r.Verdict, got, c.asks)
			}
		})
	}
}

func TestTheAddressesInALine(t *testing.T) {
	for line, want := range map[string]string{
		`network: fixed settings found: "LAN": address 192.0.2.10/24 192.0.2.11/24, gateway 192.0.2.1, DNS 192.0.2.2`: "192.0.2.10 192.0.2.11",
		"##hcimig step=network status=fact key=set msg=LAN: 192.0.2.10/24 gw 192.0.2.1":                               "192.0.2.10",
		"RESULT addrs=192.0.2.10 198.51.100.7":                                                                        "192.0.2.10 198.51.100.7",
		"a route to 198.51.100.0/24, 999.1.1.1/24 is no":                                                              "",
		"kernel 5.14.0-70/24": "",
	} {
		if got := FormatItems(Named(line)); got != want {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
}
