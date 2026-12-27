package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"hcimig/internal/hyperv"
	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/source"
	"hcimig/internal/statedir"
	"hcimig/internal/trace"
)

// Services stopped on this machine before a final copy (the manager's side
// and the reasons: manager/winsource.go).
//
// A person chose, for this machine, services that are stopped for the final
// copy: their files are closed on disk and nobody writes to them any more.
// This program stops exactly those, and before each the running services
// that depend on it, the way Windows' own Services window (or systemd) does.
// They are stopped when the new VM has answered and before the copy reads
// anything (runPassCtl); on a Linux whose writes are recorded they run on
// until little is left to read (settling.go). What can be done before is done
// before.
//
// Each is written down on this machine before it is stopped
// (svcRecordFile), so that whatever ends this program or the machine, the
// next start knows it. A service that was stopped comes back whenever the
// cutover does not happen:
//
//   - the final copy does not end well (one could not be stopped, the
//     connection is gone, a person stopped it): started again here, at
//     once. A new try of the final copy stops them again;
//   - this program died in the final copy: its next start does it
//     (servicesAtStart);
//   - the final copy ended well and the cutover did not go on: the manager
//     says so ("start-services"), again and again until it is answered;
//   - the manager is gone after the final copy: they are started when it was
//     not heard for as long as its order said (Command.ServicesAlone).
//
// After that copy this program looks whether they are stopped still: the
// machine starts them itself when it is restarted, and a person or a monitor
// can. The manager is told with each poll (svcRecord.Again), and says what
// becomes of the others.
//
// They stay stopped once the manager says that the new VM took over
// ("keep-services"): a service started again on the old machine would take
// writes the new VM never sees. A manager from before that word sends no
// ServicesAlone, and then only its order starts them. This program never
// starts a service it did not stop.

// svcState is what the system says of one service.
type svcState struct {
	Found   bool
	Name    string   // its own name, in the system's spelling
	State   string   // Running, Stopped, StopPending, ... ("Running" only where the system is sure)
	Running bool     // anything but Stopped
	Deps    []string // what has to be stopped before it and is not stopped, in the order to stop it
}

// svcControl is the system's service control, as far as this file needs it.
type svcControl interface {
	Look(name string) (svcState, error)
	Stop(name string, wait time.Duration) error
	Start(name string, wait time.Duration) error
	// Runs: it runs, or is starting or ending, and the system is sure of it.
	// Cheap enough to be asked twice a minute.
	Runs(name string) (bool, error)
}

// svcRecord is what this program stopped and has not started again.
type svcRecord struct {
	Job     string    `json:"job"`
	At      time.Time `json:"at"`
	Asked   []string  `json:"asked"`
	Stopped []string  `json:"stopped"` // in the order they were stopped
	// Stage: how far the cutover they were stopped for is known to be.
	// "": written by a release before 2026-12-24, which did not say.
	Stage string `json:"stage,omitempty"`
	// Copied: when the final copy ended well. AloneS: the seconds without a
	// word from the manager after which they are started again from then on
	// (Command.ServicesAlone; 0: only when it says so).
	Copied *time.Time `json:"copied,omitempty"`
	AloneS int        `json:"alone_s,omitempty"`
	// UpS: for how many seconds this machine had been running then.
	UpS int64 `json:"up_s,omitempty"`
	// Again: why they do not count as stopped since that copy any more
	// (lookAgain). The manager hears it with each poll, until its order.
	Again string `json:"again,omitempty"`
	// PID: the hcimig that looks after it (serviceshere.go).
	PID int `json:"pid,omitempty"`
	// On: the machine they are stopped on.
	On *madeOn `json:"on,omitempty"`
}

// The stages of a record.
const (
	svcInFinal = "final-copy" // the final copy has not ended: without this program it never does
	svcCopied  = manager.ServicesCopied
	svcStay    = manager.ServicesStay
	svcKept    = manager.ServicesKept
)

// waits: the final copy is over, and no word came yet that the new VM took over.
func (r *svcRecord) waits() bool { return r.Stage == svcCopied || r.Stage == svcStay }

// svcStore keeps the record (a file; a variable in tests).
type svcStore interface {
	load() (*svcRecord, error)
	save(*svcRecord) error
	clear() error
}

