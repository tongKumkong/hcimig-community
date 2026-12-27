package source

// Programs that work in the desktop of somebody who is signed in to this Windows.
//
// The screen of a control room, the program at a scale, the one that prints labels: many
// run in the session of a person, day and night, and nothing starts them but that
// person's sign-in, or a click. A cutover is a restart. The new VM stands at its sign-in
// screen, its system is up, and the program is not there. So it is named before the
// cutover (ByHand), and the new system is asked for it afterwards
// (manager/deskprograms.go).
//
// People have many programs open, and few of them matter to anybody else. Named are those
// that are at work without a person:
//   - one whose port another machine uses; on a server every one that has a port open
//     (servicesByHand);
//   - one that a file in a Startup folder starts and that has run for a day, unless a
//     service's program lies beside it: then it is only the window of that service;
//   - one that has worked for a day without a stop, with the processor or together with
//     another machine of this site, in a session that is there since Windows was started.
//
// Not named: what belongs to Windows or comes from Microsoft, what is connected with the
// internet at most looks (a browser, a chat), and what runs in the sessions of several
// people. And nothing where Windows signs somebody in by itself after each start: there the
// program comes back as on the old machine.

import (
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
)

const (
	deskEvery = 5 * time.Minute
	// deskGap: after a longer time without a look (the machine stood still) the day
	// begins anew.
	deskGap = 6 * deskEvery
	// deskLong: a day and the night in it.
	deskLong = 20 * time.Hour
	// deskEarly: a session from so soon after the start of Windows is one that the
	// machine needs; one from later is somebody's who looked after something.
	deskEarly = 2 * time.Hour
	// deskOver: a program that somebody closed for the cutover is named for so long still.
	deskOver = time.Hour
	// deskBusy: the part of one processor that a program at work uses; deskTalks: that of
	// one which is connected with the same machine all the time. One that is only open
	// stays below both.
	deskBusy  = 0.01
	deskTalks = 0.001
	// deskAway: a program that is connected with the internet at more than one look in so
	// many is a browser or a chat; others only send a message there now and then.
	deskAway = 10
)

// ownService: what to do about a program in somebody's session.
const ownService = "give it a service of its own, or it starts again only when that person signs in"

// deskBrowsers show a page of this site for weeks where there is no internet.
var deskBrowsers = map[string]bool{"chrome": true, "firefox": true, "opera": true, "brave": true}

// deskProgram is a program in the session of somebody who is signed in, as one look
// finds it.
type deskProgram struct {
	name    string
	pid     uint32
	start   int64         // a process number is used again: the start tells them apart
	age     time.Duration // since the start
	cpu     time.Duration // used since then
	session uint32
	first   bool     // the session is there since Windows was started (deskEarly)
	startup bool     // a file in a Startup folder names it, and no service lies beside it
	to      []string // the machines of this site that it is connected with
	away    bool     // it is connected with the internet
	asked   bool     // another machine is connected to a port of it
}

// deskWork keeps what the looks have found.
type deskWork struct {
	once sync.Once
	mu   sync.Mutex
	at   time.Time
	last map[uint32]deskProgram
	seen map[string]*deskSeen // by the name in small letters
}

type deskSeen struct {
	name        string
	at          time.Time     // when it was there last
	looks, away int           // so many looks, and with the internet at so many of them
	many        bool          // it runs in more than one session
	long        time.Duration // it has worked for so long without a stop
	works       bool          // that was a day once
	startup     bool
	to          string // the machine that it is connected with
	asked       bool
}

var localDesk deskWork

// watch looks again and again for as long as this program runs.
func (d *deskWork) watch(look func() []deskProgram) {
	d.once.Do(func() {
		d.take(time.Now(), look())
		go func() {
			for {
				time.Sleep(deskEvery)
				d.take(time.Now(), look())
			}
		}()
	})
}

