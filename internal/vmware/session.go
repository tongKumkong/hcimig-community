package vmware

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/spaceguard"
	"hcimig/internal/transfer"
	"hcimig/internal/vmware/nfc"
)

// SnapshotPrefix starts the name of every snapshot this package takes, so a
// snapshot left behind by a crashed run can be recognized and removed.
const SnapshotPrefix = "hcimig-"

// Options controls Open.
type Options struct {
	// Quiesce asks VMware Tools to flush the guest file systems (VSS on
	// Windows) for the snapshot. Without Tools the snapshot is taken
	// crash-consistent and a note is added to Machine.Notes.
	Quiesce bool
	// EnableCBT turns on changed-block tracking before the snapshot when it
	// is off (ReconfigVM). CBT lets unallocated areas be skipped.
	EnableCBT bool
	// ResetCBT starts changed-block tracking anew before this pass's
	// snapshot (resetTracking): ordered by a person, because the tracking of
	// this VM no longer answers. A running VM only. ResetSaid is told what
	// became of it ("done", or why not) also when Open fails after it: it is
	// not to be done a second time.
	ResetCBT  bool
	ResetSaid func(string)
	// IgnoreCBT reads every byte even when CBT could tell what is allocated.
	IgnoreCBT bool
	// SkipUnused: areas that changed-block tracking reports as never written
	// (change id "*") are not read. Off unless asked for: on the lab
	// (2026-12-02, vCenter 6.7, a powered-off Windows VM whose tracking had
	// just been switched on) that list called areas unused that held data.
	// The sender reads a sample of such areas and stops trusting a list it
	// catches, but a list that is wrong in a few places can pass the sample.
	// What changed between two copies (a real change id) does not depend on
	// this.
	SkipUnused bool
	// SnapshotName overrides the default "hcimig-<UTC timestamp>". It is
	// prefixed with "hcimig-" if it does not start with it.
	SnapshotName string
	// Owner: the id of the manager this reader works for (owner.go); its
	// snapshots are named hcimig-m<Owner>-..., and only its own leftovers
	// (and those of Adopt) are removed. OwnerName goes in the description.
	// "" reads as before ids existed: then every hcimig- snapshot with an
	// id is another manager's.
	Owner, OwnerName string
	Adopt            []string
	// TaskTimeout bounds snapshot creation and other tasks (default 30m);
	// snapshot removal gets four times as long (consolidation of a large
	// delta takes time).
	TaskTimeout time.Duration
	Logf        func(format string, args ...interface{})
	// Space: the free space kept on the datastores the snapshot grows on
	// (internal/spaceguard). Set: no snapshot is taken while one of them
	// is under the floor (a *spaceguard.LowError), and Session.Space reads
	// them while the snapshot is held. nil: nothing is looked at.
	Space *spaceguard.Config
	// HostCopies: how many copies read from the VM's host while this one
	// does, this one with it; they share the host's NFC memory (nfcread.go).
	// 0: not known.
	HostCopies int
	// Final: this is the final copy of a cutover (the refusal's advice).
	Final bool
	// Felt gets what belongs into the record about the VM's own wait for its
	// disks while the copy reads (vmwait.go); warn: a person may want to act.
	// nil: it goes to Logf.
	Felt func(warn bool, msg string, f map[string]interface{})
	// Full, asked again and again: the copy gives way to nobody at this moment,
	// so not to the VM's own reads and writes either. nil: it always gives way.
	Full func() bool
	// Consolidate: this reader's last session of the VM left its disks
	// unmerged (LeftError.Disks): VMware is asked again first. Never for a
	// VM that needs it for another reason: that is its owner's to do.
	Consolidate bool
	// AskClock: a running VM whose host's clock is wrong is not copied, and
	// nothing is done to it, before a person has decided (*ClockError,
	// hostclock.go). false: the copy says so and goes on.
	AskClock bool
}

// Session is an opened VM: disks ready to read and, for a running VM, the
// snapshot that freezes them. Close must always be called.
type Session struct {
	Machine *inventory.Machine
	Disks   []transfer.SourceDisk

	c        *Client
	vm       moRef
	snapName string
	snap     moRef
	taken    bool // CreateSnapshot was sent (even if its result is unknown)
	timeout  time.Duration
	logf     func(format string, args ...interface{})
	// owner, ownerName: the manager (Options.Owner).
	owner, ownerName string

	closed    int32
	closeOnce sync.Once
	// done is closed when the session is closed: reads in flight end at
	// once, without retrying against the snapshot being removed.
	done     chan struct{}
	closeErr error
	// unsound: what Sound found, once.
	soundOnce sync.Once
	unsound   error
	// nfc: the disks read over NFC, closed before the snapshot goes.
	nfc   *nfcPass
	final bool // Options.Final
	// info: the VM as Open read it; space, spaceBefore: the free space of
	// the datastores its snapshot grows on (space.go).
	info        *vmInfo
	space       spaceState
	spaceBefore []spaceguard.Store
	// trackingReset: what came of Options.ResetCBT ("" when not asked for).
	trackingReset string
	// read: Open went through, so the disks were read from the snapshot.
	read bool
	// began: the server's clock when Open began; hostDoubt: why tracking is
	// not trusted on the VM's host; reverted: revertedSince's answers
	// (recorddoubt.go).
	began, hostDoubt string
	// beside: the snapshot beside which the tracking was switched on
	// (trackedLater). frozen: the disks as hcimig's snapshot holds them.
	beside string
	frozen []vdisk
	// holder: another VM that uses a disk of this one (Holders), looked for
	// once when the tracking cannot be read.
	holder     string
	holderOnce sync.Once
	revertMu   sync.Mutex
	reverted   map[string]revertAnswer
	// usualWait: how long the VM's own reads and writes took before the
	// snapshot, waited: at each look since; eased: how much the copy holds
	// back for them, readTook: what one of its reads takes, in ns (vmwait.go).
	usualWait vmWait
	full      func() bool // Options.Full
	waitMu    sync.Mutex
	waited    []vmWait
	eased     atomic.Int32
	readTook  atomic.Int64
	// log: the VM's own log, nil for a copy that does not look at it; stood: how
	// long the VM stood still for this copy by its word (stood.go).
	log   *vmLog
	stood platform.Stood
}

// TrackingReset: "done" when this session had VMware start changed-block
// tracking anew, or why it did not; "" when it was not asked to.
func (s *Session) TrackingReset() string { return s.trackingReset }

// Snapshot is the managed object id of the session snapshot ("" for a cold
// read of a powered-off VM).
// cbtMinHW: changed-block tracking exists from virtual hardware version 7
// (ESX 4.0) on.
const cbtMinHW = 7

func (s *Session) Snapshot() string { return s.snap.Value }

// SnapshotName is the name of the session snapshot ("" if none).
func (s *Session) SnapshotName() string {
	if !s.taken {
		return ""
	}
	return s.snapName
}

// prefix: the start of this reader's snapshot names.
func (s *Session) prefix() string {
	if s.owner == "" {
		return SnapshotPrefix
	}
	return SnapshotPrefix + "m" + s.owner + "-"
}

