//go:build go1.18
// +build go1.18

package main

import (
	"strconv"
	"strings"
	"time"
)

// A Windows outside a domain takes a network that it does not know for a public one, and
// its firewall keeps closed there what it opens in the network of a firm: shared folders,
// often Remote Desktop. After a move to another network, or behind another router, a port then
// answers nobody although its service runs. The manager sees that it is silent; why is
// seen from inside alone.

// fireWord answers the manager's question for ports that do not answer it.
type fireWord struct {
	// Closed: those of them that the firewall keeps closed because a network of this
	// machine is a public one. None: it is not that.
	Closed []int `json:"closed"`
	Domain bool  `json:"domain,omitempty"` // it belongs to a domain, and none of its networks is the domain's
	Card   int   `json:"card,omitempty"`   // its one card, by the number that Windows gives it; 0: it has several
	Old    bool  `json:"old,omitempty"`    // before Windows 8 and Server 2012: no Set-NetConnectionProfile
}

const (
	fireShare = 200 // the firewall is not read again before so many times as long as that took
	fireRare  = time.Hour
	fireLimit = time.Minute
)

// The three kinds of network that the firewall has rules for, as the registry names them,
// and as a rule does.
const (
	inDomain = iota
	inPrivate
	inPublic
)

// The machine's own settings call the private one StandardProfile, a group policy
// PrivateProfile.
var fireKinds = map[string]int{"domainprofile": inDomain, "standardprofile": inPrivate, "privateprofile": inPrivate, "publicprofile": inPublic,
	"domain": inDomain, "private": inPrivate, "public": inPublic}

// fireRules is what the registry says of the firewall.
type fireRules struct {
	off  [3]bool        // it lets everybody in there
	open [3][]portRange // TCP ports that a rule opens there
}

type portRange struct{ low, high int }

// read takes what "reg query ... /s" prints. A key of a group policy is read after the
// machine's own and stands over it.
func (f *fireRules) read(text string) {
	key := ""
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "HKEY_") {
			key = strings.ToLower(l)
			continue
		}
		last := key[strings.LastIndex(key, `\`)+1:]
		if kind, ok := fireKinds[last]; ok && strings.HasSuffix(last, "profile") {
			if w := strings.Fields(l); len(w) == 3 && strings.EqualFold(w[0], "EnableFirewall") {
				f.off[kind] = w[2] == "0x0"
			}
			continue
		}
		if !strings.HasSuffix(key, `\firewallpolicy\firewallrules`) && !strings.HasSuffix(key, `\windowsfirewall\firewallrules`) {
			continue // the rules of Windows' own services and of its Store apps have keys of their own
		}
		f.rule(l)
	}
}

// rule reads one, as [MS-GPFAS] 2.2.2 writes it: "v2.30|Action=Allow|Active=TRUE|Dir=In|
// Protocol=6|Profile=Private|LPort=445|App=System|Name=...". Without a profile it holds
// in every network.
func (f *fireRules) rule(l string) {
	var kinds []int
	var ports []portRange
	is := map[string]string{}
	for _, w := range strings.Split(l, "|")[1:] {
		k, v, _ := strings.Cut(strings.ToLower(w), "=")
		switch {
		case k == "profile":
			if kind, ok := fireKinds[v]; ok {
				kinds = append(kinds, kind)
			}
		case strings.HasPrefix(k, "lport"):
			a, b, more := strings.Cut(v, "-")
			if !more {
				b = a
			}
			low, err := strconv.Atoi(a)
			high, err2 := strconv.Atoi(b)
			if err == nil && err2 == nil {
				ports = append(ports, portRange{low, high})
			}
		default:
			is[k] = v
		}
	}
	if is["action"] != "allow" || is["active"] != "true" || is["dir"] != "in" || is["protocol"] != "6" {
		return
	}
	if kinds == nil {
		kinds = []int{inDomain, inPrivate, inPublic}
	}
	for _, k := range kinds {
		f.open[k] = append(f.open[k], ports...)
	}
}

func (f *fireRules) opens(kind, port int) bool {
	for _, r := range f.open[kind] {
		if port >= r.low && port <= r.high {
			return true
		}
	}
	return f.off[kind]
}

// closed: those of the ports that would be open if the network were not a public one: a
// private one or, for a member of a domain, the domain's.
func (f *fireRules) closed(ports []int, member bool) []int {
	out := []int{}
	for _, p := range ports {
		if !f.opens(inPublic, p) && (f.opens(inPrivate, p) || member && f.opens(inDomain, p)) {
			out = append(out, p)
		}
	}
	return out
}

// appliesTo: the part that "netsh advfirewall show publicprofile" prints is in what
// "show currentprofile" does, which has one for each kind of network that this machine is
// in now. Both begin with the same heading, in the language of this Windows.
func appliesTo(current, one string) bool {
	head := ""
	for _, l := range strings.Split(one, "\n") {
		if head = strings.TrimSpace(l); head != "" {
			break
		}
	}
	for _, l := range strings.Split(current, "\n") {
		if head != "" && strings.TrimSpace(l) == head {
			return true
		}
	}
	return false
}
