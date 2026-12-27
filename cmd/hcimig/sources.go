package main

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/nutanix"
	"hcimig/internal/platform"
	"hcimig/internal/scp"
	"hcimig/internal/source"
	"hcimig/internal/spaceguard"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
	"hcimig/internal/vmware"
)

// passSource is whatever is being migrated: this machine's own disks, image
// files, or a VMware VM read from outside. The rest of the agent does not
// care which.
// notePower keeps the source VM's power as an open found it.
func (ps *passSource) notePower(off bool) {
	v := int64(1)
	if off {
		v = 2
	}
	ps.powerAt.Store(time.Now().UnixNano())
	ps.power.Store(v)
}

// powerReport fills the report's word on the source VM's power, when an
// open found it.
func (ps *passSource) powerReport(r *manager.Report) {
	switch ps.power.Load() {
	case 1:
		r.SourcePower = "on"
	case 2:
		r.SourcePower = "off"
	default:
		return
	}
	r.SourcePowerAt = time.Unix(0, ps.powerAt.Load()).UTC()
}

// wayReport: how the disks came from the platform, with this reader's address on that way.
func (ps *passSource) wayReport() *platform.Way {
	if ps.way == nil {
		return nil
	}
	w := ps.way()
	if from := strings.Split(w.From, ", ")[0]; from != "" {
		// Nothing is sent: the system says which of its addresses it would take.
		if c, err := net.Dial("udp", net.JoinHostPort(from, "9")); err == nil {
			w.To, _, _ = net.SplitHostPort(c.LocalAddr().String())
			c.Close()
		}
	}
	return &w
}

// finalAsk is the question whether a final copy could begin now.
type finalAsk struct {
	off  bool          // the source is going to be shut down first
	need []string      // the volumes that must have a shadow copy (manager.Command.NeedShadow)
	most time.Duration // whoever asks goes on without an answer after this (0: it waits)
}

