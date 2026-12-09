package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/source"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

type agentFlags struct {
	target, job, token            string
	disks, exclude, images        multi
	final, freeze, rehash, noComp bool
	noSnapshot, list              bool
	tryOpen                       bool
	plainDisks                    bool
	limitMbps, blockKB, workers   int
	retries, freezeMax            int
	manager, enroll, name         string
	vsphere, vm, vsThumb          string
	vsEnableCBT, vsNoCBT, listVMs bool
	vsSkipUnused                  bool
	vsCredStdin                   bool
	hyperv, stopOnStdin           bool
	uninstall, foreground         bool
	nodeFile                      string // set by the service: who this agent is (service.go)
	nutanix, nxThumb              string
	nxCredStdin                   bool
	nxPD                          string
	scp, scpFingerprint           string // a VM on Sangfor SCP read from outside (scpsrc.go)
	scpServerName                 string
	scpCredStdin, scpPlain        bool
	via                           string // started by this collector
	fixOpts                       multi
	log                           logOptions
}

// spoolDir is where a managed agent keeps log events until the manager has
// them: one directory per agent identity (manager, name, what it reads),
// under the user cache directory (or the temp directory).
func (a *agentFlags) spoolDir() string {
	if a.log.noSpool {
		return ""
	}
	if a.log.spoolDir != "" {
		return a.log.spoolDir
	}
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	mgr := a.manager
	if i := strings.Index(mgr, "#"); i >= 0 {
		mgr = mgr[:i]
	}
	id := []string{mgr, a.name, strings.Join(a.images, ","), a.vsphere, a.vm, strings.Join(a.disks, ",")}
	if a.hyperv || a.nutanix != "" {
		id = append(id, fmt.Sprint(a.hyperv), a.nutanix) // older spools keep their directory
	}
	if a.scp != "" {
		id = append(id, "scp", a.scp)
	}
	h := sha256.Sum256([]byte(strings.Join(id, "|")))
	return filepath.Join(base, "hcimig", "log-spool-"+hex.EncodeToString(h[:6]))
}

