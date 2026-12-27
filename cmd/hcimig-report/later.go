package main

import (
	"fmt"
	"io"
	"io/ioutil"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// later: the last word of a first start that reached nobody is said again.
// A person may start the new VM with its network cards disconnected, and a
// first start may come before the network lets it out: the reporter's own
// tries end after 40 seconds, and the manager then never heard that the
// system is up.
//
// Usage: hcimig-report later DIR REPORTER [ARG...]
//
// The reporter leaves a file later-EVENT in DIR for every report that has
// to arrive and removes it when it did (or when the manager refused it).
// The file holds the reporter's arguments, one a line, and lines "env
// NAME=VALUE". The reporter itself is run again, not the old report sent:
// the addresses it names are those of now. The pauses grow from one minute
// to a quarter of an hour, a change of the network ends a pause, and after a
// day it is over. How long it has waited is kept in DIR: a restart of the
// system goes on with it.
const (
	laterFor   = 24 * time.Hour
	laterFirst = time.Minute
	laterMost  = 15 * time.Minute
	laterStep  = 10 * time.Second
)

type laterRun struct {
	dir   string
	run   func(args, env []string)
	net   func() string // what the network looks like now
	now   func() time.Time
	sleep func(time.Duration)
	out   io.Writer
}

func laterMain(args []string, out io.Writer) int {
	if len(args) < 2 {
		return notSent
	}
	l := laterRun{dir: args[0], net: netState, now: time.Now, sleep: time.Sleep, out: out}
	l.run = func(more, env []string) {
		c := exec.Command(args[1], append(append([]string(nil), args[2:]...), more...)...)
		c.Env = append(append(os.Environ(), "HCIMIG_REP_LATE=1"), env...)
		c.Stdout, c.Stderr = out, out
		c.Run()
	}
	return l.loop()
}

func (l laterRun) loop() int {
	kept := filepath.Join(l.dir, "later.waited")
	before := waitedBefore(kept)
	begun, pause, said := l.now(), laterFirst, false
	for {
		marks, _ := filepath.Glob(filepath.Join(l.dir, "later-*"))
		if len(marks) == 0 {
			return sent
		}
		waited := before + l.now().Sub(begun)
		if waited >= laterFor {
			fmt.Fprintf(l.out, "%s hcimig: report: nobody was reached for a day; it is not tried again\r\n", l.now().Format("2006-01-02 15:04:05"))
			return notSent
		}
		if !said {
			said = true
			fmt.Fprintf(l.out, "%s hcimig: report: nobody was reached; it is tried again for a day at most, and as soon as the network of this system changes\r\n", l.now().Format("2006-01-02 15:04:05"))
		}
		was, end, changed := l.net(), l.now().Add(pause), false
		for !changed && l.now().Before(end) {
			l.sleep(laterStep)
			changed = l.net() != was
		}
		keepWaited(kept, before+l.now().Sub(begun))
		if pause *= 2; changed {
			pause = laterFirst
		} else if pause > laterMost {
			pause = laterMost
		}
		for _, m := range marks {
			if args, env := markOf(m); len(args) > 0 {
				l.run(args, env)
			}
		}
	}
}

// waitedBefore, keepWaited: how long something has gone on, over the restarts of the
// system. Not when it began: the clock of a new VM may be set in between.
func waitedBefore(file string) time.Duration {
	b, _ := ioutil.ReadFile(file)
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n < 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

func keepWaited(file string, d time.Duration) {
	ioutil.WriteFile(file, []byte(strconv.Itoa(int(d/time.Second))), 0600)
}

func markOf(path string) (args, env []string) {
	b, err := readFile(path)
	if err != nil {
		return nil, nil
	}
	for _, s := range strings.Split(strings.TrimSuffix(strings.Replace(string(b), "\r", "", -1), "\n"), "\n") {
		if strings.HasPrefix(s, "env ") {
			env = append(env, s[4:])
		} else {
			args = append(args, s)
		}
	}
	return args, env
}

// netState: the cards that are up with their addresses, and on Linux which
// of them has a link.
func netState() string {
	var s []string
	cards, _ := net.Interfaces()
	for _, c := range cards {
		as, _ := c.Addrs()
		s = append(s, fmt.Sprint(c.Name, c.Flags, as))
	}
	links, _ := filepath.Glob("/sys/class/net/*/carrier")
	for _, f := range links {
		b, _ := ioutil.ReadFile(f)
		s = append(s, f+"="+strings.TrimSpace(string(b)))
	}
	return strings.Join(s, " ")
}

// lastWord: the events that say how a first start ended. Only they are said
// again later: a "start" is said by whatever comes after it.
func lastWord(event string) bool {
	switch event {
	case "ok", "gave-up", "up":
		return true
	}
	return false
}
