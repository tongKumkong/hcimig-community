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
	"hcimig/internal/manager"
	"hcimig/internal/statedir"
	"hcimig/internal/trace"
)

// Services stopped on this machine before a final copy (the manager's side
// and the reasons: manager/winsource.go).
//
// A person chose, for this machine, services that are stopped right before
// the final copy reads anything: their files are closed on disk and nobody
// writes to them any more. This program stops exactly those, and before
// each the running services that depend on it, the way Windows' own
// Services window does.
//
// What it stopped is written down on this machine before the next one is
// stopped (svcRecordFile), so that it is known after a restart of this
// program or of the machine. The services are started again, from that
// record, when one of them could not be stopped (the final copy is then not
// made), when the manager says the cutover did not happen ("start-services")
// and when another, ordinary copy is ordered. After a cutover they stay
// stopped. This program never starts a service it did not stop, and never
// starts them by itself because time has passed: while the new VM takes
// over, a service started again on the old machine would take writes the
// new VM never sees.

// svcState is what Windows says of one service.
type svcState struct {
	Found   bool
	Name    string   // its own name, in Windows' spelling
	State   string   // Running, Stopped, StopPending, ...
	Running bool     // anything but Stopped
	Deps    []string // the services that depend on it and are not stopped, in the order to stop them
}

// svcControl is Windows' service control, as far as this file needs it.
type svcControl interface {
	Look(name string) (svcState, error)
	Stop(name string, wait time.Duration) error
	Start(name string, wait time.Duration) error
}

// svcRecord is what this program stopped and has not started again.
type svcRecord struct {
	Job     string    `json:"job"`
	At      time.Time `json:"at"`
	Asked   []string  `json:"asked"`
	Stopped []string  `json:"stopped"` // in the order they were stopped
}

// svcStore keeps the record (a file; a variable in tests).
type svcStore interface {
	load() (*svcRecord, error)
	save(*svcRecord) error
	clear() error
}

// The same rule as the manager's (winsource.go): a service's own name, and
// nothing that could be anything else in a command.
var svcNameOK = regexp.MustCompile(`^[A-Za-z0-9_.$-]{1,80}$`)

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

// stopServicesFor stops the named services for the final copy of job and
// returns every service that is stopped for it now (dependents included,
// those of an earlier try of the same cutover too). An error: the final
// copy must not be made; what this program had stopped is started again.
// halt (nil: never) is asked before each service: a person stopped the
// copy, so no further service is stopped and what was stopped is started
// again (the lab, 2026-12-11: services went on being stopped for 4 s after
// the stop).
func stopServicesFor(lt *trace.Logger, ctl svcControl, st svcStore, job string, names []string, budget time.Duration, halt func() bool) ([]string, error) {
	sp := lt.Step("source.services", trace.F{"stop": names, "os": runtime.GOOS})
	for _, n := range names {
		if !svcNameOK.MatchString(n) {
			return nil, sp.End(fmt.Errorf("%q is not a service's name; nothing was stopped and the final copy is not made", n))
		}
	}
	rec, err := st.load()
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
	rec.Job, rec.Asked = job, names
	deadline := time.Now().Add(budget)
	fail := func(err error) ([]string, error) {
		back := ""
		if len(rec.Stopped) > 0 {
			started, failed := startRecorded(sp, ctl, st, rec)
			back = ". Started again: " + orNone(started)
			if len(failed) > 0 {
				back += ". NOT started again, start them by hand: " + strings.Join(failed, "; ")
			}
		}
		return nil, sp.End(fmt.Errorf("%v. The final copy is not made, and nothing was switched%s", err, back))
	}
	stop1 := func(n, why string) error {
		if halt != nil && halt() {
			return fmt.Errorf("the copy was stopped by the operator before %s was stopped: no more services are stopped", n)
		}
		left := time.Until(deadline)
		if left < 5*time.Second {
			return fmt.Errorf("stopping the services took longer than %s; %s was not stopped any more", budget, n)
		}
		sp.Infof("stopping %s%s", n, why)
		t0 := time.Now()
		if err := ctl.Stop(n, left); err != nil {
			return fmt.Errorf("the service %s could not be stopped: %v", n, err)
		}
		if !hasName(rec.Stopped, n) {
			rec.Stopped = append(rec.Stopped, n)
		}
		if err := st.save(rec); err != nil {
			// Not written down means not started again later: do not go on.
			return fmt.Errorf("the service %s was stopped but that could not be written down on this machine (%v)", n, err)
		}
		sp.Infof("%s is stopped (%s)", n, time.Since(t0).Round(100*time.Millisecond))
		return nil
	}
	var idle []string
	for _, n := range names {
		s, err := ctl.Look(n)
		if err != nil {
			return fail(fmt.Errorf("the service %s could not be looked up: %v", n, err))
		}
		if !s.Found {
			return fail(fmt.Errorf("there is no service called %q on this machine (the name \"sc query\" shows after SERVICE_NAME is meant, not the displayed one)", n))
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
			if !svcNameOK.MatchString(d) {
				return fail(fmt.Errorf("the service %q depends on %s and runs; its name is one hcimig does not put into a command, so %s is not stopped", d, n, n))
			}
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
		msg = "stopped before the final copy, as chosen for this machine: " + strings.Join(rec.Stopped, ", ") +
			". Their files are closed; they are started again if the cutover does not happen and stay stopped after it. To start them by hand: " + netStart(rec.Stopped)
	} else {
		st.clear()
	}
	sp.EndMsg(nil, msg)
	return append([]string(nil), rec.Stopped...), nil
}

func orNone(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, ", ")
}

