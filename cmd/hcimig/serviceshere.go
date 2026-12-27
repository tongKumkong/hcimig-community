package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/source"
	"hcimig/internal/trace"
)

// The services of this very machine (services.go): who is asked, where the
// record lies, when they are started without an order, and what the manager
// is told.

// svcNow is this machine's record as this process last read or wrote it.
// The polls and the watch look at it and not at the disk, which stands still
// while the writes are paused.
var svcNow atomic.Pointer[svcRecord]

// svcStartFor is the job whose services the manager ordered to be started again
// ("": none since the last final copy).
var svcStartFor atomic.Value

// svcHere is this machine's record.
type svcHere struct{ svcFile }

func svcStoreHere() svcHere { return svcHere{svcFile{svcRecordFile()}} }

func noteRecord(r *svcRecord) {
	if r == nil || len(r.Stopped) == 0 {
		svcNow.Store(nil)
		return
	}
	c := *r
	c.Stopped = append([]string(nil), r.Stopped...)
	svcNow.Store(&c)
}

func (h svcHere) load() (*svcRecord, error) {
	r, err := h.svcFile.load()
	if err == nil {
		noteRecord(r)
	}
	return r, err
}

func (h svcHere) save(r *svcRecord) error {
	r.PID = os.Getpid()
	if r.On == nil {
		r.On = machineHere()
	}
	err := h.svcFile.save(r)
	if err == nil {
		noteRecord(r)
	}
	return err
}

func (h svcHere) clear() error {
	err := h.svcFile.clear()
	if err == nil {
		noteRecord(nil)
		endServicesTimer()
	}
	return err
}

// servicesHere is this machine's service control, servicesKnown whether
// this build has one for it (both replaced in tests).
var (
	servicesHere = func(lt *trace.Logger) svcControl {
		if runtime.GOOS == "windows" {
			return winServices{run: psRun}
		}
		return linuxServices{root: "/", run: runSystem, note: func(msg string) { lt.Event(trace.Warn, "source.services", msg, nil) }}
	}
	servicesKnown = func() bool { return runtime.GOOS == "windows" || runtime.GOOS == "linux" }
)

// servicesRetries: how often a final copy with services stopped tries to get
// a lost connection back (about three minutes) before it ends and they are
// started again. The manager tries the final copy again later.
const servicesRetries = 8

// canStopServices: this program reads the machine it runs on, and that is
// the machine's own system.
func canStopServices(src *passSource) bool {
	return servicesKnown() && shutsDownThisMachine(src) && os.Getenv("HCIMIG_BOOT_IMAGE") != "1" && !bootImage()
}

// startOnNewVM tells the adaptation which services the first start of the new VM
// starts. A boot image from before 2026-12-26 parts the names at blanks: it gets
// those without one, and the others by an option that it does not know.
func startOnNewVM(opts map[string]string, stopped []string) {
	all := startOrder(stopped)
	var plain []string
	for _, n := range all {
		if !strings.Contains(n, " ") {
			plain = append(plain, n)
		}
	}
	if len(plain) > 0 {
		opts["start_services"] = strings.Join(plain, " ")
	}
	if len(plain) < len(all) {
		opts["start_services_named"] = strings.Join(all, ";")
	}
}

// ownServices: internal/source, ran.go.
var ownServices = source.OwnServices

// ranBefore tells the adaptation which services of this machine's own programs run now,
// as the final copy begins: its new system says which of them do not run there, and
// starts those that are set to start by hand, where the manager wants it (cmd/hcimig-report,
// services.go). Those that hcimig has stopped for this cutover already count as running.
func ranBefore(lt *trace.Logger, cmd manager.Command, opts map[string]string) {
	auto, hand := ownServices(servicesStopped(cmd.Job).Stopped)
	if cmd.OwnServices != manager.OwnServicesStart {
		hand = nil
	}
	if len(auto) > 0 {
		opts["ran_auto"] = strings.Join(auto, ";")
	}
	if len(hand) > 0 {
		opts["ran_by_hand"] = strings.Join(hand, ";")
	}
	if len(auto)+len(hand) == 0 {
		return
	}
	msg := fmt.Sprintf("%d services of its own programs run on this machine now: the new system says which of them do not run there", len(auto)+len(hand))
	if len(hand) > 0 {
		msg += ". It also starts those that are set to start by hand: " + strings.Join(hand, ", ")
	}
	lt.Event(trace.Info, "source.services-run", msg, trace.F{"start_with_it": auto, "by_hand": hand})
}

