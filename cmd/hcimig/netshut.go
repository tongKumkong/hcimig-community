package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/netshut"
	"hcimig/internal/sockets"
	"hcimig/internal/source"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// The network of a Windows shut for its final copy.
//
// A Windows read by its own agent serves on while its final copy is read and
// adapted: what it confirms to its clients from the shadow copy on, until it
// is off, is on no copy. Where the operator chose that the source is shut
// down or taken off the network at the cutover, the manager therefore has the
// agent shut the network first, for everything but hcimig
// (Command.ShutNet). The order: the new VM has answered, the chosen services
// are stopped, the network is shut, the shadow copy set is made, the copy
// reads it, and the network stays shut until the machine is off.
//
// It is shut by a process of its own, and on a machine whose storage is loaded
// the start of any program can take minutes. So that process is started with the
// order, before anything else (netWarm), and has loaded all it needs when its
// moment comes. When it is not ready then, the services are not stopped yet and
// no shadow copy is made: the machine serves on, and the copy waits for it for
// up to netWarmMax.
//
// It never stays shut for a cutover that does not happen. It opens when the
// copy fails or is stopped, when the manager says so ("release-source"), when
// another copy is ordered, when the manager was not reached for
// pauseNoContact, when no order came for pauseHoldMax after the copy, when the
// machine still runs netOffMax after it was told to shut down, and, with no
// line of this file, when this program ends or hangs, or Windows restarts
// (internal/netshut). Only once Windows has taken the order to shut down it
// stays shut without this program, until Windows is down (netGoesOff).
//
// Where it cannot be done the final copy is made as without it, and the
// record says why.

const (
	// netOffMax: a machine that was told to shut down is off by then, or
	// somebody stopped the shutdown.
	netOffMax = netshut.StayMax
	// netStayMax: how long Windows may take to have it stay shut.
	netStayMax = 8 * time.Second
	// netThroughMax: how long hcimig's own ways through the shut network may
	// take to show that they are open.
	netThroughMax = 15 * time.Second
	// netShutMax: how long Windows may take to shut it once the process that
	// does it is ready.
	netShutMax = 30 * time.Second
	// levelLast: the last place among the programs that Windows ends one after
	// the other when it goes down (outlastServices), for the process that keeps
	// the network shut. This one is told right before it: it ends with this one,
	// and would be waited for in vain.
	levelLast = 0x100
)

// netWarmMax: how long a final copy waits for that process, and how often its
// line says so.
var netWarmMax, netWarmSay = 2 * time.Minute, 10 * time.Second

// netDoor is a network that is shut (*netshut.Door).
type netDoor interface {
	Beat() error
	Holds(wait time.Duration) error
	Stay(wait time.Duration) error
	Open()
	Ended() <-chan struct{}
}

// netHelper is the process that shuts it, started ahead (*netshut.Helper).
type netHelper interface {
	Ready() <-chan struct{}
	Err() error
	Shut(netshut.Plan) (netDoor, error)
	Drop()
}

type netProcess struct{ *netshut.Helper }

func (h netProcess) Shut(p netshut.Plan) (netDoor, error) {
	d, err := h.Helper.Shut(p, netShutMax)
	if err != nil {
		return nil, err
	}
	return d, nil
}

// netHere is what this machine has for it (replaced in tests).
var netHere = struct {
	can   func() bool
	needs func() source.NetNeeds
	warm  func() netHelper
	// hangUp closes what this machine's programs opened to other machines, and
	// says how many connections that were.
	hangUp func() (int, func())
	// outlast has Windows tell this process only after its services that the
	// machine goes down, at this level; false: it may be told before them.
	outlast func(level int) bool
	// clear takes away what a shutdown that did not come has left.
	clear func() (was bool, err error)
}{
	can:   func() bool { return runtime.GOOS == "windows" },
	needs: source.NeedsNet,
	warm: func() netHelper {
		cmd := exec.Command(selfPath(), "net-shut")
		withoutWindow(cmd)
		return netProcess{netshut.Warm(cmd, selfPath())}
	},
	hangUp:  sockets.HangUp,
	outlast: outlastServices,
	clear:   netshut.Clear,
}