type passSource struct {
	name      string
	platform  string // platform.Routes id when it is not this machine's own disks
	inventory func() (*inventory.Machine, error)
	// lightLook: inventory for a reader that waits, with as few questions to the
	// platform as it can do with. nil: inventory.
	lightLook func() (*inventory.Machine, error)
	// open prepares one consistent view (snapshot / freeze / shadow copies)
	// and returns a cleanup that must always run. Both record their step
	// (source.open / source.freeze / source.vss / source.snapshot, and
	// source.thaw / source.snapshot-remove for the cleanup) in tl.
	open func(tl *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error)
	// final is set while the cutover's final pass opens the source (a
	// reader that keeps something between passes gives it back after it).
	final bool
	// short is set while a pass opens the source of which little is read: a
	// good copy came before, and what was written since is asked for.
	short bool
	// audit, noRecord: how that copy treats the record of writes
	// (source.Options).
	audit, noRecord bool
	// copied is set when this pass's data reached the new VM (every disk
	// stored, or the pass ended well); a reader that keeps a point to read
	// the next pass from keeps only such a pass's (Hyper-V, H4).
	copied atomic.Bool
	// stoppedPart is set when this pass ended part way by the manager's
	// pause or a person's stop (not a failure, not a source released while
	// it still read), after it had compared whole blocks: how it ended and
	// how far it got. A reader that can keep a point for the next copy to
	// go on from keeps it then (Hyper-V); nil otherwise.
	stoppedPart atomic.Pointer[stoppedPart]
	// recordKept: after the source was released, whether its platform can
	// be asked what is written after the good copy that token (a disk's
	// ChangeToken) belongs to. nil: what the copy said stands (Hyper-V).
	recordKept func(token string) bool
	// power: the source VM's power as the last open found it (0: not
	// known, 1: on, 2: off) and when (unix ns): sent with the copy's report
	// (manager.Report.SourcePower), so the manager knows a source that is
	// off without a listing of its platform.
	power, powerAt atomic.Int64
	// wasOff: set by open, when its platform said that the source is off before a
	// disk of it was opened (closedFree).
	wasOff bool
	// shutdown has the source VM shut down through its platform and returns when
	// it is off. A guest that had its time and still runs is still's to judge
	// (offwait.go). cut: its power was cut, and why (platform.CutLate,
	// CutUnasked). nil: this reader runs in the source, or cannot.
	shutdown func(still stillFunc) (cut string, err error)
	// isOff: the source VM is powered off right now. nil: cannot tell.
	isOff func() (bool, error)
	// load: what its platform shows of its work now; cut: its power is cut, as a
	// person ordered (false: it had gone off by itself). nil: cannot.
	load func() (platform.Load, error)
	cut  func() (bool, error)
	// wait: the wait for the source to be off that goes on now. report: set by a
	// managed reader, tells the manager of it.
	wait   atomic.Pointer[offWait]
	report func(manager.Report)
	// freeLater: set before open from the manager's order
	// (manager.Command.FreeLater). looked: set by a final copy that goes by it, for
	// the closing of what open opened; one that never tells it is waited for.
	// removal: what went on after the last copy (freelater.go).
	freeLater bool
	looked    lookedFunc
	removal   atomic.Pointer[removal]
	// off: what this program did to the source before the final copy of a
	// cutover, and whether the manager has heard it (offword.go).
	off offWord
	// look: what the platform says of the source VM right now (power
	// state, when it was started, which cards are connected), for the
	// manager's question before a cutover that waited with its source off
	// goes on (manager/srclook.go). nil: cannot.
	look func() (*manager.SourceLook, error)
	// left: what the last copy could not take off the source VM again
	// (srcleft.go), until its report says so. tidy tries that once more and
	// returns what stays; nil: this reader leaves nothing on a VM.
	left atomic.Pointer[manager.LeftWord]
	tidy func(sp *trace.Span, left []inventory.Left) ([]inventory.Left, error)
	// stood: how long the source VM stood still for the last copy, until its report
	// says so; nil: not known.
	stood atomic.Pointer[platform.Stood]
	// again: what the last copy's source is to be looked at for once more
	// (manager.LeftWord.Again).
	again []inventory.Left
	// start powers the source VM on again: after a cutover that did not
	// happen although the source had been shut down for it. nil: cannot.
	start func() error
	// staysOff takes away what would start the source with its host although it is
	// off (the start list of an ESXi host, Hyper-V's "always start"): shutdown does
	// it for a source that it switches off, this is for one that is found off later
	// (holdOff). worksAgain gives it back, as start does, to a source that somebody
	// else started. nil: its platform has nothing of the kind.
	staysOff, worksAgain func()
	// disconnect takes the source off the network without stopping it and
	// without changing where its network cards are connected; it returns
	// what it did, in words for the log. nil: this computer's own cards
	// (an agent), or a platform where this build cannot. cards are the
	// cards it changed, with what reconnect needs to put each back.
	disconnect func() (did string, cards []manager.NetCard, err error)
	// reconnect connects exactly those cards again as they were: after a
	// cutover that did not happen although the source had been taken off
	// the network for it. nil: cannot.
	reconnect func(cards []manager.NetCard) (string, error)
	// held: set by open when the source is held by something that can run
	// out by itself (frozen file systems); see source.Session.Held.
	held func() error
	// settle: set by open on a running machine for its final copy: what the
	// end of that copy needs to come to one moment (transfer/settle.go), and
	// settleOf with it. latePause: the pause is not made by open but at that
	// end. lateMoment: set before open: whoever ordered the copy knows that
	// its moment can come there (manager.Command.Moment). liveRounds,
	// needMoment: the same (manager.Command.LiveRounds, NeedMoment).
	settle     transfer.Settler
	settleOf   string
	latePause  bool
	lateMoment bool
	// byHand: the copy was started at this machine with --target. It says which
	// disks it leaves out, as the manager does of the others.
	byHand     bool
	liveRounds bool
	needMoment []string
	turn       func() error // set before open: a pause for the whole copy waits for it (settling.go)
	lostRecord string       // the job whose last final copy ended because the record of writes failed
	// unrecorded: source.Session.Unrecorded, for the manager (nil: not a
	// running Linux machine). pauseMax: source.Options.FreezeMaxMinutes.
	unrecorded *[]string
	pauseMax   int
	// logTo: the step the reader's own lines go to.
	logTo atomic.Pointer[trace.Span]
	// pauses: opening it with this quiesce pauses the machine's writes (a
	// Linux machine read by its own agent, its file systems frozen): the
	// copy connects to the new VM first (connectfirst.go). nil: never.
	pauses func(quiesce bool) bool
	// stopServices stops the services chosen for a final copy, after the new
	// VM has answered (serviceshere.go). nil: none. It is called right before
	// open; with stopLate (set before open) open calls it, or leaves it for
	// the end of the copy and sets stopLeft, where the machine's writes are
	// recorded until then (source.Options.Stop). opensStop: this open can.
	stopServices func() error
	opensStop    bool
	stopLate     bool
	stopLeft     bool
	// shutNet shuts the network of this Windows for a final copy, after
	// stopServices and right before open (netshut.go). nil: it stays open. An
	// error ends the copy: a domain controller's directory service that could
	// not be stopped instead (directory.go). netReady waits, before
	// stopServices, for what will shut it.
	netReady func()
	shutNet  func() error
	// apart is called by open on such a controller when not all volumes come
	// from one shadow copy set (source.Options.Apart). nil: nothing to do.
	apart func() error
	// stored is called, beside the adaptation, when every disk of a final copy
	// is on the new VM and the source was let go: the stop of that service, when
	// it ran on until then. nil: nothing to do.
	stored func()
	// storesLeft: set by open when stores of shadow copies were not read
	// ("31 file(s), 4.1 GiB"): the adaptation is told, and has Windows
	// remove them at its first start.
	storesLeft string
	// shadow: set by open on a Windows machine read by its own agent: how
	// its volumes were held for this pass (source.ShadowNote). nil elsewhere.
	shadow *source.ShadowNote
	// versions: set by open as well: what this Windows keeps for its users of
	// earlier states of its files (nil: not asked at this pass).
	versions *inventory.Versions
	// noShadowSet: set before open from the manager's order
	// (manager.Command.NoShadowSet).
	noShadowSet bool
	// perfEvents: the same (manager.Command.PerfEvents).
	perfEvents bool
	// readOnlySet, readLive: the same (manager.Command.ReadOnlySet, ReadLive).
	readOnlySet, readLive bool
	// hostCopies: set before open from the manager's order
	// (manager.Command.HostCopies).
	hostCopies int
	// full: set before open: whether this copy gives way to nobody just now
	// (copySpeed.full). nil: it gives way.
	full func() bool
	// needShadow: the same (manager.Command.NeedShadow). stopped: whether
	// this pass was stopped by a person; opening may wait for minutes.
	needShadow []string
	stopped    func() bool
	// opening: what the opening of the source waits for (a string), told by
	// open and shown in the machine's line once it takes long (tellOpening).
	opening atomic.Value
	// resetTracking: set before open from the manager's order
	// (manager.Command.ResetTracking); trackingReset: what open made of it
	// (transfer.SendResult.TrackingReset).
	resetTracking bool
	trackingReset string
	// askClock: set before open from the manager's order
	// (manager.Command.AskClock); hostClock: what open did not begin for,
	// for the report of this copy.
	askClock  bool
	hostClock *manager.HostClock
	// plain: set before open by a pass whose manager asked for the
	// source's software RAID as plain disks (inventory/plain.go); the
	// disks named to open are then disks of the reader's plan.
	plain bool
	// plainIDs: the sets' own ids from the manager, by the migration's
	// names for them (source.Options.PlainIDs).
	plainIDs map[string]string
	// places: what stays with each disk of the migration, by its name there,
	// and with each that it leaves out (source.Options.Places, LeftPlaces).
	places, leftPlaces map[string]string
	// readBefore: the disks this migration's earlier copies read
	// (manager.Command.Expect), by name.
	readBefore []string
	// empty: the disks that the new VM gets new and empty (manager.Command.EmptyDisks),
	// set before open. describes: open takes them apart by itself, and none of their
	// writes are held; for the others that is done once open has them (runPassCtl).
	empty     []string
	describes bool
	// pd: set before open from the manager's word on reading a Nutanix VM
	// through a protection domain (manager.Command.ProtectionDomain:
	// auto | existing | off; "" from a manager that does not say).
	pd string
	// encryptedOnly: set before open (manager.Command.EncryptedOnly). way: set by an open
	// that can read with and without encryption: how it did.
	encryptedOnly bool
	way           func() platform.Way
	// The free space kept on the platform's storage while a snapshot or
	// checkpoint of the source is held (space.go). spaceCfg: the floor,
	// set before open (the manager's order, or this reader's own).
	// space: set by open when it left something growing there: reads the
	// stores it grows on (nil stores: nothing is held any more).
	// spaceBefore: what open's own look found; spaceWord: "snapshot" or
	// "checkpoint".
	spaceCfg    spaceguard.Config
	space       func() ([]spaceguard.Store, error)
	spaceBefore []spaceguard.Store
	spaceWord   string
	// refuses: why a final copy of the source as it is now would not begin
	// (nil: it would), asked before anything is done to the source for a
	// cutover. nil: cannot tell.
	refuses func(finalAsk) error
	// spaceCheck: the same look without opening anything, for a final
	// copy that would first take the source off the network: a source
	// that will be refused is not touched for it. nil: no such look.
	spaceCheck func() error
	// checkFirst: a reader through the platform, whose inventory is the
	// VM's description: the disk set is checked against it before a
	// snapshot or checkpoint is asked for (diskSetFirst).
	checkFirst bool
	// disksSeen: that look was made for the copy that begins now, before the source was
	// shut down for it.
	disksSeen bool
	// encSeen: what the last copy found encrypted on each disk it opened
	// (inventory.Disk.Encrypted, by the disk's name), for a reader through
	// the platform (checkFirst): its look at the VM reads the VM's
	// description and never opens a disk, so only a copy can tell. It is
	// put into every inventory taken from then on (withSeen) and so reaches
	// the manager as an agent's own inventory does (invwatch.go); encNews:
	// the last copy found something the inventory did not say yet.
	encMu   sync.Mutex
	encSeen map[string]string
	encNews atomic.Bool
}