// Sound ends the reading and says what makes this copy worthless: hcimig's
// snapshot was deleted while the copy read it, or its files were merged
// (ErrSnapshotDeleted). nil: nothing does. Close, which removes the snapshot and
// can take long over that, goes by the same look.
func (s *Session) Sound() error {
	s.soundOnce.Do(func() {
		atomic.StoreInt32(&s.closed, 1)
		if s.done != nil {
			close(s.done)
		}
		if s.nfc != nil {
			s.nfc.close()
		}
		if !s.taken || !s.read {
			return
		}
		if s.deleted() {
			s.unsound = ErrSnapshotDeleted
		} else {
			s.unsound = s.merged()
		}
	})
	return s.unsound
}

// Close removes the snapshot (consolidating the delta into the base disk)
// and makes further reads fail. It is idempotent and always tries to remove
// the snapshot, even after errors; it retries a few times because a leaked
// snapshot on a production VM keeps growing.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		gone := s.Sound()
		if s.taken {
			if s.read {
				s.log.mark()
			}
			s.closeErr = s.removeSnapshot()
			if s.read {
				s.noteGone()
			}
			if s.closeErr == nil {
				s.closeErr = gone
			}
		}
	})
	return s.closeErr
}

func (s *Session) removeSnapshot() error {
	ref := s.snap
	for attempt := 0; ref.Value == ""; attempt++ {
		// The create task's result was never seen: find the snapshot by its
		// unique name.
		ctx, cancel := ctxTimeout(5 * time.Minute)
		v, err := s.c.vmInfo(ctx, s.vm.Value)
		cancel()
		if err != nil {
			s.logf("vmware: looking for snapshot %q failed (attempt %d): %v", s.snapName, attempt+1, err)
			if attempt == len(tidyWaits) {
				return &LeftError{VM: s.vm.Value, Snapshot: s.snapName, Err: err}
			}
			time.Sleep(s.c.backoff * tidyWaits[attempt])
			continue
		}
		for _, sn := range v.Snapshots {
			if sn.Name == s.snapName {
				ref = sn.Ref
			}
		}
		if ref.Value == "" {
			s.logf("vmware: snapshot %q of %s was never created; nothing to remove", s.snapName, s.vm.Value)
			return nil
		}
	}
	err := s.c.removeSnapshot(s.vm, ref, s.snapName, 4*s.timeout, s.logf)
	if err == nil || disksLeft(err) {
		s.snap = moRef{}
	}
	return err
}

// tidyWaits: the pauses between two tries to remove a snapshot, and to have
// the disks merged, in units of Client.backoff (half a second): 2 s to 2 min,
// about 4 minutes in all. What stands in the way is mostly a file that
// another program still holds open (a backup proxy, a read that has just
// ended) or another task of the VM, and passes.
var tidyWaits = []time.Duration{4, 20, 60, 120, 240}

// LeftError: something of hcimig's snapshot stays on the VM.
type LeftError struct {
	VM, Snapshot string // Snapshot "": the last session's
	// Disks: the snapshot is gone, but VMware could not merge the disks: the
	// VM still runs on delta files.
	Disks bool
	// Holder: which other VM uses a disk of this one (Holders); "": none, or
	// nothing pointed to one.
	Holder string
	Err    error
}

func (e *LeftError) Error() string {
	if e.Disks {
		snap := "the last copy's snapshot"
		if e.Snapshot != "" {
			snap = fmt.Sprintf("snapshot %q", e.Snapshot)
		}
		return fmt.Sprintf("vmware: %s of VM %s is removed, but VMware could not consolidate the VM's disks: it runs on delta files that keep growing, and is not copied until they are merged. "+
			"hcimig tries again by itself. To do it yourself: the VM in vSphere, Snapshots, Consolidate. Why: %s", snap, e.VM, e.Why())
	}
	return fmt.Sprintf("vmware: the snapshot %q of VM %s was not removed. hcimig tries again by itself. To do it yourself, delete it in vSphere. Why: %s", e.Snapshot, e.VM, e.Why())
}

// Why is the reason alone, the VM that holds a file first: the manager shows
// it beside the name of what stays, and cuts what is long.
func (e *LeftError) Why() string {
	if e.Holder == "" {
		return e.Err.Error()
	}
	return e.Holder + ". If that VM is a backup proxy that no longer reads the disk, take the disk off it in vSphere, but do not delete the disk's files. VMware says: " + e.Err.Error()
}

func (e *LeftError) Unwrap() error { return e.Err }

// disksLeft: err says that the snapshot is gone and the disks are not merged.
func disksLeft(err error) bool {
	var le *LeftError
	return errors.As(err, &le) && le.Disks
}

// removeSnapshot removes one snapshot and has VMware merge the disks if it
// says that they still need it. The error, if any, is a *LeftError.
func (c *Client) removeSnapshot(vm, snap moRef, name string, timeout time.Duration, logf func(string, ...interface{})) error {
	if timeout <= 0 {
		timeout = 2 * time.Hour
	}
	for attempt := 0; ; attempt++ {
		_, err := c.runTask("RemoveSnapshot_Task", snap.xml("_this")+tag("removeChildren", "false")+tag("consolidate", "true"),
			fmt.Sprintf("removing snapshot %q", name), timeout)
		// A removal that failed at merging the disks has taken the snapshot
		// off the VM all the same: the next try does not find it.
		if err == nil || IsFault(err, "ManagedObjectNotFound") {
			break
		}
		logf("vmware: removing snapshot %q failed (attempt %d): %v", name, attempt+1, err)
		if attempt == len(tidyWaits) {
			return c.leftOver(LeftError{VM: vm.Value, Snapshot: name, Err: err})
		}
		time.Sleep(c.backoff * tidyWaits[attempt])
	}
	if err := c.consolidate(vm, timeout, logf); err != nil {
		return c.leftOver(LeftError{VM: vm.Value, Snapshot: name, Disks: true, Err: err})
	}
	logf("vmware: removed snapshot %q of %s", name, vm.Value)
	return nil
}

// consolidate has VMware merge the VM's disks when it says that they need it.
func (c *Client) consolidate(vm moRef, timeout time.Duration, logf func(string, ...interface{})) error {
	for attempt := 0; ; attempt++ {
		need, err := c.needsConsolidation(vm)
		if err != nil {
			// Also a server older than the question (vSphere 5.0).
			logf("vmware: could not ask whether the disks of %s need consolidation: %v", vm.Value, err)
			return nil
		}
		if !need {
			return nil
		}
		logf("vmware: %s needs disk consolidation, running it (attempt %d)", vm.Value, attempt+1)
		if _, err = c.runTask("ConsolidateVMDisks_Task", vm.xml("_this"), "consolidating disks", timeout); err == nil {
			return nil
		}
		logf("vmware: consolidating the disks of %s failed (attempt %d): %v", vm.Value, attempt+1, err)
		if attempt == len(tidyWaits) {
			return err
		}
		time.Sleep(c.backoff * tidyWaits[attempt])
	}
}

func (c *Client) needsConsolidation(vm moRef) (bool, error) {
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	p, err := c.props(ctx, vm, "runtime.consolidationNeeded")
	if err != nil {
		return false, err
	}
	return p["runtime.consolidationNeeded"].bool(), nil
}

// quiesceFailure reports a snapshot error that a retry without quiescing
// may avoid (no or stopped VMware Tools, or a failing guest freeze).
func quiesceFailure(err error) bool {
	if IsFault(err, "ToolsUnavailable", "ApplicationQuiesceFault", "ToolsInstallationInProgress", "GuestOperationsUnavailable") {
		return true
	}
	l := strings.ToLower(err.Error())
	return strings.Contains(l, "quiesc") || strings.Contains(l, "vmware tools")
}