// netShutMain is the body of the internal "net-shut" command, the process
// that keeps the network shut.
func netShutMain() {
	// Told to end, by Windows going down, it stays: the agent's end of the
	// line decides, and the network goes with Windows. (Windows ends a
	// program that ignores the signal; one that takes it and does nothing
	// goes on.)
	signal.Notify(make(chan os.Signal, 1), os.Interrupt, syscall.SIGTERM)
	outlastServices(levelLast)
	netshut.Serve(os.Stdin, os.Stdout, netshut.Prepare, netshut.Shut, netshut.Quiet)
}

// canShutNet: this program reads the Windows it runs on.
func canShutNet(src *passSource) bool {
	return netHere.can() && shutsDownThisMachine(src) && os.Getenv("HCIMIG_BOOT_IMAGE") != "1" && !bootImage()
}

// shutNet is this machine's network while it is shut.
type shutNet struct {
	job   string
	pass  int
	since time.Time
	door  netDoor
	gone  chan struct{}

	mu     sync.Mutex
	copied time.Time // the final copy ended well then
	off    time.Time // the machine was told to shut down then
	stays  bool      // it stays shut without this program (netGoesOff)
	unhook func()
}

var netKept struct {
	sync.Mutex
	n *shutNet
	// notFor: the cutover whose final copy was made with the network open,
	// because it could not be shut.
	notFor string
}

func netNow() *shutNet {
	netKept.Lock()
	defer netKept.Unlock()
	return netKept.n
}

// netIsShut: the network is shut for job now.
func netIsShut(job string) bool {
	n := netNow()
	return n != nil && n.job == job
}

// netShutMS: for how long the network has been shut for job (0: it is not).
func netShutMS(job string) int64 {
	if n := netNow(); n != nil && n.job == job {
		return time.Since(n.since).Milliseconds() + 1
	}
	return 0
}

// netSameSince: nothing can have reached this machine since an earlier final
// copy of this cutover that this machine did not serve on after it: its
// network is shut still, or was not shut for that one either.
func netSameSince(job string) bool {
	netKept.Lock()
	defer netKept.Unlock()
	return netKept.n != nil && netKept.n.job == job || netKept.notFor == job
}

// netWarm is the process that will shut the network for one final copy.
type netWarm struct {
	job   string
	lt    *trace.Logger
	ctl   *passCtl
	tell  func(transfer.Progress)
	h     netHelper // nil: none was started
	began time.Time
	again bool // it was started a second time
	late  bool // it was waited for in vain
}

// warmNet starts it, and waits for nothing.
func warmNet(lt *trace.Logger, ctl *passCtl, job string) *netWarm {
	w := &netWarm{job: job, lt: lt, ctl: ctl}
	if !netIsShut(job) { // still, from the final copy before this one
		w.start()
	}
	return w
}

func (w *netWarm) start() { w.h, w.began = netHere.warm(), time.Now() }

// drop ends it when the network was not shut: the cutover did not come to it.
func (w *netWarm) drop() {
	if w.h != nil {
		w.h.Drop()
	}
}

// wait returns when it is ready, when it said that it cannot shut the network,
// when it was waited for long enough, or when the copy is stopped. It has done
// nothing to this machine then. One that ended without a word is started once
// more.
func (w *netWarm) wait() {
	if netIsShut(w.job) {
		return
	}
	if w.h == nil {
		w.start()
	}
	end, say := time.Now().Add(netWarmMax), time.Time{}
	if w.late {
		end = time.Now()
	}
	t := time.NewTicker(netWarmSay / 20)
	defer t.Stop()
	for {
		select {
		case <-w.h.Ready():
			if errors.Is(w.h.Err(), netshut.ErrEnded) && !w.again {
				w.again = true
				w.lt.Event(trace.Info, "source.net-shut", "the process that is to shut this machine's network ended without a word; it is started again", nil)
				w.start()
				continue
			}
			if !say.IsZero() {
				w.tell(transfer.Progress{Phase: "opening"})
				w.lt.Event(trace.Info, "source.net-shut", fmt.Sprintf("the process that is to shut this machine's network answered %s after its start", time.Since(w.began).Round(time.Second)), nil)
			}
			return
		case now := <-t.C:
			switch {
			case w.ctl.stopped():
				return
			case !now.Before(end):
				if w.late = true; !say.IsZero() {
					w.tell(transfer.Progress{Phase: "opening"})
				}
				return
			case say.IsZero():
				if netHere.needs().Not != "" {
					return // it is not shut anyway
				}
				w.lt.Event(trace.Info, "source.net-shut", fmt.Sprintf("the process that is to shut this machine's network is not ready yet, %s after its start: the machine is slow to start programs now. The final copy waits up to %s for it, before the shadow copies. This machine serves on meanwhile", now.Sub(w.began).Round(time.Second), netWarmMax), nil)
			case now.Sub(say) < netWarmSay:
				continue
			}
			say = now
			w.tell(transfer.Progress{Phase: "opening", Opening: fmt.Sprintf("waiting for the process that shuts this machine's network (%s so far)", now.Sub(w.began).Round(time.Second))})
		}
	}
}

