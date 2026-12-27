package main

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// linuxServices stops and starts a Linux machine's services the way its
// system does: through systemd where that runs, else through Upstart's jobs
// and the init scripts. No name goes through a shell.
type linuxServices struct {
	root string // "/"; a made-up machine in tests
	run  func(limit time.Duration, name string, args ...string) (out string, code int, err error)
	note func(string) // something a person has to know of a stop that worked
}

func (l linuxServices) at(p string) string { return filepath.Join(l.root, p) }

func (l linuxServices) systemd() bool { return dirExists(l.at("run/systemd/system")) }

// runSystem runs one of the system's own programs. A daemon that an init
// script leaves behind may hold on to the output: nobody waits for that.
func runSystem(limit time.Duration, name string, args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	const path = "/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/sbin:/usr/local/bin"
	for _, d := range strings.Split(path, ":") {
		if !strings.Contains(name, "/") && fileExists(filepath.Join(d, name)) {
			name = filepath.Join(d, name)
		}
	}
	c := exec.CommandContext(ctx, name, args...)
	c.Dir, c.Env = "/", []string{"PATH=" + path, "LC_ALL=C", "TERM=dumb"}
	var b bytes.Buffer
	c.Stdout, c.Stderr, c.WaitDelay = &b, &b, 2*time.Second
	err := c.Run()
	if ctx.Err() != nil {
		return b.String(), -1, fmt.Errorf("no answer within %s", limit)
	}
	code := -1
	if c.ProcessState != nil {
		code = c.ProcessState.ExitCode()
	}
	if code == 0 {
		err = nil
	}
	return b.String(), code, err
}

// The kinds of unit that are stopped and started: a service, and what
// starts one by itself.
var svcUnit = regexp.MustCompile(`\.(service|socket|timer|path)$`)
var otherUnit = regexp.MustCompile(`\.(target|slice|scope|mount|automount|swap|device)$`)

// keptUnits: this machine, or hcimig on it, does not go on without them.
var keptUnits = regexp.MustCompile(`^(systemd-.*|dbus|dbus-broker|` + serviceName + `)\.(service|socket)$`)

func unitName(n string) (string, error) {
	switch {
	case svcUnit.MatchString(n):
		return n, nil
	case otherUnit.MatchString(n):
		return "", fmt.Errorf("it is not a service: name the services themselves (a container: the service that starts it)")
	}
	return n + ".service", nil
}

// show reads properties of one unit.
func (l linuxServices) show(u string) (map[string]string, error) {
	args := []string{"show"}
	for _, p := range []string{"Id", "LoadState", "ActiveState", "Result", "CanStart", "CanStop", "Transient", "RequiredBy", "RequisiteOf", "BoundBy", "ConsistsOf", "PropagatesStopTo", "TriggeredBy"} {
		args = append(args, "-p", p)
	}
	// Some systemctl end with 1 when they do not know one of these, and have said the
	// others (RHEL 7, for PropagatesStopTo). So it goes by what is said.
	out, code, err := l.run(time.Minute, "systemctl", append(args, u)...)
	m := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			m[k] = strings.TrimSpace(v)
		}
	}
	if err != nil && (code != 1 || m["ActiveState"] == "") {
		return nil, fmt.Errorf("systemctl show: %v: %s", err, clipOut(out))
	}
	if m["ActiveState"] == "" {
		return nil, fmt.Errorf("systemctl's answer was not understood: %s", clipOut(out))
	}
	return m, nil
}

