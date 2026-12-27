package manager

// A random walk over cutovers. One VM that is read through its platform, or a
// machine with the agent on it, its reader, a destination and a person; each of
// them fails, dies or comes late at any moment, orders and reports get lost or
// come twice, somebody starts the source by hand or shuts it down, the
// customer's hook does not answer, and the manager is killed and started again
// with what was on its disk just then.
//
// Whatever happened, three things hold:
//
//   - the new VM is started only from a whole final copy, never beside its
//     source, never from a copy its source has gone past, and a system that
//     runs is never switched off under a person's hands;
//   - once everybody answers again, nothing waits for ever;
//   - then exactly one of the two machines is at work, or a person was told
//     what to decide.
//
// HCIMIG_WALKS sets how many walks are made, HCIMIG_WALK makes one again and
// tells all of it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

type walk struct {
	t         *testing.T
	dir, dist string
	after     string // what the cutover does to the source

	ops sync.WaitGroup // what runs beside the walk's own steps

	mu     sync.Mutex
	rnd    *rand.Rand
	m      *Manager
	runs   int // of the manager
	dying  bool
	calm   bool // nothing fails any more
	told   []string
	news   map[string]bool // what the notifications told since the machine was last fine (toldAs)
	record []string        // the end of the machine's own record
	wrong  string
	sorted string // how it ended

	on, net bool // the source
	agent   bool // hcimig runs on it, and not beside its platform
	gone    bool // and removed itself
	steps   int
	byHand  int  // the step at which somebody started it by hand
	tooLate bool // and the manager was at the start of the new VM already, or had the answer to its last look coming
	unseen  bool // and just before the new VM was started: nothing sees that in time
	stays   bool // an agent's machine that does not go off
	beside  bool // an agent's machine did not go off, and its word on that had not come: the new VM is started, and a person is told
	saidNo  int  // the step at which that word came
	word    bool // a person had the new VM started although the source was not known to be off
	first   bool // the final copy on the new VM was to be read with the source off
	offHand bool // somebody shut it down
	movedOn bool // it was put back to work since the final copy on the new VM began
	hook    bool // the customer's hook before the start is set, and does not answer

	// The services an agent stops for the final copy.
	svcs     bool   // some were chosen
	svcDown  string // "": they run; "final", "copied", "stay", "kept": stopped (cmd/hcimig's stages)
	svcAgain bool   // they ran again after a final copy that ended well
	vmOn     bool   // the new VM
	ownDisk  bool   // and what it starts from
	whole    int    // the final copy its disks hold, adapted (0: none, or half a copy)
	knows    int    // the final copy its boot image remembers to have finished

	// The reader's program: what it knows is gone when it is started anew.
	reaches bool // it reaches the manager
	isNew   bool // it was started anew, and has not enrolled yet
	reader  int  // which start of it
	last    string
	copies  *Command // the copy it runs
	ends    bool     // that copy is over, its report not answered yet
	did     string   // "off", "was-off", "net-off" for didJob's pass
	didPass int
	cards   bool // it took the cards off itself
	removes bool // it still removes the snapshot of its last final copy, which is over
	out     []*walkOut
}

// here: the reader runs, as far as that depends on the source.
func (w *walk) here() bool { return !w.agent || w.works() && !w.gone }

// walkOut is one report or line that is sent until it is answered.
type walkOut struct {
	what string
	send func(m *Manager) error
	end  bool     // of the copy
	last bool     // of an agent whose machine goes off: said once
	no   bool     // its machine did not go off
	then *walkOut // what is said after it
	busy bool
}

func (w *walk) note(f string, a ...interface{}) { w.told = append(w.told, fmt.Sprintf(f, a...)) }

// one: it happens, one time in n, while things may still fail. w.mu held.
func (w *walk) one(n int) bool { return !w.calm && w.rnd.Intn(n) == 0 }

func (w *walk) works() bool { return w.on && w.net }

func (w *walk) fault(f string, a ...interface{}) {
	if w.wrong == "" {
		w.wrong = fmt.Sprintf(f, a...)
	}
	w.note("WRONG: "+f, a...)
}

// ---------------------------------------------------------------------------
// The destination

type walkDriver struct {
	w    *walk
	runs int // the manager it belongs to
}

var errWalk = errors.New("the platform did not answer")

func (d walkDriver) Check(*dest.VMSpec) error { return nil }
func (d walkDriver) Create(s *dest.VMSpec) (*dest.VM, error) {
	return &dest.VM{ID: s.Name, Name: s.Name}, nil
}
func (d walkDriver) BootImage(*dest.VM, *dest.VMSpec) error { return nil }
func (d walkDriver) Manual() bool                           { return false }

// call: one order to the platform. done carries it out; it can fail before or
// after that.
func (d walkDriver) call(what string, done func()) error {
	w := d.w
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.dying || d.runs != w.runs:
		return errWalk
	case w.one(7):
		w.note("platform: %s refused", what)
		return errors.New("not enough memory on any node")
	}
	done()
	if what != "powered off" && w.one(12) { // (a person who goes back is told to look)
		w.note("platform: %s, answer lost", what)
		return errWalk
	}
	w.note("platform: %s", what)
	return nil
}

