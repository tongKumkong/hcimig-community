//go:build go1.18
// +build go1.18

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"hcimig/internal/activation"
	"hcimig/internal/drives"
	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
)

// look: after its first start the new system says which ports it has open to other
// machines, and who is connected to them. The manager compares both with the old one. It
// can ask a TCP port itself; a service on UDP (a log server, RADIUS) answers nobody who
// asks it from outside, and was not missed before its users did. And an open port says
// nothing of the network, or the firewall, between it and those who used it. Each report
// carries the time too (post), so a clock that a time service sets right after the start,
// or that nobody does, is seen; and which services of the old machine do not run here
// (services.go). Where a program of the old machine ran at the desktop of somebody who was
// signed in, the manager asks for it by its name: whether it runs, and how many people are
// signed in here (no names). Of a Windows it asks why ports that the old machine had open
// stay silent (firewall.go). A Windows also says whether it is activated: to its licence
// the new VM is another machine, and it runs on without. And each says which disks and
// volumes it has (internal/drives): a disk that a Windows keeps offline, or a file system
// that Linux did not mount, stops no start, and was seen when its files were missed.
//
// Usage: hcimig-report look DIR LOG
//
// DIR holds report.conf, LOG takes a line at the start and at the end: a file of its
// own on Windows, where the script cannot write to one that another program has open.
//
// It reads the system's own tables of sockets, disks and mounts, and opens no connection but
// the one to the manager. It sends at once, when that has changed, and when the manager wants
// to hear again: the answer to each report says after how many seconds, and whether it wants
// to know who is connected, as far as it was not told yet. Without that word it ends, as
// it does when the report code is refused. The script calls it twice:
// beside its other work, so that the manager knows soon, and at its end, where the call
// waits for the first one or, after a restart of the system, goes on with it. How long
// it has gone on is kept in DIR: after four days, or a day in which nobody was reached,
// it is over whatever the manager said.
const (
	lookStep  = 15 * time.Second // the shortest pause between two readings
	lookRare  = 5 * time.Minute  // the longest
	lookShare = 1000             // a pause is at least so many times as long as the reading took
	lookFor   = 4 * 24 * time.Hour
	lookAway  = 24 * time.Hour
	lookBytes = 15 << 10 // the manager takes 16 KiB (toolsreport.go)
	lookParts = 5        // so many reports at a time: of a crowd the rest comes with the next ones
)

type lookRun struct {
	dir, job string
	name     func() string
	open     func() inventory.OpenPorts // reads the tables; talks: who is connected, as they stood then
	desk     func(want []string) *deskWord
	fire     func(ports []int) *fireWord
	licence  func(now time.Time) *inventory.Activation // of a Windows; nil: it does not say
	drives   func(now time.Time) *inventory.Drives     // nil: the system does not say it
	talks    func(users, calls int) (t *sockets.Talks, more bool, taken func())
	own      *services // those of the source (services.go); nil: none
	send     func(body []byte) (rc int, answer []byte)
	net      func() string // what the network looks like now
	now      func() time.Time
	sleep    func(time.Duration)
	out      io.Writer
}

func lookMain(dir, log string) int {
	text, err := readFile(filepath.Join(dir, "report.conf"))
	if err != nil {
		return notSent
	}
	conf := parseConf(text)
	r, w := &portReader{}, windowsLicence(activation.Now)
	d := drivesNow(drives.Now)
	l := lookRun{dir: dir, job: conf["job"], name: hostName, open: r.open, desk: deskNow, fire: fireNow, licence: w.now, drives: d.now, talks: r.tally.Talks, net: netState, now: time.Now, sleep: time.Sleep, out: logFile(log)}
	l.send = func(body []byte) (int, []byte) { return deliver(conf, body, io.Discard) }
	for {
		over, busy := alone(filepath.Join(dir, "look.lock"))
		if !busy {
			defer over()
			l.own = servicesOf(dir, l.out)
			return l.loop()
		}
		time.Sleep(lookStep) // the first call is at it
	}
}

// logFile is written line by line and not held open in between.
type logFile string