// shutNetwork shuts it for the final copy of cmd. target: where that copy
// goes.
func shutNetwork(c *mgrClient, lt *trace.Logger, cmd manager.Command, target string, warm *netWarm) {
	if n := netNow(); n != nil && n.job == cmd.Job {
		n.mu.Lock()
		n.copied = time.Time{}
		n.mu.Unlock()
		lt.Event(trace.Info, "source.net-shut", "this machine's network is shut still, since "+n.since.UTC().Format("15:04:05 UTC")+", from the final copy before this one", nil)
		return
	}
	sp := lt.Step("source.net-shut", nil)
	not := func(why string) {
		netKept.Lock()
		netKept.notFor = cmd.Job
		netKept.Unlock()
		sp.Warnf("this machine's network is not shut for the final copy: %s. It serves on until it goes off, and what reaches it after the shadow copy is not on the new VM. To lose nothing, stop the applications' services for the final copy", why)
		sp.Skip("this machine stays on the network during the final copy")
	}
	if warm.wait(); warm.ctl.stopped() {
		sp.Skip("the pass was stopped by the operator before this machine's network was shut")
		return
	}
	needs := netHere.needs()
	if needs.Not != "" {
		not(needs.Not)
		return
	}
	select {
	case <-warm.h.Ready():
	default:
		not(fmt.Sprintf("the process that shuts it was not ready %s after its start (this machine is very slow to start programs now)", time.Since(warm.began).Round(time.Second)))
		return
	}
	open := openNow(source.OpenFilesNow) // before the rest: it can take two seconds
	plan := netshut.Plan{Program: selfPath(), LetIn: append(managerAddrs(c), cmd.LetIn...), Servers: needs.Servers}
	hung, _ := netHere.hangUp()
	sp.Set("closed", hung)
	door, err := warm.h.Shut(plan)
	if err != nil {
		not(err.Error())
		return
	}
	netHere.hangUp() // what called again before it was shut
	n := &shutNet{job: cmd.Job, pass: cmd.Pass, since: time.Now(), door: door, gone: make(chan struct{})}
	n.unhook = onSignal(func() { openNet(n, "hcimig is being stopped on this machine", trace.Warn) })
	netKept.Lock()
	netKept.n, netKept.notFor = n, ""
	netKept.Unlock()
	go n.watch(netshut.Beat)
	if err := netThrough(c, cmd, target); err != nil {
		openNet(n, "hcimig itself did not get through it", trace.Warn)
		not(err.Error() + " (a VPN or a proxy on this machine that carries hcimig's connection is cut too)")
		return
	}
	if len(needs.Servers) > 0 {
		sp.Set("file_servers", needs.Servers)
	}
	calls := ""
	if hung > 0 {
		calls = fmt.Sprintf("The %d connections that its programs had opened to other machines were closed first, so that none of these keeps a place for this machine. ", hung)
	}
	sp.EndMsg(nil, fmt.Sprintf("this machine's network is shut for everything but hcimig: open connections are cut, remote control too, and nobody can store anything here any more that the new VM would not have. "+calls+
		"It opens by itself when the cutover does not happen, when the manager is not reached for %s, when no order comes for %s after the copy, and when hcimig ends or Windows restarts", pauseNoContact, pauseHoldMax))
	if said := openWords(open); said != "" {
		lt.Event(trace.Info, "source.net-shut", said, trace.F{"open_files": open.Files, "computers": open.Computers})
	}
}