// heard: whether the start that comes is a person's word on a source that is not known
// to be off. What they pressed while the manager was busy it does a moment later, when
// the cutover may wait for that word.
func (d walkDriver) heard() {
	d.w.mu.Lock()
	m := d.w.m
	d.w.mu.Unlock()
	m.mu.Lock()
	j := m.Jobs["db"]
	word := j != nil && j.SrcUnsure != nil && j.SrcUnsure.Person
	m.mu.Unlock()
	d.w.mu.Lock()
	d.w.word = word
	d.w.mu.Unlock()
}

func (d walkDriver) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	d.heard()
	return d.call("switched to its own disk", func() {
		w := d.w
		if w.vmOn && w.ownDisk {
			w.fault("the new VM's system runs and is switched off")
		}
		w.ownDisk, w.vmOn, w.knows = true, false, 0
		if o.Start {
			w.started()
		}
	})
}

func (d walkDriver) Start(*dest.VM) error {
	d.heard()
	return d.call("started", d.w.started)
}

// started: the new VM starts now. w.mu held.
func (w *walk) started() {
	switch {
	case w.vmOn:
		return
	case !w.ownDisk:
		w.fault("the new VM is started before it was switched to its own disk")
	case w.whole == 0:
		w.fault("the new VM is started from half a copy")
	case w.byHand > 0 && (w.steps-w.byHand < 6 || w.tooLate): // just after the last look
		w.unseen = true
	case w.after != "keep" && w.works() && (w.word || w.agent && w.gone && (w.saidNo == 0 || w.steps-w.saidNo < 3)):
		w.beside = true
	case w.after != "keep" && w.works():
		w.fault("the new VM is started beside its source")
	case w.after != "keep" && w.movedOn:
		w.fault("the new VM is started from a copy its source has gone past")
	case w.svcAgain:
		w.fault("the new VM is started, and the services ran again after its final copy")
	case w.svcDown == ServicesCopied && w.works() && !w.gone:
		w.fault("the new VM is started, and its source would start the stopped services again as soon as it hears no manager")
	}
	w.vmOn = true
}

func (d walkDriver) Stop(*dest.VM) error { return d.call("powered off", func() { d.w.vmOn = false }) }

func (d walkDriver) Reimage(*dest.VM) error {
	return d.call("restarted from the image", func() {
		if d.w.vmOn && d.w.ownDisk {
			d.w.fault("the new VM's system runs and is put back to the image")
		}
		d.w.vmOn, d.w.ownDisk, d.w.knows = true, false, 0
	})
}

func (d walkDriver) Power(*dest.VM) (s string, err error) {
	err = d.call("asked for its power", func() {
		if s = "stopped"; d.w.vmOn {
			s = "running"
		}
	})
	return s, err
}

// ---------------------------------------------------------------------------
// The reader

// say sends a report until it is answered. w.mu held.
func (w *walk) say(what string, end bool, r Report) {
	r.Job = "db"
	w.out = append(w.out, &walkOut{what: what, end: end, send: func(m *Manager) error {
		c := r
		return m.report("s-db", "ss-db", &c)
	}})
}

// line sends a line of the reader's record. w.mu held.
func (w *walk) line(step, ph string, pass int, f trace.F) {
	w.out = append(w.out, &walkOut{what: step + " " + ph, send: func(m *Manager) error {
		m.mu.Lock()
		defer m.mu.Unlock()
		if j := m.Jobs["db"]; j != nil {
			e := &trace.Event{Step: step, Ph: ph, Role: "source", Pass: pass, T: time.Now(), F: f}
			m.sourceOffEvent(j, e)
			m.backSourceEvent(j, e)
			m.save()
		}
		return nil
	}})
}

func (w *walk) forget() {
	w.reader++
	w.isNew = true
	w.last, w.copies, w.ends, w.did, w.didPass, w.cards, w.removes, w.out = "", nil, false, "", 0, false, false, nil
	if w.svcDown == "final" {
		w.servicesBack(0) // the next one starts what a copy that never ends had stopped
	}
}

// servicesBack: the agent starts what it had stopped, and says so.
func (w *walk) servicesBack(pass int) {
	r := &ServicesReport{Back: true, Why: "walk"}
	if w.svcDown != "" {
		w.svcAgain = w.svcAgain || w.svcDown != "final"
		r.Started = []string{"app.service"}
	}
	w.svcDown = ""
	w.say("services run", false, Report{Pass: pass, Services: r})
}

// poll: the reader fetches its orders, and carries them out.
func (w *walk) poll() {
	w.mu.Lock()
	if !w.reaches || w.dying || !w.here() {
		w.mu.Unlock()
		return
	}
	m, last, reader, runs := w.m, w.last, w.reader, NodeRuns{}
	if w.copies != nil {
		runs = NodeRuns{Job: "db", Pass: w.copies.Pass}
	}
	held, isNew := w.svcDown, w.isNew
	w.isNew = false
	w.mu.Unlock()
	if isNew { // as Manager.Register does it
		m.mu.Lock()
		n := m.Nodes["s-db"]
		n.queue, n.given, n.runs, n.runsSaid = n.ordersOverEnrol(), nil, nil, 0
		m.readerEnrolled(n, "192.0.2.77", false)
		m.mu.Unlock()
	}
	if held != "" && held != "final" {
		m.noteServicesHeld("s-db", "ss-db", &ServicesHeld{Job: "db", Services: []string{"app.service"}, Stage: held})
	}
	q, err := m.pollCtx(context.Background(), "s-db", "ss-db", nodeWord{Order: &last, Runs: &runs}, 0)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil || w.dying || reader != w.reader || len(q) == 0 {
		return
	}
	if w.one(6) {
		w.note("reader: an answer with %s is lost", kinds(q))
		return
	}
	w.last = q[len(q)-1].Order
	for _, c := range q {
		w.carryOut(c)
		if reader != w.reader {
			return // it died
		}
	}
}