func agentMain(args []string) {
	var a agentFlags
	fs := newFlags("agent")
	fs.StringVar(&a.target, "target", "", "receiver or relay address host:port (direct mode, no manager)")
	fs.StringVar(&a.job, "job", "default", "job name, must match the receiver")
	fs.StringVar(&a.token, "token", envOr("HCIMIG_TOKEN", ""), "job token (or env HCIMIG_TOKEN)")
	fs.Var(&a.disks, "disk", "disk to send, repeatable (default: every fixed disk)")
	fs.Var(&a.exclude, "exclude", "disk to leave out, repeatable")
	fs.Var(&a.images, "image", "send a raw image file instead of local disks, repeatable")
	fs.BoolVar(&a.final, "final", false, "final (cutover) pass: the receiver adapts the guest afterwards")
	fs.BoolVar(&a.freeze, "freeze", false, "Linux: flush and freeze filesystems during the pass (use with --final)")
	fs.IntVar(&a.freezeMax, "freeze-max", 60, "minutes after which frozen filesystems are thawed no matter what")
	fs.BoolVar(&a.noSnapshot, "no-snapshot", false, "Windows: read live disks without a VSS shadow copy")
	fs.BoolVar(&a.rehash, "rehash", false, "make the receiver re-read its disks (verify / repair)")
	fs.BoolVar(&a.noComp, "no-compress", false, "do not compress (faster on a fast LAN)")
	fs.IntVar(&a.limitMbps, "limit-mbps", 0, "network rate limit in megabits per second (0 = unlimited)")
	fs.IntVar(&a.blockKB, "block-kb", 1024, "block size in KiB (power of two, 64..8192)")
	fs.IntVar(&a.workers, "workers", 0, "parallel read/hash workers (default: CPUs, max 8)")
	fs.IntVar(&a.retries, "retries", 20, "reconnect attempts when the connection breaks")
	fs.BoolVar(&a.list, "list", false, "print the inventory of this machine as JSON and exit")
	fs.BoolVar(&a.plainDisks, "plain-disks", false, "without a manager (--try-open, or a copy straight to a receiver): read this machine with its software RAID turned into plain disks, as a migration through the manager does by default; \"plain\" in --list shows the disks that gives. With a manager the migration's own choice decides")
	fs.BoolVar(&a.tryOpen, "try-open", false, "open this machine's disks as a copy would (Windows: make the shadow copies and run the checks before a copy), print what was found, release everything and exit; nothing is sent and no manager is needed")
	fs.Var(&a.fixOpts, "fix", "finalize option key=value, repeatable (see docs/api.md)")
	fs.StringVar(&a.manager, "manager", envOr("HCIMIG_MANAGER", ""), "manager URL, e.g. https://10.0.0.5:8443 (managed mode)")
	fs.StringVar(&a.enroll, "enroll", envOr("HCIMIG_ENROLL", ""), "enrollment secret of the manager (or env HCIMIG_ENROLL)")
	fs.StringVar(&a.name, "name", "", "name shown in the manager (default: hostname, or the VM name)")
	fs.StringVar(&a.vsphere, "vsphere", "", "agentless VMware source: URL of vCenter or ESXi (login from env VSPHERE_USER / VSPHERE_PASS)")
	fs.StringVar(&a.vm, "vm", "", "with --vsphere: name or id of the VM to migrate")
	fs.StringVar(&a.vsThumb, "vsphere-thumbprint", "", "with --vsphere: pin the server certificate (SHA-1 or SHA-256)")
	fs.BoolVar(&a.listVMs, "list-vms", false, "with --vsphere: list the VMs and exit")
	fs.BoolVar(&a.vsCredStdin, "vsphere-cred-stdin", false, "with --vsphere: read the user name and the password as two lines from standard input")
	fs.BoolVar(&a.vsEnableCBT, "enable-cbt", false, "with --vsphere: turn on changed-block tracking on the VM, so that a later copy of the running VM reads only what was written")
	fs.BoolVar(&a.vsSkipUnused, "skip-unused", false, "with --vsphere: do not read areas that changed-block tracking reports as never written (faster first copy; a sample is checked, but trust VMware's list only on a patched host)")
	fs.BoolVar(&a.vsNoCBT, "no-cbt", false, "with --vsphere: read every byte even if changed-block tracking is on")
	fs.BoolVar(&a.hyperv, "hyperv", false, "agentless Hyper-V source: run on the Hyper-V host as Administrator, with --vm (or --list-vms)")
	fs.StringVar(&a.nutanix, "nutanix", "", "agentless Nutanix AHV source: URL of Prism (login from env NUTANIX_USER / NUTANIX_PASS)")
	fs.StringVar(&a.nxThumb, "nutanix-thumbprint", "", "with --nutanix: pin the Prism certificate (SHA-256)")
	fs.BoolVar(&a.nxCredStdin, "nutanix-cred-stdin", false, "with --nutanix: read the user name and the password as two lines from standard input")
	fs.StringVar(&a.nxPD, "nutanix-protection-domain", "off", "with --nutanix: track changes through a protection domain so repeat copies read only what changed: auto (a VM in no protection domain gets one of hcimig's own, holding only it), existing (as auto, and a VM already in a protection domain gets hcimig's local snapshots in that domain), off. A reader run by the manager follows the machine's setting instead (auto unless switched off); run by hand nothing removes hcimig's protection domain afterwards, so the default here is off")
	fs.StringVar(&a.scp, "scp", "", "agentless Sangfor SCP source (SCP and HCI "+scpMinVersion+" or newer): URL of SCP; reads a running VM without stopping it (keys from env SCP_ACCESS_KEY / SCP_SECRET_KEY, or SCP_USER / SCP_PASS)")
	fs.StringVar(&a.scpFingerprint, "scp-fingerprint", "", "with --scp: pin SCP's certificate (SHA-256)")
	fs.StringVar(&a.scpServerName, "scp-server-name", "", "with --scp: the name SCP answers under when the URL gives its address")
	fs.BoolVar(&a.scpCredStdin, "scp-cred-stdin", false, "with --scp: read three lines from standard input: keys or password, then the access key or user name, then the secret key or password")
	fs.BoolVar(&a.scpPlain, "scp-plain", false, "with --scp: read the disks from the cluster nodes without TLS even when the platform offers it")
	fs.BoolVar(&a.stopOnStdin, "stop-on-stdin", false, "set by a supervisor: stop cleanly (removing snapshots/checkpoints) when \"stop\" or end of input arrives on standard input")
	fs.StringVar(&a.via, "via-collector", "", "set by a collector: its name, so the manager shows where this source runs")
	fs.BoolVar(&a.foreground, "foreground", false, "with --manager: run in this terminal until stopped and install nothing (default: enrol, then leave a service that starts at boot)")
	fs.StringVar(&a.nodeFile, "node-file", "", "set by the service: the file with this agent's own id and secret")
	fs.BoolVar(&a.uninstall, "uninstall", false, "remove hcimig from this machine: this program file, its log spool (--log-spool DIR) and its empty folders, then exit")
	proxy := proxyFlag(fs)
	a.log.flags(fs, true)
	fs.Parse(args)
	trace.Secret(a.token, a.enroll, proto.NormJoinCode(a.enroll))
	setProxy(*proxy)
	spool := ""
	if a.manager != "" && !a.list && !a.listVMs && !a.uninstall && !a.tryOpen {
		spool = a.spoolDir()
	}
	startTrace("source", nodeName(a.name), &a.log, spool)
	if a.hyperv && a.via != "" {
		markReaderSpool(spool, a.via) // the host's removal takes this spool with it
	}
	if a.uninstall {
		uninstallStandalone(&a)
		return
	}
	if a.stopOnStdin {
		go stopOnStdin()
	}

	// A managed agent stays up between passes: only there can it record
	// what is written in between (source.Options.TrackWrites). When it is
	// stopped, the kernel's tracing instance goes with it.
	// Not on a machine started from the hcimig image: its own system is
	// off and nobody writes to its disks, so the kernel's write counters
	// already say "nothing changed" (the record the manager's table names
	// for such a source); a trace of writes there would only be a second,
	// unproven record that makes the manager compare everything before
	// the cutover (lab, CentOS 5.4: an unneeded whole compare).
	so := source.Options{Disks: a.disks, Exclude: a.exclude, Images: a.images, Freeze: a.freeze,
		FreezeMaxMinutes: a.freezeMax, NoSnapshot: a.noSnapshot, Logf: logf, TrackWrites: a.manager != "" && os.Getenv("HCIMIG_BOOT_IMAGE") != "1"}
	// With a manager the migration's choice decides, per copy; the
	// inventory it is sent is the machine as it is, with the plan beside.
	so.Plain = a.plainDisks && a.manager == ""
	if so.TrackWrites {
		onSignal(source.StopTracking)
	}
	var src *passSource
	n := 0
	for _, on := range []bool{a.vsphere != "", a.hyperv, a.nutanix != "", a.scp != "", len(a.images) > 0} {
		if on {
			n++
		}
	}
	if n > 1 {
		fatal("choose one of --vsphere, --hyperv, --nutanix, --scp and --image")
	}
	if a.scp != "" {
		if a.listVMs {
			scpListVMs(&a)
			return
		}
		if a.vm == "" {
			fatal("--scp needs --vm <name or id> (or --list-vms)")
		}
		src = scpSource(&a)
		announceSupport(src.platform)
		if a.name == "" {
			a.name = src.name
		}
	} else if a.hyperv || a.nutanix != "" {
		if a.listVMs {
			if a.hyperv {
				hypervListVMs()
			} else {
				nutanixListVMs(&a)
			}
			return
		}
		if a.vm == "" {
			fatal("--hyperv and --nutanix need --vm <name or id> (or --list-vms)")
		}
		if a.hyperv {
			src = hypervSource(&a)
		} else {
			src = nutanixSource(&a)
		}
		announceSupport(src.platform)
		if a.name == "" {
			a.name = src.name
		}
	} else if a.vsphere != "" {
		if a.listVMs {
			listVMs(&a)
			return
		}
		if a.vm == "" {
			fatal("--vsphere needs --vm <name or id> (or --list-vms)")
		}
		src = vsphereSource(&a)
		if a.name == "" {
			a.name = src.name
		}
	} else {
		src = localSource(so)
	}

	if a.tryOpen {
		tryOpen(&a, so)
		return
	}
	if a.list {
		m, err := src.inventory()
		if err != nil {
			fatal("%v", err)
		}
		m.AgentInfo = "hcimig " + Version
		b, _ := json.MarshalIndent(m, "", "  ")
		fmt.Println(string(b))
		return
	}
	if a.manager != "" {
		managedAgent(&a, src)
		source.StopTracking()
		return
	}
	if a.target == "" || a.token == "" {
		fatal("agent needs --target and --token (direct mode) or --manager and --enroll (managed mode)")
	}
	res, err := runPass(tl().With(a.job, 0), src, a.target, a.job, a.token, a.freeze, nil, a.sendOptions(nil), a.retries, nil)
	if err != nil {
		tl().SyncFiles(5 * time.Second)
		fatal("%v", err)
	}
	printResult(res, a.final)
	if a.final && !res.FinalizeOK {
		os.Exit(3)
	}
}