func (name logFile) Write(b []byte) (int, error) {
	f, err := os.OpenFile(string(name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return f.Write(b)
}

func (l lookRun) loop() int {
	done, kept := filepath.Join(l.dir, "look.done"), filepath.Join(l.dir, "look.waited")
	if _, err := os.Stat(done); err == nil {
		return sent
	}
	started := l.own.begin(waitedBefore(kept))
	rc, why := l.looks(kept)
	os.WriteFile(done, nil, 0600)
	l.say(why)
	started()
	return rc
}

func (l lookRun) say(s string) {
	fmt.Fprintf(l.out, "%s hcimig: open ports: %s"+eol, l.now().Format("2006-01-02 15:04:05"), s)
}

func (l lookRun) looks(kept string) (rc int, why string) {
	before, begun := waitedBefore(kept), l.now()
	heard, wanted := begun, begun // when the manager was last reached, and when it wants to hear again
	step, away, talks := lookStep, lookStep, false
	var last string
	var desk []string // the programs that the manager asks for
	var shut []int    // the ports that it asks for, and what the firewall has to do with them
	var fire *fireWord
	var fireAt time.Time // read again from then on
	for {
		licence, has := l.licence(l.now()), l.drives(l.now())
		at := l.now()
		ran := before + at.Sub(begun)
		if keepWaited(kept, ran); ran >= lookFor {
			return sent, "it is over after four days"
		}
		word := lookWord{Name: l.name(), Open: l.open(), Drives: has, Activation: licence}
		if len(desk) > 0 {
			word.Desk = l.desk(desk)
		}
		took := l.now().Sub(at)
		if began := l.now(); len(shut) == 0 {
			fire = nil
		} else if !began.Before(fireAt) {
			fire = l.fire(shut)
			fireAt = l.now().Add(bounded(fireShare*l.now().Sub(began), lookStep, fireRare))
		}
		word.Firewall, word.Services = fire, l.own.report()
		if b, _ := json.Marshal(word); string(b) != last || !at.Before(wanted) {
			rc, a := l.tell(word, talks)
			switch {
			case rc == refused:
				return rc, "the manager takes no more reports from this system"
			case rc != sent && at.Sub(heard) >= lookAway:
				return rc, "the manager was not reached for a day; it is not tried again"
			case rc != sent:
				l.pause(away)
				away = bounded(2*away, lookStep, lookRare)
				continue
			}
			if a.Again <= 0 {
				return sent, "the manager was told which ports this system has open to other machines"
			}
			if last == "" {
				l.say("the manager is told which ports this system has open to other machines, and again when that changes")
			}
			if a.Talks && !talks {
				l.say("the manager is also told which machines are connected to them")
			}
			if fmt.Sprint(a.Firewall) != fmt.Sprint(shut) {
				shut, fireAt = a.Firewall, time.Time{}
			}
			again := time.Duration(a.Again) * time.Second
			talks, desk, last, heard, wanted, away = a.Talks, a.Desk, string(b), at, at.Add(again), lookStep
			if step = bounded(again/4, lookStep, lookRare); len(desk) > 0 && word.Desk == nil || len(shut) > 0 && fireAt.IsZero() {
				step = lookStep // asked for just now
			}
		}
		l.sleep(bounded(lookShare*took, step, lookRare))
	}
}

func hostName() string {
	name, _ := os.Hostname()
	return name
}

// lookWord is what a report says of this system: its name, the ports it has open, its disks
// and volumes, how the services of the source are here, whether a Windows is activated and,
// where the manager asks for them, which of these programs run and what the firewall does
// with these ports.
type lookWord struct {
	Name       string                 `json:"name"` // the computer name
	Open       inventory.OpenPorts    `json:"open"`
	Drives     *inventory.Drives      `json:"drives,omitempty"`
	Services   *inventory.OwnServices `json:"services,omitempty"`
	Desk       *deskWord              `json:"desk,omitempty"`
	Firewall   *fireWord              `json:"firewall,omitempty"`
	Activation *inventory.Activation  `json:"activation,omitempty"`
}

type deskWord struct {
	People int      `json:"people"` // so many are signed in
	Runs   []string `json:"runs"`
}

// lookAnswer is what the manager wants: to hear again after so many seconds (0: no more),
// who is connected, whether these programs run, and whether the firewall keeps these ports
// closed.
type lookAnswer struct {
	Again    int      `json:"again_s"`
	Talks    bool     `json:"talks"`
	Desk     []string `json:"desk"`
	Firewall []int    `json:"firewall"`
}

// tell says that and, where the manager wants to know it, who has come since the last
// word.
func (l lookRun) tell(word lookWord, talks bool) (rc int, a lookAnswer) {
	for i := 0; i < lookParts; i++ {
		body, more, taken := l.body(word, talks)
		rc, answer := l.send(body)
		if rc != sent {
			return rc, a
		}
		taken()
		var in struct {
			Look lookAnswer `json:"look"`
		}
		json.Unmarshal(answer, &in)
		if a = in.Look; !more || a.Again <= 0 {
			break
		}
	}
	return sent, a
}

func (l lookRun) body(word lookWord, talks bool) (b []byte, more bool, taken func()) {
	say := map[string]interface{}{"job": l.job, "event": "look", "tool": "hcimig", "tls": "pinned", "name": word.Name, "open": word.Open}
	if word.Desk != nil {
		say["desk"] = word.Desk
	}
	if word.Firewall != nil {
		say["firewall"] = word.Firewall
	}
	if word.Activation != nil {
		say["activation"] = word.Activation
	}
	if word.Services != nil {
		o := *word.Services
		o.For = int(l.now().Sub(l.own.from) / time.Second)
		say["services"] = o
	}
	if word.Drives != nil {
		say["drives"] = word.Drives
		if b, _ = json.Marshal(say); len(b) > lookBytes {
			delete(say, "drives") // the rest gets through without
		}
	}
	if b, _ = json.Marshal(say); !talks {
		return b, false, func() {}
	}
	for n := 512; n > 0; n /= 2 { // so many as one report holds
		var t *sockets.Talks
		if t, more, taken = l.talks(n, n/8); t == nil {
			break
		}
		say["talks"] = t
		if b, _ = json.Marshal(say); len(b) <= lookBytes {
			break
		}
	}
	return b, more, taken
}

// pause waits before the manager is tried again. A change of the network ends it: the
// first try can come before the cards have their addresses.
func (l lookRun) pause(d time.Duration) {
	was, end := l.net(), l.now().Add(d)
	for l.now().Before(end) && l.net() == was {
		l.sleep(laterStep / 2)
	}
}

func bounded(d, low, high time.Duration) time.Duration {
	if d > high {
		return high
	}
	if d < low {
		return low
	}
	return d
}

// unhurried asks the system for something that it may take its time for. It is asked once in
// a while, beside the other work, and what it said last stands until its answer is there.
type unhurried[T any] struct {
	ask   func() T
	every time.Duration
	wait  time.Duration // so long the other work waits for the answer, each time
	last  T             // at first: what is said before the first answer
	at    time.Time
	comes chan T // the answer; nil: it is not being asked
}

func (u *unhurried[T]) now(now time.Time) T {
	if u.comes == nil && (u.at.IsZero() || now.Sub(u.at) >= u.every) {
		u.at, u.comes = now, make(chan T, 1)
		go func(c chan<- T) { c <- u.ask() }(u.comes)
	}
	if u.comes != nil {
		select {
		case u.last = <-u.comes:
			u.comes = nil
		case <-time.After(u.wait):
		}
	}
	return u.last
}

// drivesNow: what the system says of its disks and volumes (nil: nothing), or that it has
// not answered yet.
func drivesNow(ask func() *inventory.Drives) *unhurried[*inventory.Drives] {
	return &unhurried[*inventory.Drives]{ask: ask, every: time.Minute, wait: 5 * time.Second, last: &inventory.Drives{Asked: true}}
}

// windowsLicence: what a Windows says of its activation; nil: this system says nothing of
// it. While its licence service takes its time, that is said.
func windowsLicence(ask func() (inventory.Activation, bool)) *unhurried[*inventory.Activation] {
	return &unhurried[*inventory.Activation]{every: lookRare, wait: 10 * time.Second, last: &inventory.Activation{State: inventory.ActivationAsked},
		ask: func() *inventory.Activation {
			if a, ok := ask(); ok {
				return &a
			}
			return nil
		}}
}

// portReader names the programs behind the ports as the agent on the source did. To
// find them is what costs time, so it is done once for each, and not for one that is
// open for a moment only.
type portReader struct {
	names map[portKey]string
	seen  map[portKey]bool
	tally sockets.Tally
}

type portKey struct {
	udp   bool
	port  int
	owner uint64
}

func (r *portReader) open() (o inventory.OpenPorts) {
	r.tally.Read()
	ports := sockets.Ports()
	first := r.seen == nil
	names, seen := map[portKey]string{}, map[portKey]bool{}
	var ask []sockets.Port
	for _, p := range ports {
		k := portKey{p.UDP, p.Port, p.Owner}
		if n, ok := r.names[k]; ok {
			names[k] = n
		} else if first || r.seen[k] {
			ask = append(ask, p)
		}
		seen[k] = true
	}
	if len(ask) > 0 {
		for i, n := range sockets.Names(ask) {
			names[portKey{ask[i].UDP, ask[i].Port, ask[i].Owner}] = n
		}
	}
	r.names, r.seen = names, seen
	for _, p := range ports {
		l := inventory.Listen{Port: p.Port, By: names[portKey{p.UDP, p.Port, p.Owner}]}
		if p.UDP {
			o.UDP = append(o.UDP, l)
		} else {
			o.TCP = append(o.TCP, l)
		}
	}
	from, to := sockets.HandOut(false)
	o.TCP = inventory.FixedListens(o.TCP, from, to)
	from, to = sockets.HandOut(true)
	o.UDP = inventory.FixedUDP(o.UDP, from, to)
	return o
}