// snapshotsOf gives hcimig's own leftovers from a crashed run, which Open
// removes, and why the VM is not read now: another manager's copy, or a
// backup's snapshot. A snapshot that was made to stay is no reason: it is left
// alone, and hcimig's own goes on top of it (standing).
func (o Options) snapshotsOf(v *vmInfo) (ours []snapInfo, err error) {
	mine := map[string]bool{o.Owner: true, "": true} // "": names from before ids, leftovers of anyone
	for _, a := range o.Adopt {
		mine[a] = true
	}
	for _, sn := range v.Snapshots {
		if !strings.HasPrefix(sn.Name, SnapshotPrefix) {
			continue
		}
		if id := SnapshotOwner(sn.Name); !mine[id] {
			// Another manager's: it copies this VM now. Nothing is removed.
			return nil, &OtherManagerError{VM: v.Name, Snapshot: sn.Name, Owner: id, OwnerName: ownerNameIn(sn.Desc)}
		}
		ours = append(ours, sn)
	}
	return ours, v.backupAtWork()
}

// foreign: the VM's snapshots that are not hcimig's.
func (v *vmInfo) foreign() (l []snapInfo) {
	for _, sn := range v.Snapshots {
		if !strings.HasPrefix(sn.Name, SnapshotPrefix) {
			l = append(l, sn)
		}
	}
	return l
}

// onlyOurs: the VM has snapshots, and all of them are hcimig's.
func (v *vmInfo) onlyOurs() bool { return len(v.Snapshots) > 0 && len(v.foreign()) == 0 }

// standing says what the VM's disks are built on that was made to stay: a
// snapshot, or the VM a linked clone was made of; "". Such a VM is read over
// NFC, whose host opens a file of a snapshot chain by its name and gives the
// disk as the guest saw it there. Nothing of the chain is removed, merged or
// renamed.
//
// Change tracking is not switched on for it, and not off and on: tracking that
// begins on top of a snapshot leaves writes out without an error (VMware wants
// a VM without snapshots for it).
func (v *vmInfo) standing() string {
	if l := v.foreign(); len(l) > 0 {
		var names []string
		for _, sn := range l {
			names = append(names, strconv.Quote(sn.Name))
		}
		return "the VM has a snapshot that is not hcimig's (" + strings.Join(names, ", ") + ")"
	}
	for _, d := range v.Devices.disks {
		if d.HasParent {
			return "the VM is a linked clone, or runs on the files of a snapshot that is not in its list"
		}
	}
	return ""
}

// unreadable says why the VM's disks cannot be read, nil when they can.
func (c *Client) unreadable(ctx context.Context, v *vmInfo, running bool) error {
	if len(v.Devices.disks) == 0 {
		return fmt.Errorf("vmware: VM %q has no virtual disks", v.Name)
	}
	var probs, delta []string
	for _, d := range v.Devices.disks {
		if d.HasParent {
			delta = append(delta, d.FileName)
		}
		if p := v.diskProblem(d, running); p != "" {
			probs = append(probs, fmt.Sprintf("disk %q (%s) %s", d.Label, d.FileName, p))
		}
	}
	if len(delta) > 0 || !running {
		if doing := c.atWork(ctx, v, true); doing != "" {
			return held(v.Name, doing)
		}
	}
	if len(delta) > 0 {
		// Not read as a chain that stays: hcimig would have VMware merge what
		// is not its own when it removes its snapshot.
		if need, err := c.needsConsolidation(v.Ref); err == nil && need {
			return fmt.Errorf("%w. If nothing will merge them, on the VM in vSphere: Snapshots, Consolidate:\n  %s", held(v.Name, "a snapshot of it was removed (by a backup, for one) and VMware has not merged "+
				"its files yet; a backup product mostly has it tried again"), strings.Join(delta, "\n  "))
		}
	}
	if len(probs) > 0 {
		return fmt.Errorf("vmware: VM %q cannot be read agentlessly:\n  %s", v.Name, strings.Join(probs, "\n  "))
	}
	if err := c.noWay(ctx, v); err != nil {
		return fmt.Errorf("vmware: VM %q cannot be read agentlessly: %w", v.Name, err)
	}
	return nil
}

// WouldRefuse says why Open would refuse the VM as it is now, nil when it
// would not (or when it cannot be asked: Open says it then). off: the VM is
// going to be shut down first. Asked before anything is done to the source
// for a cutover, so that it does not go off for a final copy that cannot
// begin. Nothing is changed.
func (c *Client) WouldRefuse(vm string, o Options, off bool) error {
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	v, err := c.vmInfo(ctx, vm)
	if err != nil {
		return nil
	}
	ours, err := o.snapshotsOf(v)
	if err != nil {
		return err
	}
	cold := v.Power == "poweredOff" || off
	if doing := c.atWork(ctx, v, cold); doing != "" {
		return held(v.Name, doing)
	}
	if v.NoSnapshot && !cold {
		return held(v.Name, "vSphere has the call that takes a snapshot switched off for it, as a backup product does it while it works")
	}
	if len(ours) > 0 || o.Consolidate {
		return nil // Open tidies up first; until then the disks are not as it will read them
	}
	return c.unreadable(ctx, v, !cold)
}

// youngSnapshot: a snapshot this young is taken as another program's that
// goes away by itself (a backup in progress); an older one was made to stay.
const youngSnapshot = 24 * time.Hour

// young: sn is less than a day old by the clock that dated it, the server's: the
// clock of the computer that reads can be wrong. A snapshot dated further ahead
// was made while the server's clock was wrong; it would not get old for months.
func (v *vmInfo) young(sn snapInfo) bool {
	now := v.Now
	if now.IsZero() {
		now = time.Now() // the server does not say
	}
	age := now.Sub(sn.Created)
	return !sn.Created.IsZero() && age <= youngSnapshot && age >= -youngSnapshot
}

// backupAtWork: one of the snapshots that are not hcimig's is so young that a
// backup is taken to be at work; nil when there is none.
func (v *vmInfo) backupAtWork() error {
	for _, sn := range v.foreign() {
		if v.young(sn) {
			return fmt.Errorf("vmware: "+transfer.HeldText+": VM %q has a snapshot that is not hcimig's (%q, taken %s UTC), as a backup makes one while it runs. Nothing was read. "+
				"If nothing is running that will remove it, delete it in vSphere, or let it get a day old: then the VM is copied with the snapshot left as it is", v.Name, sn.Name, sn.Created.UTC().Format("2006-01-02 15:04"))
		}
	}
	return nil
}

// frozenDisks reads which files hcimig's own snapshot froze, and their change
// ids. It is asked again when the question fails: without the answer nobody
// knows what is about to be read.
func (s *Session) frozenDisks() ([]vdisk, error) {
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(s.c.backoff << uint(attempt))
		}
		ctx, cancel := ctxTimeout(5 * time.Minute)
		var p map[string]*node
		p, err = s.c.props(ctx, s.snap, "config.hardware.device")
		cancel()
		if err == nil && p["config.hardware.device"] != nil {
			return parseDevices(p["config.hardware.device"].Kids).disks, nil
		}
		if err == nil {
			err = errors.New("the answer holds no disks")
		}
		if IsFault(err, "ManagedObjectNotFound") {
			break // deleted meanwhile: asking again does not bring it back
		}
	}
	return nil, fmt.Errorf("vmware: which files snapshot %q froze could not be read, so nothing is copied from them: %w", s.snapName, err)
}