// sawDisks keeps what the copy that opened m found encrypted on its disks.
func (ps *passSource) sawDisks(m *inventory.Machine) {
	if ps == nil || !ps.checkFirst || m == nil {
		return
	}
	ps.encMu.Lock()
	defer ps.encMu.Unlock()
	if ps.encSeen == nil {
		ps.encSeen = map[string]string{}
	}
	for _, d := range m.Disks {
		if was, ok := ps.encSeen[d.Name]; !ok || was != d.Encrypted {
			ps.encSeen[d.Name] = d.Encrypted
			if d.Encrypted != "" || ok {
				ps.encNews.Store(true)
			}
		}
	}
}

// encFound: what the copies found encrypted, by disk name (only the
// disks found encrypted); nil when nothing.
func (ps *passSource) encFound() map[string]string {
	if ps == nil {
		return nil
	}
	ps.encMu.Lock()
	defer ps.encMu.Unlock()
	var out map[string]string
	for k, v := range ps.encSeen {
		if v != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = v
		}
	}
	return out
}

// withSeen puts what the copies found encrypted into m, a look at the VM
// that did not open its disks. m is returned.
func (ps *passSource) withSeen(m *inventory.Machine) *inventory.Machine {
	if ps == nil || m == nil {
		return m
	}
	ps.encMu.Lock()
	defer ps.encMu.Unlock()
	for i := range m.Disks {
		if e, ok := ps.encSeen[m.Disks[i].Name]; ok && m.Disks[i].Encrypted == "" {
			m.Disks[i].Encrypted = e
		}
	}
	return m
}

