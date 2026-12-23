package vmware

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/spaceguard"
	"hcimig/internal/transfer"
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
	// this VM no longer answers. A running VM only.
	ResetCBT bool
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
	// Final: this is the final copy of a cutover (the refusal's advice).
	Final bool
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
	// nfcs: disks open over NFC, closed before the snapshot goes.
	nfcs []*nfcDisk
	// info: the VM as Open read it; space, spaceBefore: the free space of
	// the datastores its snapshot grows on (space.go).
	info        *vmInfo
	space       spaceState
	spaceBefore []spaceguard.Store
	// trackingReset: what came of Options.ResetCBT ("" when not asked for).
	trackingReset string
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

// Close removes the snapshot (consolidating the delta into the base disk)
// and makes further reads fail. It is idempotent and always tries to remove
// the snapshot, even after errors; it retries a few times because a leaked
// snapshot on a production VM keeps growing.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		atomic.StoreInt32(&s.closed, 1)
		if s.done != nil {
			close(s.done)
		}
		for _, n := range s.nfcs {
			n.close()
		}
		if s.taken {
			s.closeErr = s.removeSnapshot()
		}
	})
	return s.closeErr
}

func (s *Session) removeSnapshot() error {
	var last error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(s.c.backoff << uint(attempt))
		}
		ref := s.snap
		if ref.Value == "" {
			// The create task's result was never seen: find the snapshot
			// by its unique name.
			ctx, cancel := ctxTimeout(5 * time.Minute)
			v, err := s.c.vmInfo(ctx, s.vm.Value)
			cancel()
			if err != nil {
				last = err
				continue
			}
			found := false
			for _, sn := range v.Snapshots {
				if sn.Name == s.snapName {
					ref, found = sn.Ref, true
				}
			}
			if !found {
				s.logf("vmware: snapshot %q of %s was never created; nothing to remove", s.snapName, s.vm.Value)
				return nil
			}
		}
		err := s.c.removeSnapshot(s.vm, ref, s.snapName, 4*s.timeout)
		if err == nil || IsFault(err, "ManagedObjectNotFound") {
			s.logf("vmware: removed snapshot %q of %s", s.snapName, s.vm.Value)
			s.snap = moRef{}
			return nil
		}
		last = err
		s.logf("vmware: removing snapshot %q failed (attempt %d): %v", s.snapName, attempt+1, err)
	}
	return fmt.Errorf("vmware: SNAPSHOT %q OF VM %s WAS NOT REMOVED, delete it in vSphere by hand: %w", s.snapName, s.vm.Value, last)
}

