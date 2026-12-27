package manager

import (
	"math"
	"net"
	"net/http"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// A source at another site.
//
// Its copies go over a link that others use too, that can be slow, and that can have an
// allowance for each month. So before its first copy the set-up form and the command
// line say how much that copy sends at the most, and how long that takes. Of a source in
// the same building nothing is said: there nobody needs the numbers.
//
// How far a source is the manager sees on the connection over which the source's program
// asks for work: the system knows the round trip of each. That is so for agents of every
// release, and nothing is sent for it. Where a proxy stands in between it is the way to
// the proxy, and nothing is said.
//
// A round trip can be long without a long way: a copy fills the line, or a host gives a
// VM no time. It is never too short. So a machine that does not look near is looked at
// again a few times, and a place is as near as the nearest machine there.

const (
	// farRound (ms): in one building, and between the buildings of one town, a round trip
	// takes less. nearRound: at one place it takes less than that.
	farRound, nearRound = 5.0, 2.0
	// roundFor: the shortest one counts for so long, or until the machine comes from another
	// network: it can be carried to another site.
	roundFor = 24 * time.Hour
	// roundLooks: a machine that does not look near is looked at so often before that is
	// taken for its distance.
	roundLooks = 5
	// rateFor, rateLeast: a copy says how fast its link is for so long, and when it sent as
	// much as that. Most of a smaller one is the time it takes to begin.
	rateFor   = 30 * 24 * time.Hour
	rateLeast = 64 << 20
)

// roundWait: until the next look at such a machine. roundTrip: for tests.
var (
	roundWait = 2 * time.Second
	roundTrip = proto.RoundTrip
)

// roundSeen takes the round trip of the connection that a node's program polls over, at
// the first poll on it: then the system has it from the handshake. Later it is not to be
// trusted. The system keeps the shortest of the last minutes only, and on a connection
// that is mostly quiet the other end acknowledges late on purpose. again: another look is
// wanted, so the next poll should come soon, and on a connection of its own.
func (m *Manager) roundSeen(id, secret string, r *http.Request) (again bool) {
	c, _ := r.Context().Value(connKey{}).(net.Conn)
	if p := pubConnOf(r); p != nil {
		c = p.Conn
	}
	if c == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if n == nil || !m.secretOK(n, secret) || n.roundOn == r.RemoteAddr {
		return false
	}
	if n.roundOn != "" && networkOf(n.roundOn) != networkOf(r.RemoteAddr) {
		n.RoundMS, n.roundNo = 0, 0
	}
	n.roundOn = r.RemoteAddr
	d := roundTrip(c)
	return d > 0 && n.roundIs(d, m.now())
}

// roundIs keeps the shortest round trip of the last day, in tenths of a millisecond.
// again: this one is not enough to say so.
func (n *Node) roundIs(d time.Duration, now time.Time) (again bool) {
	ms := math.Max(math.Round(d.Seconds()*1e4)/10, 0.1)
	if n.RoundMS > 0 && now.Sub(n.roundAt) <= roundFor {
		if ms <= n.RoundMS {
			n.RoundMS, n.roundAt = ms, now
		}
		return false
	}
	if n.roundNo == 0 || ms < n.roundBest {
		n.roundBest = ms
	}
	if n.roundNo++; n.roundBest >= nearRound && n.roundNo < roundLooks {
		return true
	}
	n.RoundMS, n.roundAt, n.roundNo = n.roundBest, now, 0
	return false
}

// placeOf names the place a node reports from: the site it reads at, or the network it
// comes from where a VPN or a leased line joins the two.
func placeOf(n *Node) string {
	if n == nil {
		return ""
	}
	if k := siteKey(n); k != "" {
		return k
	}
	if at := networkOf(n.Remote); at != "" {
		return "@site:" + at
	}
	return ""
}

// networkOf: the network of an address, as far as an address tells it.
func networkOf(remote string) string {
	ip := net.ParseIP(hostOf(remote))
	if v4 := ip.To4(); v4 != nil {
		return v4.Mask(net.CIDRMask(24, 32)).String()
	} else if ip != nil {
		return ip.Mask(net.CIDRMask(64, 128)).String()
	}
	return ""
}

// placeRounds: how far each place is (ms), by the nearest node there. m.mu held.
func (m *Manager) placeRounds() map[string]float64 {
	out := map[string]float64{}
	for _, n := range m.Nodes {
		if n.RoundMS == 0 {
			continue
		}
		if at := placeOf(n); at != "" && (out[at] == 0 || n.RoundMS < out[at]) {
			out[at] = n.RoundMS
		}
	}
	return out
}

// farSite is the place of a source that is at another site than the manager, "" of one
// that is near. rounds: placeRounds.
func farSite(n *Node, rounds map[string]float64) string {
	if at := placeOf(n); at != "" && (n.WAN || rounds[at] >= farRound) {
		return at
	}
	return ""
}

// FarSource is what is known of the link to a source at another site.
type FarSource struct {
	// Rate: the bytes a second that the fastest copy from there sent over it, of the last 30
	// days; 0: none has run.
	Rate int64 `json:"rate,omitempty"`
}

// farSites is what is known of the places that nodes report from, for one answer.
type farSites struct {
	rounds map[string]float64 // placeRounds
	rates  map[string]int64   // siteRates
}

// farSites: m.mu held.
func (m *Manager) farSites() farSites {
	rounds := m.placeRounds()
	return farSites{rounds, m.siteRates(rounds)}
}

// farOf is what is known of the link to n alone, nil for a source that is near. A batch
// asks it for every machine: for a near one nothing is gone through, since a place is as
// near as the nearest machine there. m.mu held.
func (m *Manager) farOf(n *Node) *FarSource {
	if !n.WAN && n.RoundMS > 0 && n.RoundMS < farRound {
		return nil
	}
	return m.farSites().of(n)
}

// of: nil for a source that is near.
func (f farSites) of(n *Node) *FarSource {
	at := farSite(n, f.rounds)
	if at == "" || n.Kind != "agent" {
		return nil
	}
	return &FarSource{Rate: f.rates[at]}
}

// siteRates: how fast copies went over the links from other sites, by farSite. m.mu held.
func (m *Manager) siteRates(rounds map[string]float64) map[string]int64 {
	out, now := map[string]int64{}, m.now()
	for _, j := range m.Jobs {
		at := farSite(m.Nodes[j.SourceNode], rounds)
		if at == "" {
			continue
		}
		seen := func(sent int64, s float64) {
			if sent >= rateLeast && s > 0 {
				if r := int64(float64(sent) / s); r > out[at] {
					out[at] = r
				}
			}
		}
		for i := len(j.Passes) - 1; i >= 0 && now.Sub(j.Passes[i].Start) < rateFor; i-- {
			seen(j.Passes[i].Wire, j.Passes[i].Seconds)
		}
		if n := len(j.Passes); n > 0 && j.State == "syncing" && j.Progress != nil {
			seen(j.Progress.WireBytes, now.Sub(j.Passes[n-1].Start).Seconds())
		}
	}
	return out
}

// overHours: a time that is not known to the minute.
func overHours(s float64) string {
	switch h := s / 3600; {
	case h >= 48:
		return trace.Num(h/24, 0) + " days"
	case h >= 2:
		return trace.Num(h, 0) + " hours"
	}
	return trace.Num(math.Max(math.Ceil(s/60), 2), 0) + " minutes"
}