// stopForFinal stops the services the manager's order names, and tells the
// manager what was stopped. A Windows' adaptation gets the list too (opts):
// the new VM's first start starts them. An error ends the final copy.
func stopForFinal(c *mgrClient, lt *trace.Logger, src *passSource, cmd manager.Command, opts map[string]string, halt func() bool, back bool) error {
	if !canStopServices(src) {
		lt.Event(trace.Warn, "source.services", "the manager asked for services to be stopped before the final copy ("+strings.Join(cmd.StopServices, ", ")+"), and this machine is not read by an agent on its own system: nothing is stopped", nil)
		return nil
	}
	if err := stopHere(lt, cmd, halt, back); err != nil {
		return err
	}
	if l := servicesStopped(cmd.Job).Stopped; len(l) > 0 && runtime.GOOS == "windows" {
		startOnNewVM(opts, l)
	}
	// Said now; the copy does not wait for an answer, and the report of its
	// end says it once more.
	said := make(chan struct{})
	go func() {
		defer close(said)
		c.post("/api/node/report", manager.Report{Job: cmd.Job, Pass: cmd.Pass, Services: servicesStopped(cmd.Job)}, nil, false)
	}()
	select {
	case <-said:
	case <-time.After(3 * time.Second):
	}
	return nil
}

func stopHere(lt *trace.Logger, cmd manager.Command, halt func() bool, back bool) error {
	svcStartFor.Store("")
	svcMu.Lock()
	defer svcMu.Unlock()
	servicesTimer()
	_, err := stopServices(lt, servicesHere(lt), svcStoreHere(), cmd.Job, cmd.StopServices, svcStopBudget, halt, back)
	return err
}

// servicesStopped is this program's word on what is stopped for job now.
func servicesStopped(job string) *manager.ServicesReport {
	w := &manager.ServicesReport{}
	if r := svcNow.Load(); r != nil && r.Job == job {
		w.Stopped = r.Stopped
	}
	return w
}

// servicesSince is w, the word on what was stopped as a final copy of job
// ended, as it is when it goes out: with the manager out of reach some of it can
// have been started again since (servicesWatch), and the manager may hear of the
// copy's end first.
func servicesSince(w *manager.ServicesReport, job string) *manager.ServicesReport {
	if w == nil || w.Back {
		return w
	}
	var again []string
	for _, n := range w.Stopped {
		if !hasName(servicesStopped(job).Stopped, n) {
			again = append(again, n)
		}
	}
	if len(again) == 0 {
		return w
	}
	return &manager.ServicesReport{Back: true, Started: again, Why: "hcimig on the source had started them again before it could say that the final copy had ended"}
}

// servicesStillStopped: those stopped for a final copy of job are, all this
// time. A final copy that is asked for again may then give its earlier
// result; when they ran in between it has to read what they wrote.
func servicesStillStopped(job string) bool {
	r := svcNow.Load()
	return r != nil && r.Job == job && r.Again == ""
}

// directoryRanAgain: the directory service of a domain controller was stopped
// for the final copy and is not stopped any more as that copy ends. The other
// domain controllers may have had something from it since that the copy does not
// hold, so nothing may be cut over from it. (Of an application's service that
// did the same it is only said: servicesAfterFinal.)
func directoryRanAgain(ctl svcControl, stopped []string) error {
	if !hasName(stopped, inventory.DirectoryService) {
		return nil
	}
	s, err := ctl.Look(inventory.DirectoryService)
	switch {
	case err != nil:
		return fmt.Errorf("whether this domain controller's directory service (%s) stayed stopped during the final copy is not known (%v), so there is no cutover from this copy. Cut over again", inventory.DirectoryService, err)
	case s.Running || s.State != "Stopped":
		return directoryUp()
	}
	return nil
}

func directoryUp() error {
	return fmt.Errorf("this domain controller's directory service (%s) ran again before the final copy was over: something on this machine started it. The other domain controllers may have changes from it that the copy does not hold, so there is no cutover from this copy. Keep it from being started (a monitoring program may do that), then cut over again", inventory.DirectoryService)
}

