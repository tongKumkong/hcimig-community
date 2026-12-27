package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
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
	noShadowSet                   bool
	acceptMixed                   bool
	tryOpen                       bool
	plainDisks                    bool
	normalPrio                    bool // this pass runs beside the machine's own programs, not below them (managedPass)
	limitMbps, blockKB, workers   int
	retries, freezeMax            int
	manager, enroll, name         string
	vsphere, vm, vsThumb          string
	vsEnableCBT, vsNoCBT, listVMs bool
	vsSkipUnused                  bool
	spacePct, spaceGiB            int // the free space kept on a source datastore (space.go; 0: the defaults)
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
// them: one directory per agent identity (manager, name, what it reads).
// The service on Linux (root, started by systemd without a home folder)
// keeps it beside its node file, /var/lib/hcimig/log-spool-<hex>, a folder
// of root's own; any other run under the user cache directory (or the temp
// directory). The spool refuses a folder that is not private to the user
// (trace.OpenSpool).
func (a *agentFlags) spoolDir() string {
	if a.log.noSpool {
		return ""
	}
	if a.log.spoolDir != "" {
		return a.log.spoolDir
	}
	if a.unixService() {
		return filepath.Join(filepath.Dir(a.nodeFile), a.spoolName())
	}
	return filepath.Join(userCacheBase(), "hcimig", a.spoolName())
}

// unixService: this is the agent's service on Linux (or another Unix): it
// was given its node file.
func (a *agentFlags) unixService() bool {
	return a.nodeFile != "" && runtime.GOOS != "windows"
}

// oldSpoolDir is where the service of a version before the spool moved
// beside the node file kept it ("" when this run is not that service):
// under the cache folder of its home ($HOME/.cache: a loop started from
// rc.local), or in the temporary folder (/tmp/hcimig: systemd gives the
// service no home).
func (a *agentFlags) oldSpoolDir() string {
	if a.log.noSpool || a.log.spoolDir != "" || !a.unixService() {
		return ""
	}
	return filepath.Join(userCacheBase(), "hcimig", a.spoolName())
}

// spoolName names the spool folder by the agent's identity.
func (a *agentFlags) spoolName() string {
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
	return "log-spool-" + hex.EncodeToString(h[:6])
}