// tryOpen opens this machine's own disks the way a copy does and closes
// them again: the shadow copies are made and released, every check before
// a copy runs and says what it looked at, and nothing is read for sending.
// For a person at the machine who wants to know, before a migration or
// when a copy said something unexpected, what a copy will do here.
func tryOpen(a *agentFlags, so source.Options) {
	if a.vsphere != "" || a.hyperv || a.nutanix != "" || a.scp != "" || len(a.images) > 0 {
		fatal("--try-open is for this machine's own disks: not with --vsphere, --hyperv, --nutanix, --scp or --image")
	}
	say := func(f string, v ...interface{}) { fmt.Printf(f+"\n", v...) }
	so.TrackWrites = false
	so.Logf, so.Detail = say, say
	say("hcimig %s: opening this machine as a copy would. Nothing is sent.", Version)
	if so.Plain {
		say("with its software RAID turned into plain disks (--plain-disks), as a migration through the manager does by default")
	} else if m, err := source.Inventory(so); err == nil && m.Plain.HasChanges() {
		say("this machine has software RAID that a migration through the manager turns into plain disks by default (%s); this run reads the disks as they are. Add --plain-disks to see that reading", m.Plain.Summary(len(m.Disks)))
	}
	s, err := source.Open(so)
	if err != nil {
		fatal("%v", err)
	}
	for _, d := range s.Machine.Disks {
		say("disk %s: %s, %s", d.Name, transfer.Human(d.Size), d.Table)
	}
	for _, n := range s.Machine.Notes {
		say("note: %s", n)
	}
	if err := s.Close(); err != nil {
		fatal("releasing what was opened: %v", err)
	}
	say("everything opened for this was released")
}