func (w *walk) carryOut(c Command) {
	if w.one(25) {
		w.note("reader: dies with the order %s", c.Cmd)
		w.forget()
		return
	}
	w.note("reader: %s (copy %d, final %v, again %v)", c.Cmd, c.Pass, c.Final, c.Resume)
	switch c.Cmd {
	case "sync":
		if w.copies != nil && !w.ends || w.removes {
			w.say("busy", false, Report{Done: true, Pass: c.Pass, Order: c.Order, Error: SourceBusy})
			return
		}
		w.copies, w.ends = &c, false
		if c.Final {
			w.goesOffFirst(c)
		} else if w.svcDown != "" {
			w.servicesBack(c.Pass)
		}
		if c.Final && len(c.StopServices) > 0 {
			c.Resume = c.Resume && w.svcDown != ""
			w.svcDown, w.svcAgain = "final", false
			for i := len(w.out) - 1; i >= 0; i-- { // (its word on the stop before is over)
				if w.out[i].what == "services run" {
					w.out = append(w.out[:i:i], w.out[i+1:]...)
				}
			}
			w.say("services stopped", false, Report{Pass: c.Pass, Services: &ServicesReport{Stopped: c.StopServices}})
		}
		if w.vmOn && !w.ownDisk && !(c.Final && c.Resume && w.knows == c.Pass) {
			w.whole, w.knows, w.movedOn, w.first = 0, 0, false, c.ShutdownFirst || c.DisconnectFirst
		}
	case "abort":
		if w.copies != nil && w.copies.Pass == c.Pass && !w.ends {
			w.ends = true
			if w.svcDown == "final" {
				w.servicesBack(c.Pass)
			}
			w.say("stopped", true, Report{Pass: c.Pass, Done: true, Stopped: true, Error: StoppedByOperator})
		}
	case "start-source":
		if w.copies != nil && !w.ends {
			w.copies, w.ends = nil, false // it ends that copy first
		}
		if w.one(8) {
			w.line("power.source-on", trace.PhFail, c.Pass, nil)
			return
		}
		was := w.on
		w.sourceOn(true, w.net)
		w.did = ""
		w.line("power.source-on", trace.PhOK, c.Pass, trace.F{"was_running": was})
	case "reconnect-source":
		if len(c.Cards) == 0 {
			w.line("power.source-on", trace.PhSkip, c.Pass, nil)
			return
		}
		w.sourceOn(w.on, true)
		w.did, w.cards = "", false
		w.line("power.source-on", trace.PhOK, c.Pass, trace.F{"how": "reconnect"})
	case "shutdown-source":
		if w.one(8) {
			w.line("power.source-off", trace.PhFail, c.Pass, nil)
			return
		}
		w.on = false
		w.line("power.source-off", trace.PhOK, c.Pass, nil)
	case "start-services":
		w.servicesBack(c.Pass)
	case CmdKeepServices:
		if w.svcDown != "" {
			w.svcDown = ServicesKept
		}
	case CmdServicesLook:
		h := &ServicesHeld{Job: "db", Stage: ServicesCopied, Look: c.Options["id"]}
		switch {
		case w.svcDown == "":
			h.Again = "no record any more that they are stopped"
		case c.Options["stay"] == "" || w.svcDown == ServicesKept:
		case w.one(6):
			h.StayError = "its disk is full"
		default:
			w.svcDown = ServicesStay
		}
		if w.svcDown != "" {
			h.Services, h.Stage = []string{"app.service"}, w.svcDown
		}
		if !w.one(5) {
			w.say("services look", false, Report{Pass: c.Pass, ServicesHeld: h})
			w.out[len(w.out)-1].last = true
		}
	case "uninstall":
		w.uninstall(c)
	case CmdSourceLook:
		l := &SourceLook{ID: c.Options["id"], On: w.on, State: map[bool]string{true: "poweredOn", false: "poweredOff"}[w.on], Cards: true}
		if w.net {
			l.CardsOn = []string{"4000"}
		}
		w.say("look", false, Report{Pass: c.Pass, SourceLook: l})
	}
}

// uninstall: the agent removes itself, and its machine goes off, or not. The
// word on it can go lost for good with the machine.
func (w *walk) uninstall(c Command) {
	r, second, no := &UninstallResult{State: "removed", Program: "removed"}, (*UninstallResult)(nil), false
	switch {
	case w.copies != nil && !w.ends:
		r = &UninstallResult{State: "refused", Detail: "a copy is running"}
		w.say("removal refused", false, Report{Pass: c.Pass, Uninstall: r})
		return
	case w.stays && c.Disconnect && w.rnd.Intn(3) > 0: // a Windows agent: it says that it goes off, and then that it could not
		r.Shutdown = "requested"
		second = &UninstallResult{State: "removed", Program: "removed", Shutdown: "failed: still enabled"}
	case w.stays && (c.Shutdown || c.Disconnect):
		r.Shutdown, no = "failed: denied", true
	case c.Shutdown:
		r.Shutdown, w.on = "requested", false
	case c.Disconnect:
		r.Shutdown, r.Then, w.net = "requested", "disconnect", false
	}
	if w.svcDown == ServicesCopied && !c.Shutdown && !c.Disconnect {
		w.svcDown, w.svcAgain = "", true
	}
	w.forget()
	w.gone, w.isNew = true, false // it says its last word itself
	w.note("agent: removed itself, source on %v, on the network %v", w.on, w.net)
	if second != nil {
		w.say("still on", false, Report{Pass: c.Pass, Uninstall: second})
		w.out[0].last, w.out[0].no = true, true
	}
	if !w.one(5) {
		w.say("removed", false, Report{Pass: c.Pass, Uninstall: r})
		o := w.out[len(w.out)-1]
		if o.last, o.no = true, no; second != nil {
			o.then, w.out = w.out[0], w.out[1:]
		}
	}
}