func agentMain(args []string) {
	var a agentFlags
	fs := newFlags("agent")
	fs.StringVar(&a.target, "target", "", "receiver or relay address host:port (direct mode, no manager)")
	fs.StringVar(&a.job, "job", "default", "job name, must match the receiver")
	fs.StringVar(&a.token, "token", envOr("HCIMIG_TOKEN", ""), "job token (or env HCIMIG_TOKEN)")
	fs.Var(&a.disks, "disk", "disk to send, repeatable (default: every fixed disk that is not on USB). The installed service keeps this flag")
	fs.Var(&a.exclude, "exclude", "disk to leave out, repeatable. The installed service keeps this flag")
	fs.Var(&a.images, "image", "send a raw image file instead of local disks, repeatable")
	fs.BoolVar(&a.final, "final", false, "final (cutover) pass: the receiver adapts the guest afterwards")
	fs.BoolVar(&a.freeze, "freeze", false, "Linux: flush and freeze filesystems during the pass (use with --final)")
	fs.IntVar(&a.freezeMax, "freeze-max", freezeMinutes, "minutes after which frozen filesystems are thawed no matter what")
	fs.BoolVar(&a.acceptMixed, "accept-mixed", false, "with --final: go on although the copy does not show the running machine (Windows: its volumes that are read without a shadow copy) as it was at one moment (its writes could not be recorded, or were too many to follow); without it such a copy ends before the guest is adapted")
	fs.BoolVar(&a.noSnapshot, "no-snapshot", false, "Windows: make no VSS shadow copies, read every volume while Windows runs. The end of the final copy reads again what was written meanwhile; where that is not possible, what is read may not fit together on the new VM, and the manager holds the cutover until a person accepts that. The installed service keeps this flag")
	fs.BoolVar(&a.noShadowSet, "no-shadow-set", false, "Windows: a shadow copy per volume, one after the other, instead of one set of all volumes with the applications' writers. The installed service keeps this flag")
	fs.BoolVar(&a.rehash, "rehash", false, "make the receiver re-read its disks (verify / repair)")
	fs.BoolVar(&a.noComp, "no-compress", false, "do not compress (faster on a fast LAN)")
	fs.IntVar(&a.limitMbps, "limit-mbps", 0, "network rate limit in megabits per second (0 = unlimited)")
	fs.IntVar(&a.blockKB, "block-kb", blockKBDefault, "block size in KiB (power of two, 64..8192)")
	fs.IntVar(&a.workers, "workers", 0, "workers that read, hash and compress; no more reads at once than that (0: by the CPUs, 4 to 8, and more where the disk takes more reads at once)")
	fs.IntVar(&a.retries, "retries", retriesDefault, "reconnect attempts when the connection breaks")
	fs.BoolVar(&a.list, "list", false, "print the inventory of this machine as JSON and exit")
	fs.BoolVar(&a.plainDisks, "plain-disks", false, "without a manager (--try-open, or a copy straight to a receiver): read this machine with its software RAID turned into plain disks, as a migration through the manager does by default; \"plain\" in --list shows the disks that gives. With a manager the migration's own choice decides")
	fs.BoolVar(&a.tryOpen, "try-open", false, "open this machine's disks as a copy would (Windows: make the shadow copies and run the checks before a copy), print what was found, release everything and exit; nothing is sent and no manager is needed")
	fs.Var(&a.fixOpts, "fix", "finalize option key=value, repeatable (see docs/api.md)")
	fs.StringVar(&a.manager, "manager", envOr("HCIMIG_MANAGER", ""), "manager URL, e.g. https://10.0.0.5:8443 (managed mode)")
	fs.StringVar(&a.enroll, "enroll", envOr("HCIMIG_ENROLL", ""), "enrollment secret of the manager (or env HCIMIG_ENROLL)")
	fs.StringVar(&a.name, "name", "", "name shown in the manager (default: the host name; for a VM or an image file, its name)")
	fs.StringVar(&a.vsphere, "vsphere", "", "agentless VMware source: URL of vCenter or ESXi (login from env VSPHERE_USER / VSPHERE_PASS)")
	fs.StringVar(&a.vm, "vm", "", "with --vsphere: name or id of the VM to migrate")
	fs.StringVar(&a.vsThumb, "vsphere-thumbprint", "", "with --vsphere: pin the server certificate (SHA-1 or SHA-256)")
	fs.BoolVar(&a.listVMs, "list-vms", false, "with --vsphere: list the VMs and exit")
	fs.BoolVar(&a.vsCredStdin, "vsphere-cred-stdin", false, "with --vsphere: read the user name and the password as two lines from standard input")
	fs.BoolVar(&a.vsEnableCBT, "enable-cbt", false, "with --vsphere: turn on changed-block tracking on the VM, so that a later copy of the running VM reads only what was written")
	fs.BoolVar(&a.vsSkipUnused, "skip-unused", false, "with --vsphere: do not read areas that changed-block tracking reports as never written (faster first copy; a sample is checked, but trust VMware's list only on a patched host)")
	fs.BoolVar(&a.vsNoCBT, "no-cbt", false, "with --vsphere: read every byte even if changed-block tracking is on")
	fs.IntVar(&a.spacePct, "source-free-pct", 0, "with --vsphere or --hyperv: per cent of a source datastore (or volume) kept free while a snapshot or checkpoint of a running VM is held (0 = 5; the floor a manager sends with an order to copy wins)")
	fs.IntVar(&a.spaceGiB, "source-free-gib", 0, "with --vsphere or --hyperv: and at least this many GiB (0 = 10; the floor a manager sends with an order to copy wins)")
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
	left := source.ThawLeft() // before the first line is written: that would wait too
	trace.Secret(a.token, a.enroll, proto.NormJoinCode(a.enroll))
	setProxy(*proxy)
	spool := ""
	if a.manager != "" && !a.list && !a.listVMs && !a.uninstall && !a.tryOpen {
		spool = a.spoolDir()
	}
	moved := moveOldSpool(a.oldSpoolDir(), spool)
	a.log.passing = a.wantService()
	startTrace("source", nodeName(a.name), &a.log, spool)
	moved()
	if len(left) > 0 {
		tl().Event(trace.Warn, "source.thaw", "the writes on "+strings.Join(left, ", ")+" were still paused, and go on now: the hcimig agent before this one was ended during a final copy, together with the process that lets them go on", trace.F{"mounts": left})
	}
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
		FreezeMaxMinutes: a.freezeMax, NoSnapshot: a.noSnapshot, NoShadowSet: a.noShadowSet, Build: Version, Logf: logf, TrackWrites: (a.manager != "" || a.final) && os.Getenv("HCIMIG_BOOT_IMAGE") != "1"}
	if a.manager == "" {
		// One final copy by hand: what is written while it reads is recorded
		// for its end (transfer/settle.go), beside the record a service on
		// this machine may be keeping.
		so.TrackName = "hcimig-final"
	}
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
	} else if a.vsphere != "" {
		if a.listVMs {
			listVMs(&a)
			return
		}
		if a.vm == "" {
			fatal("--vsphere needs --vm <name or id> (or --list-vms)")
		}
		src = vsphereSource(&a)
	} else {
		src = localSource(so)
	}
	if a.name == "" {
		a.name = src.name // the VM's, or the image file's; "": this computer's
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
	// Below the machine's own programs (prio.go); a pass given --final by
	// hand runs at normal priority, as a managed final pass does.
	if a.onProduction() && !a.final {
		prioLowAtStart()
	}
	if os.Getenv("HCIMIG_BOOT_IMAGE") != "1" || a.vsphere != "" || a.nutanix != "" || a.scp != "" {
		endFirst() // when memory runs out: this program, not the machine's own (memory_linux.go)
	}
	if a.manager != "" {
		managedAgent(&a, src)
		source.StopTracking()
		return
	}
	if a.target == "" || a.token == "" {
		fatal("agent needs --target and --token (direct mode) or --manager and --enroll (managed mode)")
	}
	src.lateMoment, src.liveRounds, src.byHand = true, true, true
	res, err := runPass(tl().With(a.job, 0), src, a.target, a.job, a.token, a.freeze, nil, a.sendOptions(nil), a.retries, nil)
	source.StopTracking()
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
	sayUSB(s.Machine.USBDisks, say)
	for _, n := range s.Machine.Notes {
		say("note: %s", n)
	}
	if err := s.Close(); err != nil {
		fatal("releasing what was opened: %v", err)
	}
	say("everything opened for this was released")
}

// onProduction: this program runs on the running machine whose disks it reads
// (its own, or a Hyper-V host's): not on one that the boot image started, and
// not beside a platform that it reads from outside.
func (a *agentFlags) onProduction() bool {
	return os.Getenv("HCIMIG_BOOT_IMAGE") != "1" && (a.hyperv || (a.vsphere == "" && a.nutanix == "" && a.scp == "" && len(a.images) == 0))
}

// shares: how a copy shares the link to the new VM with what else goes over it. A
// machine stands still for a final copy, and applications wait for one that pauses
// their writes.
func (a *agentFlags) shares(paused bool) proto.Manner {
	switch {
	case a.normalPrio:
		return proto.TakeAll
	case a.final || paused:
		return proto.GiveHalf
	}
	return proto.GiveWay
}