// recordSaid is what a copy says of the record of this machine's writes, and of
// how long they can be paused where there is none (nil: not a running Linux
// machine).
func (ps *passSource) recordSaid() *manager.SourceMoment {
	if ps.unrecorded == nil {
		return nil
	}
	return &manager.SourceMoment{Unrecorded: *ps.unrecorded, PauseMax: ps.pauseMax}
}

// shadowSaid: how a Windows machine's volumes were held for this copy, for the
// manager (nil: another source, or nothing was opened).
func (ps *passSource) shadowSaid() *manager.ShadowNote {
	n := ps.shadow
	if n == nil {
		return nil
	}
	return &manager.ShadowNote{Mode: n.Mode, Volumes: n.Volumes, Apart: n.Apart, Writers: n.Writers, Failed: n.Failed, LeftOut: n.LeftOut, Why: n.Why, Live: n.Live, Later: n.Later, ByRecord: n.ByRecord, Settles: n.Settles}
}

// sayUSB names the disks on USB that a copy leaves out.
func sayUSB(l []inventory.Disk, say func(string, ...interface{})) {
	for _, d := range l {
		say("disk %s (%s) is on USB: it is not copied. To copy it too, name every disk to copy with --disk", d.Name, transfer.Human(d.Size))
	}
}

func localSource(so source.Options) *passSource {
	var ps *passSource
	ps = &passSource{
		pauseMax:  so.FreezeMaxMinutes,
		describes: true,
		inventory: func() (*inventory.Machine, error) { return source.Inventory(so) },
		open: func(tl *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			o := so
			o.Freeze, o.Places, o.LeftPlaces = so.Freeze || quiesce, ps.places, ps.leftPlaces
			o.NoShadowSet, o.ReadOnlySet, o.ReadLive = so.NoShadowSet || ps.noShadowSet, ps.readOnlySet, ps.readLive
			o.Final, o.NeedShadow, o.Stopped = ps.final, ps.needShadow, ps.stopped
			o.Audit, o.NoRecord, o.PerfEvents = ps.audit, ps.noRecord, ps.perfEvents
			o.LatePause, o.Turn = ps.lateMoment, ps.turn
			o.LiveRounds, o.NeedMoment = ps.liveRounds, ps.needMoment
			ps.shadow, ps.versions, ps.settle, ps.settleOf, ps.latePause, ps.stopLeft, ps.unrecorded = nil, nil, nil, "", false, false, nil
			o.ReadBefore, o.Empty = ps.readBefore, ps.empty
			if ps.plain {
				o.Plain, o.PlainPick, o.PlainIDs = true, disks, ps.plainIDs
			} else if len(disks) > 0 {
				o.Disks = disks
			}
			step, closeStep := "source.open", ""
			switch {
			case len(o.Images) > 0:
			case runtime.GOOS == "linux" && o.Freeze && !(o.Final && o.LatePause):
				step, closeStep = "source.freeze", "source.thaw"
			case runtime.GOOS == "windows" && !o.NoSnapshot && !o.ReadLive:
				step, closeStep = "source.vss", "source.vss"
			}
			sp := tl.Step(step, trace.F{"images": o.Images, "disks": o.Disks, "plain_disks": o.Plain, "plain_pick": o.PlainPick, "exclude": o.Exclude, "freeze": o.Freeze, "freeze_max_min": o.FreezeMaxMinutes, "os": runtime.GOOS})
			ps.logTo.Store(sp)
			o.Logf = func(f string, a ...interface{}) { ps.logTo.Load().Logf(f, a...) }
			if ps.stopLate {
				o.Stop = func() error {
					sp.Infof("the chosen services are stopped now, for as long as the copy reads: the writes to this machine's disks are not all recorded, so that cannot wait until little is left to read")
					if err := ps.stopServices(); err != nil {
						return notStopped{err}
					}
					return nil
				}
			}
			if ps.apart != nil {
				o.Apart = func() error {
					if err := ps.apart(); err != nil {
						return notStopped{err}
					}
					return nil
				}
			}
			s, err := source.Open(o)
			var no notStopped
			if errors.As(err, &no) {
				sp.Skip("not opened: not every chosen service was stopped")
				return nil, nil, nil, no.error
			}
			if err != nil {
				return nil, nil, nil, sp.End(err)
			}
			var names []string
			for _, d := range s.Machine.Disks {
				names = append(names, fmt.Sprintf("%s(%s,%s)", d.Name, transfer.Human(d.Size), d.Table))
			}
			ps.held = s.Held
			ps.settle, ps.settleOf, ps.latePause, ps.stopLeft = s.Settle, s.SettleOf, s.LatePause, s.LateStop
			if s.Live {
				ps.unrecorded = &s.Unrecorded
			}
			if step != "source.freeze" && s.Settle != nil {
				if s.Held != nil && !s.LatePause {
					// Asked for at the end of the copy, and not possible there.
					tl.Done("source.freeze", "this machine's writes are paused now, for as long as the copy reads: the writes to its disks are not all recorded, so the pause cannot wait until little is left to read", nil)
					closeStep = "source.thaw"
				} else if o.LatePause {
					sp.Set("late_moment", true) // not this step: source.moment, or source.freeze before it
					if s.SettleOf != "" {
						sp.Set("late_of", s.SettleOf) // these volumes; the others are of this step
					}
				}
			}
			ps.shadow, ps.versions = s.Shadow, s.Versions
			if s.Shadow != nil {
				sp.Set("shadow", s.Shadow)
				if at := s.Shadow.At; !at.IsZero() {
					// This step ends later: what it made is looked at, its files are listed.
					sp.Set("made_s_ago", time.Since(at).Seconds())
				}
			}
			sp.Set("opened", names)
			if l := s.Machine.USBDisks; len(l) > 0 {
				sp.Set("usb_disks", transfer.DiskRefs(l))
				if ps.byHand {
					sayUSB(l, logf)
				}
			}
			sp.Set("notes", s.Machine.Notes)
			if len(s.Volumes) > 0 {
				// Per volume: in use, free, and the free bytes not read.
				var notRead, files int64
				for _, v := range s.Volumes {
					notRead += v.NotRead
					files += v.FilesNotRead
				}
				sp.Set("volumes", s.Volumes)
				ps.storesLeft = ""
				if n, b := source.StoresNotRead(s.Volumes); n > 0 {
					ps.storesLeft = fmt.Sprintf("%d file(s), %s", n, transfer.Human(b))
				}
				sp.Set("fs_free_not_read", notRead)
				if files > 0 {
					// Page and hibernation files, not read either (fsfiles.go).
					sp.Set("fs_files_not_read", files)
				}
			}
			sp.End(nil)
			cleanup := func() error {
				if ps.copied.Load() {
					s.Copied()
				}
				if closeStep == "" {
					if s.LatePause && !s.Settle.WillPause() {
						// A pause made at the end that is still in place: kept,
						// or the copy broke off in it.
						return tl.Step("source.thaw", nil).End(s.Close())
					}
					return s.Close()
				}
				if closeStep == "source.vss" {
					err := s.Close()
					lvl := trace.Info
					if err != nil {
						lvl = trace.Warn
					}
					tl.Event(lvl, "source.vss", "shadow copies released", trace.F{"error": trace.ErrString(err)})
					return err
				}
				cs := tl.Step(closeStep, nil)
				return cs.End(s.Close())
			}
			return s.Machine, s.Disks, cleanup, nil
		},
		pauses: func(quiesce bool) bool {
			return runtime.GOOS == "linux" && len(so.Images) == 0 && (so.Freeze || quiesce)
		},
		opensStop: runtime.GOOS == "linux" && len(so.Images) == 0,
		refuses: func(q finalAsk) error {
			o := so
			o.NeedShadow = q.need
			return source.ShadowBusy(o, q.most)
		},
	}
	if len(so.Images) > 0 {
		ps.name = source.ImageName(so.Images[0])
	}
	return ps
}

