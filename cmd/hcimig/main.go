// hcimig migrates machines to Sangfor HCI without installing drivers.
//
// One binary, several roles:
//
//	hcimig agent      on the source: read the disks and send what changed
//	hcimig receiver   on the destination VM (boot image): write the disks
//	hcimig manager    orchestrator: creates the VM on HCI, schedules syncs,
//	                  one-click cutover, relay when source cannot reach the VM
package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"hcimig/internal/source"
	"hcimig/internal/trace"
)

// Version is set at build time.
var Version = "dev"

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(s string) error { *m = append(*m, splitList(s)...); return nil }

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// logf is the old free-text logger, now an adapter: the line becomes an
// event of the process's trace logger (level guessed from the wording) and
// is still printed as "HH:MM:SS message" on stderr.
func logf(format string, args ...interface{}) { trace.Default().Logf(format, args...) }

// tl is the process's trace logger.
func tl() *trace.Logger { return trace.Default() }

func fatal(format string, args ...interface{}) {
	fmt.Fprintf(os.Stderr, "hcimig: "+format+"\n", args...)
	os.Exit(1)
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

var exitHooks struct {
	sync.Mutex
	fs    []*func()
	once  sync.Once
	flush func() // ships the log before the process ends (managed nodes)
	ch    chan os.Signal
}

// livePasses: the copies this process runs and their data connections. When
// the process is told to stop (Ctrl-C, a service stop, its supervisor), the
// connections are closed first and the copies given a moment to end, and
// only then do the cleanups remove what the copies read from. In the other
// order a copy went on reading a checkpoint that was being removed, and
// what it could no longer read reached the new VM as zeros (the lab,
// 2026-12-07; the sender now also refuses that by itself, SourceGoneError).
var livePasses struct {
	sync.Mutex
	stopping bool
	conns    map[net.Conn]struct{}
	running  int
	idle     chan struct{} // closed when the last copy ended after stopping
}

// interruptGrace: how long the cleanups wait for cut-off copies to end.
var interruptGrace = 10 * time.Second

// errInterrupted is the error of a copy cut off because the process stops.
var errInterrupted = errors.New("this program was told to stop while the copy ran: the copy is cut off here and nothing is retried")

// passBegin counts a copy in; the returned function counts it out.
func passBegin() (end func()) {
	livePasses.Lock()
	livePasses.running++
	livePasses.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			livePasses.Lock()
			livePasses.running--
			if livePasses.running == 0 && livePasses.stopping && livePasses.idle != nil {
				close(livePasses.idle)
				livePasses.idle = nil
			}
			livePasses.Unlock()
		})
	}
}

// passConn remembers a copy's data connection. False: the process is
// stopping; the caller closes c and ends the copy.
func passConn(c net.Conn) bool {
	livePasses.Lock()
	defer livePasses.Unlock()
	if livePasses.stopping {
		return false
	}
	if livePasses.conns == nil {
		livePasses.conns = map[net.Conn]struct{}{}
	}
	livePasses.conns[c] = struct{}{}
	return true
}

func passConnDone(c net.Conn) {
	livePasses.Lock()
	delete(livePasses.conns, c)
	livePasses.Unlock()
}

// interrupting: the process was told to stop; no copy connects again.
func interrupting() bool {
	livePasses.Lock()
	defer livePasses.Unlock()
	return livePasses.stopping
}

// interruptPasses cuts every running copy off and waits up to wait for
// them to end. It returns how many still ran when the wait was over.
func interruptPasses(wait time.Duration) int {
	livePasses.Lock()
	livePasses.stopping = true
	for c := range livePasses.conns {
		c.Close()
	}
	var idle chan struct{}
	if livePasses.running > 0 {
		if livePasses.idle == nil {
			livePasses.idle = make(chan struct{})
		}
		idle = livePasses.idle
	}
	livePasses.Unlock()
	if idle == nil {
		return 0
	}
	select {
	case <-idle:
		return 0
	case <-time.After(wait):
	}
	livePasses.Lock()
	defer livePasses.Unlock()
	return livePasses.running
}

// requestStop runs the same cleanups as Ctrl-C (snapshots and checkpoints
// removed, log flushed), then exits.
func requestStop() {
	onSignal(nil)
	exitHooks.Lock()
	ch := exitHooks.ch
	exitHooks.Unlock()
	select {
	case ch <- os.Interrupt:
	default:
	}
}