func (a *agentFlags) sendOptions(progress func(transfer.Progress)) transfer.SendOptions {
	o := transfer.SendOptions{BlockSize: a.blockKB << 10, Workers: a.workers, Compress: !a.noComp,
		// Not when the applications wait for the copy, their writes paused.
		Yield:            a.onProduction() && !a.final && !a.normalPrio && !a.freeze,
		Line:             a.shares(a.freeze),
		LimitBytesPerSec: manager.WireRate(int64(a.limitMbps) * 1000), Rehash: a.rehash, Final: a.final, RefuseMixed: a.final && !a.acceptMixed, Logf: logf, Trace: tl(),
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
// those, and its speed is the bytes compared per second since the last line that
// had got further. On a slow copy one block can take longer than it is from line
// to line: one without anything new says that, and not 0.
type progressLog struct {
	lt                *trace.Logger
	first, last, info time.Time
	more              time.Time // of the last line that had got further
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
		pl.first, pl.more, pl.lastDone = now, now, 0
	}
	pct := 0.0
	if p.TotalSize > 0 {
		pct = float64(p.TotalDone) * 100 / float64(p.TotalSize)
	}
	since, done, what := pl.more, p.TotalDone-pl.lastDone, "now"
	if !syncing {
		since, done, what = pl.first, p.TotalDone, "on average"
	}
	speed, rate, took := "", 0.0, now.Sub(since)
	switch {
	case took <= time.Second/2: // not known yet
	case done == 0 && syncing:
		speed = "  nothing more compared for " + took.Round(time.Second).String()
	default:
		if syncing && !pl.more.Equal(pl.last) { // it may have stood still for most of that time
			what = "over the last " + took.Round(time.Second).String()
		}
		rate = float64(done) / took.Seconds()
		speed = "  " + transfer.Human(int64(rate)) + "/s " + what
	}
	if pl.last = now; p.TotalDone > pl.lastDone {
		pl.more, pl.lastDone = now, p.TotalDone
	}
	disk := fmt.Sprintf("disk %d/%d", p.Disk+1, p.Disks)
	if p.AtOnce > 1 {
		disk = fmt.Sprintf("%d disks at once, %d/%d done", p.AtOnce, p.Through, p.Disks)
	}
	msg := fmt.Sprintf("%s: %5.1f%%  %s  compared %s of %s  sent %s (%s on the wire)%s",
		p.Phase, pct, disk, transfer.Human(p.TotalDone), transfer.Human(p.TotalSize),
		transfer.Human(p.SentBytes), transfer.Human(p.WireBytes), speed)
	f := trace.F{"compared": p.TotalDone, "to_compare": p.TotalSize, "sent_bytes": p.SentBytes, "wire_bytes": p.WireBytes,
		"disk": p.Disk, "disks_at_once": p.AtOnce, "read_errors": p.ReadErrors}
	if rate > 0 {
		f["bytes_per_s"] = int64(rate)
	}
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
// diskSetFirst checks the disk set a copy is held to (SendOptions.Expect)
// against the VM's description, before a snapshot or checkpoint is asked
// for, on a reader through the platform. A copy that is going to be
// refused is refused here and nothing is done to the source: the lab
// (2026-12-11) saw a Hyper-V copy take its 17 s checkpoint with the guest's
// backup service (writes held, backup marks in Active Directory and SQL
// Server) and then be refused for its disks. The check after the snapshot
// (transfer.CheckDiskSet in the sender) stays and decides: this one refuses
// only where its answer cannot depend on the order the description lists
// the disks in, and says nothing when the description cannot be read.
func diskSetFirst(lt *trace.Logger, src *passSource, disks []string, o transfer.SendOptions) error {
	if !src.checkFirst || len(o.Expect) == 0 || src.plain || src.inventory == nil {
		return nil
	}
	see := src.inventory
	if src.lightLook != nil {
		see = src.lightLook // the disks are the VM's own description
	}
	mc, err := see()
	if err != nil || mc == nil || len(mc.Disks) == 0 {
		return nil
	}
	var now []inventory.Disk
	for _, d := range mc.Disks {
		if len(disks) > 0 && !nameIn(disks, d.Name) {
			continue // not chosen: left out, as the reader leaves it out
		}
		now = append(now, d)
	}
	err = transfer.CheckDiskSet(o.Expect, now, o.ExpectNames)
	if err == nil || (!o.ExpectNames && len(now) == len(o.Expect)) {
		// The same number where only the number is held to: the place of
		// each disk is the sender's to judge, after the snapshot.
		return nil
	}
	var names []string
	for _, d := range now {
		names = append(names, fmt.Sprintf("%s=%s", d.Name, transfer.Human(d.Size)))
	}
	lt.Failed("source.disk-set", "the copy was not started; no snapshot or checkpoint was taken", err, trace.F{"disks": names, "earlier": len(o.Expect), "before_snapshot": true})
	return transfer.Final(err)
}

func nameIn(l []string, s string) bool {
	for _, x := range l {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// sourceOff: the source VM is off right now, says its platform.
func sourceOff(src *passSource) bool {
	if src.isOff == nil {
		return false
	}
	off, err := src.isOff()
	return err == nil && off
}

// closedFree finds what is free on the disks (transfer.SendOptions.Free) of a source
// whose own system does not run: it was started from the boot image, or it is off, by
// its platform's word from before its disks were opened (passSource.wasOff), from now, and from
// when the copy asks. The word from now is fetched beside the copy, because mostly
// none of it is needed. nil: it cannot be known.
func closedFree(src *passSource, m *inventory.Machine, sd []transfer.SourceDisk, blockSize int, logf func(string, ...interface{})) *transfer.FreeLook {
	if m.BootImage {
		return transfer.NewFreeLook(func() [][]transfer.Extent { return source.ClosedFree(sd, blockSize, logf) })
	}
	if !src.wasOff {
		return nil
	}
	opened := make(chan bool, 1)
	go func() { opened <- sourceOff(src) }()
	return transfer.NewFreeLook(func() [][]transfer.Extent {
		if !<-opened || !sourceOff(src) {
			return nil
		}
		return source.ClosedFree(sd, blockSize, logf)
	})
}

// openingLong: an opening of the source that takes longer says in the machine's
// line what it waits for; again every openingAgain, with how long it has.
var openingLong, openingAgain = 30 * time.Second, 30 * time.Second

// tellOpening does that until done is called, which takes back what was said: the
// copy itself reports only when the new VM has answered.
func tellOpening(src *passSource, tell func(transfer.Progress)) (done func()) {
	src.opening.Store("")
	if tell == nil {
		return func() {}
	}
	over, ended, began, said := make(chan struct{}), make(chan struct{}), time.Now(), false
	go func() {
		defer close(ended)
		for wait := openingLong; ; wait = openingAgain {
			t := time.NewTimer(wait)
			select {
			case <-over:
				t.Stop()
				return
			case <-t.C:
			}
			if what := src.opening.Load().(string); what != "" {
				said = true
				tell(transfer.Progress{Phase: "opening", Opening: fmt.Sprintf("waiting for %s (%s so far)", what, time.Since(began).Round(time.Second))})
			}
		}
	}()
	return func() {
		close(over)
		<-ended
		if said {
			tell(transfer.Progress{Phase: "opening"})
		}
	}
}

func runPassCtl(lt *trace.Logger, src *passSource, target, job, token string, quiesce bool, disks []string, o transfer.SendOptions, retries int, cs *trace.Span, ctl *passCtl) (*transfer.SendResult, error) {
	o.Trace = lt
	tell := o.Progress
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
	defer stayAwake.hold(lt, o.Final)()
	src.final, src.audit, src.noRecord = o.Final, o.Audit, o.NoRecord
	_, known := passMemos.Load(job)
	src.short = (known && job != "" || o.Last != nil) && !o.NoRecord && !o.Rehash && !o.Audit
	src.copied.Store(false)
	src.stoppedPart.Store(nil)
	src.looked, src.wasOff = nil, false
	var good <-chan []inventory.Left
	if o.Final && src.freeLater {
		good = src.looks()
	}
	if !src.disksSeen {
		if err := diskSetFirst(lt, src, disks, o); err != nil {
			if cs != nil {
				cs.Skip("the copy was not started: the source's disks are not the ones the earlier copies read (seen before anything was asked of the source)")
			}
			return nil, err
		}
	}
	// A source whose writes the opening pauses is paused only with a
	// working connection to the new VM (connectfirst.go); services are
	// stopped and the network is shut only with one.
	var first *dataLink
	if pauses := src.pauses != nil && src.pauses(quiesce); pauses || src.stopServices != nil || src.shutNet != nil {
		what := beforeNetwork
		switch {
		case pauses:
			what = beforePause
		case src.stopServices != nil:
			what = beforeServices
		}
		if cs == nil {
			cs = lt.Step("connect", trace.F{"target": target, "mode": "direct"})
		}
		l, err := connectBeforePause(lt, target, job, token, retries, cs, ctl, what)
		if err != nil {
			return nil, err
		}
		first = l
		defer first.closeUnused(ctl)
	}
	src.stopped = ctl.stopped
	if src.shutNet != nil {
		if src.netReady(); ctl.stopped() {
			if cs != nil && !cs.Ended() {
				cs.Skip("the pass was stopped by the operator before this machine's network was shut")
			}
			return nil, errStopped
		}
	}
	if src.stopServices != nil && !src.stopLate {
		err := src.stopServices()
		if ctl.stopped() {
			if cs != nil && !cs.Ended() {
				cs.Skip("the pass was stopped by the operator while the services were being stopped; those stopped are started again")
			}
			return nil, errStopped
		}
		if err != nil {
			if cs != nil && !cs.Ended() {
				cs.Skip("a service chosen to be stopped before the final copy could not be stopped")
			}
			return nil, err
		}
	}
	if src.shutNet != nil {
		err := src.shutNet()
		if ctl.stopped() {
			if cs != nil && !cs.Ended() {
				cs.Skip("the pass was stopped by the operator while this machine's network was being shut; it is opened again")
			}
			return nil, errStopped
		}
		if err != nil {
			if cs != nil && !cs.Ended() {
				cs.Skip("this machine's network could not be shut, and its directory service could not be stopped instead")
			}
			return nil, err
		}
	}
	if src.shutNet != nil && retries > servicesRetries {
		retries = servicesRetries // (with services stopped: sendAttempts)
	}
	// In the final copy of a VM read through its platform somebody may be waiting from here on:
	// the connection is made beside the opening, and several disks are asked at the same time.
	waited := o.Final && src.checkFirst
	var link <-chan *dataLink
	if waited && first == nil {
		link = connectBeside(target, job, token, ctl)
		defer func() { go func() { (<-link).closeUnused(ctl) }() }() // when the source could not be opened
	}
	opened := tellOpening(src, tell)
	open := disks
	if !src.describes && len(disks) > 0 {
		open = append(disks[:len(disks):len(disks)], src.empty...)
	}
	m, sd, closeFn, err := src.open(lt, quiesce, open)
	if err == nil && !src.describes {
		if sd, err = source.SetEmptyApart(m, sd, src.empty); err != nil {
			if e := closeFn(); e != nil {
				logf("CLEANUP PROBLEM: %v", e)
			}
		}
	}
	opened()
	if ctl.stopped() && err != nil {
		src.left.Store(leftOnSource(err)) // the stopped copy's report names it
		if cs != nil && !cs.Ended() {
			cs.Skip("the pass was stopped by the operator while the source was being opened")
		}
		return nil, errStopped
	}
	if err != nil {
		if cs != nil && !cs.Ended() {
			cs.Skip("the source could not be opened")
		}
		return nil, err
	}
	src.sawDisks(m)
	for _, d := range m.EmptyDisks {
		lt.Done("source.empty-disk", fmt.Sprintf("disk %s (%s) is not copied: the new VM gets it new and empty, as chosen", d.Name, transfer.Human(d.Size)), trace.F{"disk": d.Name, "size": d.Size, "file_systems": d.New.FS})
	}
	o.Free, o.Off = closedFree(src, m, sd, o.BlockSize, lt.Logf), src.wasOff
	o.AskTogether = waited
	// The source's storage is looked at for as long as the copy holds a
	// snapshot on it (space.go).
	watch := startSpaceWatch(lt, src, o.Final)
	if watch != nil {
		also := o.Watch
		o.Watch = func() error {
			if also != nil {
				if err := also(); err != nil {
					return err
				}
			}
			return watch.err()
		}
		progress := o.Progress
		o.Progress = func(p transfer.Progress) {
			watch.progress(p)
			if progress != nil {
				progress(p)
			}
		}
	}
	var once sync.Once
	var closeErr error
	gone := make(chan struct{}) // closed when the source is free
	// The writes of this machine are paused for this final copy (a Linux
	// freeze): a lost connection then gets a short window (pausewin.go).
	var pz *pauseWatch
	closeOnce := func() {
		once.Do(func() {
			watch.disarm()
			watch.closing()
			releasing(true)
			if closeErr = closeFn(); closeErr != nil {
				logf("CLEANUP PROBLEM: %v", closeErr)
			}
			src.left.Store(src.leftWord(closeErr))
			releasing(false)
			pz.gone()
			close(gone)
		})
	}
	switch {
	case o.Final && src.settle != nil && src.latePause:
		pz = &pauseWatch{release: closeOnce, released: true} // it begins later (settling.go)
	case o.Final && quiesce && src.held != nil && src.held() == nil:
		pz = newPauseWatch(closeOnce)
	}
	parked := false // the pause outlives this copy (hold.go), or the removal of a snapshot (freelater.go)
	defer func() {
		if !parked {
			closeOnce()
		}
	}()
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
		stored := src.stored // this copy's: its release may still go on when the next one begins
		o.Stored = func() {
			logf("every disk is stored on the new VM: the source is released now, while the new VM adapts the system")
			watch.disarm() // from here on nothing ends this pass: the snapshot goes now
			src.copied.Store(true)
			go func() {
				closeOnce()
				if stored != nil {
					stored()
				}
			}()
		}
	}
	// Ordered to keep the pause until this machine is off the network: it
	// is not released beside the adaptation, and not at the end (hold.go).
	hold := ctl.holdsPause() && o.Final && quiesce
	if hold && (src.held == nil || !shutsDownThisMachine(src) || runtime.GOOS != "linux") {
		hold = false
		lt.Event(trace.Warn, "source.freeze", "the pause cannot be kept until this machine is off the network, although that was chosen: nothing is paused here that could be kept (no file system that can be frozen, or not a Linux machine read by its own agent). The source is released when the new VM has every disk stored, as without that choice", nil)
	}
	if hold {
		o.Stored = func() {
			src.copied.Store(true)
			logf("every disk is stored on the new VM: this machine's writes stay paused, as chosen, until it is taken off the network")
		}
	}
	if o.Final && src.settle != nil {
		st := &passSettler{Settler: src.settle, lt: lt, src: src, pz: pz, keep: hold, ctl: ctl, services: src.stopServices != nil}
		if src.stopLeft {
			st.stop = src.stopServices
		}
		o.Settle, o.SettleOf = st, src.settleOf
	}
	// Counted as a running copy until it has let go of the connection: a
	// stop of this program waits for that before the source is released.
	passEnd := passBegin()
	if link != nil {
		first = <-link
		defer first.closeUnused(ctl)
	}
	res, err := sendWithRetryCtl(lt, target, job, token, m, sd, o, retries, cs, ctl, pz, first)
	passEnd()
	if err == nil {
		src.copied.Store(true)
	}
	if low := watch.tripped(); low != nil && err != nil {
		// Whatever the copy ended with after the watch spoke (a closed
		// connection, a read that failed on the way out): this is why.
		err = low
	}
	// Ended part way by a pause or a stop: said to the source before it is
	// released below (a reader may keep a point to go on from).
	src.stoppedPart.Store(partEnd(err, ctl, watch.tripped() != nil, job))
	if err == nil && hold && src.held() == nil && !pz.wasReleased() {
		parked = true
		parkPause(lt, job, o.Pass, closeOnce, src.held)
		return res, nil
	}
	if err == nil && good != nil && src.endsBefore(lt, good, closeOnce, gone) {
		parked = true
		return res, nil
	}
	if err == nil {
		// Some sources can only tell after reading whether what they read
		// was consistent (a Hyper-V VM that was off and got started).
		closeOnce()
		if passInvalid(closeErr, o.Final) {
			return nil, closeErr
		}
		lostRecords(lt, job, res, src.recordKept)
	}
	return res, err
}

func sendWithRetry(lt *trace.Logger, target, job, token string, m *inventory.Machine, disks []transfer.SourceDisk, o transfer.SendOptions, retries int, cs *trace.Span) (*transfer.SendResult, error) {
	return sendWithRetryCtl(lt, target, job, token, m, disks, o, retries, cs, nil, nil, nil)
}

// sendWithRetryCtl sends one pass, reconnecting when the connection breaks.
// pz: the source's writes are paused for this pass (nil: nothing is): a
// lost connection then gets one short window, not the retries
// (pausewin.go). first: a connection made and authenticated before the
// source was opened (connectfirst.go), used by the first attempt; nil: none.
func sendWithRetryCtl(lt *trace.Logger, target, job, token string, m *inventory.Machine, disks []transfer.SourceDisk, o transfer.SendOptions, retries int, cs *trace.Span, ctl *passCtl, pz *pauseWatch, first *dataLink) (*transfer.SendResult, error) {
	// What this pass reads, kept over its attempts: an attempt after a
	// lost connection does not read again what an earlier one delivered.
	// And over passes of the job: a pass that was paused, stopped or broke
	// off leaves what it compared to the next one (transfer.Unfinished),
	// which uses it where the source provably still holds it.
	o.Seen = transfer.NewSeen()
	o.Before = unfinished.take(job)
	res, err := sendAttempts(lt, target, job, token, m, disks, o, retries, cs, ctl, pz, first)
	if err != nil {
		if u := transfer.Unfinish(o.Seen, disks, time.Now()); u != nil {
			unfinished.keep(job, u)
		} else {
			unfinished.putBack(job, o.Before.Untouched())
		}
	}
	return res, err
}

// endedFor: why SendOptions.Watch ended the copy ("": err is not its word).
func endedFor(err error) string {
	var void voidCopy
	switch {
	case asSpaceLow(err) != nil:
		return "the source's storage is short of free space"
	case errors.As(err, &void):
		return void.Error()
	}
	return ""
}

// sendAttempts runs the attempts of one pass (sendWithRetryCtl).
func sendAttempts(lt *trace.Logger, target, job, token string, m *inventory.Machine, disks []transfer.SourceDisk, o transfer.SendOptions, retries int, cs *trace.Span, ctl *passCtl, pz *pauseWatch, first *dataLink) (*transfer.SendResult, error) {
	m.AgentInfo = "hcimig " + Version
	var lastErr error
	mode := ""                                // of the way it changed to (otherWay)
	relayed, backIn := false, wayBackAfter    // it goes through the relay for want of a better way
	defer func() { first.closeUnused(ctl) }() // one that came too late
	if o.Final && o.FinalID == "" {
		// A pass not ordered by a manager: its own final pass id.
		o.FinalID = proto.NewToken()[:12]
	}
	reached := o.ResumeFinal              // the new VM answered this final pass before (a resumed one: the manager's retry)
	o.Stopped = ctl.stopped               // a step a person's stop ended is recorded as stopped, not as failed
	o.Paused = ctl.pausedStop             // ... and one the manager paused, as paused
	o.PersonPaused = ctl.personPausedStop // ... and a person's pause, as paused by the operator
	stopped := func() (*transfer.SendResult, error) {
		if ctl.pausedStop() {
			if !cs.Ended() {
				cs.Skip("the pass was paused by the manager; it goes on later")
			}
			lt.Event(trace.Info, "connect", "pass paused by the manager: the data connection is closed and nothing is retried now; the copy goes on later", trace.F{"target": target})
			return nil, errStopped
		}
		if ctl.personPausedStop() {
			if !cs.Ended() {
				cs.Skip("the pass was paused by the operator; it goes on when it is resumed")
			}
			lt.Event(trace.Info, "connect", "pass paused by the operator: the data connection is closed and nothing is retried now; the copy goes on when it is resumed", trace.F{"target": target})
			return nil, errStopped
		}
		if !cs.Ended() {
			cs.Skip("the pass was stopped by the operator")
		}
		lt.Event(trace.Info, "connect", "pass stopped by the operator: the data connection is closed and nothing is retried", trace.F{"target": target})
		return nil, errStopped
	}
	allocCaught, noWait := false, false
	// What an attempt that lost its connection had already sent, and when
	// the pass began: a final pass whose answer was lost is answered again
	// by the new VM without the figures ("already finished"), and the pass
	// must not be reported as one that compared nothing (lab, 2026-12-03:
	// "pass done in 194s: 0 B compared").
	var sentBefore []transfer.DiskStats
	// Nor does that answer of an older boot image say what moment the copy
	// shows, or that it shows none and only a person's word had it used.
	var moment *transfer.Moment
	// What the attempts that lost their connection sent, per disk: the
	// pass's figures are those of all its attempts, not of the last one.
	earlier := map[int]transfer.DiskStats{}
	var delivered int64 // blocks of this pass the new VM is known to hold from attempts that broke
	progress := o.Progress
	passStart := time.Now()
	badOff, badTimes := int64(-1), 0 // the place the source last failed to deliver, and how often in a row
	broughtNew := false              // the last attempt brought something new across (a paused source's window starts again)
	var lastHeard time.Time          // when the new VM was last heard on the connection of the last attempt (its start: not at all)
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
	// From when services are stopped for this copy on, it does not try for as
	// long as another one.
	fewer := func() bool {
		if !o.Final || retries <= servicesRetries || !servicesStillStopped(job) {
			return false
		}
		retries = servicesRetries
		return true
	}
	fewer()
	for attempt := 0; attempt <= retries; attempt++ {
		if ctl.stopped() {
			return stopped()
		}
		if o.Watch != nil {
			if werr := o.Watch(); werr != nil {
				// The source's storage is running out (space.go), or
				// nothing may be cut over from this copy (directory.go):
				// no further attempt, the snapshot goes now.
				if !cs.Ended() {
					cs.Skip("the copy was ended: " + endedFor(werr))
				}
				return nil, werr
			}
		}
		if interrupting() {
			return interrupted()
		}
		pausedNow := pz.paused()
		var windowEnds time.Time // of a paused source's window
		if attempt >= wayTries && !relayed && !pausedNow && !sourceUnread(lastErr) {
			if l, way, md := ctl.otherWay(target, job, token); l != nil {
				how := "at its other address " + way
				if md == "relay" {
					how = "through the manager relay " + way
				}
				lt.Event(trace.Warn, "connect", fmt.Sprintf("nothing gets through to %s any more (%v): the copy goes on %s", target, lastErr, how), trace.F{"target": way, "before": target, "mode": md})
				first, target, mode, noWait, relayed = l, way, md, true, md == "relay"
			}
		}
		if noWait {
			noWait = false
		} else if attempt > 0 && pausedNow {
			// The writes are paused: no growing pauses and no twenty
			// attempts. One short window, then they are let go on.
			left := pz.lost(lt, target, lastErr, broughtNew, time.Now(), lastHeard)
			broughtNew = false
			windowEnds = time.Now().Add(left)
			if left <= 0 {
				isStored := stored != nil && atomic.LoadInt32(stored) == 1
				if lerr := pz.letGo(lt, lastErr, isStored); lerr != nil {
					if !cs.Ended() {
						cs.Set("attempts", attempt)
						cs.End(lerr)
					}
					return nil, lerr
				}
				attempt = 0 // from here on only the answer is fetched, as after any release
				continue
			}
			wait := pausedRetryStep
			if wait > left {
				wait = left
			}
			logf("retrying in %s while this machine's writes are paused (%s of %s left): %v", wait, left.Round(time.Second), pausedReconnect, lastErr)
			if !ctl.sleep(wait) {
				return stopped()
			}
		} else if attempt > 0 {
			wait := time.Duration(attempt) * retryStep
			if wait > time.Minute {
				wait = time.Minute
			}
			logf("retrying in %s (attempt %d of %d): %v", wait, attempt, retries, lastErr)
			var readErr *transfer.SourceReadError
			if errors.As(lastErr, &readErr) {
				// Not the link to the new VM: the record must not say so (sourceUnread).
				lt.Event(trace.Warn, "source.read", fmt.Sprintf("the source could not be read at offset %d; trying again in %s (attempt %d of %d; the same place %d times in a row ends the pass)", readErr.Offset, wait, attempt, retries, sameReadFailures),
					trace.F{"offset": readErr.Offset, "attempt": attempt, "error": lastErr.Error()})
			} else {
				lt.Event(trace.Warn, "connect", fmt.Sprintf("connection to %s lost or refused; retrying in %s (attempt %d of %d)", target, wait, attempt, retries),
					trace.F{"target": target, "attempt": attempt, "of": retries, "wait_s": int64(wait / time.Second), "error": lastErr.Error()})
			}
			if !ctl.sleep(wait) {
				return stopped()
			}
		}
		if relayed && !pausedNow && first.used {
			// After the pause, right before the next try there: the new VM may be back.
			if l, way, md := ctl.otherWay(target, job, token); l != nil {
				first, target, mode, relayed = l, way, md, false
				lt.Event(trace.Info, "connect", wentBack(way), trace.F{"target": way, "mode": md, "attempt": attempt})
			}
		}
		start := time.Now()
		if reached && o.Final {
			// The receiver answered an earlier attempt of THIS final pass: the
			// guest may already have been adapted before the link broke. The
			// receiver answers with that result only for this pass's FinalID.
			// (Not answered yet, it may still hold the result of an earlier
			// try of the cutover, which this pass was told not to take.)
			o.ResumeFinal = true
		}
		var c net.Conn
		var pc *proto.Conn
		if first != nil && !first.used {
			// Connected and authenticated before the source was opened, or meanwhile.
			first.used = true
			c, pc, start = first.c, first.pc, start.Add(-first.took)
			defer passConnDone(c)
		} else {
			dialFor := 20 * time.Second
			if pausedNow && pausedReconnect/2 < dialFor {
				// A dial that hangs must not use up the window by itself.
				dialFor = pausedReconnect / 2
			}
			dialFor = withinWindow(dialFor, windowEnds) // nor outlast it
			var fp string
			var err error
			c, fp, err = dataDial(target, dialFor)
			if err != nil {
				lastErr = err
				lastHeard = time.Time{}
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
			pc = proto.NewConn(c)
			if err := proto.ClientHandshake(pc, proto.RoleSender, job, token, fp); err != nil {
				c.Close()
				cs.Set("attempts", attempt+1)
				return nil, cs.End(fmt.Errorf("handshake with %s: %v", target, err)) // wrong token or job: retrying will not help
			}
		}
		pz.use(pc) // watched tightly while the writes are paused
		ctl.setProto(pc)
		took := time.Since(start)
		connected := func() {
			if cs.Ended() {
				if attempt > 0 {
					lt.Event(trace.Info, "connect", fmt.Sprintf("reconnected to %s after %d attempt(s); blocks already delivered are not sent again", target, attempt), trace.F{"target": target, "attempt": attempt})
				}
				return
			}
			cs.Set("attempts", attempt+1)
			cs.Set("connected_to", target)
			if mode != "" {
				cs.Set("mode", mode)
			}
			cs.Set("handshake_ms", took.Milliseconds())
			cs.EndMsg(nil, fmt.Sprintf("connected to %s (%s)", target, cs.Fields()["mode"]))
		}
		if ctl == nil || ctl.relay == "" || target != ctl.relay {
			connected()
			connected = nil
		} // else when the new VM has answered: the relay makes the handshake by itself
		if md, _ := cs.Fields()["mode"].(string); mode != "" {
			o.Mode = mode
		} else if md != "" {
			o.Mode = md
		}
		// What the last pass of this job left, so that only what changed
		// since is read (transfer.PassMemo). This process remembers it; after
		// a restart the manager's copy (already in o.Last) is used. A memo
		// that no longer fits is harmless: the destination's seal decides.
		v, known := passMemos.Load(job)
		if known && job != "" && !o.NoRecord {
			o.Last = v.(*transfer.PassMemo)
		}
		if atomic.LoadInt32(&memoDistrust) == 1 {
			o.Last = nil
		}
		if !known && undone(o.Last, source.RecordSession()) {
			o.Last = nil
			lt.Event(trace.Warn, "source.changed-areas", "this machine was set back to a snapshot with its memory after the last good copy: the record of writes in that memory does not know what was undone, so every disk is compared in full", nil)
		}
		if v, ok := passRecords.Load(job); ok && job != "" {
			o.Records = v.(map[string]string)
		}
		isStored := stored != nil && atomic.LoadInt32(stored) == 1
		if isStored {
			o.SourceReleased = true
		}
		o.Progress = progressWithEarlier(progress, earlier)
		if o.HelloWithin = 0; pz.paused() && !isStored {
			o.HelloWithin = withinWindow(pausedReconnect, windowEnds)
		}
		so := o
		if so.Answered = connected; relayed && !o.Final && !o.Rehash { // (a whole compare begins anew at each try, and sends little)
			so.Watch = ctl.watchBack(o.Watch, backIn)
		}
		res, err := transfer.Send(pc, m, disks, so)
		reached = reached || res != nil
		if lastHeard = pc.Heard(); res != nil || isStored {
			pz.reached()
		} else {
			// Only the handshake was answered. A relay does that also when
			// no new VM is there any more: the window goes on. (With every
			// disk stored it is enough: a new VM that adapts the system
			// answers when it is through, and the pause is to be kept.)
			lastHeard = start
		}
		if err != nil {
			if res != nil && len(res.Disks) > 0 {
				sentBefore = transfer.WithEarlier(res.Disks, earlier)
			}
			if res != nil && res.Moment != nil {
				moment = res.Moment
			}
			transfer.AddEarlier(earlier, res)
		}
		if job != "" && err == nil {
			// A failed attempt keeps the memo of the last good pass: the
			// new VM's seal decides whether it still holds (it is dropped
			// at the first block written), and a copy refused before it
			// sent anything leaves it valid.
			if res != nil && res.Memo != nil {
				passMemos.Store(job, res.Memo)
			} else {
				passMemos.Delete(job)
			}
			if res != nil && len(res.Records) > 0 {
				passRecords.Store(job, res.Records)
			}
		}
		if no := (notStopped{}); errors.As(err, &no) && !ctl.stopped() {
			// Not a lost connection: the copy is not made without them.
			c.Close()
			ctl.setConn(nil)
			return res, no.error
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
		if transfer.IsRecordLost(err) && !ctl.stopped() {
			// The record that this pass's cut belongs to has failed: every
			// further attempt on the opened source hears the same. The next
			// final copy starts a record anew.
			c.Close()
			ctl.setConn(nil)
			if !cs.Ended() {
				cs.End(err)
			}
			return res, err
		}
		if why := endedFor(err); why != "" {
			// Not a lost connection: the reader gives its snapshot up
			// (space.go, directory.go). Nothing is tried again on it.
			c.Close()
			ctl.setConn(nil)
			if !cs.Ended() {
				cs.Skip("the copy was ended: " + why)
			}
			return res, err
		}
		var told *transfer.ReceiverError
		if transfer.IsReleased(err) || stored != nil && atomic.LoadInt32(stored) == 1 && errors.As(err, &told) {
			// Not a lost connection either: this pass cannot read again.
			// Nor when the new VM said why it cannot finish the copy that it
			// holds: the next attempt would only hear that there is no
			// result, and the job would name that and not the reason.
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
				err = fmt.Errorf("the source could not be read, %d times in a row at the same place (%s: %v). This is the source's side, not the link to the new VM: check this disk on the source platform (its datastore, its snapshot chain), then copy again; what was copied is kept", badTimes, transfer.Human(sre.Offset), sre.Err)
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
		if transfer.IsFinal(err) {
			// Not a lost connection: a refusal of what the source or the
			// new VM is (the source's disks are not those the earlier copies
			// read, a disk does not fit the new VM, places of a final copy
			// that cannot be read). Another attempt on this snapshot gives
			// the same answer, so the pass ends now and the snapshot goes
			// with it (transfer/final.go; the lab, 2026-12-10: 20 attempts
			// over 15 minutes with the snapshot held).
			c.Close()
			ctl.setConn(nil)
			if how := transfer.DiskAdvice(err); ctl != nil && how != "" {
				err = fmt.Errorf("%v. %s", err, how)
			}
			if !cs.Ended() {
				cs.End(err)
			}
			return res, transfer.Final(err)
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
			if res != nil && res.Moment == nil {
				res.Moment = moment // a boot image that does not say it with its answer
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
		if back := (wayBackError{}); errors.As(err, &back) {
			if backIn < wayBackMost {
				backIn *= 2 // where that does not hold it is not tried every five minutes
			}
			if l, way, md := ctl.otherWay(target, job, token); l != nil {
				first, target, mode, relayed = l, way, md, false
				lt.Event(trace.Info, "connect", wentBack(way), trace.F{"target": way, "mode": md})
			} // else something else answers there: it goes on through the relay
			attempt = -1
			continue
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
			broughtNew = true
		}
		if fewer() {
			attempt = 0
		}
	}
	if pz.paused() {
		// The attempts ran out (a window longer than they last): the
		// writes are not left paused for the next try either.
		isStored := stored != nil && atomic.LoadInt32(stored) == 1
		if lerr := pz.letGo(lt, lastErr, isStored); lerr != nil {
			if !cs.Ended() {
				cs.Set("attempts", retries+1)
				cs.End(lerr)
			}
			return nil, lerr
		}
	}
	err := fmt.Errorf("giving up after %d attempts (the first and %d retries) in a row that brought nothing new: %v", retries+1, retries, lastErr)
	if !cs.Ended() {
		cs.Set("attempts", retries+1)
		cs.End(err)
	}
	var sre *transfer.SourceReadError
	if errors.As(lastErr, &sre) {
		return nil, err
	}
	return nil, linkLostError{err}
}

// progressWithEarlier: the live figures of an attempt after a reconnect go
// on from what the attempts before it sent, instead of starting at zero again
// (lab, 2026-12-07). Of every disk: they are not copied in the order of their
// numbers, and several at a time.
func progressWithEarlier(report func(transfer.Progress), earlier map[int]transfer.DiskStats) func(transfer.Progress) {
	if report == nil || len(earlier) == 0 {
		return report
	}
	var sent, wire int64 // now: the caller changes earlier between attempts
	for _, e := range earlier {
		sent, wire = sent+e.SentBytes, wire+e.WireBytes
	}
	return func(p transfer.Progress) {
		p.SentBytes += sent
		p.WireBytes += wire
		report(p)
	}
}

// sameReadFailures: after this many attempts in a row that ended at the
// same place of the source, the pass stops with the source's error.
const sameReadFailures = 3

// retryStep: the pause before attempt N of a pass is N times this (a
// minute at most). N counts the attempts in a row that read nothing new.
var retryStep = 5 * time.Second

// sourceUnread: err is about reading the source, not about the way to the new VM.
func sourceUnread(err error) bool {
	var r *transfer.SourceReadError
	return errors.As(err, &r)
}

// passMemos: job id -> *transfer.PassMemo of its last pass that ended well.
var passMemos sync.Map

// passRecords: job id -> transfer.SendResult.Records of the same pass; not
// dropped with the memo. (A manager of the release before does not keep them.)
var passRecords sync.Map

// undone: last, the manager's memo of the last good copy, is by the record of
// writes that this very process keeps (session), and the process knows of no
// such copy. The machine was set back since to a snapshot with its memory. That
// record goes on counting its cuts from there: the number that the memo names
// comes again, for a later moment, and the answer would leave out all that was
// undone.
func undone(last *transfer.PassMemo, session string) bool {
	if last == nil || session == "" {
		return false
	}
	for _, c := range last.Changes {
		if strings.Contains(c, "|sess="+session+"|") {
			return true
		}
	}
	return false
}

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

// The source's release after a pass (its snapshot or checkpoint removed,
// Hyper-V's merge waited for) can outlast the pass: a copy ordered then is
// answered "still busy", and says with what and since when (the lab,
// 2026-12-11: only "still busy" while a merge waited for a removed disk).
var releaseState struct {
	sync.Mutex
	since time.Time
}

func releasing(on bool) {
	releaseState.Lock()
	defer releaseState.Unlock()
	if on {
		releaseState.since = time.Now()
	} else {
		releaseState.since = time.Time{}
	}
}

func releasesNow() bool {
	releaseState.Lock()
	defer releaseState.Unlock()
	return !releaseState.since.IsZero()
}

// busyWhat: what the running pass does now, for the answer "still busy".
func busyWhat(passSince time.Time) string {
	releaseState.Lock()
	rel := releaseState.since
	releaseState.Unlock()
	if !rel.IsZero() {
		return fmt.Sprintf(": it is releasing the previous copy's snapshot or checkpoint, since %s UTC (%s); a platform that merges files back (Hyper-V) can take long, and the record of that pass says what it waits for",
			rel.UTC().Format("15:04:05"), time.Since(rel).Round(time.Second))
	}
	if !passSince.IsZero() {
		return fmt.Sprintf(": that copy runs since %s UTC (%s)", passSince.UTC().Format("15:04:05"), time.Since(passSince).Round(time.Second))
	}
	return ""
}