// The same rules as the manager's (winsource.go): a service's own name on
// Windows, a unit's or an init script's on Linux, and nothing that could be
// anything else in a command.
var (
	winNameOK  = regexp.MustCompile(`^[A-Za-z0-9_.$#-]([A-Za-z0-9_.$#()+@ -]{0,198}[A-Za-z0-9_.$#()+@-])?$`)
	unitNameOK = regexp.MustCompile(`^[A-Za-z0-9_.:@\\][A-Za-z0-9_.:@\\-]{0,199}$`)
)

func svcNameOK(n string) bool { return winNameOK.MatchString(n) || unitNameOK.MatchString(n) }

// How long the services may take: all of them together to stop (the
// manager waits that long before it looks at a silent copy), one to start.
// First values, to be checked with real databases.
var (
	svcStopBudget = 15 * time.Minute
	svcStartWait  = 5 * time.Minute
)

// svcMu: one stop or start of services at a time, and none while this
// program removes itself.
var svcMu sync.Mutex

func hasName(list []string, n string) bool {
	for _, x := range list {
		if strings.EqualFold(x, n) {
			return true
		}
	}
	return false
}

// directoryLast: the names with a domain controller's directory at the end.
// What is stopped last is started first, and a service that signs in with an
// account of the domain does not start before it.
func directoryLast(names []string) []string {
	var out, dir []string
	for _, n := range names {
		if strings.EqualFold(n, inventory.DirectoryService) {
			dir = append(dir, n)
		} else {
			out = append(out, n)
		}
	}
	return append(out, dir...)
}

// stopServices stops the named services for the final copy of job and
// returns every service that is stopped for it now (dependents included,
// those of an earlier try of the same cutover too). An error: nothing may be
// cut over from that copy. What this program had stopped is started again
// with back; without it that waits until the copy has failed for it
// (servicesAfterFinal), when this machine's network is open again, and the
// manager, which knows of some that they are stopped, is told.
// halt (nil: never) is asked before each service: a person stopped the
// copy, so no further service is stopped and what was stopped is started
// again (the lab, 2026-12-11: services went on being stopped for 4 s after
// the stop).
func stopServices(lt *trace.Logger, ctl svcControl, st svcStore, job string, names []string, budget time.Duration, halt func() bool, back bool) ([]string, error) {
	names = directoryLast(servicesNamed(ctl, names))
	rec, err := st.load()
	f := trace.F{"stop": names, "os": runtime.GOOS}
	if rec != nil && rec.Job == job && len(rec.Stopped) > 0 {
		f["still"] = rec.Stopped // since an earlier try of this cutover
	}
	sp := lt.Step("source.services", f)
	for _, n := range names {
		if !svcNameOK(n) {
			return nil, sp.End(fmt.Errorf("%q is not a service's name; nothing was stopped and the final copy is not made", n))
		}
	}
	if err != nil {
		sp.Warnf("this machine's record of services stopped earlier cannot be read (%v): it is started anew", err)
		rec = nil
	}
	if rec != nil && rec.Job != job {
		// Another migration of this machine stopped them and never started
		// them again (it was cut over, or given up by hand): they are not
		// this cutover's to start.
		if len(rec.Stopped) > 0 {
			sp.Infof("services stopped for an earlier migration of this machine and not started since are left as they are, and are not this cutover's to start again: %s", strings.Join(rec.Stopped, ", "))
		}
		rec = nil
	}
	if rec == nil {
		rec = &svcRecord{Job: job, At: time.Now()}
	}
	rec.Job, rec.Asked, rec.Stage, rec.Copied, rec.AloneS, rec.UpS, rec.Again = job, names, svcInFinal, nil, 0, 0, ""
	deadline := time.Now().Add(budget)
	fail := func(err error) ([]string, error) {
		again := ""
		switch {
		case len(rec.Stopped) == 0:
			st.clear() // the one that could not be stopped was on it
		case !back:
			if serr := st.save(rec); serr != nil {
				sp.Warnf("this machine's record of stopped services could not be written: %v", serr)
			}
		default:
			started, failed := startRecorded(sp, ctl, st, rec)
			again = ". Started again: " + orNone(started)
			if len(failed) > 0 {
				again += ". Not started again, start them yourself: " + strings.Join(failed, "; ")
			}
		}
		if !back {
			return nil, sp.End(fmt.Errorf("%v. There is no cutover from this copy, and nothing was switched", err))
		}
		return nil, sp.End(fmt.Errorf("%v. The final copy is not made, and nothing was switched%s", err, again))
	}
	stop1 := func(n, why string) error {
		if halt != nil && halt() {
			return fmt.Errorf("the copy was stopped by the operator before %s was stopped: no more services are stopped", n)
		}
		left := time.Until(deadline)
		if left < 5*time.Second {
			return fmt.Errorf("stopping the services took longer than %s; %s was not stopped any more", budget, n)
		}
		// Written down first: ended between the two, this program would
		// leave a service stopped that nobody knows of.
		had := hasName(rec.Stopped, n)
		if !had {
			rec.Stopped = append(rec.Stopped, n)
		}
		drop := func() {
			if !had {
				rec.Stopped = rec.Stopped[:len(rec.Stopped)-1]
			}
		}
		if err := st.save(rec); err != nil {
			drop()
			return fmt.Errorf("the service %s was not stopped: that it is stopped could not be written down on this machine (%v)", n, err)
		}
		sp.Infof("stopping %s%s", n, why)
		t0 := time.Now()
		if err := ctl.Stop(n, left); err != nil {
			// One that is only late with its stop stays on the record: it
			// ends some time, and has to be started again then.
			if s, lerr := ctl.Look(n); lerr == nil && s.State == "Running" {
				drop()
			}
			return fmt.Errorf("the service %s could not be stopped: %v", n, err)
		}
		sp.Infof("%s is stopped (%s)", n, time.Since(t0).Round(100*time.Millisecond))
		return nil
	}
	var idle []string
	for _, n := range names {
		s, err := lookService(ctl, n)
		if err != nil {
			return fail(err)
		}
		if s.Name != "" {
			n = s.Name
		}
		if !s.Running {
			if hasName(rec.Stopped, n) {
				sp.Infof("%s is still stopped from an earlier try of this cutover", n)
			} else {
				idle = append(idle, n)
				sp.Infof("%s is not running: left as it is, and not started later", n)
			}
			continue
		}
		for _, d := range s.Deps {
			if err := stop1(d, " (it depends on "+n+")"); err != nil {
				return fail(err)
			}
		}
		if err := stop1(n, ""); err != nil {
			return fail(err)
		}
	}
	sp.Set("stopped", rec.Stopped)
	sp.Set("not_running", idle)
	msg := "no service had to be stopped: none of the chosen ones was running"
	if len(rec.Stopped) > 0 {
		msg = "stopped for the final copy, as chosen for this machine: " + strings.Join(rec.Stopped, ", ") +
			". Their files are closed; they are started again if the cutover does not happen and stay stopped after it. To start them by hand: " + startByHand(runtime.GOOS, rec.Stopped)
	} else {
		st.clear()
	}
	sp.EndMsg(nil, msg)
	return append([]string(nil), rec.Stopped...), nil
}