// onSignal runs f once when the process is asked to stop, so snapshots are
// released and filesystems thawed even on Ctrl-C. It returns a function that
// removes f again (when the pass ended normally). After the cleanups the
// log is flushed to the manager (bounded wait), then the process exits.
func onSignal(f func()) (remove func()) {
	exitHooks.Lock()
	fp := &f
	exitHooks.fs = append(exitHooks.fs, fp)
	exitHooks.Unlock()
	exitHooks.once.Do(func() {
		ch := make(chan os.Signal, 1)
		exitHooks.ch = ch
		signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
		go func() {
			sig := <-ch
			logf("interrupted (%v), cleaning up", sig)
			// First the copies: a cleanup below removes the snapshot,
			// shadow copy or checkpoint a running copy reads from.
			if n := interruptPasses(interruptGrace); n > 0 {
				logf("%d running copy(ies) did not end within %s of being cut off; cleaning up anyway (a copy that reads a source that is gone ends by itself and sends nothing of it)", n, interruptGrace)
			}
			exitHooks.Lock()
			fs := append([]*func(){}, exitHooks.fs...)
			fl := exitHooks.flush
			exitHooks.Unlock()
			for i := len(fs) - 1; i >= 0; i-- {
				if fs[i] != nil && *fs[i] != nil {
					(*fs[i])()
				}
			}
			if fl != nil {
				fl()
			}
			tl().SyncFiles(5 * time.Second)
			os.Exit(exitStopped)
		}()
	})
	return func() {
		exitHooks.Lock()
		for i, x := range exitHooks.fs {
			if x == fp {
				exitHooks.fs = append(exitHooks.fs[:i], exitHooks.fs[i+1:]...)
				break
			}
		}
		exitHooks.Unlock()
	}
}

// onStopFlush sets what flushes the log when the process is stopped.
func onStopFlush(f func()) {
	exitHooks.Lock()
	exitHooks.flush = f
	exitHooks.Unlock()
	onSignal(nil)
}

// logOptions are the optional logging settings of agent and receiver.
type logOptions struct {
	jsonFile string // also write every event to this JSONL file
	spoolDir string // agent: where unshipped events wait on disk ("" = automatic)
	spoolMB  int
	noSpool  bool
	textFile string // agent: the readable log ("" = agent.log in the spool directory, "off" = none)
	passing  bool   // an install run: its log goes with it when the service works (dropInstallLog), so nobody is sent there
}

func (o *logOptions) flags(fs *flag.FlagSet, spool bool) {
	fs.StringVar(&o.jsonFile, "log-json", envOr("HCIMIG_LOG_JSON", ""), "also write every log event as JSON lines to this file (optional)")
	if spool {
		fs.StringVar(&o.spoolDir, "log-spool", envOr("HCIMIG_LOG_SPOOL_DIR", ""), "managed agent: directory where log events wait until the manager has them (default: the user cache directory)")
		fs.IntVar(&o.spoolMB, "log-spool-mb", int(envInt("HCIMIG_LOG_SPOOL_MB", trace.DefaultSpoolBytes>>20)), "size cap of the log spool in MB")
		fs.BoolVar(&o.noSpool, "no-log-spool", os.Getenv("HCIMIG_LOG_SPOOL") == "off", "keep unshipped log events in memory only")
		fs.StringVar(&o.textFile, "log-file", envOr("HCIMIG_LOG_FILE", ""), "managed agent: a log a person can read on this machine (default: agent.log in the log spool directory, at most 12 MB; \"off\" for none). \"hcimig logs\" shows it")
	}
}

func envInt(name string, def int64) int64 {
	var v int64
	if _, err := fmt.Sscan(os.Getenv(name), &v); err == nil && v > 0 {
		return v
	}
	return def
}