// removeSnapshot removes one snapshot and consolidates if vSphere says the
// disks still need it.
func (c *Client) removeSnapshot(vm, snap moRef, name string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 2 * time.Hour
	}
	_, err := c.runTask("RemoveSnapshot_Task", snap.xml("_this")+tag("removeChildren", "false")+tag("consolidate", "true"),
		fmt.Sprintf("removing snapshot %q", name), timeout)
	if err != nil {
		return err
	}
	ctx, cancel := ctxTimeout(time.Minute)
	p, perr := c.props(ctx, vm, "runtime.consolidationNeeded")
	cancel()
	if perr == nil && p["runtime.consolidationNeeded"].bool() {
		c.logf("vmware: %s needs disk consolidation, running it", vm.Value)
		if _, err := c.runTask("ConsolidateVMDisks_Task", vm.xml("_this"), "consolidating disks", timeout); err != nil {
			return err
		}
	}
	return nil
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
	s := &Session{c: c, vm: vmRef(vm), timeout: o.TaskTimeout, logf: logf, owner: o.Owner, ownerName: o.OwnerName, done: make(chan struct{})}
	ok := false
	defer func() {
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
	// Snapshots: our own leftovers from a crashed run are removed; anybody
	// else's mean the base disk is stale and the chain must be cleaned up
	// by the operator.
	mine := map[string]bool{o.Owner: true, "": true} // "": names from before ids, leftovers of anyone
	for _, a := range o.Adopt {
		mine[a] = true
	}
	var ours, foreign []snapInfo
	for _, sn := range v.Snapshots {
		if !strings.HasPrefix(sn.Name, SnapshotPrefix) {
			foreign = append(foreign, sn)
			continue
		}
		if id := SnapshotOwner(sn.Name); !mine[id] {
			// Another manager's: it copies this VM now. Nothing is removed.
			return nil, &OtherManagerError{VM: v.Name, Snapshot: sn.Name, Owner: id, OwnerName: ownerNameIn(sn.Desc)}
		}
		ours = append(ours, sn)
	}
	if len(foreign) > 0 {
		var names []string
		for _, sn := range v.Snapshots {
			names = append(names, strconv.Quote(sn.Name))
		}
		return nil, fmt.Errorf("vmware: VM %q has snapshots (%s): its base disks are stale and delta files are not read. "+
			"Delete or consolidate all snapshots (Snapshot Manager > Delete All) and run again", v.Name, strings.Join(names, ", "))
	}
	for _, sn := range ours {
		logf("vmware: removing leftover snapshot %q of %q from an earlier run", sn.Name, v.Name)
		if err := c.removeSnapshot(s.vm, sn.Ref, sn.Name, 4*o.TaskTimeout); err != nil {
			return nil, fmt.Errorf("vmware: removing leftover snapshot %q of %q: %w", sn.Name, v.Name, err)
		}
	}
	if len(ours) > 0 {
		ctx2, cancel2 := ctxTimeout(10 * time.Minute)
		v, err = c.vmInfo(ctx2, vm)
		cancel2()
		if err != nil {
			return nil, err
		}
		if len(v.Snapshots) > 0 {
			return nil, fmt.Errorf("vmware: VM %q still has %d snapshot(s) after removing leftovers", v.Name, len(v.Snapshots))
		}
	}
	running := v.Power != "poweredOff"
	if len(v.Devices.disks) == 0 {
		return nil, fmt.Errorf("vmware: VM %q has no virtual disks", v.Name)
	}
	var probs []string
	for _, d := range v.Devices.disks {
		if p := v.diskProblem(d, running); p != "" {
			probs = append(probs, fmt.Sprintf("disk %q (%s) %s", d.Label, d.FileName, p))
		}
	}
	if len(probs) > 0 {
		return nil, fmt.Errorf("vmware: VM %q cannot be read agentlessly:\n  %s", v.Name, strings.Join(probs, "\n  "))
	}

	m, vdisks := v.machine()
	m.Notes = nil
	if o.EnableCBT && !v.CBT && !v.Template && v.HW > 0 && v.HW < cbtMinHW {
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

	if !running && v.CBT && !o.IgnoreCBT && o.SkipUnused && !v.Template {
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
				if len(v2.Snapshots) > 0 {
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
		if o.ResetCBT && !v.Template {
			v2, why, err := s.resetTracking(v)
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
		err := s.createSnapshot(quiesce)
		if err != nil && quiesce && quiesceFailure(err) {
			logf("vmware: quiesced snapshot failed (%v), retrying without quiescing", err)
			m.Notes = append(m.Notes, "quiesced snapshot failed, taken crash-consistent instead: "+err.Error())
			// The failed attempt may have left a half-made snapshot.
			if cerr := s.Close(); cerr != nil {
				return nil, cerr
			}
			s.closeOnce, s.closed, s.taken, s.done = sync.Once{}, 0, false, make(chan struct{})
			err = s.createSnapshot(false)
		}
		if err != nil {
			return nil, err
		}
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
	if s.snap.Value != "" && v.CBT {
		ctx3, cancel3 := ctxTimeout(5 * time.Minute)
		p, err := c.props(ctx3, s.snap, "config.hardware.device")
		cancel3()
		if err == nil && p["config.hardware.device"] != nil {
			for _, d := range parseDevices(p["config.hardware.device"].Kids).disks {
				changeIDs[d.Key] = d.ChangeID
			}
		} else if err != nil {
			logf("vmware: reading snapshot change ids: %v", err)
		}
	}

	// Locate and verify every flat file.
	disks := make([]*Disk, len(vdisks))
	for i, d := range vdisks {
		dd, err := c.openDisk(v, d, m.Disks[i])
		if err == nil && dd.nfc != nil {
			s.nfcs = append(s.nfcs, dd.nfc)
		}
		if err != nil {
			return nil, fmt.Errorf("vmware: VM %q disk %q (%s): %w", v.Name, d.Label, d.FileName, err)
		}
		dd.s, dd.snapshot, dd.changeID = s, s.snap, changeIDs[d.Key]
		dd.tune.key = dd.url // the next pass starts with the number of read requests that worked
		dd.useCBT = v.CBT && !o.IgnoreCBT
		dd.skipUnused = dd.useCBT && o.SkipUnused
		if !running && dd.descCID != "" {
			// Powered off, and the disk's content id is known: this names
			// the content (Disk.StateToken).
			// The descriptor is read fresh at every pass; the id the API
			// reports (d.ContentID) can lag behind it and is not used.
			dd.state = fmt.Sprintf("vmware-off v1|%s|%s|cid=%s|%d", d.FileName, dd.url, dd.descCID, d.Capacity)
		}
		disks[i] = dd
	}

	// Look at the content: partition table, ESP, bootability. An explicit
	// boot order in the VM wins; otherwise the first bootable disk is the
	// boot disk, falling back to disk 0 of the lowest controller.
	explicitBoot := v.BootDiskKey != 0
	for i, dd := range disks {
		di := &m.Disks[i]
		di.Table, di.HasESP, di.Bootable, di.BIOSBoot = inventory.ProbeDisk(dd, 512)
		di.Encrypted = inventory.ProbeEncrypted(dd, 512)
		if !explicitBoot {
			di.Boot = false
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
	if v.CBT && !o.IgnoreCBT && o.SkipUnused {
		m.Notes = append(m.Notes, "changed-block tracking is on: unallocated areas are skipped")
	} else if v.CBT && !o.IgnoreCBT {
		m.Notes = append(m.Notes, "changed-block tracking is on: used for what changes between copies; the whole disk is read at the first copy (VMware's list of unused areas is not used unless switched on in Settings)")
	}
	s.Machine = m
	s.info = v
	ok = true
	return s, nil
}

// resetTracking switches changed-block tracking of a running VM off and on
// again. VMware applies either at the VM's next stun, so a snapshot is taken
// and removed while it is off; the pass's own snapshot, taken right after,
// applies the "on". The VM keeps running. It returns the VM as it is after
// that, and why the tracking was not reset ("" when it was); an error only
// when the VM cannot be read safely now. Tracking that was switched off is
// always switched on again, whatever went wrong in between.
func (s *Session) resetTracking(v *vmInfo) (*vmInfo, string, error) {
	c := s.c
	set := func(on bool) error {
		_, err := c.runTask("ReconfigVM_Task", s.vm.xml("_this")+"<spec>"+tag("changeTrackingEnabled", strconv.FormatBool(on))+"</spec>",
			"switching changed-block tracking "+map[bool]string{true: "on", false: "off"}[on], s.timeout)
		return err
	}
	s.logf("vmware: resetting changed-block tracking of %q: off, a snapshot taken and removed, on again", v.Name)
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
		s.snap, s.snapName, s.taken = moRef{}, "", left != nil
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
		why = "it was switched off and COULD NOT BE SWITCHED ON AGAIN (" + on.Error() + "): switch it on in vSphere, or let the next copy do it"
	}
	ctx, cancel := ctxTimeout(10 * time.Minute)
	v2, err := c.vmInfo(ctx, s.vm.Value)
	cancel()
	if err != nil {
		return nil, "", err
	}
	if len(v2.Snapshots) > 0 {
		return nil, "", fmt.Errorf("vmware: VM %q has a snapshot after its changed-block tracking was reset: not read. Delete all snapshots in vSphere and run again", v.Name)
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
// serves byte ranges of it with the right size.
func (c *Client) openDisk(v *vmInfo, d vdisk, info inventory.Disk) (*Disk, error) {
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
	dir := path.Dir(rel)
	flat := ""
	ext, cid, fetched, err := c.descriptorExtent(c.folderURL(dcPath, dsName, rel), d.Capacity)
	if err == nil {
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
	running := v.Power != "poweredOff"
	var err1 error
	if !(running && c.nfcFirst()) {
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
	nd, err := openNFCDisk(c, v.Ref, d.FileName)
	if err == nil {
		dd.nfc = nd
		if err = nd.read(0, buf); err != nil {
			nd.close()
		}
	}
	if err != nil {
		where := ""
		if nd != nil {
			where = nd.where
		}
		if err1 == nil {
			return nil, fmt.Errorf("reading %s over NFC: %w%s", d.FileName, err, nfcReachable(where))
		}
		return nil, fmt.Errorf("checking %s: %v; ESXi refuses the disk files of a running VM over HTTPS (ESXi 7 and later), and reading it over NFC (TCP port 902 of the host) failed too: %w%s",
			flat, err1, err, nfcReachable(where))
	}
	if running && atomic.CompareAndSwapInt32(&c.preferNFC, 0, 1) {
		c.logf("vmware: %s refuses a running VM's disk files over HTTPS (ESXi 7 and later): disks of running VMs are read over NFC (port 902) from now on", c.host())
	}
	c.logf("vmware: disk %s is read over NFC (%s)", d.FileName, nd.where)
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

// PowerOff turns the VM off hard and waits up to timeout.
func (c *Client) PowerOff(vm string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	st, err := c.PowerState(vm)
	if err != nil {
		return err
	}
	if st == "poweredOff" {
		return nil
	}
	if _, err := c.runTask("PowerOffVM_Task", vmRef(vm).xml("_this"), "powering off "+vm, timeout); err != nil {
		return fmt.Errorf("vmware: %w", err)
	}
	return nil
}

// ShutdownGuest asks the guest OS (through VMware Tools) to shut down and
// waits up to timeout for the VM to be powered off.
func (c *Client) ShutdownGuest(vm string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	st, err := c.PowerState(vm)
	if err != nil {
		return err
	}
	if st == "poweredOff" {
		return nil
	}
	ctx, cancel := ctxTimeout(timeout)
	defer cancel()
	if _, err := c.call(ctx, "ShutdownGuest", vmRef(vm).xml("_this")); err != nil {
		return fmt.Errorf("vmware: guest shutdown of %s: %w", vm, err)
	}
	delay := c.pollMin
	for {
		p, err := c.props(ctx, vmRef(vm), "runtime.powerState")
		if err == nil && p["runtime.powerState"].str() == "poweredOff" {
			return nil
		}
		if !sleepCtx(ctx, delay) {
			return fmt.Errorf("vmware: guest of %s did not shut down within %v", vm, timeout)
		}
		if delay *= 2; delay > c.pollMax {
			delay = c.pollMax
		}
	}
}