// take adds one look.
func (d *deskWork) take(now time.Time, look []deskProgram) {
	d.mu.Lock()
	defer d.mu.Unlock()
	between := now.Sub(d.at)
	if d.at.IsZero() || between > deskGap || between < 0 {
		between = 0
	}
	if d.seen == nil {
		d.seen = map[string]*deskSeen{}
	}
	type sum struct {
		cpu                         time.Duration
		in                          map[uint32]bool
		first, startup, away, asked bool
		to                          map[string]bool
	}
	sums, last := map[string]*sum{}, map[uint32]deskProgram{}
	for _, p := range look {
		k := strings.ToLower(p.name)
		s := sums[k]
		if s == nil {
			s = &sum{in: map[uint32]bool{}, to: map[string]bool{}}
			sums[k] = s
		}
		if d.seen[k] == nil {
			d.seen[k] = &deskSeen{name: p.name}
		}
		last[p.pid] = p
		if was, ok := d.last[p.pid]; ok && was.start == p.start {
			s.cpu += p.cpu - was.cpu
		} else {
			s.cpu += p.cpu
		}
		s.in[p.session] = true
		s.first, s.away, s.asked = s.first || p.first, s.away || p.away, s.asked || p.asked
		s.startup = s.startup || p.startup && p.age >= deskLong
		for _, a := range p.to {
			s.to[a] = true
		}
	}
	for k, x := range d.seen {
		s := sums[k]
		if s == nil {
			if now.Sub(x.at) > deskLong {
				delete(d.seen, k)
			}
			continue
		}
		x.at = now
		if x.looks++; s.away {
			x.away++
		}
		x.many, x.startup, x.asked = x.many || len(s.in) > 1, x.startup || s.startup, x.asked || s.asked
		talks := s.to[x.to]
		if !talks {
			x.to = ""
			for a := range s.to {
				if x.to == "" || a < x.to {
					x.to = a
				}
			}
		}
		least := deskBusy
		if talks {
			least = deskTalks
		}
		if between > 0 && s.first && s.cpu.Seconds() >= least*between.Seconds() {
			x.long += between
		} else {
			x.long = 0
		}
		x.works = x.works || x.long >= deskLong
	}
	d.at, d.last = now, last
}

// apart: it is connected with the internet at most looks, or runs in several sessions.
func (x *deskSeen) apart() bool { return x.many || x.away*deskAway > x.looks }

// asked: another machine was connected to a port of this program.
func (d *deskWork) asked(name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	x := d.seen[strings.ToLower(name)]
	return x != nil && x.asked && !x.apart()
}

// list: those that are at work without a port that others use.
func (d *deskWork) list(now time.Time) (out []inventory.ByHand) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, x := range d.seen {
		if !x.works && !x.startup || x.apart() || now.Sub(x.at) > deskOver {
			continue
		}
		what := x.name
		if x.to != "" {
			what += ", connected to " + x.to
		}
		out = append(out, inventory.ByHand{What: "a program in somebody's session (" + what + ")", Fix: ownService, Desk: x.name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].What < out[j].What })
	return out
}

// startupText is what a file in a Startup folder says, its name first: a script names the
// program that it starts, and a shortcut holds the path of it, in one byte for each letter
// or in two.
func startupText(name string, b []byte) string {
	return "\\" + strings.ToLower(name+"\n"+strings.ReplaceAll(string(b), "\x00", ""))
}

// startedFrom: does one of these files start this program?
func startedFrom(files []string, exe string) bool {
	exe = strings.ToLower(exe) + ".exe"
	for _, f := range files {
		for rest := f; ; {
			i := strings.Index(rest, exe)
			if i < 0 {
				break
			}
			if i > 0 && strings.ContainsAny(rest[i-1:i], "\\/\"' \t\n=") {
				return true
			}
			rest = rest[i+1:]
		}
	}
	return false
}

// ofSite tells an address of the networks here (a private one, or one in a network of this
// machine's own) from one in the internet.
func ofSite(own []netip.Prefix) func(netip.Addr) bool {
	return func(a netip.Addr) bool {
		a = a.Unmap()
		for _, p := range own {
			if p.Masked().Contains(a) {
				return true
			}
		}
		return a.IsPrivate() || a.IsLinkLocalUnicast()
	}
}