func (w *walk) sourceOn(on, net bool) {
	was := w.works()
	w.on, w.net, w.offHand = on, net, w.offHand && !on
	if w.works() && !was {
		w.movedOn = true
		if w.vmOn && w.ownDisk && w.after != "keep" {
			w.fault("the source is put back to work beside its new VM")
		}
	}
}

// goesOffFirst: the order of a final copy says that the source goes off before
// it is read. w.mu held.
func (w *walk) goesOffFirst(c Command) {
	switch {
	case !c.ShutdownFirst && !c.DisconnectFirst:
		return
	case (c.ShutdownFirst && w.on || c.DisconnectFirst && w.net) && w.one(6):
		w.note("reader: the source does not go off")
		return // the copy reads a source at work
	case c.ShutdownFirst && w.on:
		w.on, w.did = false, "off"
	case c.ShutdownFirst && w.did != "off":
		w.did = "was-off"
	case c.DisconnectFirst && w.net:
		w.net, w.did, w.cards = false, "net-off", true
	case c.DisconnectFirst:
		w.did = "net-off"
	}
	w.didPass = c.Pass
	r := Report{Pass: c.Pass}
	w.offWord(c.Pass, &r)
	w.say("source "+w.did, false, r)
}

// offWord is cmd/hcimig's: what this program did for that copy.
func (w *walk) offWord(pass int, r *Report) string {
	if w.didPass != pass || w.did == "" {
		return "nothing"
	}
	switch w.did {
	case "off":
		r.SourceOff = true
	case "was-off":
		r.SourceWasOff = true
	case "net-off":
		r.SourceNetOff = &NetOff{}
		if w.cards {
			r.SourceNetOff.Cards = []NetCard{{ID: "4000"}}
		}
	}
	return w.did
}

// copyEnds: the running copy comes to its end. w.mu held.
func (w *walk) copyEnds() {
	c := w.copies
	if c == nil || w.ends {
		return
	}
	w.ends = true
	r := Report{Pass: c.Pass, Done: true}
	if !w.agent {
		r.SourcePower, r.SourcePowerAt = map[bool]string{true: "on", false: "off"}[w.on], time.Now()
	}
	if c.ShutdownFirst || c.DisconnectFirst {
		r.SourceDone = w.offWord(c.Pass, &r)
	}
	switch {
	case !w.vmOn || w.ownDisk:
		r.Error = "connection refused by the new VM"
	case c.Final && c.Resume && w.knows == c.Pass:
		r.Result = goodFinal()
		r.Result.AlreadyFinal = true
	case w.one(5):
		r.Error = "connection reset by peer"
	case w.one(12):
		r.Error = adaptFailed
	case c.Final:
		w.whole, w.knows = c.Pass, c.Pass
		r.Result = goodFinal()
	default:
		r.Result = &transfer.SendResult{Disks: []transfer.DiskStats{{Size: 1 << 30, Blocks: 1 << 10, Unchanged: 1 << 10}}}
	}
	if w.svcDown == "final" && r.Error == "" {
		w.svcDown, r.Services = ServicesCopied, &ServicesReport{Stopped: []string{"app.service"}}
	} else if w.svcDown == "final" {
		w.servicesBack(c.Pass)
	}
	if !w.agent && c.FreeLater && r.Error == "" && (!c.ShutdownFirst && !c.DisconnectFirst || w.didPass == c.Pass) {
		w.removes, r.SourceLeft = true, &LeftWord{Again: []inventory.Left{{Kind: "snapshot", Name: "hcimig-1"}}, Going: true}
	}
	w.note("reader: copy %d ends: %q, source %s, its snapshot still being removed %v", c.Pass, r.Error, r.SourceDone, w.removes)
	w.say("end", true, r)
}

// deliver sends what the reader has to say; each in its own time.
func (w *walk) deliver() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.reaches || w.dying || w.isNew {
		return
	}
	m, reader := w.m, w.reader
	for _, o := range w.out {
		if o.busy || !o.last && (w.one(3) || !w.here()) {
			continue
		}
		o.busy = true
		o := o
		w.ops.Add(1)
		go func() {
			defer w.ops.Done()
			err := o.send(m)
			w.mu.Lock()
			defer w.mu.Unlock()
			o.busy = false
			if !o.last && (err != nil || w.dying || w.reader != reader || w.one(8)) {
				return // not answered, as far as the reader knows: it comes again
			}
			if o.end {
				w.copies, w.ends = nil, false
			}
			if o.no && err == nil {
				w.saidNo = w.steps
				w.note("agent: said that its machine stays on")
			}
			for i := range w.out {
				if w.out[i] == o {
					w.out = append(w.out[:i:i], w.out[i+1:]...)
					break
				}
			}
			if o.then != nil {
				w.out = append(w.out, o.then)
			}
		}()
	}
}