func env2(a, b string) string {
	if v := os.Getenv(a); v != "" {
		return v
	}
	return os.Getenv(b)
}

func vsphereConnect(a *agentFlags) *vmware.Client {
	user, pass := env2("HCIMIG_VSPHERE_USER", "VSPHERE_USER"), env2("HCIMIG_VSPHERE_PASS", "VSPHERE_PASS")
	if a.vsCredStdin {
		rd := bufio.NewReader(os.Stdin)
		u, _ := rd.ReadString('\n')
		p, _ := rd.ReadString('\n')
		user, pass = strings.TrimRight(u, "\r\n"), strings.TrimRight(p, "\r\n")
	}
	if user == "" || pass == "" {
		fatal("vSphere login: set VSPHERE_USER and VSPHERE_PASS in the environment, or use --vsphere-cred-stdin (never the command line)")
	}
	trace.Secret(pass)
	c, err := vmware.Connect(vmware.Config{URL: a.vsphere, User: user, Password: pass, Thumbprint: a.vsThumb, Logf: logf, Trace: tl()})
	if err != nil {
		fatal("%svSphere %s: %v", refusedMark(err), a.vsphere, err)
	}
	return c
}

// refusedMark is put before a reader's last words when its platform refused
// the user name and password themselves (wrong, changed, locked, disabled,
// expired): "SIGN-IN REFUSED: ". A collector that reads it stops trying that
// sign-in for a while instead of starting the reader again and again, which
// is what locks an account out (collector.RefusedMark). Only the platform's
// own, unmistakable answer counts, as for the manager's own sign-ins: a
// server that does not answer, a certificate or a missing right never does.
func refusedMark(err error) string {
	if err == nil {
		return ""
	}
	var s *scp.SignInRefused
	if vmware.IsFault(err, "InvalidLogin") || nutanix.IsStatus(err, 401) || errors.As(err, &s) {
		return collector.RefusedMark + ": "
	}
	return ""
}