// sameFrozen checks that what hcimig's snapshot froze is what is about to be
// read: the disk files the VM ran on when it was looked at.
//
// Between that look and the snapshot lie seconds. When another program's
// snapshot (a backup's) is finished in them, the VM writes to a new file from
// then on: the file hcimig noted is as old as that snapshot, while the change
// ids are those of hcimig's own, later one. What was written in between was
// in no copy, and no later copy asked for it, without a word (found
// 2026-12-24 with the tests' vCenter).
func sameFrozen(vm string, noted, frozen []vdisk) error {
	file := map[int32]string{}
	for _, d := range frozen {
		file[d.Key] = d.FileName
	}
	for _, d := range noted {
		f, ok := file[d.Key]
		if !ok {
			return fmt.Errorf("vmware: disk %q of VM %q is not in hcimig's snapshot: the VM's disks were changed in the same moment. Nothing was read; copy it again", d.Label, vm)
		}
		if f != d.FileName {
			return fmt.Errorf("vmware: "+transfer.HeldText+": VM %q was given other disk files in the same seconds as hcimig took its snapshot (disk %q: %s, then %s), as a backup's snapshot does it. Nothing was read, and hcimig's snapshot is removed again",
				vm, d.Label, d.FileName, f)
		}
	}
	if len(frozen) != len(noted) {
		return fmt.Errorf("vmware: VM %q has %d disks in hcimig's snapshot and had %d just before: its disks were changed in the same moment. Nothing was read; copy it again", vm, len(frozen), len(noted))
	}
	return nil
}

// ErrSnapshotDeleted is returned by Session.Close when somebody else removed
// hcimig's snapshot while the copy read it: VMware then merged what the VM
// had written since into the very files that were being read. The next copy
// brings those blocks (VMware's record names them); a final copy has none
// after it.
var ErrSnapshotDeleted = errors.New("vmware: hcimig's snapshot was deleted by somebody else while its disks were being read; this copy is not consistent, run it again")

// mergedError is an ErrSnapshotDeleted of a snapshot below hcimig's.
type mergedError string

func (e mergedError) Error() string {
	return "vmware: a snapshot below hcimig's was deleted by somebody else while the disks were being read (" + string(e) + "); this copy is not consistent, run it again"
}

func (e mergedError) Is(t error) bool { return t == ErrSnapshotDeleted }

// merged: the files that hcimig's snapshot froze are others now. On a VM that
// has a snapshot of its owner below hcimig's, its deletion merges them, and
// the name that was being read is free: the next snapshot gives it to a file
// the VM writes. nil also when VMware cannot be asked.
func (s *Session) merged() error {
	if s.info == nil || s.info.standing() == "" {
		return nil
	}
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	p, err := s.c.props(ctx, s.snap, "config.hardware.device")
	if err != nil || p["config.hardware.device"] == nil {
		return nil
	}
	now := map[int32]string{}
	for _, d := range parseDevices(p["config.hardware.device"].Kids).disks {
		now[d.Key] = d.FileName
	}
	for _, d := range s.frozen {
		if f := now[d.Key]; f != d.FileName {
			return mergedError(fmt.Sprintf("%s was read from %s and is %s now", d.Label, d.FileName, f))
		}
	}
	return nil
}

// deleted: hcimig's snapshot is not on the VM any more, although this session
// did not remove it. false when VMware cannot be asked: Close goes on then.
func (s *Session) deleted() bool {
	if s.snap.Value == "" {
		return false
	}
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	p, err := s.c.props(ctx, s.vm, "snapshot", "name")
	if err != nil || p["name"].str() == "" {
		return false
	}
	var there []snapInfo
	if t := p["snapshot"]; t != nil {
		walkSnapshots(t.children("rootSnapshotList"), &there)
	}
	for _, sn := range there {
		if sn.Ref.Value == s.snap.Value {
			return false
		}
	}
	return true
}