// ---------------------------------------------------------------------------
// The person, and the manager's end

func (w *walk) person() {
	w.mu.Lock()
	m, works, moved, runs := w.m, w.works(), w.movedOn, w.vmOn && w.ownDisk
	acts := []string{"cutover", "cutover", "cutover", "plan", "sync", "stop", "stop", "boot", "boot", "source-off", "reimage", "go-back", "pause", "resume"}
	a, own := acts[w.rnd.Intn(len(acts))], w.rnd.Intn(2) == 0
	w.mu.Unlock()
	arg := ""
	if a == "go-back" {
		arg = "db"
	}
	m.mu.Lock()
	j := m.Jobs["db"]
	held, unknown := cutoverHeld(j) && j.SourceHold != nil, startUnknown(j) || time.Since(j.giveUpAsked) < giveUpAgain
	again := j.srcSvcTold && j.SrcSvcAgain != "" // it was told that the services run again, and cuts over again
	ran := j.SrcSvcAgain != ""                   // the machine's line says so
	if a == "boot" && j.HookHold != nil && own {
		arg = "without-hook"
	}
	if at := time.Now(); a == "plan" && j.State != "done" && j.State != "cutover" {
		j.CutoverPlan = &at
		m.save()
	}
	m.mu.Unlock()
	if a == "plan" {
		w.mu.Lock()
		w.note("person: plans the cutover for now")
		w.mu.Unlock()
		return
	}
	if a == "boot" && (held && (works || moved) || again) || a == "source-off" && ran || a == "stop" && unknown && runs {
		return // the page asks whether the source is off, or the new VM: it is not
	}
	w.ops.Add(1)
	go func() {
		defer w.ops.Done()
		w.mu.Lock()
		w.note("person: %s %s", a, arg)
		w.mu.Unlock()
		err := m.Action("db", a, arg)
		m.Flush() // the answer waits for the disk
		w.mu.Lock()
		defer w.mu.Unlock()
		if err != nil {
			w.note("person: %s: %v", a, err)
		} else {
			w.note("person: %s: done", a)
		}
	}()
}

// killed: the manager dies now and is started again with what was on its disk.
func (w *walk) killed() {
	w.mu.Lock()
	w.dying = true
	old := w.m
	w.runs++
	from, to := filepath.Join(w.dir, "data"+strconv.Itoa(w.runs-1)), filepath.Join(w.dir, "data"+strconv.Itoa(w.runs))
	w.note("THE MANAGER IS KILLED")
	w.mu.Unlock()
	old.mu.Lock() // no further write begins
	for folderList(from) != copied(from, to) || folderList(from) != folderList(to) {
		time.Sleep(time.Millisecond) // one was under way
	}
	old.mu.Unlock()
	w.bury(old)
	w.begin(to)
}

// folderList is what the folder holds, copied a fresh copy of it.
func folderList(dir string) (l string) {
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			l += "?"
			return nil
		}
		if in, err := d.Info(); err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			l += fmt.Sprintf("%s %d %d\n", rel, in.Size(), in.ModTime().UnixNano())
		}
		return nil
	})
	return l
}

func copied(from, to string) string {
	l := folderList(from)
	os.RemoveAll(to)
	filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(from, p)
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o700)
		}
		if b, err := os.ReadFile(p); err == nil {
			os.WriteFile(filepath.Join(to, rel), b, 0o600)
			if in, err := d.Info(); err == nil {
				os.Chtimes(filepath.Join(to, rel), in.ModTime(), in.ModTime())
			}
		}
		return nil
	})
	return l
}

// bury ends all that a manager still does.
func (w *walk) bury(m *Manager) {
	m.mu.Lock()
	m.Dests = map[string]*Destination{}
	m.Jobs["db"].offWatch = nil
	m.mu.Unlock()
	m.Close()
	w.ops.Wait()
	m.offWG.Wait()
}

func (w *walk) begin(data string) {
	// A cutover that is under way on the disk is stopped by the start itself.
	b, _ := os.ReadFile(filepath.Join(data, "state", "jobs", "db.json"))
	var was struct{ State string }
	json.Unmarshal(b, &was)
	m, err := New(Config{DataDir: data, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: w.dist, LogOut: io.Discard})
	if err != nil {
		w.t.Fatal(err)
	}
	m.stopWait = 5 * time.Millisecond
	// Who is silent here was heard an hour ago (tick): not told yet, as somebody who
	// went silent a moment ago in life.
	m.mu.Lock()
	m.Notify = &NotifySettings{OfflineMinutes: 90}
	m.mu.Unlock()
	n := &m.ntf
	n.mu.Lock()
	n.running, n.seen, n.waveFin = true, map[string]*seenRow{}, map[string]int{} // somebody is to be told
	n.mu.Unlock()
	w.mu.Lock()
	w.m, w.dying = m, false
	w.mu.Unlock()
	key := w.look(time.Now())
	m.mu.Lock()
	early, step := false, ""
	if j := m.Jobs["db"]; j != nil {
		early, step = was.State != "cutover", j.FailedStep
	}
	m.mu.Unlock()
	w.mu.Lock()
	if early && key != "" && key != "done" && !w.news[as(key)] {
		// (What it failed at can stand behind something more pressing.)
		w.note("told by nobody: %s, just before the manager was killed", key)
		w.news[as(key)], w.news[as("machine.failed|failed:"+step)] = true, true
	}
	w.mu.Unlock()
}