// servicesNamed: what a person wrote, as the names of this machine's services. A
// blank can be a part of a name (also of the one that the Services window displays),
// and can stand between two names.
func servicesNamed(ctl svcControl, names []string) (out []string) {
	for _, n := range names {
		words := strings.Fields(n)
		if len(words) > 1 && svcNameOK(n) {
			if s, err := ctl.Look(n); err != nil {
				words = []string{n}
			} else if s.Found {
				words = []string{s.Name}
			}
		}
		for _, w := range words {
			if !hasName(out, w) {
				out = append(out, w)
			}
		}
	}
	return out
}

// lookService: the service of that name as it is now, or why it is not stopped
// for a copy.
func lookService(ctl svcControl, n string) (svcState, error) {
	s, err := ctl.Look(n)
	if err != nil {
		return s, fmt.Errorf("the service %s could not be looked up: %v", n, err)
	}
	if !s.Found {
		return s, fmt.Errorf("there is no service called %q on this machine (%s)", n, svcNameHint(runtime.GOOS))
	}
	for _, d := range s.Deps {
		if s.Running && !svcNameOK(d) {
			return s, fmt.Errorf("the service %q depends on %s and runs; its name is one hcimig does not put into a command, so %s is not stopped", d, s.Name, s.Name)
		}
	}
	return s, nil
}

func orNone(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, ", ")
}