// unitList reads a property that lists units; a newer systemctl puts a name
// with a backslash in quotes.
func unitList(v string) []string {
	var out []string
	for _, n := range strings.Fields(v) {
		if q := strings.TrimPrefix(n, "$"); len(q) > 2 && (q[0] == '"' || q[0] == '\'') {
			n = strings.ReplaceAll(strings.Trim(q, `"'`), `\\`, `\`)
		}
		out = append(out, n)
	}
	return out
}

func unitUp(p map[string]string) bool {
	return p["ActiveState"] != "inactive" && p["ActiveState"] != "failed"
}

func (l linuxServices) Look(name string) (svcState, error) {
	if !unitNameOK.MatchString(name) {
		return svcState{}, fmt.Errorf("%q is not a service's name", name)
	}
	if !l.systemd() {
		return l.lookInit(name)
	}
	u, err := unitName(name)
	if err != nil {
		return svcState{}, err
	}
	p, err := l.show(u)
	if err != nil {
		return svcState{}, err
	}
	if p["LoadState"] == "not-found" && !unitUp(p) {
		return svcState{}, nil
	}
	s := svcState{Found: true, Name: u, Running: unitUp(p)}
	if id := p["Id"]; id != "" {
		s.Name = id
	}
	switch p["ActiveState"] {
	case "active", "reloading":
		s.State = "Running"
	case "activating":
		s.State = "StartPending"
	case "deactivating":
		s.State = "StopPending"
	default:
		s.State = "Stopped"
		return s, nil
	}
	if p["CanStart"] == "no" || p["LoadState"] != "loaded" || p["Transient"] == "yes" {
		return svcState{}, fmt.Errorf("it runs, but systemd could not start it again (its unit is %s)", map[bool]string{true: "one made for this run only", false: p["LoadState"]}[p["Transient"] == "yes"])
	}
	const byHand = "systemd does not let %s be stopped by hand (RefuseManualStop in its unit)"
	if p["CanStop"] == "no" {
		return svcState{}, fmt.Errorf(byHand, s.Name)
	}
	// What goes down with it (systemd stops what requires it, is bound to it
	// or is a part of it), and before all of it what would start it again.
	seen := map[string]bool{s.Name: true}
	var starters, users []string
	var walk func(p map[string]string) error
	walk = func(p map[string]string) error {
		for _, n := range unitList(p["TriggeredBy"]) {
			if seen[n] || !svcUnit.MatchString(n) {
				continue
			}
			seen[n] = true
			if q, err := l.show(n); err != nil {
				return err
			} else if unitUp(q) {
				starters = append(starters, n)
			}
		}
		for _, k := range []string{"RequiredBy", "RequisiteOf", "BoundBy", "ConsistsOf", "PropagatesStopTo"} {
			for _, n := range unitList(p[k]) {
				if seen[n] {
					continue
				}
				seen[n] = true
				q, err := l.show(n)
				if err != nil {
					return err
				}
				if !unitUp(q) {
					continue
				}
				if err := walk(q); err != nil {
					return err
				}
				switch {
				case svcUnit.MatchString(n):
					if q["CanStop"] == "no" {
						return fmt.Errorf(byHand+", and it goes down with this one", n)
					}
					users = append(users, n)
				case strings.HasSuffix(n, ".mount") || strings.HasSuffix(n, ".swap"):
					return fmt.Errorf("%s needs it: stopping it would take that away from this machine", n)
				}
			}
		}
		return nil
	}
	if err := walk(p); err != nil {
		return svcState{}, err
	}
	s.Deps = append(starters, users...)
	for _, n := range append([]string{s.Name}, s.Deps...) {
		if keptUnits.MatchString(n) {
			return svcState{}, fmt.Errorf("stopping it would stop %s, which this machine or hcimig needs to go on", n)
		}
	}
	return s, nil
}

func (l linuxServices) Stop(name string, wait time.Duration) error {
	if !unitNameOK.MatchString(name) {
		return fmt.Errorf("%q is not a service's name", name)
	}
	if !l.systemd() {
		return l.initDo(name, "stop", wait)
	}
	u, err := unitName(name)
	if err != nil {
		return err
	}
	if out, _, err := l.run(wait, "systemctl", "stop", u); err != nil {
		return fmt.Errorf("%v: %s", err, clipOut(out))
	}
	p, err := l.show(u)
	if err != nil {
		return err
	}
	if unitUp(p) {
		return fmt.Errorf("it is %s again after its stop: something starts it", p["ActiveState"])
	}
	switch p["Result"] {
	case "timeout", "signal", "core-dump", "watchdog":
		l.note(u + " did not end by itself when it was stopped (systemd says: " + p["Result"] + "), it was ended by force. Its files are as after a crash: the application repairs them at its start on the new VM, if it can")
	}
	return nil
}

func (l linuxServices) Start(name string, wait time.Duration) error {
	if !unitNameOK.MatchString(name) {
		return fmt.Errorf("%q is not a service's name", name)
	}
	if l.goesDown() {
		return fmt.Errorf("this machine is shutting down")
	}
	if !l.systemd() {
		return l.initDo(name, "start", wait)
	}
	u, err := unitName(name)
	if err != nil {
		return err
	}
	if out, _, err := l.run(wait, "systemctl", "start", u); err != nil {
		return fmt.Errorf("%v: %s", err, clipOut(out))
	}
	return nil
}

// goesDown: the machine is shutting down or restarting; what is on the
// record is started when it is up again.
func (l linuxServices) goesDown() bool {
	if l.systemd() {
		out, _, _ := l.run(10*time.Second, "systemctl", "is-system-running")
		return strings.TrimSpace(out) == "stopping"
	}
	out, code, _ := l.run(10*time.Second, "runlevel")
	f := strings.Fields(out)
	return code == 0 && len(f) == 2 && (f[1] == "0" || f[1] == "6")
}

// ---------------------------------------------------------------------------
// Without systemd

// initName: the job or script of that name; job: it is one of Upstart's.
func (l linuxServices) initName(name string) (n string, script string, job bool) {
	n = strings.TrimSuffix(name, ".service")
	if strings.ContainsAny(n, `\`) || strings.HasPrefix(n, ".") {
		return n, "", false
	}
	if fileExists(l.at("etc/init/" + n + ".conf")) {
		return n, "", true
	}
	for _, d := range []string{"etc/init.d", "etc/rc.d/init.d"} {
		if p := l.at(filepath.Join(d, n)); fileExists(p) {
			return n, p, false
		}
	}
	return n, "", false
}

// lookInit asks a job or a script for its state. Many scripts answer
// "status" with nothing or with 0 whatever the state is: only a clear "not
// running" (LSB: 1, 2, 3) is taken, and "Running" is never said of one, so
// that it is always started again.
// Runs: not of an init script, whose word on that can be anything ("Started").
func (l linuxServices) Runs(name string) (bool, error) {
	s, err := l.Look(name)
	return s.Running && s.State != "Started", err
}

func (l linuxServices) lookInit(name string) (svcState, error) {
	n, script, job := l.initName(name)
	if script == "" && !job {
		return svcState{}, nil
	}
	s := svcState{Found: true, Name: n, State: "Started", Running: true}
	if job {
		out, _, err := l.run(30*time.Second, "initctl", "status", n)
		if err != nil {
			return svcState{}, fmt.Errorf("initctl status: %v: %s", err, clipOut(out))
		}
		if s.Running = !strings.Contains(out, "stop/"); s.Running {
			s.State = "Running" // Upstart knows
		}
	} else if _, code, _ := l.run(30*time.Second, script, "status"); code >= 1 && code <= 3 {
		s.Running = false
	}
	if !s.Running {
		s.State = "Stopped"
	}
	return s, nil
}

// asOwn: a daemon started from here is not to run below the machine's other
// programs, nor to be the first to go when memory runs out, as this one is;
// nor in the C locale that runSystem asks its questions in, which the machine's
// own scripts leave alone when it is set (a Java program would write "?" for
// every Thai letter); and it is not to hold on to an output that ends with
// this command.
const asOwn = `unset LC_ALL; echo 0 >/proc/self/oom_score_adj 2>/dev/null; renice 0 -p $$ >/dev/null 2>&1; ionice -c 0 -p $$ >/dev/null 2>&1; exec "$@" </dev/null >/dev/null 2>&1`

func (l linuxServices) initDo(name, verb string, wait time.Duration) error {
	n, script, job := l.initName(name)
	cmd := []string{script, verb}
	switch {
	case job:
		cmd = []string{"initctl", verb, n}
	case script == "":
		return fmt.Errorf("there is no script /etc/init.d/%s any more", n)
	}
	if _, code, err := l.run(wait, "sh", append([]string{"-c", asOwn, "hcimig"}, cmd...)...); err != nil {
		return fmt.Errorf("%s ended with status %d (%v)", strings.Join(cmd, " "), code, err)
	}
	if verb == "stop" {
		if s, err := l.lookInit(n); err == nil && s.Running {
			l.note(n + " was stopped by its script, which answers all the same that it runs: look whether it does (many scripts answer so whatever the state is)")
		}
	}
	return nil
}