func (a *agentFlags) sendOptions(progress func(transfer.Progress)) transfer.SendOptions {
	o := transfer.SendOptions{BlockSize: a.blockKB << 10, Workers: a.workers, Compress: !a.noComp,
		LimitBytesPerSec: int64(a.limitMbps) * 1000 * 1000 / 8, Rehash: a.rehash, Final: a.final, Logf: logf, Trace: tl(),
		FinalizeOptions: map[string]string{}}
	for _, kv := range a.fixOpts {
		for i := 0; i < len(kv); i++ {
			if kv[i] == '=' {
				o.FinalizeOptions[kv[:i]] = kv[i+1:]
				break
			}
		}
	}
	o.Progress = progress
	return o
}

// progressLog writes the progress of a pass to the job's trail: a debug
// line every 5 s (kept only while there is room, never in the console's
// default view) and an info line at most once a minute, plus the closing
// line. Percent and speed are of what this pass compares: a pass that
// reads only the areas written since the last one goes from 0 to 100 % over
// those, and its speed is the bytes compared per second since the last line.
type progressLog struct {
	lt                *trace.Logger
	first, last, info time.Time
	lastDone          int64
}

func (pl *progressLog) line(p transfer.Progress) {
	now := time.Now()
	syncing := p.Phase == "syncing"
	if syncing && now.Sub(pl.last) < 5*time.Second {
		return
	}
	if pl.first.IsZero() || p.TotalDone < pl.lastDone {
		// A new pass, or the comparison started again (the source's record
		// of what changed proved wrong): the speed starts again too.
		pl.first, pl.last, pl.lastDone = now, now, 0
	}
	pct := 0.0
	if p.TotalSize > 0 {
		pct = float64(p.TotalDone) * 100 / float64(p.TotalSize)
	}
	var rate float64
	if syncing {
		if dt := now.Sub(pl.last).Seconds(); dt > 0.5 {
			rate = float64(p.TotalDone-pl.lastDone) / dt
		}
	} else if dt := now.Sub(pl.first).Seconds(); dt > 0.5 {
		rate = float64(p.TotalDone) / dt // the average of the pass
	}
	pl.last, pl.lastDone = now, p.TotalDone
	what := "now"
	if !syncing {
		what = "on average"
	}
	msg := fmt.Sprintf("%s: %5.1f%%  disk %d/%d  compared %s of %s  sent %s (%s on the wire)  %s/s %s",
		p.Phase, pct, p.Disk+1, p.Disks, transfer.Human(p.TotalDone), transfer.Human(p.TotalSize),
		transfer.Human(p.SentBytes), transfer.Human(p.WireBytes), transfer.Human(int64(rate)), what)
	f := trace.F{"compared": p.TotalDone, "to_compare": p.TotalSize, "sent_bytes": p.SentBytes, "wire_bytes": p.WireBytes,
		"bytes_per_s": int64(rate), "disk": p.Disk, "read_errors": p.ReadErrors}
	if syncing && now.Sub(pl.info) < time.Minute {
		pl.lt.Log(trace.Event{Level: trace.Debug, Ph: trace.PhProgress, Msg: msg, F: f})
		return
	}
	pl.info = now
	pl.lt.Event(trace.Info, "", msg, f)
}