// svcNameHint says which name is meant.
func svcNameHint(goos string) string {
	if goos == "windows" {
		return "the name \"sc query\" shows after SERVICE_NAME is meant"
	}
	return "the name \"systemctl list-units --type=service\" shows is meant, or without systemd the name of its script in /etc/init.d"
}

// startOrder is the order to start what was stopped in this one: the last
// first (a service before those that depend on it), and before all of them
// the sockets, which systemd does not open any more once their service runs.
func startOrder(stopped []string) []string {
	var socks, rest []string
	for i := len(stopped) - 1; i >= 0; i-- {
		if n := stopped[i]; strings.HasSuffix(n, ".socket") {
			socks = append(socks, n)
		} else {
			rest = append(rest, n)
		}
	}
	return append(socks, rest...)
}

// startByHand is what a person types to start them again.
func startByHand(goos string, stopped []string) string {
	return manager.StartServicesBy(goos, startOrder(stopped))
}

// startRecorded starts what the record says was stopped (startOrder). What
// could not be started stays in the record.
func startRecorded(sp *trace.Span, ctl svcControl, st svcStore, rec *svcRecord) (started, failed []string) {
	notYet := map[string]bool{}
	for _, n := range startOrder(rec.Stopped) {
		if !svcNameOK(n) {
			failed = append(failed, n+": not a name hcimig puts into a command")
			continue // dropped from the record: it cannot have been stopped by this program
		}
		s, err := ctl.Look(n)
		if err == nil && s.Found && s.State == "Running" {
			started = append(started, n+" (was running already)")
			continue
		}
		if err == nil && !s.Found {
			failed = append(failed, n+": no such service any more")
			continue
		}
		if err == nil {
			err = ctl.Start(n, svcStartWait)
		}
		if err != nil {
			failed = append(failed, n+": "+err.Error())
			notYet[n] = true
			continue
		}
		started = append(started, n)
	}
	var left []string // in the order they were stopped
	for _, n := range rec.Stopped {
		if notYet[n] {
			left = append(left, n)
		}
	}
	rec.Stopped = left
	if len(left) == 0 {
		if err := st.clear(); err != nil {
			sp.Warnf("this machine's record of stopped services could not be removed: %v", err)
		}
	} else if err := st.save(rec); err != nil {
		sp.Warnf("this machine's record of stopped services could not be written: %v", err)
	}
	return started, failed
}

// startServicesBack starts again the services this program stopped for the
// final copy of job, and returns its word on them for the manager. nil: it
// had stopped none for it. What was stopped for another migration of this
// machine is left as it is: that one may have been cut over, and its
// services stay stopped on the old machine.
func startServicesBack(lt *trace.Logger, ctl svcControl, st svcStore, job, why string) *manager.ServicesReport {
	rec, err := st.load()
	if err != nil {
		lt.Event(trace.Warn, "source.services", "this machine's record of the services hcimig stopped cannot be read ("+err.Error()+"): nothing is started. Start what was stopped by hand (the record of the cutover names them)", nil)
		return nil
	}
	if rec == nil || len(rec.Stopped) == 0 || rec.Job != job {
		return nil
	}
	sp := lt.Step("source.services", trace.F{"start": rec.Stopped, "why": why, "os": runtime.GOOS})
	were := append([]string(nil), rec.Stopped...)
	started, failed := startRecorded(sp, ctl, st, rec)
	word := &manager.ServicesReport{Back: true, Started: started, Failed: failed, Why: why}
	sp.Set("started", started)
	if len(failed) > 0 {
		sp.Set("failed", failed)
		sp.End(fmt.Errorf("%s: of the services stopped for the final copy (%s), started again: %s; not started, start them yourself on this machine: %s",
			why, strings.Join(were, ", "), orNone(started), strings.Join(failed, "; ")))
		return word
	}
	sp.EndMsg(nil, why+": the services stopped for the final copy run again: "+strings.Join(started, ", "))
	return word
}

// finalCopyWell: the final copy of job ended well. Whether its services stay
// stopped is the manager's to say from now on, and this program's when the
// manager is not heard for alone (0: a manager that does not tell when the
// new VM took over). It returns those that run although they were stopped:
// something on this machine started them during the copy.
func finalCopyWell(ctl svcControl, st svcStore, job string, alone time.Duration, now time.Time) (again []string, err error) {
	rec, err := st.load()
	if err != nil || rec == nil || rec.Job != job || len(rec.Stopped) == 0 {
		return nil, err
	}
	rec.copyOver(now)
	rec.AloneS = int(alone / time.Second)
	err = st.save(rec)
	for _, n := range rec.Stopped { // the quick look: the manager asks in a moment, and svcMu is held
		if up, lerr := ctl.Runs(n); lerr == nil && up {
			again = append(again, n)
		}
	}
	return again, err
}

