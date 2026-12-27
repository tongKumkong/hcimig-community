//go:build go1.18
// +build go1.18

package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/svc"
)

// services: the services of the source's own programs that ran there when the final copy
// began (internal/source, ran.go). A new VM is a restart: what somebody had once started by
// hand is not there after it, and a service that starts with the system may fail on the new
// VM. So this program starts those that are set to start by hand, and says with its other
// words (look.go) which of them all do not run.
//
// DIR/look.services has a line for each, in the order in which they were started on the
// source: "auto NAME" for one that starts with the system, "hand NAME" for the others.
// Those are started once the first are up: what they need is there then. One that does not
// stay up is tried twice more. One that ended by itself, or that a person stopped, is left
// alone. A restart in the first hour, for a driver or the platform's tools, or to see
// whether the new VM comes up again, repeats it; a later one is as it was on the source.
// How a service starts is not changed.
const (
	svcFirst  = time.Hour
	svcStep   = 5 * time.Second
	svcSettle = 3 * time.Minute // what starts with the system is up by then, or does not come
	svcNext   = time.Minute     // so long one has to come up before the next is started
	svcEvery  = time.Minute     // the look at all of them, for the manager
	svcSaid   = 20              // so many names of a kind are told to it: one report is not long
)

// svcTries: how long after the one before each try comes.
var svcTries = []time.Duration{0, 2 * time.Minute, 5 * time.Minute}

type services struct {
	auto, hand []string
	look       func(names []string) map[string]svc.State
	start      func(name string) error
	now        func() time.Time
	sleep      func(time.Duration)
	out        io.Writer

	from    time.Time // since when they are looked at
	mu      sync.Mutex
	began   map[string]error // what came of the last order to start one
	over    bool             // nothing is started any more
	at      time.Time
	last    *inventory.OwnServices
	started []string
}

// servicesOf reads which there are; nil: none.
func servicesOf(dir string, out io.Writer) *services {
	s := &services{look: svc.Look, start: svc.Start, now: time.Now, sleep: time.Sleep, out: out, began: map[string]error{}}
	text, _ := readFile(filepath.Join(dir, "look.services"))
	for _, l := range strings.Split(string(text), "\n") {
		switch how, name, _ := strings.Cut(strings.TrimSpace(l), " "); {
		case name == "", name[0] == '-': // (nothing that systemctl takes for an option)
		case how == "auto":
			s.auto = append(s.auto, name)
		case how == "hand":
			s.hand = append(s.hand, name)
		}
	}
	if len(s.auto)+len(s.hand) == 0 {
		return nil
	}
	s.from = s.now()
	return s
}

func (s *services) say(text string) {
	fmt.Fprintf(s.out, "%s hcimig: services: %s"+eol, s.now().Format("2006-01-02 15:04:05"), text)
}

// begin starts those that are set to start by hand, beside the look. before: how long that
// has gone on already. The answer waits for the end of it.
func (s *services) begin(before time.Duration) (ended func()) {
	if s == nil {
		return func() {}
	}
	if len(s.hand) == 0 || before >= svcFirst {
		s.over = true
		return func() {}
	}
	end := make(chan struct{})
	go func() { defer close(end); s.startByHand() }()
	return func() { <-end }
}

func (s *services) startByHand() {
	begun := s.now()
	for _, wait := range svcTries {
		s.sleep(wait)
		for s.now().Sub(begun) < svcSettle && !s.autoUp() {
			s.sleep(svcStep)
		}
		for _, n := range s.hand {
			s.startOne(n)
		}
	}
	s.mu.Lock()
	s.over = true
	s.mu.Unlock()
}

func (s *services) autoUp() bool {
	is := s.look(s.auto)
	for _, n := range s.auto {
		if x, ok := is[n]; ok && !x.Up && !x.Gone && x.Auto {
			return false
		}
	}
	return true
}

func (s *services) startOne(name string) {
	is, ok := s.look([]string{name})[name]
	_, tried := s.began[name]
	if !ok || is.Up || is.Waits || is.Gone || tried && is.Error == "" && s.began[name] == nil {
		return
	}
	err := s.start(name)
	s.mu.Lock()
	if s.began[name] = err; err == nil && !contains(s.started, name) && len(s.started) < svcSaid {
		s.started = append(s.started, name)
	}
	s.mu.Unlock()
	if err != nil {
		s.say(name + " ran on the old machine and is set to start by hand; it could not be started: " + oneLine(err.Error()))
		return
	}
	s.say(name + " is started: it ran on the old machine, and is set to start by hand")
	for end := s.now().Add(svcNext); s.now().Before(end); { // the next one may need it
		s.sleep(svcStep)
		if x := s.look([]string{name})[name]; !x.Waits {
			return
		}
	}
}

// report says which of them do not run now; nil: nothing is known of them.
func (s *services) report() *inventory.OwnServices {
	if s == nil {
		return nil
	}
	if s.last != nil && s.now().Sub(s.at) < svcEvery {
		return s.last
	}
	is := s.look(append(append([]string{}, s.auto...), s.hand...))
	if len(is) == 0 {
		return s.last
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o := &inventory.OwnServices{Started: append([]string{}, s.started...)}
	one := func(n string, hand bool) {
		x, ok := is[n]
		if !ok || x.Gone || !hand && !x.Up && !x.Auto { // switched off or removed since: nobody wants it to run
			return
		}
		if o.All++; x.Up && !x.New {
			return
		}
		d := inventory.DownService{Name: n, ByHand: hand, Waits: x.Up || x.Waits || hand && !s.over, Error: x.Error}
		if err := s.began[n]; err != nil {
			d.Error = oneLine(err.Error())
		}
		if len(o.Down) == svcSaid {
			o.More++
			return
		}
		o.Down = append(o.Down, d)
	}
	for _, n := range s.auto {
		one(n, false)
	}
	for _, n := range s.hand {
		one(n, true)
	}
	s.last, s.at = o, s.now()
	return o
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