// runPass opens the source once (one snapshot / one freeze) and sends it,
// reconnecting when the network breaks. Blocks already delivered are not
// sent again because the receiver remembers them. Steps go to lt; cs is the
// open connect step (nil: one is started here).
func runPass(lt *trace.Logger, src *passSource, target, job, token string, quiesce bool, disks []string, o transfer.SendOptions, retries int, cs *trace.Span) (*transfer.SendResult, error) {
	return runPassCtl(lt, src, target, job, token, quiesce, disks, o, retries, cs, nil)
}

// runPassCtl is runPass that the manager can stop through ctl (abort.go):
// the source is then released exactly as at a normal end.
func runPassCtl(lt *trace.Logger, src *passSource, target, job, token string, quiesce bool, disks []string, o transfer.SendOptions, retries int, cs *trace.Span, ctl *passCtl) (*transfer.SendResult, error) {
	o.Trace = lt
	if lt != nil {
		// The engine's lines belong to this job and pass (not to the
		// process): they carry its id and pass number in the trail.
		o.Logf = lt.Logf
		pl, progress := &progressLog{lt: lt}, o.Progress
		o.Progress = func(p transfer.Progress) {
			if progress != nil {
				progress(p)
			}
			pl.line(p)
		}
	}
	src.final = o.Final
	m, sd, closeFn, err := src.open(lt, quiesce, disks)
	if err != nil {
		if cs != nil {
			cs.Skip("the source could not be opened")
		}
		return nil, err
	}
	var once sync.Once
	var closeErr error
	closeOnce := func() {
		once.Do(func() {
			if closeErr = closeFn(); closeErr != nil {
				logf("CLEANUP PROBLEM: %v", closeErr)
			}
		})
	}
	defer closeOnce()
	defer onSignal(closeOnce)()
	if cs == nil {
		cs = lt.Step("connect", trace.F{"target": target, "mode": "direct"})
	}
	if !ctl.setRelease(closeOnce) {
		// Stopped while the snapshot / freeze was being made.
		if !cs.Ended() {
			cs.Skip("the pass was stopped by the operator before it connected")
		}
		closeOnce()
		return nil, errStopped
	}
	if o.Final {
		if _, set := o.FinalizeOptions[storesOption]; !set && src.storesLeft != "" {
			o.FinalizeOptions[storesOption] = src.storesLeft
		}
		o.Held = src.held
		// The source is held only until the new VM has every disk stored:
		// the adaptation that follows reads nothing of it, and a frozen file
		// system or a quiesced snapshot held through it kept a production
		// system waiting for minutes. Released beside the adaptation, not
		// before it: removing a snapshot takes time the cutover does not have.
		o.Stored = func() {
			logf("every disk is stored on the new VM: the source is released now, while the new VM adapts the system")
			go closeOnce()
		}
	}
	// Counted as a running copy until it has let go of the connection: a
	// stop of this program waits for that before the source is released.
	passEnd := passBegin()
	res, err := sendWithRetryCtl(lt, target, job, token, m, sd, o, retries, cs, ctl)
	passEnd()
	if err == nil {
		// Some sources can only tell after reading whether what they read
		// was consistent (a Hyper-V VM that was off and got started).
		closeOnce()
		if passInvalid(closeErr) {
			return nil, closeErr
		}
	}
	return res, err
}

func sendWithRetry(lt *trace.Logger, target, job, token string, m *inventory.Machine, disks []transfer.SourceDisk, o transfer.SendOptions, retries int, cs *trace.Span) (*transfer.SendResult, error) {
	return sendWithRetryCtl(lt, target, job, token, m, disks, o, retries, cs, nil)
}