// Open prepares a VM for one pass. A powered-off VM without snapshots is
// read directly; a running VM gets a temporary snapshot whose frozen base
// disks are read and which Close removes.
func (c *Client) Open(vm string, o Options) (*Session, error) {
	if o.TaskTimeout <= 0 {
		o.TaskTimeout = 30 * time.Minute
	}
	logf := o.Logf
	if logf == nil {
		logf = c.logf
	}
	s := &Session{c: c, vm: vmRef(vm), timeout: o.TaskTimeout, logf: logf, owner: o.Owner, ownerName: o.OwnerName, full: o.Full, done: make(chan struct{})}
	ok := false
	defer func() {
		if s.trackingReset != "" && o.ResetSaid != nil {
			o.ResetSaid(s.trackingReset)
		}
		if !ok {
			if err := s.Close(); err != nil {
				logf("%v", err)
			}
		}
	}()
	ctx, cancel := ctxTimeout(10 * time.Minute)
	defer cancel()

	v, err := c.vmInfo(ctx, vm)
	if err != nil {
		return nil, err
	}
	ours, err := o.snapshotsOf(v)
	if err != nil {
		return nil, err
	}
	// Before anything is taken away: that sets the clock as well.
	clock := c.hostClock(ctx, v)
	if clock != nil && o.AskClock {
		if err := c.WouldRefuse(vm, o, false); err != nil {
			return nil, err
		}
		return nil, &ClockError{VM: v.Name, Clock: *clock}
	}
	for _, sn := range ours {
		logf("vmware: removing leftover snapshot %q of %q from an earlier run", sn.Name, v.Name)
		if err := c.removeSnapshot(s.vm, sn.Ref, sn.Name, 4*o.TaskTimeout, logf); err != nil {
			return nil, busyFault(v.Name, "a snapshot left by an earlier copy could not be removed", fmt.Errorf("vmware: removing leftover snapshot %q of %q: %w", sn.Name, v.Name, err))
		}
	}
	if o.Consolidate && len(ours) == 0 {
		logf("vmware: the disks of %q were left unmerged by the last copy: VMware is asked again", v.Name)
		if err := c.consolidate(s.vm, 4*o.TaskTimeout, logf); err != nil {
			// Somebody holds a file, or merges by himself: it passes.
			return nil, fmt.Errorf("%w. %w", held(v.Name, "the disks left by the last copy could not be merged yet"), c.leftOver(LeftError{VM: s.vm.Value, Disks: true, Err: err}))
		}
	}
	if len(ours) > 0 || o.Consolidate {
		ctx2, cancel2 := ctxTimeout(10 * time.Minute)
		v, err = c.vmInfo(ctx2, vm)
		cancel2()
		if err != nil {
			return nil, err
		}
		if ours, err = o.snapshotsOf(v); err != nil {
			return nil, err // another program's was taken meanwhile
		}
		if len(ours) > 0 {
			return nil, fmt.Errorf("vmware: VM %q still has %d snapshot(s) of hcimig after removing leftovers", v.Name, len(ours))
		}
	}
	running := v.Power != "poweredOff"
	if err := c.unreadable(ctx, v, running); err != nil {
		return nil, err
	}

	m, vdisks := v.machine()
	m.Notes = nil
	if clock != nil {
		m.Notes = append(m.Notes, clock.String()+". VMware Tools can set the clock of this VM to its host's time when the snapshot of a copy is taken and again when it is removed. "+clockCure)
	}
	standing := v.standing()
	if standing != "" {
		m.Notes = append(m.Notes, standing+": its disks are read as they are now, over the host's NFC service, and what is there stays untouched")
	}
	if (o.EnableCBT || v.CBT) && !o.IgnoreCBT && !v.Template {
		s.hostDoubt = v.hostDoubt()
		s.beside = c.trackedLater(ctx, v)
		s.began = c.serverTime(ctx)
	}
	if o.EnableCBT && !v.CBT && s.hostDoubt != "" {
		m.Notes = append(m.Notes, "changed-block tracking was not switched on, nothing was changed on the VM: "+s.hostDoubt)
	} else if o.EnableCBT && !v.CBT && !v.Template && standing != "" {
		m.Notes = append(m.Notes, "changed-block tracking was not switched on, because "+standing+" and VMware's record leaves writes out when it begins then: every copy compares the whole disks and sends what differs "+
			"(it takes longer, nothing is lost). Nothing was changed on the VM")
	} else if o.EnableCBT && !v.CBT && !v.Template && v.HW > 0 && v.HW < cbtMinHW {
		// Said before anything is tried: VMware refuses the setting on such
		// a VM, and the refusal alone ("could not enable ...") does not say
		// why or what it costs.
		m.Notes = append(m.Notes, fmt.Sprintf("this VM's virtual hardware is version %d: VMware keeps its record of changed blocks only from version %d on, "+
			"so every copy compares the whole disks and sends what differs (it takes longer, nothing is lost). Nothing was changed on the VM", v.HW, cbtMinHW))
	} else if o.EnableCBT && !v.CBT && !v.Template {
		logf("vmware: enabling changed-block tracking on %q", v.Name)
		if _, err := c.runTask("ReconfigVM_Task", s.vm.xml("_this")+"<spec>"+tag("changeTrackingEnabled", "true")+"</spec>",
			"enabling changed-block tracking", o.TaskTimeout); err != nil {
			m.Notes = append(m.Notes, "could not enable changed-block tracking: "+err.Error())
		} else {
			v.CBT = true
			m.Notes = append(m.Notes, "changed-block tracking was enabled on the VM")
		}
	}

	skipUnused := o.SkipUnused && standing == "" // its list of areas in use is not relied on for a chain
	if !running && v.CBT && !o.IgnoreCBT && skipUnused && !v.Template {
		// A powered-off VM answers questions about its tracked areas only
		// once its tracking files exist, and VMware makes them when the VM
		// is started or a snapshot is taken. Tracking that was switched on
		// while the VM was off has none: the question fails (FileFault), and
		// every empty area of the disk would be read (lab, 2026-12-02: 60 GiB
		// read for 15 GiB of data). A snapshot, removed at once, makes them.
		key := v.Devices.disks[0].Key
		if err := c.trackingAnswers(s.vm, key); err != nil && IsFault(err, "FileFault") {
			logf("vmware: %q is powered off and its change tracking has no files yet (%v): taking and removing a snapshot to create them", v.Name, err)
			s.snapName = s.prefix() + "tracking-" + time.Now().UTC().Format("20060102T150405Z")
			cerr := s.createSnapshot(false)
			if cerr == nil {
				cerr = s.removeSnapshot()
			} else if rerr := s.removeSnapshot(); rerr != nil {
				return nil, rerr // a half-made snapshot must not stay
			}
			s.snap, s.snapName, s.taken = moRef{}, "", false
			if cerr != nil {
				m.Notes = append(m.Notes, "change tracking has no files yet and they could not be created ("+cerr.Error()+"): empty disk areas are read too")
			} else {
				// The change ids are new now.
				ctx2, cancel2 := ctxTimeout(10 * time.Minute)
				v2, err := c.vmInfo(ctx2, vm)
				cancel2()
				if err != nil {
					return nil, err
				}
				if left, err := o.snapshotsOf(v2); err != nil {
					return nil, err
				} else if len(left) > 0 {
					return nil, fmt.Errorf("vmware: VM %q still has a snapshot after the tracking files were created", v.Name)
				}
				notes := m.Notes
				v = v2
				m, vdisks = v.machine()
				m.Notes = notes
				if err := c.trackingAnswers(s.vm, key); err != nil {
					m.Notes = append(m.Notes, "change tracking still does not answer after a snapshot was taken and removed ("+err.Error()+"): empty disk areas are read too")
				} else {
					m.Notes = append(m.Notes, "change tracking had no files yet: a snapshot was taken and removed to create them")
				}
			}
		}
	}

	if running {
		s.snapName = o.SnapshotName
		if s.snapName == "" {
			s.snapName = s.prefix() + time.Now().UTC().Format("20060102T150405Z")
		} else if !strings.HasPrefix(s.snapName, SnapshotPrefix) {
			s.snapName = s.prefix() + s.snapName
		}
		// The snapshot's delta grows on the datastores of the disks for as
		// long as the copy runs: none is taken while one of them is short
		// of free space (internal/spaceguard). Leftovers of an earlier run
		// were removed above, so what they held is free again.
		if o.Space != nil {
			sctx, scancel := ctxTimeout(2 * time.Minute)
			stores, serr := c.storeSpace(sctx, v, &s.space)
			scancel()
			if serr != nil {
				m.Notes = append(m.Notes, "the free space of the VM's datastores could not be read ("+serr.Error()+"): this copy runs without hcimig's look at it")
			} else if low := spaceguard.CheckBefore(*o.Space, v.Name, stores); low != nil {
				low.Final = o.Final
				return nil, low
			} else {
				s.spaceBefore = stores
			}
		}
		switch {
		case !o.ResetCBT:
		case s.hostDoubt != "":
			s.trackingReset = "it would change nothing: " + s.hostDoubt
		case standing != "":
			s.trackingReset = standing + ", and VMware's record leaves writes out when it begins then"
			if len(v.foreign()) > 0 {
				s.trackingReset += ". Delete that snapshot in vSphere, then order the reset again"
			}
		default:
			if holder := c.Holders(vm); holder != "" {
				// Started anew, it would not answer either.
				s.trackingReset = holder + ". VMware cannot read the tracking of such a disk: take the disk off that VM in vSphere, but do not delete the disk's files; then order the reset again"
			}
		}
		if s.trackingReset != "" {
			m.Notes = append(m.Notes, "changed-block tracking was not reset: "+s.trackingReset)
		} else if o.ResetCBT && !v.Template {
			v2, why, err := s.resetTracking(v, o)
			if err != nil {
				return nil, err
			}
			s.trackingReset = "done"
			if why != "" {
				s.trackingReset = why
				m.Notes = append(m.Notes, "changed-block tracking was not reset: "+why)
			} else {
				m.Notes = append(m.Notes, "changed-block tracking was switched off and on again, as ordered: VMware's record of writes starts anew. The next backup of this VM by a program that uses it reads the whole disks once")
			}
			notes := m.Notes
			v = v2
			m, vdisks = v.machine()
			m.Notes = notes
		}
		quiesce := o.Quiesce
		if quiesce && v.Tools != "" && v.Tools != "guestToolsRunning" {
			quiesce = false
			m.Notes = append(m.Notes, "VMware Tools not running ("+v.Tools+"): snapshot taken without quiescing (crash-consistent)")
		}
		s.usualWait = vmWait{-1, -1}
		if !o.Final {
			wctx, wcancel := ctxTimeout(20 * time.Second)
			if l, err := c.waits(wctx, v.Ref, waitBefore); err == nil {
				s.usualWait = usualWait(l, waitWindow)
			} else {
				logf("vmware: how long the disks of %q take is not known: %v", v.Name, err)
			}
			wcancel()
			s.log = c.logOf(ctx, v)
			s.log.mark()
		}
		err := s.createSnapshot(quiesce)
		if err != nil && quiesce && quiesceFailure(err) {
			logf("vmware: quiesced snapshot failed (%v), retrying without quiescing", err)
			m.Notes = append(m.Notes, "quiesced snapshot failed, taken crash-consistent instead: "+err.Error())
			// The failed attempt may have left a half-made snapshot.
			if cerr := s.Close(); cerr != nil {
				return nil, cerr
			}
			s.soundOnce, s.closeOnce, s.closed, s.taken, s.done = sync.Once{}, sync.Once{}, 0, false, make(chan struct{})
			err = s.createSnapshot(false)
		}
		if err != nil {
			return nil, busyFault(v.Name, "vSphere takes no snapshot of it", err)
		}
		s.stood.Made = s.log.stopped()
		logf("vmware: took snapshot %q (%s) of %q", s.snapName, s.snap.Value, v.Name)
	}

	if !running && o.ResetCBT {
		s.trackingReset = "the VM is powered off: its copies go by the content ids of its disks, not by changed-block tracking"
		m.Notes = append(m.Notes, "changed-block tracking was not reset: "+s.trackingReset)
	}

	// Change ids of the frozen state (snapshot config, or the VM's own for
	// a cold read).
	changeIDs := map[int32]string{}
	for _, d := range vdisks {
		changeIDs[d.Key] = d.ChangeID
	}
	if s.snap.Value != "" {
		frozen, err := s.frozenDisks()
		if err != nil {
			return nil, err
		}
		if err := sameFrozen(v.Name, vdisks, frozen); err != nil {
			return nil, err
		}
		s.frozen = frozen
		for _, d := range frozen {
			changeIDs[d.Key] = d.ChangeID
		}
	}

	// Locate and verify every flat file, and look at its content: partition
	// table, ESP, bootability. An explicit boot order in the VM wins;
	// otherwise the first bootable disk is the boot disk, falling back to
	// disk 0 of the lowest controller.
	explicitBoot := v.BootDiskKey != 0
	s.info, s.final = v, o.Final
	s.nfc = newNFCPass(c, v.Ref, s.done, o.HostCopies)
	disks := make([]*Disk, len(vdisks))
	for i, d := range vdisks {
		dd, err := c.openDisk(v, d, m.Disks[i], s.nfc)
		if err != nil {
			return nil, fmt.Errorf("vmware: VM %q disk %q (%s): %w", v.Name, d.Label, d.FileName, err)
		}
		dd.s, dd.snapshot, dd.changeID = s, s.snap, changeIDs[d.Key]
		dd.tune.key = dd.url // the next pass starts with the number of read requests that worked
		dd.useCBT = v.CBT && !o.IgnoreCBT
		dd.skipUnused = dd.useCBT && skipUnused
		if !running && dd.descCID != "" {
			// Powered off, and the disk's content id is known: this names
			// the content (Disk.StateToken).
			// The descriptor is read fresh at every pass; the id the API
			// reports (d.ContentID) can lag behind it and is not used.
			dd.state = fmt.Sprintf("vmware-off v1|%s|%s|cid=%s|%d", d.FileName, dd.url, dd.descCID, d.Capacity)
		}
		disks[i] = dd
		di := &m.Disks[i]
		look := &lookReader{d: dd, got: map[int64][]byte{}}
		di.Table, di.HasESP, di.Bootable, di.BIOSBoot = inventory.ProbeDisk(look, 512)
		di.Encrypted = inventory.ProbeEncrypted(look, 512)
		if !explicitBoot {
			di.Boot = false
		}
		if n := dd.nfc.Load(); n != nil && i > 0 {
			n.later() // the first is mostly the boot disk, which is read first
		}
	}
	m.Disks = inventory.OrderBootFirst(m.Disks)
	byPath := map[string]*Disk{}
	for _, dd := range disks {
		byPath[dd.info.Path] = dd
	}
	for _, di := range m.Disks {
		dd := byPath[di.Path]
		dd.info = di
		s.Disks = append(s.Disks, dd)
	}
	if !running {
		m.Notes = append(m.Notes, "VM is powered off: disks read directly without a snapshot")
		var ids []string
		for _, dd := range disks {
			if dd.descCID == "" {
				ids = append(ids, "unknown")
			} else {
				ids = append(ids, dd.descCID)
			}
		}
		m.Notes = append(m.Notes, "content ids of the disks: "+strings.Join(ids, ", ")+" (unchanged ids at the next pass mean the disks are not read again)")
	}
	if v.CBT && !o.IgnoreCBT && skipUnused {
		m.Notes = append(m.Notes, "changed-block tracking is on: unallocated areas are skipped")
	} else if v.CBT && !o.IgnoreCBT {
		m.Notes = append(m.Notes, "changed-block tracking is on: used for what changes between copies; the whole disk is read at the first copy (VMware's list of unused areas is not used unless switched on in Settings)")
	}
	s.Machine = m
	s.read = true
	ok = true
	if s.taken && (s.usualWait[0] >= 0 || s.usualWait[1] >= 0) {
		felt := o.Felt
		if felt == nil {
			felt = func(_ bool, msg string, _ map[string]interface{}) { logf("vmware: %s", msg) }
		}
		go s.watchWait(s.done, waitEvery, felt)
	}
	return s, nil
}