// as is toldAs of a seenRow's key.
func as(key string) string {
	i := strings.IndexByte(key, '|')
	return toldAs(key[:i], key[i+1:])
}

// look: the notifications look at the machine, and what they gathered goes out. key:
// what is wrong with it (seenRow).
func (w *walk) look(now time.Time) (key string) {
	w.mu.Lock()
	m := w.m
	w.mu.Unlock()
	atomic.StoreInt32(&m.mc.stale, 1)
	m.notifyWatch(now)
	n := &m.ntf
	n.mu.Lock()
	evs := stillSo(n.queue, n.seen)
	n.queue = nil
	if s := n.seen["db"]; s != nil {
		key = s.key
	}
	n.mu.Unlock()
	m.mu.Lock()
	step := ""
	if j := m.Jobs["db"]; j != nil {
		step = j.FailedStep
	}
	m.mu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	if key == "" || key == "done" {
		w.news = map[string]bool{}
	}
	for _, ev := range evs {
		if ev.ID == "db" && ev.Text == "" && ev.Kind != "cutover.done" {
			w.note("a person is told: %s %s", ev.Kind, ev.Cause)
			w.news[toldAs(ev.Kind, ev.Cause)] = true
			if ev.Kind == "machine.failed" { // the message has the machine's whole line
				w.news[as("machine.failed|failed:"+step)] = true
			}
		}
	}
	return key
}

// tick: some time passes.
func (w *walk) tick() {
	w.mu.Lock()
	m, reaches, image, calm := w.m, w.reaches && w.here(), w.vmOn && !w.ownDisk, w.calm
	written := calm || w.rnd.Intn(2) == 0
	w.mu.Unlock()
	m.mu.Lock()
	j := m.Jobs["db"]
	if src := m.Nodes["s-db"]; !reaches {
		src.LastSeen = time.Now().Add(-time.Hour)
	}
	if rcv := m.Nodes["r-db"]; image {
		rcv.LastSeen = time.Now()
	} else {
		rcv.LastSeen = time.Now().Add(-time.Hour)
	}
	if past := time.Now().Add(-time.Second); j.RetryAt != nil {
		j.RetryAt = &past
	}
	m.mu.Unlock()
	m.schedulerTick()
	w.look(time.Now())
	if written {
		m.Flush()
	}
}

// atStart: the manager is at the start of the new VM, or was just given the answer
// about the source that it starts it by.
func atStart(m *Manager) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs["db"]
	return j.busy == "starting the new VM" || strings.HasPrefix(j.busy, "asking the source's platform whether the source is") && j.srcLookID == ""
}

// looked: the answer to a look at the source is on its way to the manager. w.mu held.
func (w *walk) looked() bool {
	for _, o := range w.out {
		if o.what == "look" {
			return true
		}
	}
	return false
}

// step: one thing happens.
func (w *walk) step() {
	w.mu.Lock()
	w.steps++
	n := w.rnd.Intn(100)
	if w.calm {
		n = 99
	}
	switch {
	case n < 4:
		w.mu.Unlock()
		w.killed()
		return
	case n < 8:
		if !w.gone {
			w.note("reader: started anew")
			w.forget()
		}
	case n < 14:
		w.reaches = !w.reaches
		w.note("reader: reaches the manager: %v", w.reaches)
	case !w.reaches && w.svcDown == ServicesCopied && w.here() && w.one(3):
		w.note("agent: hears no manager for 15 minutes, and starts the stopped services")
		w.servicesBack(0)
	case n < 16:
		if !w.agent && !w.works() && !(w.vmOn && w.ownDisk) {
			w.note("somebody starts the source on its platform")
			w.byHand = w.steps
			w.sourceOn(true, true)
			w.movedOn = w.movedOn && w.first // (one that goes off after the copy may work until then)
			m := w.m
			w.mu.Unlock()
			late := atStart(m)
			w.mu.Lock()
			w.tooLate = late || w.looked()
		} else if !w.agent && w.works() && w.copies == nil && w.one(3) {
			w.note("somebody shuts the source down on its platform")
			w.on, w.offHand = false, true
		}
	case n < 18:
		w.hook = !w.hook
		w.note("the customer's hook answers: %v", !w.hook)
		m, set := w.m, w.hook
		w.mu.Unlock()
		m.mu.Lock()
		if m.Hooks = nil; set {
			m.Hooks = &HookSettings{Global: HookSet{hookStart: {Where: "hook.example", Set: time.Now()}}}
		}
		m.save()
		m.mu.Unlock()
		w.mu.Lock()
	case n < 34:
		w.mu.Unlock()
		w.person()
		w.mu.Lock()
	case n < 52:
		w.copyEnds()
	}
	if w.calm {
		w.copyEnds()
	}
	if w.removes && w.copies == nil && (w.calm || w.rnd.Intn(4) == 0) {
		w.note("reader: the snapshot is removed")
		w.removes = false
		w.say("removed", false, Report{SourceLeft: &LeftWord{Over: true}})
	}
	m := w.m
	w.mu.Unlock()
	w.poll()
	w.deliver()
	w.tick()
	if !atStart(m) {
		w.mu.Lock()
		w.tooLate = w.tooLate && w.looked()
		w.mu.Unlock()
	}
}