func sendWithRetryCtl(lt *trace.Logger, target, job, token string, m *inventory.Machine, disks []transfer.SourceDisk, o transfer.SendOptions, retries int, cs *trace.Span, ctl *passCtl) (*transfer.SendResult, error) {
	m.AgentInfo = "hcimig " + Version
	var lastErr error
	if o.Final && o.FinalID == "" {
		// A pass not ordered by a manager: its own final pass id.
		o.FinalID = proto.NewToken()[:12]
	}
	reached := o.ResumeFinal // a resumed pass (the manager's retry) reached it before
	o.Stopped = ctl.stopped  // a step a person's stop ended is recorded as stopped, not as failed
	stopped := func() (*transfer.SendResult, error) {
		if !cs.Ended() {
			cs.Skip("the pass was stopped by the operator")
		}
		lt.Event(trace.Info, "connect", "pass stopped by the operator: the data connection is closed and nothing is retried", trace.F{"target": target})
		return nil, errStopped
	}
	// What this pass has read, kept over its attempts: an attempt after a
	// lost connection does not read again what an earlier one delivered.
	o.Seen = transfer.NewSeen()
	allocCaught, noWait := false, false
	// What an attempt that lost its connection had already sent, and when
	// the pass began: a final pass whose answer was lost is answered again
	// by the new VM without the figures ("already finished"), and the pass
	// must not be reported as one that compared nothing (lab, 2026-12-03:
	// "pass done in 194s: 0 B compared").
	var sentBefore []transfer.DiskStats
	// What the attempts that lost their connection sent, per disk: the
	// pass's figures are those of all its attempts, not of the last one.
	earlier := map[int]transfer.DiskStats{}
	var delivered int64 // blocks of this pass the new VM is known to hold from attempts that broke
	progress := o.Progress
	passStart := time.Now()
	badOff, badTimes := int64(-1), 0 // the place the source last failed to deliver, and how often in a row
	// Set when the source was released (SendOptions.Stored): an attempt
	// after that only fetches the answer, it cannot read the source.
	var stored *int32
	if o.Stored != nil {
		stored = new(int32)
		release := o.Stored
		o.Stored = func() {
			if atomic.CompareAndSwapInt32(stored, 0, 1) {
				release()
			}
		}
	}
	interrupted := func() (*transfer.SendResult, error) {
		if !cs.Ended() {
			cs.End(errInterrupted)
		}
		lt.Event(trace.Warn, "connect", "this program was told to stop while the copy ran: the data connection is closed before the source is released, and nothing is retried", trace.F{"target": target})
		return nil, errInterrupted
	}
	for attempt := 0; attempt <= retries; attempt++ {
		if ctl.stopped() {
			return stopped()
		}
		if interrupting() {
			return interrupted()
		}
		if noWait {
			noWait = false
		} else if attempt > 0 {
			wait := time.Duration(attempt) * retryStep
			if wait > time.Minute {
				wait = time.Minute
			}
			logf("retrying in %s (attempt %d of %d): %v", wait, attempt, retries, lastErr)
			var readErr *transfer.SourceReadError
			if errors.As(lastErr, &readErr) {
				// Not the link to the new VM: the record must not say so.
				lt.Event(trace.Warn, "source.read", fmt.Sprintf("the source could not be read at offset %d; trying again in %s (attempt %d of %d; the same place %d times in a row ends the pass)", readErr.Offset, wait, attempt, retries, sameReadFailures),
					trace.F{"offset": readErr.Offset, "attempt": attempt, "error": lastErr.Error()})
			} else {
				lt.Event(trace.Warn, "connect", fmt.Sprintf("connection to %s lost or refused; retrying in %s (attempt %d of %d)", target, wait, attempt, retries),
					trace.F{"target": target, "attempt": attempt, "error": lastErr.Error()})
			}
			if !ctl.sleep(wait) {
				return stopped()
			}
		}
		start := time.Now()
		if reached && o.Final {
			// An earlier attempt of THIS final pass reached the receiver: the
			// guest may already have been adapted before the link broke. The
			// receiver answers with that result only for this pass's FinalID.
			o.ResumeFinal = true
		}
		c, fp, err := dataDial(target, 20*time.Second)
		if err != nil {
			lastErr = err
			continue
		}
		if !ctl.setConn(c) {
			c.Close()
			return stopped()
		}
		if !passConn(c) {
			c.Close()
			ctl.setConn(nil)
			return interrupted()
		}
		defer passConnDone(c)
		pc := proto.NewConn(c)
		if err := proto.ClientHandshake(pc, proto.RoleSender, job, token, fp); err != nil {
			c.Close()
			cs.Set("attempts", attempt+1)
			return nil, cs.End(fmt.Errorf("handshake with %s: %v", target, err)) // wrong token or job: retrying will not help
		}
		reached = true
		if !cs.Ended() {
			cs.Set("attempts", attempt+1)
			cs.Set("connected_to", target)
			cs.Set("handshake_ms", time.Since(start).Milliseconds())
			cs.EndMsg(nil, fmt.Sprintf("connected to %s (%s)", target, cs.Fields()["mode"]))
		} else if attempt > 0 {
			lt.Event(trace.Info, "connect", fmt.Sprintf("reconnected to %s after %d attempt(s); blocks already delivered are not sent again", target, attempt), trace.F{"target": target, "attempt": attempt})
		}
		if md, _ := cs.Fields()["mode"].(string); md != "" {
			o.Mode = md
		}
		// What the last pass of this job left, so that only what changed
		// since is read (transfer.PassMemo). This process remembers it; after
		// a restart the manager's copy (already in o.Last) is used. A memo
		// that no longer fits is harmless: the destination's seal decides.
		if v, ok := passMemos.Load(job); ok && job != "" && !o.NoRecord {
			o.Last = v.(*transfer.PassMemo)
		}
		if atomic.LoadInt32(&memoDistrust) == 1 {
			o.Last = nil
		}
		if stored != nil && atomic.LoadInt32(stored) == 1 {
			o.SourceReleased = true
		}
		o.Progress = progressWithEarlier(progress, earlier)
		res, err := transfer.Send(pc, m, disks, o)
		if err != nil {
			if res != nil && len(res.Disks) > 0 {
				sentBefore = transfer.WithEarlier(res.Disks, earlier)
			}
			transfer.AddEarlier(earlier, res)
		}
		if job != "" {
			if err == nil && res != nil && res.Memo != nil {
				passMemos.Store(job, res.Memo)
			} else {
				passMemos.Delete(job)
			}
		}
		if transfer.IsSourceGone(err) && !ctl.stopped() {
			// The opened source is gone (its snapshot or checkpoint was
			// removed, the device lost): another attempt on it reads
			// nothing. The copy ends here; the next one opens the source
			// anew. Named as a failed read of the source, not as a lost
			// connection.
			c.Close()
			ctl.setConn(nil)
			lt.Step("source.read", trace.F{"gone": true}).End(err)
			if !cs.Ended() {
				cs.End(err)
			}
			return res, err
		}
		if transfer.IsReleased(err) {
			// Not a lost connection either: this pass cannot read again.
			c.Close()
			ctl.setConn(nil)
			if !cs.Ended() {
				cs.End(err)
			}
			return res, err
		}
		var sre *transfer.SourceReadError
		if errors.As(err, &sre) {
			// The source platform could not deliver a block. Once may be
			// its link; the same place three times in a row is the disk on
			// the source's side, and twenty more attempts change nothing
			// (seen on the lab, 2026-12-05: 21 attempts over 27 minutes at
			// one offset, reported as a lost connection).
			if sre.Offset == badOff {
				badTimes++
			} else {
				badOff, badTimes = sre.Offset, 1
			}
			if badTimes >= sameReadFailures {
				c.Close()
				ctl.setConn(nil)
				err = fmt.Errorf("the source could not be read at offset %d, %d times in a row at the same place (%v). This is the source's side, not the link to the new VM: check this disk on the source platform (its datastore, its snapshot chain), then copy again; what was delivered is kept", sre.Offset, badTimes, sre.Err)
				// As a failed step of its own: the job's card then names
				// "Read the source disk" as what failed, not the sending
				// step the read error surfaced in (the lab, 2026-12-05).
				lt.Step("source.read", trace.F{"offset": sre.Offset, "times": badTimes}).End(err)
				if !cs.Ended() {
					cs.End(err)
				}
				return res, err
			}
		} else if err != nil {
			badOff, badTimes = -1, 0
		}
		var fe *source.FreezeExpiredError
		if errors.As(err, &fe) {
			// Not a lost connection: the freeze is gone, and another
			// attempt would read a system that writes again.
			c.Close()
			ctl.setConn(nil)
			if !cs.Ended() {
				cs.End(err)
			}
			return res, err
		}
		if transfer.IsDiskPlanRefused(err) {
			// Not a lost connection: the new VM's disks do not fit this
			// source's, and no further attempt changes that.
			c.Close()
			ctl.setConn(nil)
			err = fmt.Errorf("%v. The disks of this source no longer fit the new VM made for it (a disk was added, such as a mounted virtual disk file or a newly attached disk, or one grew): detach it, or delete the job and add the machine again so that the new VM gets the same disks", err)
			if !cs.Ended() {
				cs.End(err)
			}
			return res, err
		}
		if transfer.IsUnreadable(err) {
			// Not a lost connection: reading again changes nothing.
			c.Close()
			ctl.setConn(nil)
			if !cs.Ended() {
				cs.End(err)
			}
			return res, err
		}
		if transfer.IsAllocWrong(err) {
			// From now on this reader reads everything (sources.go).
			atomic.StoreInt32(&allocDistrust, 1)
			if !o.AuditAlloc {
				// Not a lost connection, and waiting changes nothing: the
				// same pass goes on at once and reads every block, also
				// those it took as zeros on the platform's word before.
				o.AuditAlloc, allocCaught = true, true
				logf("%v. Going on at once: this pass now reads the whole disk", err)
				lt.Event(trace.Warn, "source.unused-list", "the source platform's list of unused disk areas was caught being wrong; the copy goes on at once and reads the whole disk, and the list is not used again for this machine",
					trace.F{"error": err.Error()})
				c.Close()
				ctl.setConn(nil)
				lastErr = err
				noWait = true
				attempt--
				continue
			}
		}
		if res != nil && res.ReportWrong {
			// The source's word on what changed was caught being wrong:
			// this process compares everything from now on.
			atomic.StoreInt32(&allocDistrust, 1)
			atomic.StoreInt32(&memoDistrust, 1)
			passMemos.Delete(job)
		}
		c.Close()
		ctl.setConn(nil)
		if err == nil {
			if allocCaught && res != nil {
				res.AllocWrong = true
			}
			if res != nil && len(res.Disks) == 0 && len(sentBefore) > 0 {
				res.Disks = sentBefore
				res.Duration = time.Since(passStart).Seconds()
			} else if res != nil && len(earlier) > 0 {
				res.Disks = transfer.WithEarlier(res.Disks, earlier)
				res.Duration = time.Since(passStart).Seconds()
			}
			return res, nil
		}
		if ctl.stopped() {
			return stopped()
		}
		lastErr = err
		if n := transfer.Delivered(res); n > delivered {
			// This attempt found more of the disk on the new VM than any
			// before it: the attempts since then brought something across,
			// so the link works between its drops. The attempts are
			// counted, and the pauses grow, only over attempts in a row
			// that brought nothing new: a long copy over a line that drops
			// for a moment every hour is not ended by its twentieth drop
			// (seen on the lab, 2026-12-07: the second recovered outage of
			// one copy began at "attempt 5 of 20" with a 25 s pause). It
			// cannot go on for ever: a block is counted once, and only when
			// the new VM holds it.
			delivered = n
			attempt = 0
		}
	}
	err := fmt.Errorf("giving up after %d attempts in a row that brought nothing new: %v", retries+1, lastErr)
	if !cs.Ended() {
		cs.Set("attempts", retries+1)
		cs.End(err)
	}
	return nil, err
}