// startTrace makes the process's logger. role is source or receiver;
// spool is the directory of a disk spool, "" for none.
func startTrace(role, node string, o *logOptions, spool string) {
	opt := trace.Options{Node: node, Role: role, File: o.jsonFile}
	switch {
	case o.textFile == "off":
	case o.textFile != "":
		opt.Text = o.textFile
	case spool != "":
		opt.Text = filepath.Join(spool, "agent.log")
	}
	if spool != "" {
		sp, err := trace.OpenSpool(spool, int64(o.spoolMB)<<20)
		if err != nil {
			// An install run needs no log on disk. Where sudo keeps the person's
			// HOME (Ubuntu 18.04 and older) root writes none there, and that is no
			// fault anybody could do something about.
			if !o.passing {
				fmt.Fprintf(os.Stderr, "%s log spool %s cannot be used (%v); unshipped events are kept in memory only\n", time.Now().Format("15:04:05"), spool, err)
			}
			if o.textFile == "" {
				opt.Text = "" // its readable log would lie in that folder too
			}
		} else {
			opt.Spool = sp
		}
	}
	l := trace.New(opt)
	trace.SetDefault(l)
	if !o.passing {
		sayLog()
	}
	if opt.Spool != nil && opt.Spool.PendingCount() > 0 {
		l.Event(trace.Info, "log.spool", fmt.Sprintf("%d log events from an earlier run are waiting in %s and will be sent to the manager", opt.Spool.PendingCount(), spool),
			trace.F{"pending": opt.Spool.PendingCount(), "dir": spool})
	}
}

// sayLog names this run's readable log to the person at this machine.
func sayLog() {
	if f := tl().TextPath(); f != "" {
		tl().Event(trace.Info, "log.file", fmt.Sprintf("this machine keeps a readable log in %s (\"hcimig logs\" shows it, also when the manager cannot be reached)", f),
			trace.F{"file": f})
	}
}

// communityNotice is shown wherever the product names itself (the CLI's
// help here; the console and the documents carry the same sentence).
const communityNotice = "hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support."

func usage() {
	fmt.Fprintf(os.Stderr, `hcimig %s - driverless migration to Sangfor HCI
`+communityNotice+`

Usage:
  hcimig agent    [flags]   run on the source machine (or with --image / --vsphere / --hyperv / --nutanix)
  hcimig receiver [flags]   run on the destination VM (the boot image does this)
  hcimig role --config F    boot image: ask the manager whether this VM is a new VM or a source it started
  hcimig manager  [flags]   run the orchestrator and web console
  hcimig collector [flags]  at a VMware site: read VM disks there for the manager (the boot image does this)
  hcimig hyperv-host [flags]  on a Hyper-V host (as Administrator): let the manager read VMs of this host
                            (installs itself as a service; --foreground: runs in this window only)
  hcimig ctl <command>      operate the manager from a shell, script or AI agent (JSON with --json)
  hcimig iso --base X --out Y key=value ...   prepare a boot image for a role (e.g. mode=manager)
  hcimig logs [flags]       on a source machine: show what the agent logged here, and what the manager has not received yet
  hcimig version

Run "hcimig <command> -h" for the flags of a command.
Secrets (tokens, passwords) are read from environment variables or files,
never from the command line of a long-running process when avoidable.
`, Version)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd, args := os.Args[1], os.Args[2:]
	trace.Secret(os.Getenv("HCIMIG_TOKEN"), os.Getenv("HCIMIG_ENROLL"), os.Getenv("HCIMIG_ADMIN_TOKEN"),
		os.Getenv("VSPHERE_PASS"), os.Getenv("HCIMIG_VSPHERE_PASS"), os.Getenv("NUTANIX_PASS"), os.Getenv("HCIMIG_NUTANIX_PASS"))
	switch cmd {
	case "agent":
		agentMain(args)
	case "receiver":
		receiverMain(args)
	case "role":
		roleMain(args)
	case "collector":
		collectorMain(args)
	case "hyperv-host":
		hypervHostMain(args)
	case "manager":
		managerMain(args)
	case "ctl":
		ctlMain(args)
	case "iso":
		isoMain(args)
	case "thaw-guard":
		source.ThawGuard(args)
	case "hive":
		hiveMain(args)
	case "guest-look":
		guestLookMain(args)
	case "new-disks":
		newDisksMain(args)
	case "guest-why":
		guestWhyMain(args)
	case "look":
		lookMain(args)
	case "bootsector":
		bootsectorMain(args)
	case "ntfs-sds":
		ntfsSDSMain(args)
	case "ntfs-journal":
		ntfsJournalMain(args)
	case "services-back":
		servicesBackMain()
	case "net-shut":
		netShutMain()
	case "logs":
		logsMain(args)
	case "version", "-v", "--version":
		fmt.Println(Version)
	default:
		usage()
	}
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("hcimig "+name, flag.ExitOnError)
	return fs
}