// servicesAfterFinal: the final copy the services were stopped for is over.
func servicesAfterFinal(c *mgrClient, lt *trace.Logger, cmd manager.Command, err error) {
	if err != nil {
		go servicesBack(c, lt, cmd.Job, cmd.Pass, "the final copy did not end well")
		return
	}
	go func() {
		for writesArePaused() {
			time.Sleep(time.Second) // the record's disk stands still
		}
		svcMu.Lock()
		defer svcMu.Unlock()
		if r := svcNow.Load(); r == nil || r.Stage != svcInFinal {
			return // the manager's word was faster
		}
		again, err := finalCopyWell(servicesHere(lt), svcStoreHere(), cmd.Job, time.Duration(cmd.ServicesAlone)*time.Second, time.Now())
		if err != nil {
			lt.Event(trace.Warn, "source.services", "that the final copy ended well could not be written down on this machine ("+err.Error()+"): started again, hcimig here would take it for broken off and start the services", nil)
		}
		if len(again) > 0 {
			lt.Event(trace.Warn, "source.services", "not stopped any more: "+strings.Join(again, ", ")+" ran again before the final copy was over. Something on this machine started them (a cluster manager, a monitor, a scheduled job). "+
				"What they wrote during the copy may not fit together on the new VM: switch that off and cut over again, or check the application there", trace.F{"services": again})
		}
	}()
}

// servicesBackHere starts again what this program stopped on this machine
// for job. nil: nothing.
func servicesBackHere(lt *trace.Logger, job, why string) *manager.ServicesReport {
	if !servicesKnown() {
		return nil
	}
	svcMu.Lock()
	defer svcMu.Unlock()
	if r := svcNow.Load(); r != nil && r.Job == job && r.waits() && r.Again == "" {
		// Said from now on: to start them can take minutes.
		c := *r
		c.Again = why
		noteRecord(&c)
	}
	return startServicesBack(lt, servicesHere(lt), svcStoreHere(), job, why)
}

// servicesBack is servicesBackHere with the word to the manager, which has
// to know that they run. Nothing waits for that word.
func servicesBack(c *mgrClient, lt *trace.Logger, job string, pass int, why string) {
	if word := servicesBackHere(lt, job, why); word != nil {
		go tellServices(c, job, pass, word)
	}
}

// tellServices repeats the word for about half an hour. (After that the
// polls no longer say that anything is stopped here.) It ends when a later try
// of the final copy has stopped them again: the manager would take the word for
// that stop, and have them run here beside the new VM. It begins when the manager
// has accepted this program's registration: this may be the new VM.
func tellServices(c *mgrClient, job string, pass int, word *manager.ServicesReport) {
	since := time.Now()
	for !c.accepted.Load() {
		time.Sleep(time.Second)
	}
	c.flushLogs(5 * time.Second)
	b := &backoff{min: 2 * time.Second, max: time.Minute}
	for i := 0; i < 40; i++ {
		if r := svcNow.Load(); r != nil && r.Job == job && r.At.After(since) {
			return
		}
		err := c.post("/api/node/report", manager.Report{Job: job, Pass: pass, Services: word}, nil, false)
		if err == nil {
			return
		}
		time.Sleep(pause(err, b))
	}
}

// servicesHeld goes with each poll: what is stopped here for a final copy
// that is over. The manager answers with the order that fits.
func servicesHeld() *manager.ServicesHeld {
	r := svcNow.Load()
	if r == nil || r.Stage == svcInFinal {
		return nil
	}
	return &manager.ServicesHeld{Job: r.Job, Services: r.Stopped, Stage: r.Stage, Again: r.Again}
}

// servicesLook looks whether what the record names is stopped still, once the
// final copy is over (over: it is, although the record may not say so yet).
// While this machine's writes are paused nothing can go past that copy, and the
// record's disk stands still. svcMu held.
func servicesLook(lt *trace.Logger, over bool) error {
	r := svcNow.Load()
	if r == nil || r.Again != "" || !r.waits() && !(over && r.Stage == svcInFinal) || writesArePaused() {
		return nil
	}
	c := *r
	err := c.lookAgain(lt, servicesHere(lt), false)
	if c.Again != "" {
		servicesNoted(lt, &c)
	}
	return err
}

// servicesNoted keeps r. On a disk that takes no more this process still says
// what r says.
func servicesNoted(lt *trace.Logger, r *svcRecord) {
	if err := svcStoreHere().save(r); err != nil {
		lt.Event(trace.Warn, "source.services", "this machine's record of stopped services could not be written: "+err.Error(), nil)
		noteRecord(r)
	}
}