// resetTracking switches changed-block tracking of a running VM off and on
// again. VMware applies either at the VM's next stun, so a snapshot is taken
// and removed while it is off; the pass's own snapshot, taken right after,
// applies the "on". The VM keeps running. It returns the VM as it is after
// that, and why the tracking was not reset ("" when it was); an error only
// when the VM cannot be read safely now. Tracking that was switched off is
// always switched on again, whatever went wrong in between.
func (s *Session) resetTracking(v *vmInfo, o Options) (*vmInfo, string, error) {
	c := s.c
	set := func(on bool) error {
		_, err := c.runTask("ReconfigVM_Task", s.vm.xml("_this")+"<spec>"+tag("changeTrackingEnabled", strconv.FormatBool(on))+"</spec>",
			"switching changed-block tracking "+map[bool]string{true: "on", false: "off"}[on], s.timeout)
		return err
	}
	s.logf("vmware: resetting changed-block tracking of %q: off, a snapshot taken and removed, on again", v.Name)
	own := s.snapName // the copy's own snapshot is taken after this one
	why := ""
	if err := set(false); err != nil {
		// The task may have been carried out although its result was not
		// seen: "on" is asked for below all the same.
		why = "it could not be switched off: " + err.Error()
	}
	var left error
	if why == "" {
		s.snapName = s.prefix() + "tracking-" + time.Now().UTC().Format("20060102T150405Z")
		cerr := s.createSnapshot(false)
		if rerr := s.removeSnapshot(); rerr != nil {
			left = rerr // a snapshot must not stay behind
		}
		s.snap, s.snapName, s.taken = moRef{}, own, left != nil
		if cerr != nil {
			why = "the snapshot that applies it could not be taken: " + cerr.Error()
		}
	}
	var on error
	for i := 0; i < 3; i++ {
		if on = set(true); on == nil {
			break
		}
		time.Sleep(c.backoff << uint(i+1))
	}
	if left != nil {
		s.taken = false // removeSnapshot tried and said so; Close has nothing of its own
		return nil, "", left
	}
	if on != nil {
		why = "it was switched off and could not be switched on again (" + on.Error() + "): switch it on in vSphere, or let the next copy do it"
	}
	ctx, cancel := ctxTimeout(10 * time.Minute)
	v2, err := c.vmInfo(ctx, s.vm.Value)
	cancel()
	if err != nil {
		return nil, "", err
	}
	if _, err := o.snapshotsOf(v2); err != nil {
		return nil, "", err // a backup began meanwhile
	}
	if len(v2.Snapshots) > 0 {
		return nil, "", fmt.Errorf("vmware: VM %q has a snapshot after its changed-block tracking was reset: not read. Copy it again", v.Name)
	}
	// The disks must be the base files again: a consolidation that did not
	// finish leaves the VM on a delta file, and the base would be stale.
	was := map[int32]string{}
	for _, d := range v.Devices.disks {
		was[d.Key] = d.FileName
	}
	for _, d := range v2.Devices.disks {
		if was[d.Key] != d.FileName {
			return nil, "", fmt.Errorf("vmware: disk %q of VM %q is on %s after its changed-block tracking was reset (it was on %s): the snapshot's consolidation has not finished. Consolidate the VM's disks in vSphere and run again", d.Label, v.Name, d.FileName, was[d.Key])
		}
	}
	return v2, why, nil
}