// progressWithEarlier: the live figures of an attempt after a reconnect go
// on from what the attempts before it sent on that disk, instead of
// starting at zero again (lab, 2026-12-07). earlier is copied: the caller
// changes it between attempts.
func progressWithEarlier(report func(transfer.Progress), earlier map[int]transfer.DiskStats) func(transfer.Progress) {
	if report == nil || len(earlier) == 0 {
		return report
	}
	was := make(map[int]transfer.DiskStats, len(earlier))
	for k, v := range earlier {
		was[k] = v
	}
	return func(p transfer.Progress) {
		if e, ok := was[p.Disk]; ok {
			p.SentBytes += e.SentBytes
			p.WireBytes += e.WireBytes
		}
		report(p)
	}
}

// sameReadFailures: after this many attempts in a row that ended at the
// same place of the source, the pass stops with the source's error.
const sameReadFailures = 3

// retryStep: the pause before attempt N of a pass is N times this (a
// minute at most). N counts the attempts in a row that read nothing new.
var retryStep = 5 * time.Second

// passMemos: job id -> *transfer.PassMemo of its last pass that ended well.
var passMemos sync.Map

func printResult(res *transfer.SendResult, final bool) {
	var sent, wire, size int64
	var bad int64
	for _, d := range res.Disks {
		sent += d.SentBytes
		wire += d.WireBytes
		size += d.Size
		bad += d.ReadErrors
	}
	logf("pass complete in %.0fs: %s compared, %s changed and sent (%s on the wire)", res.Duration,
		transfer.Human(size), transfer.Human(sent), transfer.Human(wire))
	if bad > 0 {
		logf("WARNING: %d unreadable 4 KiB ranges on the source were replaced with zeros", bad)
	}
	if final {
		if res.FinalizeOK {
			logf("guest adapted for the new hardware. Finalize log:\n%s", res.FinalizeLog)
		} else {
			logf("FINALIZE FAILED. The data is complete, but the guest was not adapted. Log:\n%s", res.FinalizeLog)
		}
	}
	tl().SyncFiles(5 * time.Second)
}

// memoDistrust is set when a source's claim about what changed since the
// last pass was caught being wrong: no later pass of this process skips
// reading on such a claim.
var memoDistrust int32

// allocDistrust is set when the source platform's list of unused disk areas
// was caught being wrong: every later pass of this reader ignores the list.
var allocDistrust int32

// readerOwner: the manager this reader copies for (its id goes in the
// snapshot names; only its leftovers are removed), set from each copy
// order. Empty before the first order and with an older manager.
var readerOwner struct {
	sync.Mutex
	id, name string
	adopt    []string
}

func setReaderOwner(id, name string, adopt []string) {
	readerOwner.Lock()
	readerOwner.id, readerOwner.name, readerOwner.adopt = id, name, adopt
	readerOwner.Unlock()
}

func getReaderOwner() (id, name string, adopt []string) {
	readerOwner.Lock()
	defer readerOwner.Unlock()
	return readerOwner.id, readerOwner.name, readerOwner.adopt
}