// copyOver notes on r that its final copy ended well at now.
func (r *svcRecord) copyOver(now time.Time) {
	r.Stage, r.Copied, r.UpS = svcCopied, &now, int64(svcUp()/time.Second)
}

// svcUp is for how long this machine has been running (replaced in tests).
var svcUp = source.UpFor

// restarted: this machine was started again after the final copy of r. By its
// clock, or by the time it has been running: a clock can be wrong after a start.
func (r *svcRecord) restarted(up time.Duration, now time.Time) bool {
	return up > 0 && r.Copied != nil && (int64(up/time.Second) < r.UpS || now.Add(-up).After(*r.Copied))
}

// lookAgain looks whether the services on r are stopped still since the final
// copy, and notes on r why they do not count as that any more: one of them runs,
// or this machine was restarted. What starts with the system, and how long after
// it, cannot be known of every service (a delayed start, a socket, a cluster
// manager), so a restart counts whatever runs now. An error: it could not be
// seen of one of them, and nothing is noted for that.
func (r *svcRecord) lookAgain(lt *trace.Logger, ctl svcControl, restarted bool) error {
	var run []string
	var err error
	for _, n := range r.Stopped {
		switch up, lerr := ctl.Runs(n); {
		case lerr != nil:
			err = fmt.Errorf("%s: %w", n, lerr)
		case up:
			run = append(run, n)
		}
	}
	switch {
	case restarted && len(run) > 0:
		r.Again = "this machine was restarted after the final copy; running now: " + strings.Join(run, ", ")
	case restarted:
		r.Again = "this machine was restarted after the final copy"
	case len(run) > 0:
		r.Again = "something on this machine started them again: " + strings.Join(run, ", ")
	default:
		return err
	}
	lt.Event(trace.Warn, "source.services", "the services hcimig stopped for the final copy ("+strings.Join(r.Stopped, ", ")+") do not count as stopped any more: "+r.Again+". What they write is not on the new VM; the manager is told and says what becomes of them", trace.F{"services": r.Stopped, "running": run})
	return nil
}

// keepServices: the new VM took over from job's machine. false: nothing is
// stopped for it here.
func keepServices(st svcStore, job string) (kept []string, err error) {
	rec, err := st.load()
	if err != nil || rec == nil || rec.Job != job || len(rec.Stopped) == 0 {
		return nil, err
	}
	rec.Stage = svcKept
	return rec.Stopped, st.save(rec)
}

// overdue says why the services on the record must be started again without
// an order ("": they need not). contact: when the manager was last heard, or
// this program started.
func (r *svcRecord) overdue(now, contact time.Time) string {
	if r == nil || len(r.Stopped) == 0 || r.Stage != svcCopied || r.AloneS <= 0 || r.Copied == nil {
		return ""
	}
	if r.Copied.After(contact) {
		contact = *r.Copied
	}
	alone := time.Duration(r.AloneS) * time.Second
	if now.Sub(contact) <= alone {
		return ""
	}
	return fmt.Sprintf("the manager was not heard for %s after the final copy, and had not said that the new VM took over. If it did, what is written here from now on is not on the new VM", alone)
}

// checkServices says in the record whether the chosen names are services of
// this machine, and what would be stopped with them. Nothing is changed.
func checkServices(lt *trace.Logger, ctl svcControl, names []string) {
	var ok, bad []string
	for _, n := range servicesNamed(ctl, names) {
		if !svcNameOK(n) {
			bad = append(bad, n+" (not a service's name)")
			continue
		}
		s, err := ctl.Look(n)
		switch {
		case err != nil:
			bad = append(bad, n+" (could not be looked up: "+err.Error()+")")
		case !s.Found:
			bad = append(bad, n+" (no service of this name here)")
		default:
			w := s.Name + ": " + strings.ToLower(s.State)
			if len(s.Deps) > 0 {
				w += ", stopped with it because they depend on it: " + strings.Join(s.Deps, ", ")
			}
			ok = append(ok, w)
		}
	}
	if len(bad) > 0 {
		lt.Event(trace.Warn, "source.services", "services chosen to be stopped for the final copy that this machine does not have: "+strings.Join(bad, "; ")+
			". A cutover would stop at them before anything is copied. Give the right name ("+svcNameHint(runtime.GOOS)+"), or take them off the list"+
			okPart(ok), trace.F{"missing": bad, "found": ok})
		return
	}
	lt.Event(trace.Info, "source.services", "the services chosen to be stopped for the final copy are services of this machine: "+strings.Join(ok, "; ")+". Nothing was changed now", trace.F{"found": ok})
}