func (s *Session) createSnapshot(quiesce bool) error {
	desc := "Temporary snapshot taken by hcimig to copy the disks. It is removed when the copy pass ends; " +
		"if hcimig is no longer running it is safe to delete."
	if s.owner != "" {
		desc += ownerTag(s.owner, s.ownerName)
	}
	s.taken = true // from here on Close looks for the snapshot
	r, err := s.c.runTask("CreateSnapshot_Task", s.vm.xml("_this")+tag("name", s.snapName)+tag("description", desc)+
		tag("memory", "false")+tag("quiesce", strconv.FormatBool(quiesce)),
		fmt.Sprintf("creating snapshot %q", s.snapName), s.timeout)
	if err != nil {
		return fmt.Errorf("vmware: %w", err)
	}
	s.snap = r.ref()
	if s.snap.Type == "" {
		s.snap.Type = "VirtualMachineSnapshot"
	}
	return nil
}

// openDisk resolves the flat file of a disk and checks that the server
// serves byte ranges of it with the right size, or opens the disk over NFC.
func (c *Client) openDisk(v *vmInfo, d vdisk, info inventory.Disk, p *nfcPass) (*Disk, error) {
	dsName, rel, err := parseDSPath(d.FileName)
	if err != nil {
		return nil, err
	}
	ds := v.Datastores[d.Datastore.Value]
	if ds.Name != "" && ds.Name != dsName {
		c.logf("vmware: disk path names datastore %q, backing says %q; using the path", dsName, ds.Name)
	}
	dcPath := ds.DCPath
	if dcPath == "" {
		if c.sc.About.APIType == "HostAgent" {
			dcPath = "ha-datacenter"
		} else {
			return nil, errors.New("datacenter of the datastore is unknown")
		}
	}
	running := v.Power != "poweredOff"
	onlyNFC := v.onlyNFC(d)
	dir := path.Dir(rel)
	flat, ext, cid, fetched := "", "", "", false
	if !(onlyNFC && running) {
		ext, cid, fetched, err = c.descriptorExtent(c.folderURL(dcPath, dsName, rel), d.Capacity, onlyNFC)
	}
	if onlyNFC {
		// Of the descriptor only the content id is of use, which tells
		// whether a powered-off VM's disk was written.
		if err != nil && cid == "" {
			c.logf("vmware: the descriptor of %s is not to be had (%v)", d.FileName, err)
		}
		flat = rel
	} else if err == nil {
		if strings.HasPrefix(ext, "/") {
			return nil, fmt.Errorf("descriptor extent %q is an absolute path; only extents next to the descriptor are supported", ext)
		}
		flat = path.Join(dir, ext)
	} else if !fetched {
		// The descriptor could not be fetched: fall back to the naming
		// convention and let the size check below catch surprises.
		c.logf("vmware: reading descriptor of %s failed (%v); assuming the -flat.vmdk name", d.FileName, err)
		flat = strings.TrimSuffix(rel, ".vmdk") + "-flat.vmdk"
	} else {
		return nil, err
	}
	dd := &Disk{c: c, info: info, dev: d, size: d.Capacity, url: c.folderURL(dcPath, dsName, flat)}
	dd.descCID = cid
	if d.Capacity <= 0 {
		return nil, errors.New("disk capacity is unknown")
	}
	// First ranged read: proves Range works and the file size matches.
	n := int64(512)
	if n > d.Capacity {
		n = d.Capacity
	}
	buf := make([]byte, n)
	dd.noURL = onlyNFC || running && c.nfcFirst()
	var err1 error
	if !dd.noURL && c.overNFC(v.Host) {
		nd := p.disk(d.FileName)
		err := nd.read(0, buf)
		if err == nil {
			dd.nfc.Store(nd)
			c.logf("vmware: disk %s is read over NFC (%s)", d.FileName, nd.at())
			return dd, nil
		}
		c.ways.Store(v.Host, false)
		c.logf("vmware: disk %s is read through %s, not over NFC as before: %v", d.FileName, c.host(), err)
	}
	if !dd.noURL {
		err1 = c.getRange(dd.url, 0, buf, d.Capacity, nil)
		if err1 == nil {
			return dd, nil
		}
		if !folderRefused(err1) {
			return nil, fmt.Errorf("checking %s: %w", flat, err1)
		}
	}
	// ESXi 7 and later refuse a running VM's disk files over /folder
	// (HTTP 500), also the base disk a snapshot froze: the same disk is read
	// over the host's NFC service (nfcread.go).
	nd := p.disk(d.FileName)
	dd.nfc.Store(nd)
	dd.noURL = true
	err = nd.read(0, buf)
	if last := d.Capacity - nfcSector; err == nil && last > 0 {
		// The host does not say how big the disk is that it opened.
		if err = nd.read(last, make([]byte, nfcSector)); err != nil {
			return nil, fmt.Errorf("the disk the host opened over NFC ends before the %d bytes the VM's settings say, or its end cannot be read: %w", d.Capacity, err)
		}
	}
	if err != nil {
		c.nfcSaid.Delete(v.hostKey()) // asked again before the next snapshot
		if err1 == nil {
			hint := ""
			if d.Encrypted && (errors.Is(err, nfc.ErrRefused) || IsFault(err, "NoPermission")) {
				hint = `. The disk is encrypted: the account needs the privilege "Cryptographic operations > Direct Access" (Cryptographer.Access) on this VM`
			}
			if d.HasParent {
				hint += ". A VM with a snapshot, and a linked clone, can be read from outside only this way. " + v.otherWays(false)
			}
			return nil, fmt.Errorf("reading %s over NFC: %w%s", d.FileName, err, hint)
		}
		if errors.Is(err, nfc.ErrOldHost) {
			return nil, fmt.Errorf("checking %s: %w (and there is no other way to it: %v)", flat, err1, err)
		}
		return nil, fmt.Errorf("checking %s: %v; ESXi refuses the disk files of a running VM over HTTPS (ESXi 7 and later), and reading it over NFC (TCP port 902 of the host) failed too: %w",
			flat, err1, err)
	}
	if running && err1 != nil && atomic.CompareAndSwapInt32(&c.preferNFC, 0, 1) {
		c.logf("vmware: %s refuses a running VM's disk files over HTTPS (ESXi 7 and later): disks of running VMs are read over NFC (port 902) from now on", c.host())
	}
	c.logf("vmware: disk %s is read over NFC (%s)", d.FileName, nd.at())
	return dd, nil
}