// endMark is put before the last words of a reader that did not find its VM:
// refusedMark, or that the platform does not have the VM (collector.GoneMark).
func endMark(err error) string {
	var gone platform.NoVM
	if errors.As(err, &gone) {
		return collector.GoneMark + ": "
	}
	return refusedMark(err)
}

func listVMs(a *agentFlags) {
	c := vsphereConnect(a)
	defer c.Close()
	vms, err := c.ListVMs()
	if err != nil {
		fatal("%v", err)
	}
	sort.Slice(vms, func(i, j int) bool { return strings.ToLower(vms[i].Name) < strings.ToLower(vms[j].Name) })
	fmt.Printf("%-10s %-36s %-11s %4s %7s %9s %-5s %-4s %s\n", "ID", "NAME", "POWER", "CPU", "MEM MB", "DISKS", "SNAP", "CBT", "GUEST")
	for _, v := range vms {
		if v.Template {
			continue
		}
		yn := func(b bool) string {
			if b {
				return "yes"
			}
			return "-"
		}
		fmt.Printf("%-10s %-36.36s %-11s %4d %7d %9s %-5s %-4s %s\n", v.Ref, v.Name, v.PowerState, v.CPUs, v.MemoryMB,
			transfer.Human(v.DiskBytes), yn(v.HasSnapshots), yn(v.ChangeTracking), v.GuestFullName)
	}
}

// wrongClock: what the manager hears of a first copy that did not begin
// because the clock of the VM's host is wrong; nil for any other end.
func wrongClock(err error) *manager.HostClock {
	var e *vmware.ClockError
	if !errors.As(err, &e) {
		return nil
	}
	return &manager.HostClock{Host: e.Clock.Host, HostTime: e.Clock.Says.UTC(), OurTime: e.Clock.Own.UTC()}
}

// offListSaid: the record's words on a VM that went off for its cutover, and what became of its
// place on the list of what its host starts; empty when it was on none.
func offListSaid(vm string, a vmware.AutoStart) (level, said string, f trace.F) {
	f = trace.F{"vm": vm, "host": a.Host, "was": a.Place}
	switch {
	case a.Changed && a.Err == "":
		f["automatic_start"] = "nothing"
		return trace.Info, fmt.Sprintf("VM %q was on the start list of its host %s (%s), which starts it also when it was off: it is off that list now, so that it does not come back beside the new VM. It is written in the VM's notes in vSphere, and put back when hcimig starts the VM again", vm, a.Host, a.Place), f
	case a.Changed:
		f["automatic_start"] = "nothing"
		return trace.Warn, fmt.Sprintf("VM %q was on the start list of its host %s (%s) and is off it now, so that it does not come back beside the new VM; %s. When it goes back to work, put it on the list again yourself", vm, a.Host, a.Place, a.Err), f
	case a.Err != "":
		f["starts_with_host"] = a.Host // (manager: OldMachine.StartsWith)
		return trace.Warn, fmt.Sprintf("VM %q is on the start list of its host %s, which starts it also when it was off, and hcimig could not take it off (%s): do it in vSphere, or it comes back beside the new VM when that host restarts", vm, a.Host, a.Err), f
	case a.Unseen != "":
		return trace.Info, fmt.Sprintf("the start list of the host of VM %q could not be read (%s). A VM on it comes back when its host restarts, also one that was shut down: look in vSphere, in the host's settings under Autostart", vm, a.Unseen), f
	}
	return "", "", nil
}