func netStart(names []string) string {
	var c []string
	for i := len(names) - 1; i >= 0; i-- {
		c = append(c, `net start "`+names[i]+`"`)
	}
	return strings.Join(c, " & ")
}

// startRecorded starts what the record says was stopped, last stopped
// first (a service before those that depend on it). What could not be
// started stays in the record.
func startRecorded(sp *trace.Span, ctl svcControl, st svcStore, rec *svcRecord) (started, failed []string) {
	var left []string
	for i := len(rec.Stopped) - 1; i >= 0; i-- {
		n := rec.Stopped[i]
		if !svcNameOK.MatchString(n) {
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
			left = append([]string{n}, left...) // kept in the order they were stopped
			continue
		}
		started = append(started, n)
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
// final copy of job. false: it had stopped none for it. What was stopped
// for another migration of this machine is left as it is: that one may
// have been cut over, and its services stay stopped on the old machine.
func startServicesBack(lt *trace.Logger, ctl svcControl, st svcStore, job, why string) bool {
	rec, err := st.load()
	if err != nil {
		lt.Event(trace.Warn, "source.services", "this machine's record of the services hcimig stopped cannot be read ("+err.Error()+"): nothing is started. Start what was stopped by hand (the record of the cutover names them)", nil)
		return false
	}
	if rec == nil || len(rec.Stopped) == 0 || rec.Job != job {
		return false
	}
	sp := lt.Step("source.services", trace.F{"start": rec.Stopped, "why": why, "os": runtime.GOOS})
	were := append([]string(nil), rec.Stopped...)
	started, failed := startRecorded(sp, ctl, st, rec)
	sp.Set("started", started)
	if len(failed) > 0 {
		sp.Set("failed", failed)
		sp.End(fmt.Errorf("%s: of the services stopped before the final copy (%s), started again: %s; NOT STARTED, start them by hand on this machine: %s",
			why, strings.Join(were, ", "), orNone(started), strings.Join(failed, "; ")))
		return true
	}
	sp.EndMsg(nil, why+": the services stopped before the final copy run again: "+strings.Join(started, ", "))
	return true
}

// checkServices says in the record whether the chosen names are services of
// this machine, and what would be stopped with them. Nothing is changed.
func checkServices(lt *trace.Logger, ctl svcControl, names []string) {
	var ok, bad []string
	for _, n := range names {
		if !svcNameOK.MatchString(n) {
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
		lt.Event(trace.Warn, "source.services", "services chosen to be stopped before the final copy that this machine does NOT have: "+strings.Join(bad, "; ")+
			". A cutover would stop at them before anything is copied. Give the name \"sc query\" shows after SERVICE_NAME (not the displayed name), or take them off the list"+
			okPart(ok), trace.F{"missing": bad, "found": ok})
		return
	}
	lt.Event(trace.Info, "source.services", "the services chosen to be stopped before the final copy are services of this machine: "+strings.Join(ok, "; ")+". Nothing was changed now", trace.F{"found": ok})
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
func svcRecordFile() string {
	if d := statedir.Path(); d != "" {
		return filepath.Join(d, "stopped-services.json")
	}
	return filepath.Join(os.TempDir(), "hcimig", "stopped-services.json")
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
	return &r, nil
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
	} else if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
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

// One short field per line through [Console]::Out: PowerShell 2.0 cuts a
// long line of Write-Output at 80 columns when nobody is at the console.
const svcLookScript = `$ErrorActionPreference='Stop'
try { $s = @(Get-Service -Name '%s')[0] } catch { [Console]::Out.WriteLine('NONE|'); exit 0 }
if($s -eq $null){ [Console]::Out.WriteLine('NONE|'); exit 0 }
[Console]::Out.WriteLine('NAME|' + $s.Name)
[Console]::Out.WriteLine('STATE|' + $s.Status)
foreach($d in $s.DependentServices){ if($d.Status -ne 'Stopped'){ [Console]::Out.WriteLine('DEP|' + $d.Name) } }
[Console]::Out.WriteLine('END|')`

const svcStopScript = `$ErrorActionPreference='Stop'
try {
  $s = @(Get-Service -Name '%s')[0]
  if($s.Status -ne 'Stopped'){
    if($s.Status -ne 'StopPending'){ $s.Stop() }
    $s.WaitForStatus('Stopped', (New-TimeSpan -Seconds %d))
  }
  [Console]::Out.WriteLine('OK|')
} catch { [Console]::Out.WriteLine('ERR|' + $_.Exception.Message); exit 3 }`

const svcStartScript = `$ErrorActionPreference='Stop'
try {
  $s = @(Get-Service -Name '%s')[0]
  if($s.Status -ne 'Running'){
    if($s.Status -ne 'StartPending'){ $s.Start() }
    $s.WaitForStatus('Running', (New-TimeSpan -Seconds %d))
  }
  [Console]::Out.WriteLine('OK|')
} catch { [Console]::Out.WriteLine('ERR|' + $_.Exception.Message); exit 3 }`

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
	if !svcNameOK.MatchString(name) {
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
	if !svcNameOK.MatchString(name) {
		return fmt.Errorf("%q is not a service's name", name)
	}
	out, err := w.run(fmt.Sprintf(svcStopScript, name, int(wait/time.Second)), wait+30*time.Second)
	return parseSvcDone(out, err)
}

func (w winServices) Start(name string, wait time.Duration) error {
	if !svcNameOK.MatchString(name) {
		return fmt.Errorf("%q is not a service's name", name)
	}
	out, err := w.run(fmt.Sprintf(svcStartScript, name, int(wait/time.Second)), wait+30*time.Second)
	return parseSvcDone(out, err)
}

// ---------------------------------------------------------------------------
// On a real machine

// canStopServices: this program reads the machine it runs on, and that is a
// Windows machine.
func canStopServices(src *passSource) bool {
	return runtime.GOOS == "windows" && shutsDownThisMachine(src) && os.Getenv("HCIMIG_BOOT_IMAGE") != "1"
}

// stopForFinal stops the services the manager's order names, before the
// final copy reads anything, and tells the manager what was stopped. An
// error ends the final copy before it began.
func stopForFinal(c *mgrClient, lt *trace.Logger, src *passSource, cmd manager.Command, halt func() bool) error {
	if !canStopServices(src) {
		lt.Event(trace.Warn, "source.services", "the manager asked for services to be stopped before the final copy ("+strings.Join(cmd.StopServices, ", ")+"), and this is not a Windows machine read by its own agent: nothing is stopped", nil)
		return nil
	}
	svcMu.Lock()
	stopped, err := stopServicesFor(lt, winServices{run: psRun}, svcFile{svcRecordFile()}, cmd.Job, cmd.StopServices, svcStopBudget, halt)
	svcMu.Unlock()
	if err != nil {
		return err
	}
	for i := 0; i < 5; i++ {
		if c.post("/api/node/report", manager.Report{Job: cmd.Job, Pass: cmd.Pass, Services: &manager.ServicesReport{Stopped: stopped}}, nil, false) == nil {
			break
		}
		time.Sleep(2 * time.Second)
	}
	return nil
}

// servicesBackHere starts again what this program stopped on this machine.
func servicesBackHere(lt *trace.Logger, job, why string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	svcMu.Lock()
	defer svcMu.Unlock()
	return startServicesBack(lt, winServices{run: psRun}, svcFile{svcRecordFile()}, job, why)
}