// trackingAnswers asks changed-block tracking one question about the VM's
// current state (which works for a powered-off VM only): nil when it answers.
func (c *Client) trackingAnswers(vm moRef, key int32) error {
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	_, err := c.call(ctx, "QueryChangedDiskAreas", vm.xml("_this")+tag("deviceKey", strconv.Itoa(int(key)))+tag("startOffset", "0")+tag("changeId", "*"))
	return err
}

// changedAreas loops QueryChangedDiskAreas over the whole disk.
func (c *Client) changedAreas(vm, snap moRef, key int32, capacity int64, changeID string) ([]transfer.Extent, error) {
	ctx, cancel := ctxTimeout(30 * time.Minute)
	defer cancel()
	var out []transfer.Extent
	off := int64(0)
	for off < capacity {
		body := vm.xml("_this")
		if snap.Value != "" {
			body += snap.xml("snapshot")
		}
		body += tag("deviceKey", strconv.Itoa(int(key))) + tag("startOffset", strconv.FormatInt(off, 10)) + tag("changeId", changeID)
		r, err := c.call(ctx, "QueryChangedDiskAreas", body)
		if err != nil {
			return nil, err
		}
		rv := r.child("returnval")
		start, length := rv.int64("startOffset"), rv.int64("length")
		for _, a := range rv.children("changedArea") {
			e := transfer.Extent{Offset: a.int64("start"), Length: a.int64("length")}
			if e.Offset+e.Length > capacity {
				e.Length = capacity - e.Offset
			}
			if e.Length <= 0 {
				continue
			}
			if n := len(out); n > 0 && out[n-1].Offset+out[n-1].Length == e.Offset {
				out[n-1].Length += e.Length
			} else {
				out = append(out, e)
			}
		}
		if length <= 0 || start+length <= off {
			return nil, fmt.Errorf("QueryChangedDiskAreas made no progress at offset %d", off)
		}
		off = start + length
	}
	return out, nil
}

// PowerState returns poweredOn, poweredOff or suspended.
func (c *Client) PowerState(vm string) (string, error) {
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	return c.powerState(ctx, vm)
}

func (c *Client) powerState(ctx context.Context, vm string) (string, error) {
	p, err := c.props(ctx, vmRef(vm), "runtime.powerState")
	if err != nil {
		return "", fmt.Errorf("vmware: power state of %s: %w", vm, err)
	}
	st := p["runtime.powerState"].str()
	if st == "" {
		return "", fmt.Errorf("vmware: VM %s not found", vm)
	}
	return st, nil
}

// unanswered: nobody knows whether an order was carried out. Its answer did not
// come (vCenter restarts, the line breaks), or vCenter lost the VM's host over
// it.
func unanswered(err error) bool {
	var te *transientErr
	return errors.As(err, &te) || IsFault(err, "HostCommunication", "HostNotReachable", "HostNotConnected", "Timedout")
}

// errGuestLate: a guest that was asked to shut down had its time, and its VM
// still runs.
var errGuestLate = errors.New("did not shut down")

// Shutdown switches a VM off: its guest is asked and gets the time guest for
// it. A VM that still runs then is still's to judge (nil: it is powered off): it
// went off meanwhile (true), it is powered off (false), or it is left as it is
// (an error). One whose guest cannot be asked is powered off at once. cut says
// that its power was cut, and why. While vSphere does not answer, the VM is left
// alone: its guest may be in the middle of its shutdown, or never have been
// asked.
func (c *Client) Shutdown(vm string, guest, off time.Duration, still func() (bool, error)) (cut string, err error) {
	err = c.ShutdownGuest(vm, guest)
	if err == nil || unanswered(err) {
		return "", err
	}
	cut = platform.CutUnasked
	if errors.Is(err, errGuestLate) {
		if cut = platform.CutLate; still != nil {
			if gone, err := still(); gone || err != nil {
				return "", err
			}
		}
	}
	c.logf("vmware: %v; powering the VM off", err)
	done, err := c.CutPower(vm, off)
	if !done {
		cut = ""
	}
	return cut, err
}

// PowerOff turns the VM off hard and waits up to timeout.
func (c *Client) PowerOff(vm string, timeout time.Duration) error {
	_, err := c.CutPower(vm, timeout)
	return err
}

// CutPower is PowerOff for a VM that is shutting down. cut: that is why it is
// off; false: it had gone off by itself.
func (c *Client) CutPower(vm string, timeout time.Duration) (cut bool, err error) {
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := ctxTimeout(timeout)
	defer cancel()
	st, err := c.powerState(ctx, vm)
	if err != nil || st == "poweredOff" {
		return false, err
	}
	for {
		end, _ := ctx.Deadline()
		if _, err = c.runTask("PowerOffVM_Task", vmRef(vm).xml("_this"), "powering off "+vm, time.Until(end)); err == nil {
			return true, nil
		}
		// What the VM shows counts: an order without an answer may have been
		// carried out, and one for a VM that went off by itself in that moment
		// is refused.
		if st, serr := c.PowerState(vm); serr == nil && st == "poweredOff" {
			return unanswered(err), nil
		}
		if !unanswered(err) || !sleepCtx(ctx, c.pollMax) {
			return false, fmt.Errorf("vmware: %w", err)
		}
	}
}

// ShutdownGuest asks the guest OS (through VMware Tools) to shut down and
// waits for the VM to be powered off, up to timeout after the first try. An
// order without an answer is waited for like any other, and given again. An
// error that is unanswered says that the guest was never asked.
func (c *Client) ShutdownGuest(vm string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := ctxTimeout(timeout)
	defer cancel()
	asked, unheard := false, false
	for began := time.Now(); ; {
		looked := time.Now()
		st, err := c.powerState(ctx, vm)
		took := time.Since(looked)
		if err == nil && st == "poweredOff" {
			return nil
		}
		if err == nil && !asked {
			_, err = c.call(ctx, "ShutdownGuest", vmRef(vm).xml("_this"))
			switch {
			case err == nil:
				asked = true
			case unanswered(err) || ctx.Err() != nil:
				if !unheard {
					c.logf("vmware: %v: the guest of %s may have been asked to shut down, and gets its time", err, vm)
				}
				unheard = true
			case unheard:
				asked = true // refused: its Tools end in the shutdown that the order before began
			}
		}
		// err is nil only once the guest was asked.
		never := !asked && !unheard
		if never && ctx.Err() == nil && !unanswered(err) && !IsFault(err, "TaskInProgress") {
			return fmt.Errorf("vmware: guest shutdown of %s: %w", vm, err)
		}
		if !sleepCtx(ctx, askonce.Ending(time.Since(began), c.pollMax/4, c.pollMax, took)) {
			if never {
				return &transientErr{fmt.Errorf("vmware: the guest of %s could not be asked to shut down within %v: %w", vm, timeout, err)}
			}
			return fmt.Errorf("vmware: guest of %s %w within %v", vm, errGuestLate, timeout)
		}
	}
}