// openNow: what others have open in the shared folders at this moment. The final copy
// waits two seconds for it at most.
func openNow(ask func() (source.OpenFiles, bool)) source.OpenFiles {
	said := make(chan source.OpenFiles, 1)
	go func() {
		open, _ := ask()
		said <- open
	}()
	select {
	case open := <-said:
		return open
	case <-time.After(2 * time.Second):
		return source.OpenFiles{}
	}
}

// openWords is that for the record; "" when nothing was open.
func openWords(o source.OpenFiles) string {
	if o.Files == 0 {
		return ""
	}
	files, who := "a file", "another computer"
	if o.Files > 1 {
		files = fmt.Sprintf("%d files", o.Files)
	}
	if o.Computers > 1 {
		who = fmt.Sprintf("%d other computers", o.Computers)
	} else if o.Computers == 0 {
		who = "others"
	}
	return "when this machine's network was shut, " + files + " in its shared folders could be written to by " + who + ": one that was being written to at that moment may be damaged"
}

// netThrough: hcimig's own ways are open, with new connections: the manager
// takes the word that the network is shut, and the new VM answers.
func netThrough(c *mgrClient, cmd manager.Command, target string) error {
	said := make(chan error, 1)
	go func() {
		c.hc.CloseIdleConnections()
		said <- c.post("/api/node/report", manager.Report{Job: cmd.Job, Pass: cmd.Pass, NetShutMS: netShutMS(cmd.Job)}, nil, false)
	}()
	select {
	case err := <-said:
		if err != nil {
			return fmt.Errorf("the manager was not reached through it: %v", err)
		}
	case <-time.After(netThroughMax):
		return fmt.Errorf("the manager was not reached through it within %s", netThroughMax)
	}
	if target == cmd.Relay {
		return nil // the manager's own
	}
	conn, _, err := dataDial(target, netThroughMax)
	if err != nil {
		return fmt.Errorf("the new VM was not reached through it: %v", err)
	}
	conn.Close()
	return nil
}

// managerAddrs: the addresses at which this machine reaches the manager. Its
// look at this machine mostly comes from one of them; the others are in the
// order (Command.LetIn).
func managerAddrs(c *mgrClient) (out []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	add := func(a string) {
		if a != "" && !hasName(out, a) {
			out = append(out, a)
		}
	}
	// All that it is known at: this program may have to go on at another one.
	c.mu.Lock()
	at := append([]string{c.base}, c.places.but(c.base)...)
	c.mu.Unlock()
	for _, a := range at {
		u, err := url.Parse(a)
		if err != nil {
			continue
		}
		ips, _ := net.DefaultResolver.LookupIPAddr(ctx, u.Hostname())
		for _, ip := range ips {
			add(ip.IP.String())
		}
		// A domain controller's own DNS service may be stopped by now.
		add(c.names.last(u.Hostname()))
	}
	return out
}

// openNet opens the network again and says why; false: it was not shut. only:
// that one and no other (nil: whichever it is).
func openNet(only *shutNet, why, lvl string) bool {
	netKept.Lock()
	n := netKept.n
	if n == nil || only != nil && n != only {
		netKept.Unlock()
		return false
	}
	netKept.n = nil
	netKept.Unlock()
	n.door.Open()
	defer close(n.gone) // when it is said: who waits for it may end this program
	n.mu.Lock()
	go n.unhook() // not from inside a signal handler's own lock
	n.mu.Unlock()
	took := time.Since(n.since).Round(time.Second)
	msg := fmt.Sprintf("this machine is back on its network, which was shut for %s for everything but hcimig: %s", took, why)
	logf("%s", msg)
	tl().With(n.job, n.pass).Event(lvl, "source.net-open", msg, trace.F{"shut_s": int(took.Seconds()), "why": why})
	return true
}

// overdue says why the network must open now ("": it stays shut).
func (n *shutNet) overdue(now, contact time.Time) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	const lost = ". If the cutover goes on, what reaches this machine from now on is not on the new VM"
	if contact.Before(n.since) {
		contact = n.since
	}
	switch {
	case !n.off.IsZero():
		if now.Sub(n.off) > netOffMax {
			return fmt.Sprintf("it was told to shut down %s ago and still runs", netOffMax)
		}
	case now.Sub(contact) > pauseNoContact:
		return fmt.Sprintf("the manager was not reached for %s%s", pauseNoContact, lost)
	case !n.copied.IsZero() && now.Sub(n.copied) > pauseHoldMax:
		return fmt.Sprintf("no order to go off came from the manager for %s after the final copy%s", pauseHoldMax, lost)
	}
	return ""
}