// vsphereSource reads a VM from outside: nothing is installed in the guest.
// A running VM is read from a temporary snapshot that is always removed.
func vsphereSource(a *agentFlags) *passSource {
	c := vsphereConnect(a)
	// "--vm NAME?power=on" starts the VM first (to rehearse a live copy on a
	// spare VM); "?power=off" turns it off again and exits.
	ref, power := a.vm, ""
	if i := strings.Index(ref, "?power="); i >= 0 {
		ref, power = ref[:i], ref[i+7:]
	}
	vm, err := c.FindVM(ref, a.name)
	if err != nil {
		fatal("%s%v", endMark(err), err)
	}
	switch power {
	case "on":
		logf("powering on %q", vm.Name)
		if err := c.PowerOn(vm.Ref, 5*time.Minute); err != nil {
			fatal("%v", err)
		}
		vm.PowerState = "poweredOn"
	case "off":
		logf("powering off %q", vm.Name)
		if err := c.PowerOff(vm.Ref, 5*time.Minute); err != nil {
			fatal("%v", err)
		}
		c.Close()
		os.Exit(0)
	}
	logf("vSphere %s (%s): VM %q is %s", a.vsphere, c.About().FullName, vm.Name, vm.PowerState)
	var ps *passSource
	var unmerged atomic.Bool // the last copy left the VM's disks unmerged
	owes := func(err error) error {
		var le *vmware.LeftError
		if errors.As(err, &le) && le.Disks {
			unmerged.Store(true)
		}
		return err
	}
	// The start list of its host (vmware.OffStartList).
	offList := func() {
		if level, said, f := offListSaid(vm.Name, c.OffStartList(vm.Ref)); said != "" {
			tl().Event(level, "power.source-off", said, f)
		}
	}
	backOnList := func() {
		a := c.BackOnStartList(vm.Ref)
		f := trace.F{"vm": vm.Name, "host": a.Host, "was": a.Place}
		if a.Changed {
			f["automatic_start"] = "host list"
			tl().Event(trace.Info, "power.source-on", fmt.Sprintf("VM %q is on the start list of its host %s again (%s)", vm.Name, a.Host, a.Place), f)
		}
		if a.Err != "" {
			tl().Event(trace.Warn, "power.source-on", fmt.Sprintf("VM %q was on the start list of its host before the cutover (%s), and not all of that could be put back (%s): look at the list, and at the VM's notes in vSphere", vm.Name, a.Place, a.Err), f)
		}
	}
	ps = &passSource{
		checkFirst: true,
		name:       vm.Name,
		spaceCfg:   a.spaceDefault(),
		inventory: func() (*inventory.Machine, error) {
			// A datastore of the VM that is under the floor is a note of
			// the inventory: said when the machine is added.
			cfg := ps.spaceCfg
			c.SetSpace(&cfg)
			return c.Inventory(vm.Ref)
		},
		lightLook:  func() (*inventory.Machine, error) { return c.LookAgain(vm.Ref) },
		spaceCheck: func() error { return c.CheckSpace(vm.Ref, ps.spaceCfg, true) },
		refuses: func(q finalAsk) error {
			owner, ownerName, adopt := getReaderOwner()
			return c.WouldRefuse(vm.Ref, vmware.Options{Owner: owner, OwnerName: ownerName, Adopt: adopt, Consolidate: unmerged.Load()}, q.off)
		},
		open: func(tl *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			ps.space, ps.spaceBefore, ps.spaceWord = nil, nil, "snapshot"
			ps.stood.Store(nil)
			// A reader lives for days: the VM may have been started or stopped
			// since it was found (the lab's trail said poweredOff for a VM
			// that was running, 2026-12-03).
			if st, err := c.PowerState(vm.Ref); err == nil {
				vm.PowerState = st
				ps.wasOff = strings.EqualFold(st, "poweredOff")
				ps.notePower(ps.wasOff)
			}
			sp := tl.Step("source.snapshot", trace.F{"vm": vm.Name, "vm_ref": vm.Ref, "power": vm.PowerState, "quiesce": quiesce || a.freeze,
				"cbt": vm.ChangeTracking, "server": c.About().FullName})
			owner, ownerName, adopt := getReaderOwner()
			cfg := ps.spaceCfg
			s, err := c.Open(vm.Ref, vmware.Options{Quiesce: quiesce || a.freeze, EnableCBT: a.vsEnableCBT, IgnoreCBT: a.vsNoCBT || atomic.LoadInt32(&allocDistrust) == 1, SkipUnused: a.vsSkipUnused, Logf: sp.Logf, ResetCBT: ps.resetTracking && !a.vsNoCBT, ResetSaid: func(how string) { ps.trackingReset = how },
				Consolidate: unmerged.Load(), Owner: owner, OwnerName: ownerName, Adopt: adopt, Space: &cfg, HostCopies: ps.hostCopies, Final: ps.final, AskClock: ps.askClock, Full: ps.full,
				Felt: func(warn bool, msg string, f map[string]interface{}) {
					lvl := trace.Info
					if warn {
						lvl = trace.Warn
					}
					tl.Event(lvl, "source.vm-wait", msg, f)
				}})
			if low := asSpaceLow(err); low != nil {
				// Not a failed snapshot: none was asked for. The step that
				// failed is the look at the datastore, with its numbers.
				sp.Skip("no snapshot was taken: a datastore of the VM is short of free space")
				return nil, nil, nil, tl.Step("source.space", spaceFields(low)).End(err)
			}
			if ps.hostClock = wrongClock(err); ps.hostClock != nil {
				sp.Skip("no snapshot was taken: a person is asked about the clock of the VM's host first")
				return nil, nil, nil, tl.Step("source.clock", trace.F{"host": ps.hostClock.Host, "host_time": ps.hostClock.HostTime, "our_time": ps.hostClock.OurTime}).End(err)
			}
			if err != nil {
				return nil, nil, nil, sp.End(owes(err))
			}
			unmerged.Store(false)
			if before := s.SpaceBefore(); len(before) > 0 && s.SnapshotName() != "" {
				ps.space, ps.spaceBefore = s.Space, before
				var free []string
				for _, st := range before {
					free = append(free, fmt.Sprintf("%s: %s free of %s (floor %s)", st.Name, transfer.Human(st.Free), transfer.Human(st.Capacity), transfer.Human(cfg.Floor(st.Capacity))))
				}
				sp.Set("datastores", free)
			}
			for _, n := range s.Machine.Notes {
				sp.Infof("note: %s", n)
			}
			sp.Set("snapshot", s.SnapshotName())
			sp.Set("notes", s.Machine.Notes)
			if s.SnapshotName() == "" {
				sp.Skip("VM is powered off: disks read directly without a snapshot")
			} else {
				sp.End(nil)
			}
			looked := ps.looked
			cleanup := func() error {
				if s.SnapshotName() == "" {
					return s.Close()
				}
				rs := tl.Step("source.snapshot-remove", trace.F{"snapshot": s.SnapshotName()})
				if w := s.Waited(); w != "" {
					rs.Infof("%s", w)
				}
				looked.tell(s.Sound(), []inventory.Left{{Kind: "snapshot", Name: s.SnapshotName()}})
				err := owes(s.Close())
				if st := s.Stood(); st.Longest() > 0 {
					rs.Infof("%s", st)
					rs.Set("made_ms", st.Made)
					rs.Set("gone_ms", st.Gone)
					ps.stood.Store(&st)
				}
				if !ps.final && errors.Is(err, vmware.ErrSnapshotDeleted) {
					// No loss for a copy that is not the last one (passInvalid).
					rs.Warnf("somebody else deleted hcimig's snapshot while the copy read it: what this copy read after that may be newer than the rest. The next copy brings every block written since the snapshot was taken")
					rs.Skip("the snapshot was gone already")
					return nil
				}
				return rs.End(err)
			}
			// A job may copy only some of the VM's disks ("Disks to copy").
			// The other readers applied the choice; this one sent every
			// disk, and the new VM, made for the chosen ones, refused each
			// copy with a reason that pointed at a grown or added disk.
			m, sd, perr := pickForJob(s.Machine, s.Disks, disks, cleanup)
			if perr != nil {
				return nil, nil, nil, perr
			}
			return m, sd, cleanup, nil
		},
		shutdown: func(still stillFunc) (string, error) {
			logf("shutting down source VM %q", vm.Name)
			cut, err := c.Shutdown(vm.Ref, offUsual, 5*time.Minute, still)
			if err == nil {
				offList()
			}
			return cut, err
		},
		load: func() (platform.Load, error) { return c.Load(vm.Ref) },
		cut:  func() (bool, error) { return c.CutPower(vm.Ref, 5*time.Minute) },
		isOff: func() (bool, error) {
			st, err := c.PowerState(vm.Ref)
			return st == "poweredOff", err
		},
		look: func() (*manager.SourceLook, error) {
			l, err := c.Look(vm.Ref)
			if err != nil {
				return nil, err
			}
			return &manager.SourceLook{On: l.State != "poweredOff", State: l.State, Since: l.Boot, Cards: true, CardsOn: l.CardsOn}, nil
		},
		tidy: func(sp *trace.Span, left []inventory.Left) ([]inventory.Left, error) {
			stay, err := c.RemoveLeft(vm.Ref, left, sp.Logf)
			if len(stay) == 0 {
				unmerged.Store(false) // what needs merging from now on is another program's
			}
			return stay, err
		},
		start: func() error {
			logf("starting source VM %q again", vm.Name)
			backOnList()
			return c.PowerOn(vm.Ref, 5*time.Minute)
		},
		staysOff:   offList,
		worksAgain: backOnList,
		// "Connected" and "Connect at power on" are switched off on every
		// network card; each card stays on its port group.
		disconnect: func() (string, []manager.NetCard, error) {
			logf("disconnecting the network cards of source VM %q (each stays on its port group)", vm.Name)
			was, err := c.DisconnectNICs(vm.Ref, 5*time.Minute)
			if err != nil {
				return "", nil, err
			}
			if len(was) == 0 {
				return "no network card was connected", nil, nil
			}
			var labels []string
			var cards []manager.NetCard
			for _, w := range was {
				labels = append(labels, w.Label)
				cards = append(cards, manager.NetCard{ID: w.Key, Name: w.Label, Was: fmt.Sprintf("start=%v conn=%v", w.Start, w.Conn)})
			}
			return "disconnected, each still on its network: " + strings.Join(labels, "; ") + ". To go back: tick Connected and Connect at power on again in the VM's settings", cards, nil
		},
		reconnect: func(cards []manager.NetCard) (string, error) {
			logf("connecting the network cards of source VM %q again", vm.Name)
			var was []vmware.NICState
			for _, k := range cards {
				was = append(was, vmware.NICState{Key: k.ID, Label: k.Name, Start: !strings.Contains(k.Was, "start=false"), Conn: !strings.Contains(k.Was, "conn=false")})
			}
			done, err := c.RestoreNICs(vm.Ref, was, 5*time.Minute)
			if err != nil {
				return "", err
			}
			if len(done) == 0 {
				return "every card hcimig had disconnected is connected already", nil
			}
			return "connected again as before: " + strings.Join(done, "; "), nil
		},
	}
	return ps
}

// storesOption tells the adaptation that the copy left stores of shadow
// copies unread, and how many (finalize.sh, win_dead_stores).
const storesOption = "shadow_stores_not_read"