// servicesAsked answers the manager's CmdServicesLook, which waits for it for 20 s
// (manager.servicesFresh).
func servicesAsked(c *mgrClient, cmd manager.Command) {
	lt := tl().With(cmd.Job, cmd.Pass)
	h := servicesAnswer(lt, cmd.Job, cmd.Options["id"], cmd.Options["stay"] != "")
	if h.Again == "" && h.LookError == "" {
		msg := "the manager asked before it starts the new VM: the services stopped for the final copy are stopped still (" + strings.Join(h.Services, ", ") + ")"
		if h.Stage == svcStay {
			msg += ", and stay stopped until the manager says otherwise, also when it is not heard any more. To start them all the same: " + startByHand(runtime.GOOS, h.Services)
		} else if h.StayError != "" {
			msg += ". Not confirmed to it that they stay so: " + h.StayError
		}
		lt.Event(trace.Info, "source.services", msg, nil)
	}
	for i := 0; i < 3; i++ {
		if c.post("/api/node/report", manager.Report{Job: cmd.Job, Pass: cmd.Pass, ServicesHeld: h}, nil, false) == nil {
			return
		}
		time.Sleep(2 * time.Second)
	}
}

// servicesAnswer is this program's word when the manager asks, right before it
// starts the new VM of job: it looks now. stay: they are to stay stopped from now
// on whatever becomes of the manager, and the answer says whether that is on this
// machine's disk (its Stage). A start or a stop of services that goes on here is
// not waited for to its end.
func servicesAnswer(lt *trace.Logger, job, id string, stay bool) *manager.ServicesHeld {
	err, stayErr := errors.New("hcimig there was still busy with its services"), error(nil)
	for i := 0; i < 100; i++ {
		if svcMu.TryLock() {
			if err = servicesLook(lt, true); stay {
				stayErr = servicesStay(job)
			}
			svcMu.Unlock()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	h := &manager.ServicesHeld{Job: job, Stage: svcCopied, Look: id}
	if err != nil {
		h.LookError = err.Error()
	}
	if stayErr != nil {
		h.StayError = stayErr.Error()
	}
	if r := svcNow.Load(); r != nil && r.Job == job {
		h.Services, h.Again = r.Stopped, r.Again
		if r.Stage == svcStay || r.Stage == svcKept {
			h.Stage = r.Stage
		}
	} else {
		h.Again = "hcimig there has no record any more that they are stopped"
	}
	return h
}

// servicesStay writes down that what is stopped here for job stays stopped
// until the manager says otherwise: its new VM is about to be started, and from
// then on a manager that is not heard is no sign that this machine is in use.
// svcMu held.
func servicesStay(job string) error {
	r := svcNow.Load()
	if r == nil || r.Job != job || r.Again != "" || r.Stage == svcStay || r.Stage == svcKept {
		return nil
	}
	if writesArePaused() {
		return errors.New("its writes are still paused, so it cannot write down yet that they stay stopped")
	}
	c := *r
	if c.Stage != svcCopied {
		c.copyOver(time.Now())
	}
	c.Stage = svcStay
	if err := svcStoreHere().save(&c); err != nil {
		return fmt.Errorf("that they stay stopped could not be written down on that machine: %w", err)
	}
	return nil
}

// servicesStayOff: this machine went off its network for the new VM while its
// writes were paused. Before that it could not be written down that the services
// stay stopped (servicesStay); it is now, because no word of the manager comes any more.
// The lab, 2026-12-25: fifteen minutes after a good cutover two sources
// started their databases again. When it cannot be written, it holds as long as
// this program runs.
func servicesStayOff(job string) error {
	svcMu.Lock()
	defer svcMu.Unlock()
	err := servicesStay(job)
	if r := svcNow.Load(); err != nil && r != nil && r.Job == job && r.Stage == svcCopied {
		c := *r
		c.Stage = svcStay
		noteRecord(&c)
	}
	return err
}

// servicesAtStart takes over what an hcimig before this one left on this
// machine, and watches from then on that no service stays stopped because
// the manager is gone.
func servicesAtStart(c *mgrClient) {
	onSignal(func() {
		// Told to end in the middle of a final copy (its snapshot or pause
		// is given back before this).
		if r := svcNow.Load(); r != nil && r.Stage == svcInFinal {
			servicesBackHere(tl().With(r.Job, 0), r.Job, "hcimig was stopped on this machine during the final copy")
		}
	})
	servicesLeft(c)
	began, n := time.Now(), 0
	for range time.Tick(10 * time.Second) {
		if n++; n%3 == 0 && svcMu.TryLock() {
			servicesLook(tl(), false) // what it could not see it says when it is asked
			svcMu.Unlock()
		}
		contact := time.Unix(0, atomic.LoadInt64(&mgrContact))
		if contact.Before(began) {
			contact = began
		}
		servicesWatch(c, time.Now(), contact)
	}
}

// servicesWatch starts what is overdue.
func servicesWatch(c *mgrClient, now, contact time.Time) {
	if r := svcNow.Load(); r != nil {
		if why := r.overdue(now, contact); why != "" {
			servicesBack(c, tl().With(r.Job, 0), r.Job, 0, why)
		}
	}
}

// servicesLeft takes over the record of an hcimig before this one: a final
// copy that had not ended never does. After one that ended this machine may
// have been restarted, with its services: no poll says that they are stopped
// before that was looked at.
func servicesLeft(c *mgrClient) {
	svcMu.Lock()
	r, err := svcStoreHere().svcFile.load()
	if err == nil && r != nil && len(r.Stopped) > 0 && r.waits() {
		if r.Again == "" {
			lt := tl().With(r.Job, 0)
			r.lookAgain(lt, servicesHere(lt), r.restarted(svcUp(), time.Now()))
		}
		servicesNoted(tl(), r) // this process has it now (PID)
	} else if err == nil {
		noteRecord(r)
	}
	svcMu.Unlock()
	if err != nil {
		tl().Event(trace.Warn, "source.services", "this machine's record of services hcimig stopped for a final copy cannot be read ("+err.Error()+"). If some are stopped, start them by hand", nil)
	}
	if r != nil && r.Stage == svcInFinal {
		servicesBack(c, tl().With(r.Job, 0), r.Job, 0, "the hcimig that stopped them for a final copy ended before that copy did")
	}
}

// servicesBeforeRemoval: hcimig is removed from this machine while services
// are stopped here. They are started, unless the new VM took over or may have
// (or the machine goes off now for it): what stopped them is gone after this.
func servicesBeforeRemoval(lt *trace.Logger, goesOff bool) {
	svcMu.Lock()
	r, err := svcStoreHere().load()
	svcMu.Unlock()
	if err != nil || r == nil || len(r.Stopped) == 0 {
		return
	}
	if !goesOff && (r.Stage == svcInFinal || r.Stage == svcCopied || r.Stage == svcStay && svcStartFor.Load() == r.Job) {
		servicesBackHere(lt, r.Job, "hcimig is being removed from this machine, and the manager had not said that the new VM took over")
		return
	}
	lt.Event(trace.Info, "source.services", "the services hcimig stopped on this machine for the final copy stay stopped: "+strings.Join(r.Stopped, ", ")+
		". hcimig's record of them is removed with hcimig. To start them here: "+startByHand(runtime.GOOS, r.Stopped), trace.F{"services_left_stopped": r.Stopped})
	endServicesTimer()
}

// ---------------------------------------------------------------------------
// A timer of systemd's own, for an agent that dies and does not come back
// (killed in a terminal, its service switched off): every two minutes while
// services are stopped it runs "hcimig services-back", which starts them
// when no agent is there that would.

const servicesTimerName = "hcimig-services-back"

// servicesTimer sets it up; without systemd (or with one too old for it)
// there is the agent's own next start.
func servicesTimer() {
	if runtime.GOOS != "linux" || !(linuxServices{root: "/"}).systemd() {
		return
	}
	endServicesTimer()
	if out, _, err := runSystem(20*time.Second, "systemd-run", "--unit="+servicesTimerName, "--on-active=120", "--on-unit-active=120", "--timer-property=AccuracySec=10s",
		"--description=hcimig: starts services again that it stopped for a final copy", selfPath(), "services-back"); err != nil {
		tl().Event(trace.Debug, "source.services", "no timer of systemd's own: "+err.Error()+": "+clipOut(out), nil)
	}
}

func endServicesTimer() {
	if runtime.GOOS == "linux" && (linuxServices{root: "/"}).systemd() {
		runSystem(20*time.Second, "systemctl", "stop", servicesTimerName+".timer")
	}
}

// servicesBackMain is the body of the internal "services-back" command.
func servicesBackMain() {
	st := svcStoreHere()
	left := func() *svcRecord {
		r, err := st.svcFile.load()
		if err != nil || r == nil || len(r.Stopped) == 0 || hcimigRuns(r.PID) {
			return nil
		}
		if r.Stage == svcInFinal || r.overdue(time.Now(), time.Time{}) != "" {
			return r
		}
		return nil
	}
	if left() == nil {
		return
	}
	time.Sleep(time.Minute) // an agent that is only being started again
	r := left()
	if r == nil {
		return
	}
	startTrace("source", nodeName(""), &logOptions{noSpool: true, textFile: "off"}, "")
	startServicesBack(tl().With(r.Job, 0), servicesHere(tl()), st, r.Job, "the hcimig agent that stopped them for a final copy is gone")
}

// hcimigRuns: the process of that number is an hcimig.
func hcimigRuns(pid int) bool {
	if pid <= 0 {
		return false
	}
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	return err == nil && strings.Contains(string(b), "hcimig")
}