func okPart(ok []string) string {
	if len(ok) == 0 {
		return ""
	}
	return ". Found: " + strings.Join(ok, "; ")
}

// ---------------------------------------------------------------------------
// The record on this machine

type svcFile struct{ path string }

// svcRecordFile is where the record is kept: with hcimig's other files of
// this machine (Windows: the state folder, made safe before the record is
// written or read).
var svcRecordFile = func() string {
	if d := statedir.Path(); d != "" {
		return filepath.Join(d, "stopped-services.json")
	}
	return filepath.Join(filepath.Dir(servicePaths().nodeFile), "stopped-services.json")
}

func (f svcFile) load() (*svcRecord, error) {
	if err := statedir.Guard(f.path); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	b, err := os.ReadFile(f.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r svcRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	if r.On.elsewhere() {
		f.notOurs(&r)
		return nil, nil
	}
	return &r, nil
}

// notOurs takes away a record that came here with a copy of another machine's
// disks. In this machine's own log only: the job is the other one's.
func (f svcFile) notOurs(r *svcRecord) {
	what := "is removed"
	if err := f.clear(); err != nil {
		what = "could not be removed (" + err.Error() + ")"
	}
	tl().Event(trace.Info, "source.services", "hcimig's record of services it stopped for a final copy was made on another machine (other network cards, and not the same hardware UUID): the disks of this one are a copy. The record "+
		what+", and nothing is started because of it. If this is that machine after a repair, start them by hand: "+startByHand(runtime.GOOS, r.Stopped), trace.F{"services": r.Stopped})
}

func (f svcFile) save(r *svcRecord) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if statedir.Holds(f.path) {
		if _, err := statedir.Ensure(); err != nil {
			return err
		}
	} else if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	tmp := f.path + ".new"
	if statedir.Holds(tmp) {
		if err := statedir.CreateNew(tmp, b); err != nil {
			return err
		}
	} else if err := writeSynced(tmp, b); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
}