func (n *shutNet) staysShut() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.stays
}

func (n *shutNet) watch(every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	ended := n.door.Ended()
	for {
		select {
		case <-n.gone:
			return
		case <-ended:
			if ended = nil; n.staysShut() {
				continue // Windows ends its programs on its way down
			}
			openNet(n, "the process that kept it shut ended", trace.Warn)
			return
		case <-t.C:
		}
		if why := n.overdue(time.Now(), time.Unix(0, atomic.LoadInt64(&mgrContact))); why != "" {
			openNet(n, why, trace.Warn)
			return
		}
		if err := n.door.Beat(); err != nil && !n.staysShut() {
			openNet(n, "the process that keeps it shut does not listen ("+err.Error()+")", trace.Warn)
			return
		}
	}
}

// netAfterFinal: the final copy the network was shut for is over.
func netAfterFinal(err error) {
	if err != nil {
		openNet(nil, "the final copy did not end well", trace.Info)
		return
	}
	if n := netNow(); n != nil {
		n.mu.Lock()
		n.copied = time.Now()
		n.mu.Unlock()
	}
}

// netGoesOff: Windows took the order to shut down. From here on the network
// stays shut while Windows stops its services one after the other: also when
// it tells this program to end, which is how a shutdown looks from here.
//
// Told that after the services, this program goes at once, and the process that
// keeps the network shut goes with it. Until 2026-12-25 both held on, and
// Windows waited for one of them for as long as it gives a program (5 to 20 s),
// while this machine did nothing any more but hold its address.
//
// None of that holds the network by itself: the Task Scheduler, which started
// this program, takes it and that process along when it is told to end, before
// the services, and Windows' file shares last until its kernel ends. On the lab,
// 2026-12-25, clients were served for eight seconds more, and what was confirmed
// to them was on no copy. So the network is first made to stay shut without
// either of them.
func netGoesOff() (stays bool) {
	n := netNow()
	if n == nil {
		return false
	}
	lt := tl().With(n.job, n.pass)
	err := n.door.Stay(netStayMax)
	if err == nil {
		lt.Event(trace.Info, "source.net-stays", "this machine's network stays shut until Windows is down, also while Windows ends its programs and services", nil)
	} else {
		lt.Event(trace.Warn, "source.net-ends", "this machine's network opens when Windows ends hcimig on its way down, some seconds before its services: Windows could not be told to keep it shut until then ("+err.Error()+"). What its services confirm in these seconds is not on the new VM", nil)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.off, n.stays = time.Now(), err == nil
	n.unhook()
	last := netHere.outlast(levelLast + 1)
	n.unhook = onSignal(func() {
		if last {
			readerExit(0)
			return
		}
		<-n.gone
	})
	return n.stays
}

// netClear takes away what keeps a network shut without this program, if an
// earlier one has left it on this machine: a shutdown that did not come. (After
// a restart nothing is there.)
func netClear() {
	if !netHere.can() {
		return
	}
	switch was, err := netHere.clear(); {
	case err != nil:
		tl().Event(trace.Warn, "source.net-open", "it could not be seen whether an earlier hcimig left this machine's network shut: "+err.Error()+". A restart of Windows opens it", nil)
	case was:
		tl().Event(trace.Info, "source.net-open", "an earlier hcimig had shut this machine's network for a shutdown that did not come: it is open again", nil)
	}
}

// netUntilOff returns when the machine did not go off after all; until then
// this program has to stay, because the network opens with its end.
func netUntilOff() {
	if n := netNow(); n != nil {
		n.mu.Lock()
		off := !n.off.IsZero()
		n.mu.Unlock()
		if off {
			logf("this program stays until the machine is off: its network opens when this program ends")
			<-n.gone
		}
	}
}

// netOrder says what an order that ends the cutover for this machine found.
func netOrder(cmd manager.Command) {
	if cmd.NetShut && !netIsShut(cmd.Job) {
		tl().With(cmd.Job, cmd.Pass).Event(trace.Warn, "source.net-open", "this order found this machine on its network, which was to be shut until now (the lines above say since when, and why): what reached it since then is not on the new VM", nil)
	}
}