// quiet: nothing is under way, but for the looks at the source of a cutover
// that waits. w.mu not held.
func (w *walk) quiet() bool {
	w.mu.Lock()
	idle, here := w.copies == nil && !w.removes, w.here()
	for _, o := range w.out {
		idle = idle && o.what == "look"
	}
	m := w.m
	w.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs["db"]
	for _, c := range m.Nodes["s-db"].queue {
		idle = idle && (!here || c.Cmd == CmdSourceLook)
	}
	ran := j.SourceHold != nil && (j.SourceHold.Why == "ran" || j.SrcStarted != nil) // somebody started the source: a person decides
	return idle && j.busy == "" && j.State != "syncing" && j.State != "cutover" && j.RetryAt == nil && j.Stopping == nil && !startUnknown(j) &&
		(ran || !j.SrcOffFirst && !j.SrcNetOffFirst) && j.SrcBackAsk == nil &&
		(j.CutoverPlan == nil || j.PlanWait != "" || j.Paused || j.State != "synced")
}

func (w *walk) run(steps int) {
	for i := 0; i < steps && w.wrong == ""; i++ {
		w.step()
	}
	w.mu.Lock()
	w.calm, w.reaches = true, true
	w.note("--- everybody answers from now on")
	w.mu.Unlock()
	still, calm := 0, time.Now()
	for i := 0; still < 12 && (i < 400 || time.Since(calm) < 10*time.Second); i++ {
		w.step()
		if still++; !w.quiet() {
			still = 0
		}
		time.Sleep(time.Millisecond)
	}
	w.ops.Wait()
	key := w.look(time.Now())
	for i := 1; i < 4; i++ {
		key = w.look(time.Now().Add(time.Duration(i) * 100 * time.Minute)) // what is offline is told now (begin)
	}
	m := w.m
	m.ntf.mu.Lock()
	seen := m.ntf.seen["db"]
	found := seen != nil && seen.quiet
	m.ntf.mu.Unlock()
	m.mu.Lock() // (first: the manager asks for its driver under it)
	defer m.mu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	j := m.Jobs["db"]
	at := fmt.Sprintf("%s (%s) %q; source on %v, on the network %v; new VM on %v, own disk %v", j.State, j.FailedStep, j.Detail, w.on, w.net, w.vmOn, w.ownDisk)
	new, asked := w.vmOn && w.ownDisk, cutoverHeld(j) || j.SrcDown != nil || w.agent && w.gone && strings.Contains(j.Detail, stillOff)
	switch {
	case still < 12:
		w.fault("it does not come to rest: %s", at)
	case j.SourceHold != nil && j.SourceHold.Why == holdServices && w.here() && (w.svcDown != "" || contains(m.Nodes["s-db"].Knows, KnowsServicesLook)):
		// (An agent that does not know the question says nothing of what it started again.)
		w.fault("it waits for the word of a source that answers: %s", at)
	case new && w.works() && w.after != "keep" && !w.unseen && !w.beside:
		w.fault("both are at work: %s", at)
	case new && w.works() && w.beside && (j.SrcUnsure == nil || (w.word || w.saidNo > 0) && (j.Check == nil || j.Check.State != checkLook)):
		w.fault("both are at work, and nobody is told: %s", at)
	case !new && !w.works() && !asked && !w.offHand:
		w.fault("neither is at work, and nobody is asked: %s", at)
	case new != (j.State == "done") && !asked:
		w.fault("the machine's state is not how its new VM is: %s", at)
	case new && w.works() && w.svcAgain:
		w.fault("the services stopped for the final copy run beside the new VM's: %s", at)
	case w.svcDown != "" && !new && w.works() && !asked:
		w.fault("the source is at work, and its services stay stopped: %s", at)
	case asked && !j.Paused && (key == "" || key == "done"): // (one that a person paused is shown as that)
		w.fault("a person is asked, and the lists do not say so: %s", at)
	case key != "" && key != "done" && !w.news[as(key)] && !(found && len(w.news) > 0):
		// (A manager that finds the machine in trouble at its start does not tell what else comes to
		// light of it, as when its source is seen again: somebody was told of it before.)
		w.fault("a person is needed (%s), and nobody was told: %s", key, at)
	}
	w.sorted = j.State
	if asked {
		w.sorted = "asked"
	}
	if w.record = j.Log; len(w.record) > 40 {
		w.record = w.record[len(w.record)-40:]
	}
}

