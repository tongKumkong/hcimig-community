package addrlook

import (
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Ahead is a prober that is asked before the look that needs the answers. The look belongs to
// the end of the adaptation, and with the source off somebody waits for it there; most of the
// addresses are known before that, and nothing speaks against asking while the adaptation
// works. Only silence is kept: who answered is asked again by the look, and so is everything
// that was not asked for on that card and in that VLAN, or longer than aheadFor ago. So a look
// says the same with it as without.
type Ahead struct {
	Prober
	mu    sync.Mutex
	asked map[string]*early
}

// early is the question for one address on one card.
type early struct {
	at     time.Time
	done   chan struct{}
	silent bool // from done on: nobody has it
}

// aheadFor: for so long nobody's answer stands. From the end of the look to the first word of
// the new system on the network it takes about as long.
var aheadFor = time.Minute

func askedAs(c Card, ip string, vlan int) string {
	return c.Name + " " + ip + " " + strconv.Itoa(vlan)
}

// Begin asks for items on all cards, those that it was not told before, and does not wait. own:
// as in Look.
func (a *Ahead) Begin(items []Item, own []net.IP) {
	if len(items) == 0 {
		return
	}
	cards, err := a.Prober.Cards()
	if err != nil {
		return // the look says it
	}
	mine := map[string]bool{}
	for _, ip := range own {
		mine[ip.String()] = true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.asked == nil {
		a.asked = map[string]*early{}
	}
	for _, c := range cards {
		if c.Down != "" {
			continue
		}
		var ips []net.IP
		var es []*early
		c.Tags = map[string]int{}
		for _, it := range items {
			as := askedAs(c, it.IP, it.VLAN)
			if mine[it.IP] || a.asked[as] != nil {
				continue
			}
			e := &early{at: time.Now(), done: make(chan struct{})}
			a.asked[as], es, ips = e, append(es, e), append(ips, net.ParseIP(it.IP))
			if it.VLAN > 0 {
				c.Tags[it.IP] = it.VLAN
			}
		}
		if len(ips) == 0 {
			continue
		}
		go func(c Card) {
			got, err := a.Prober.Ask(c, ips, Tries, Wait)
			for i, e := range es {
				e.silent = err == nil && got[ips[i].String()] == nil
				close(e.done)
			}
		}(c)
	}
}

// Ask is the look's question. Where one of the addresses has to be asked for now, all are: it
// takes no longer.
func (a *Ahead) Ask(c Card, ips []net.IP, tries int, wait time.Duration) (map[string]net.HardwareAddr, error) {
	for _, ip := range ips {
		a.mu.Lock()
		e := a.asked[askedAs(c, ip.String(), c.Tags[ip.String()])]
		a.mu.Unlock()
		if e != nil && time.Since(e.at) < aheadFor {
			if <-e.done; e.silent {
				continue
			}
		}
		return a.Prober.Ask(c, ips, tries, wait)
	}
	return nil, nil
}

var withNet = regexp.MustCompile(`\b[0-9]{1,3}(\.[0-9]{1,3}){3}/[0-9]{1,2}\b`)

// Named: the addresses that a line of the adaptation names while it works, with their network
// ("192.0.2.10/24") or as ResultAddrs. They are good for Begin only: what the look asks for is
// said by the lines at the end.
func Named(line string) []Item {
	ips := InSystem(line)
	for _, s := range withNet.FindAllString(line, -1) {
		if ip, n, err := net.ParseCIDR(s); err == nil && !n.IP.Equal(ip) { // else it is a route
			ips = append(ips, ip.String())
		}
	}
	return ParseItems(strings.Join(ips, " "))
}
