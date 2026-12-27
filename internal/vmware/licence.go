package vmware

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// LicenceEnd is a licence that ends on a day: a subscription, or an evaluation. From then
// on its hosts keep running the VMs that are on, start none that is off, and leave their
// vCenter (Broadcom KB 391605).
type LicenceEnd struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
	// Hosts: those it is for, by their names. None: every host of this server, or the
	// licence is the vCenter's own, which loses all of them then.
	Hosts []string `json:"hosts,omitempty"`
}

// LicenceEnds reads them, the next one first. A licence without an end is not among them.
// A vCenter says to every account which licence a host has; a host by itself lists its own.
func (c *Client) LicenceEnds() ([]LicenceEnd, error) {
	if c.sc.LicenseManager.Value == "" {
		return nil, nil
	}
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	now, vc := time.Now(), c.sc.About.IsVCenter()
	what := "licenses"
	if vc {
		what = "licenseAssignmentManager"
	}
	p, err := c.props(ctx, c.sc.LicenseManager, what)
	if err != nil || p[what] == nil {
		return nil, err
	}
	if !vc {
		var out []LicenceEnd
		for _, l := range p[what].Kids {
			if at, ok := licenceEnd(l, now); ok {
				out = append(out, LicenceEnd{Name: l.str("name"), At: at})
			}
		}
		return nextFirst(out), nil
	}
	r, err := c.call(ctx, "QueryAssignedLicenses", p[what].ref().xml("_this"))
	if err != nil {
		return nil, err
	}
	own, hosts := c.sc.About.InstanceUUID, 0
	of := map[string]*LicenceEnd{} // by name and day: evaluations end an hour apart, host by host
	all := map[string]bool{}
	for _, a := range r.children("returnval") {
		id, host := a.str("entityId"), false
		switch scope := a.str("scope"); {
		case scope != "" && !strings.EqualFold(scope, own): // of a linked vCenter
			continue
		case strings.HasPrefix(id, "host-"):
			host = true
			hosts++
		case !strings.EqualFold(id, own): // a cluster's vSAN, another product
			continue
		}
		l := a.child("assignedLicense")
		at, ok := licenceEnd(l, now)
		if !ok {
			continue
		}
		k := l.str("name") + at.Format(" 2006-01-02")
		e := of[k]
		if e == nil {
			e = &LicenceEnd{Name: l.str("name"), At: at}
			of[k] = e
		}
		if at.Before(e.At) {
			e.At = at
		}
		if host {
			e.Hosts = append(e.Hosts, orStr(a.str("entityDisplayName"), id))
		} else {
			all[k] = true
		}
	}
	var out []LicenceEnd
	for k, e := range of {
		if all[k] || len(e.Hosts) == hosts {
			e.Hosts = nil
		}
		sort.Strings(e.Hosts)
		out = append(out, *e)
	}
	return nextFirst(out), nil
}

func nextFirst(l []LicenceEnd) []LicenceEnd {
	sort.Slice(l, func(i, j int) bool { return l[i].At.Before(l[j].At) || l[i].At.Equal(l[j].At) && l[i].Name < l[j].Name })
	return l
}

// licenceEnd: a licence's properties hold its end as a date. Where there is none, an
// evaluation says how many hours are left.
func licenceEnd(l *node, now time.Time) (time.Time, bool) {
	var left time.Duration
	for _, p := range l.children("properties") {
		v := p.str("value")
		n, _ := strconv.ParseInt(v, 10, 32)
		switch p.str("key") {
		case "expirationDate":
			for _, f := range []string{time.RFC3339, "2006-01-02T15:04:05"} {
				if at, err := time.Parse(f, v); err == nil && at.Year() > 2000 {
					return at.UTC(), true
				}
			}
		case "expirationHours":
			left += time.Duration(n) * time.Hour
		case "expirationMinutes":
			left += time.Duration(n) * time.Minute
		}
	}
	return now.Add(left).UTC().Truncate(time.Hour), left > 0
}

// endsText: the ends for the record of a check.
func endsText(l []LicenceEnd) string {
	s := ""
	for _, e := range l {
		s += "; " + e.Name + " ends on " + e.At.Format("2006-01-02 15:04 UTC")
		if n := len(e.Hosts); n > 3 {
			s += " (" + strconv.Itoa(n) + " hosts)"
		} else if n > 0 {
			s += " (" + strings.Join(e.Hosts, ", ") + ")"
		}
	}
	return s
}