func newWalk(t *testing.T, seed int64, dist string) *walk {
	w := &walk{t: t, dir: t.TempDir(), dist: dist, rnd: rand.New(rand.NewSource(seed)), on: true, net: true, vmOn: true, reaches: true}
	kind := w.rnd.Intn(7)
	w.after = []string{"shutdown", "shutdown", "disconnect", "keep", "shutdown", "disconnect", "keep"}[kind]
	platform := []string{"vmware", "nutanix", "vmware", "vmware", "linux", "linux", "linux"}[kind]
	w.agent = platform == "linux"
	dest.Register("walk-test", func(map[string]string) (dest.Driver, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return walkDriver{w, w.runs}, nil
	})
	w.begin(filepath.Join(w.dir, "data0"))
	m := w.m
	m.mu.Lock()
	m.Dests["g"] = &Destination{Name: "g", Driver: "walk-test"}
	src := &Node{ID: "s-db", Kind: "agent", Name: "db", LastSeen: time.Now(), Secret: "ss-db", VMRef: "vm-7", Knows: []string{KnowsSourceLook},
		Machine: &inventory.Machine{Platform: platform, Host: "esx-1"}, wake: make(chan struct{}, 1)}
	if w.agent {
		src.VMRef, src.Knows, src.Machine.Host, src.JobID = "", nil, "", "db"
		src.AgentFiles = &inventory.AgentFiles{OS: "linux", Program: "/opt/hcimig/hcimig"}
		w.svcs, w.stays = w.rnd.Intn(2) == 0, w.rnd.Intn(3) == 0
	}
	rcv := &Node{ID: "r-db", Kind: "receiver", Name: "vm-db", LastSeen: time.Now(), Secret: "rs-db", JobID: "db", wake: make(chan struct{}, 1)}
	m.Nodes[src.ID], m.Nodes[rcv.ID] = src, rcv
	j := &Job{ID: "db", Name: "db", SourceNode: src.ID, Receiver: rcv.ID, State: "synced", Destination: "g", Path: "auto", Token: "tok-db", StartDest: true, SourceAfter: w.after,
		VM: &dest.VM{ID: "db", Name: "db"}, Spec: &dest.VMSpec{Name: "db"}, PassNo: 1, Passes: []Pass{{OK: true, Start: time.Now().Add(-200 * time.Second), Seconds: 100}}}
	if w.svcs {
		knows := []string{KnowsServices, KnowsServicesLook, KnowsServicesStay} // the last one's and two older releases
		src.Knows, j.Params = knows[:1+w.rnd.Intn(3)], map[string]string{"stop_services": "app.service"}
	}
	m.Jobs["db"] = j
	m.track(j)
	m.notePower(src, false, time.Now())
	m.save()
	m.mu.Unlock()
	m.Flush()
	return w
}

// walkClock makes the waits of a cutover short, and puts them back.
func walkClock(t *testing.T) {
	quick := map[*time.Duration]time.Duration{
		&SourceOffWait: 30 * time.Millisecond, &sourceOffPoll: time.Millisecond, &AgentWordWait: 30 * time.Millisecond, &AddrLookWait: time.Millisecond,
		&srcLookWait: 20 * time.Millisecond, &srcWatchEvery: 2 * time.Millisecond, &srcLookFresh: time.Millisecond, &srcLookAfter: time.Millisecond,
		&offLookEvery: 2 * time.Millisecond, &offLookQuick: time.Millisecond, &offLookHeld: 2 * time.Millisecond, &offOrderTime: 5 * time.Millisecond, &srcHeardWait: 5 * time.Millisecond,
		&heldStartAgain: time.Millisecond, &srcBackAgain: 10 * time.Millisecond, &srcBackGrace: 0, &startLookEvery: time.Millisecond, &startTakes: 0,
		&svcAskAgain: 2 * time.Millisecond, &svcAskMost: 4 * time.Millisecond, &svcLookWait: 20 * time.Millisecond, &sourceAskAgain: time.Millisecond, &restartResumeAfter: time.Millisecond, &saveEvery: time.Hour, &startWait: 20 * time.Millisecond, &saveRetry: time.Millisecond,
	}
	was, head := map[*time.Duration]time.Duration{}, AgentHeadStart
	for p, d := range quick {
		was[p], *p = *p, d
	}
	AgentHeadStart = map[string]time.Duration{"linux": 2 * time.Millisecond}
	t.Cleanup(func() {
		AgentHeadStart = head
		for p, d := range was {
			*p = d
		}
	})
}

func TestCutoverWalks(t *testing.T) {
	setDial(t, map[string]string{})
	walkClock(t)
	shared := t.TempDir()
	collectorManager(t, shared) // makes the folder with the boot image
	from, n := int64(1), int64(12)
	if s := os.Getenv("HCIMIG_WALKS"); s != "" {
		n, _ = strconv.ParseInt(s, 10, 64)
	}
	one := os.Getenv("HCIMIG_WALK")
	if one != "" {
		from, _ = strconv.ParseInt(one, 10, 64)
		n = from
	}
	ends, bad := map[string]int{}, 0
	for seed := from; seed <= n && bad < 8; seed++ {
		w := newWalk(t, seed, filepath.Join(shared, "dist"))
		w.run(40)
		w.bury(w.m)
		ends[map[bool]string{true: "agent, "}[w.agent]+map[bool]string{true: "services, "}[w.svcs]+w.after+": "+w.sorted]++
		if one != "" || w.wrong != "" {
			l := w.told
			if f, err := os.OpenFile(os.Getenv("HCIMIG_WALKS_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				fmt.Fprintf(f, "=== walk %d, source %s: %s\n%s\n--- its record ends with\n%s\n", seed, w.after, w.wrong, strings.Join(l, "\n"), strings.Join(w.record, "\n"))
				f.Close()
			}
			if len(l) > 90 && one == "" {
				l = l[len(l)-90:]
			}
			t.Logf("walk %d, source %s:\n%s", seed, w.after, strings.Join(l, "\n"))
		}
		if w.wrong != "" {
			bad++
			t.Errorf("walk %d, source %s: %s", seed, w.after, w.wrong)
		}
	}
	t.Logf("how they ended: %v", ends)
}