// writeSynced: on the disk when it returns, so that the record is there
// after a power cut too.
func writeSynced(p string, b []byte) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func (f svcFile) clear() error {
	err := os.Remove(f.path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// ---------------------------------------------------------------------------
// Windows' service control, through PowerShell (every Windows the agent
// runs on has it; the same way this program disables network cards)

type winServices struct {
	run func(script string, limit time.Duration) (string, error)
}

func psRun(script string, limit time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	out, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", hyperv.EncodeCommand(script)).CombinedOutput()
	if ctx.Err() != nil {
		return string(out), fmt.Errorf("no answer from Windows within %s", limit)
	}
	return string(out), err
}

// One short field per line (proto.PSSay).
const svcLookScript = proto.PSSay + `$ErrorActionPreference='Stop'
try { $s = @(Get-Service -Name '%[1]s')[0] } catch { try { $s = @(Get-Service -DisplayName '%[1]s')[0] } catch { Say 'NONE|'; exit 0 } }
if($s -eq $null){ Say 'NONE|'; exit 0 }
Say ('NAME|' + $s.Name)
Say ('STATE|' + $s.Status)
foreach($d in $s.DependentServices){ if($d.Status -ne 'Stopped'){ Say ('DEP|' + $d.Name) } }
Say 'END|'`

// Where only allowed programs run (Low), PowerShell refuses the service's own calls:
// there Windows' commands stop and start it, and the script looks once a second.
const svcStopScript = proto.PSSay + `$ErrorActionPreference='Stop'
try {
  $s = @(Get-Service -Name '%[1]s')[0]
  if($s.Status -ne 'Stopped'){
    if(Low){
      if($s.Status -ne 'StopPending'){ Stop-Service -Name $s.Name -Force -NoWait }
      for($i = 0; $i -lt %[2]d -and @(Get-Service -Name $s.Name)[0].Status -ne 'Stopped'; $i++){ Start-Sleep -Seconds 1 }
      if(@(Get-Service -Name $s.Name)[0].Status -ne 'Stopped'){ throw 'it did not stop within %[2]d seconds' }
    } else {
      if($s.Status -ne 'StopPending'){ $s.Stop() }
      $s.WaitForStatus('Stopped', (New-TimeSpan -Seconds %[2]d))
    }
  }
  Say 'OK|'
} catch { Say ('ERR|' + $_.Exception.Message); exit 3 }`

const svcStartScript = proto.PSSay + `$ErrorActionPreference='Stop'
try {
  $s = @(Get-Service -Name '%[1]s')[0]
  if($s.Status -ne 'Running'){
    if(Low){
      if($s.Status -ne 'StartPending'){ Start-Service -Name $s.Name -WarningAction SilentlyContinue }
      for($i = 0; $i -lt %[2]d -and @(Get-Service -Name $s.Name)[0].Status -ne 'Running'; $i++){ Start-Sleep -Seconds 1 }
      if(@(Get-Service -Name $s.Name)[0].Status -ne 'Running'){ throw 'it did not start within %[2]d seconds' }
    } else {
      if($s.Status -ne 'StartPending'){ $s.Start() }
      $s.WaitForStatus('Running', (New-TimeSpan -Seconds %[2]d))
    }
  }
  Say 'OK|'
} catch { Say ('ERR|' + $_.Exception.Message); exit 3 }`

// parseSvcLook reads what svcLookScript printed.
func parseSvcLook(out string) (svcState, error) {
	var s svcState
	ended := false
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "|")
		if !ok {
			continue
		}
		switch v = strings.TrimSpace(v); k {
		case "NONE":
			return svcState{}, nil
		case "NAME":
			s.Name, s.Found = v, true
		case "STATE":
			s.State = v
			s.Running = v != "Stopped"
		case "DEP":
			if v != "" {
				s.Deps = append(s.Deps, v)
			}
		case "END":
			ended = true
		}
	}
	if !s.Found || s.State == "" || !ended {
		return svcState{}, fmt.Errorf("Windows' answer was not understood: %s", clipOut(out))
	}
	return s, nil
}

// parseSvcDone reads the answer of the stop and start scripts.
func parseSvcDone(out string, runErr error) error {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "|")
		if !ok {
			continue
		}
		switch k {
		case "OK":
			return nil
		case "ERR":
			return errors.New(strings.TrimSpace(v))
		}
	}
	if runErr != nil {
		return fmt.Errorf("%v: %s", runErr, clipOut(out))
	}
	return fmt.Errorf("Windows' answer was not understood: %s", clipOut(out))
}

func clipOut(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300]
	}
	if s == "" {
		s = "(nothing)"
	}
	return s
}

func (w winServices) Look(name string) (svcState, error) {
	if !winNameOK.MatchString(name) {
		return svcState{}, fmt.Errorf("%q is not a service's name", name)
	}
	out, err := w.run(fmt.Sprintf(svcLookScript, name), time.Minute)
	s, perr := parseSvcLook(out)
	if perr != nil && err != nil {
		return s, fmt.Errorf("%v: %s", err, clipOut(out))
	}
	return s, perr
}

func (w winServices) Stop(name string, wait time.Duration) error {
	if !winNameOK.MatchString(name) {
		return fmt.Errorf("%q is not a service's name", name)
	}
	out, err := w.run(fmt.Sprintf(svcStopScript, name, int(wait/time.Second)), wait+30*time.Second)
	return parseSvcDone(out, err)
}

func (w winServices) Start(name string, wait time.Duration) error {
	if !winNameOK.MatchString(name) {
		return fmt.Errorf("%q is not a service's name", name)
	}
	out, err := w.run(fmt.Sprintf(svcStartScript, name, int(wait/time.Second)), wait+30*time.Second)
	return parseSvcDone(out, err)
}

// Runs asks the service control manager itself (svcruns_windows.go): a
// PowerShell every half minute would be felt on an old server.
func (w winServices) Runs(name string) (bool, error) {
	if !winNameOK.MatchString(name) {
		return false, fmt.Errorf("%q is not a service's name", name)
	}
	return scmRuns(name)
}
