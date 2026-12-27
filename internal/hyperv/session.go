package hyperv

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/inventory"
	"hcimig/internal/spaceguard"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// CheckpointPrefix starts the name of every checkpoint this package takes:
// hcimig-<job>-<UTC time>. Leftovers of the same job from an interrupted run
// are removed at the next Open; no other checkpoint is ever touched.
const CheckpointPrefix = "hcimig-"

// Options controls Open.
type Options struct {
	// Job names the checkpoints (hcimig-<job>-...); "" is "default".
	Job string
	// Trace receives the steps and PowerShell calls of this pass (nil: the
	// client's logger).
	Trace *trace.Logger
	// Space: the free space kept on the volumes the checkpoint of a
	// running VM grows on (space.go); nil: no look. Final: the copy is the
	// final one of a cutover (the refusal says so).
	Space *spaceguard.Config
	Final bool
	// Waits is told what the opening waits for, each time that changes
	// ("Hyper-V to merge ..."); "": nothing any more. Stopped: a person
	// stopped the copy; asked while a merge is waited for.
	Waits   func(what string)
	Stopped func() bool
}

func (o *Options) waits(what string) {
	if o.Waits != nil {
		o.Waits(what)
	}
}

// Session is one opened VM: disks ready to read and, for a running VM, the
// checkpoint that freezes them. Close must always be called.
type Session struct {
	Machine *inventory.Machine
	Disks   []transfer.SourceDisk
	// Running: the VM was running (or paused) and is read from a checkpoint.
	Running bool
	// RCT: the VM is read through a recovery checkpoint that becomes a
	// reference point after the pass (resilient change tracking, rct.go),
	// whether it runs or not.
	RCT bool
	// Checkpoint is the one taken for this pass ("" ids when none).
	CheckpointID, CheckpointName, CheckpointType string
	// CrashConsistent: the pass checkpoint was taken without the guest's
	// help because Hyper-V refused the other kind.
	CrashConsistent bool
	// Consistency: what the pass checkpoint is, in Hyper-V's words:
	// "application" (taken with the guest's help: it flushed its disks) or
	// "crash" (without). "" when no checkpoint was taken, or no guest ran.
	Consistency string
	// Notes about how the VM was read (also in Machine.Notes).
	Notes []string

	c      *Client
	tl     *trace.Logger
	vm     string
	vmName string
	job    string
	taken  bool              // Checkpoint-VM was sent (even if its answer was lost)
	own    askedCheckpoint   // what this host's record says of it (asked.go)
	kept   func()            // ends the renewing of that record
	before map[string]string // slot -> disk path before the checkpoint
	diffs  map[string]string // slot -> the differencing file the checkpoint gave the disk
	// nothing: the pass copied nothing (refused, stopped, failed): its
	// checkpoint is removed, not kept as a reference point (NothingCopied).
	nothing bool
	final   bool // the last copy before the new VM starts
	// unfinished: the pass was paused, stopped or broken off part way after
	// it had compared whole blocks (KeepUnfinished): Close keeps its checkpoint as
	// a reference point marked unfinished, for the next copy to go on from.
	unfinished *unfinishedEnd
	// The answer to a copy that goes on from one that stopped (goOnAnswer).
	goMu    sync.Mutex
	goAsked bool
	goCP    string
	goExt   map[string][]transfer.Extent
	goErr   error
	// What was written to each disk since the good copy of checkpoint wroteCP, by
	// slot (writtenSince).
	wroteMu  sync.Mutex
	wroteCP  string
	wrote    map[string]psRCTWritten
	wroteErr error
	// The reason for each reference point that Hyper-V no longer has, by
	// checkpoint (refPointLost).
	rpMu     sync.Mutex
	rpGone   map[string]error
	disks    []*Disk
	opened   time.Time
	moveMu   sync.Mutex // one at a time asks where the files are (AskPart)
	once     sync.Once
	closeErr error
	// What Sound found.
	soundOnce sync.Once
	unsound   error
	// closed: Close has begun (space.go: nothing is watched any more).
	closed      int32
	spaceBefore []spaceguard.Store
	// matched: the reference points whose change tracking ids this pass has
	// asked about (matchIDs).
	matchMu sync.Mutex
	matched map[string]bool
	baseMu  sync.Mutex // one disk at a time looks for its point (ChangedSince)
	// backup: the answer of a checkpoint taken with the guest's help; what
	// it means in the guest is said once its disks show which system it
	// runs (guestBackupNote).
	backup *psCheckpointResult
}

var unsafeJob = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func jobPrefix(job string) string {
	job = unsafeJob.ReplaceAllString(job, "_")
	if job == "" {
		job = "default"
	}
	if len(job) > 40 {
		job = job[:40]
	}
	return CheckpointPrefix + job + "-"
}

// Open prepares one pass. A running VM gets a checkpoint, and each disk is
// read from the file it had at that moment (the parent of the new .avhdx); a
// VM that is off is read from its current files and Close checks that it
// was not started meanwhile.
func (c *Client) Open(ctx context.Context, id string, o Options) (_ *Session, err error) {
	tl := o.Trace
	if tl == nil {
		tl = c.tl()
	}
	s := &Session{c: c, tl: tl, vm: id, opened: time.Now()}
	c.endLater(id) // what a final copy before this one still waited for
	defer func() {
		if err != nil {
			// Whatever was taken or opened is given back, also after a
			// cancellation (Close does not use ctx). Nothing was copied: its
			// checkpoint is no good copy's, whose points would go for it.
			s.NothingCopied()
			if cerr := s.Close(); cerr != nil {
				tl.Event(trace.Error, "source.snapshot-remove", cerr.Error(), trace.F{"vm_id": id})
			}
		}
	}()
	v, err := c.info(ctx, tl, id)
	if err != nil {
		return nil, err
	}
	prefix := jobPrefix(o.Job)
	// Leftovers of this job from an interrupted run go first: by hcimig's
	// name, or by the id that Hyper-V gave for one that was not named yet.
	own := map[string]bool{}
	for _, a := range c.askedAll(id) {
		if a.ID != "" && jobPrefix(a.Job) == prefix {
			own[strings.ToLower(a.ID)] = true
		}
	}
	var others []string
	for _, cp := range v.Checkpoints {
		switch {
		case strings.HasPrefix(cp.Name, prefix) || own[strings.ToLower(cp.ID)]:
			tl.Event(trace.Info, "source.snapshot-remove", fmt.Sprintf("removing leftover checkpoint %q of VM %q from an interrupted run", cp.Name, v.Name),
				trace.F{"checkpoint": cp.Name, "checkpoint_id": cp.ID, "vm": v.Name})
			if err := c.removeCheckpoint(context.Background(), tl, id, cp.ID, nil, nil, false); err != nil {
				if f := v.fileAway(); f != "" {
					// The host was restarted in the middle of a copy and
					// came back without this volume: Hyper-V's own words
					// name neither the file nor what to do.
					return nil, fmt.Errorf("this host cannot open %s, a disk of VM %q: nothing was copied, and the checkpoint of an earlier copy is still on the VM. Bring the volume of that file back on this host, then copy again (%w)", f, v.Name, err)
				}
				return nil, fmt.Errorf("hyperv: removing leftover checkpoint %q of %q: %w", cp.Name, v.Name, err)
			}
		case strings.HasPrefix(cp.Name, CheckpointPrefix):
			others = append(others, cp.Name)
		}
	}
	if len(others) > 0 {
		s.note(fmt.Sprintf("checkpoint(s) %s were left by another hcimig job; they are not removed: delete them in Hyper-V Manager when that job is gone", strings.Join(others, ", ")))
	}
	if len(v.Checkpoints) > 0 {
		if v, err = c.info(ctx, tl, id); err != nil {
			return nil, err
		}
	}
	if v, err = c.afterMerge(ctx, tl, v, o); err != nil {
		return nil, err
	}
	for _, w := range c.askedLook(id, v.Checkpoints, prefix) {
		tl.Event(trace.Warn, "source.snapshot", w, trace.F{"vm": v.Name})
		s.note(w)
	}
	m, plans := machine(v)
	s.Machine = m
	var read []diskPlan
	for _, p := range plans {
		if p.skip == "" {
			read = append(read, p)
		}
	}
	if len(read) == 0 {
		return nil, fmt.Errorf("hyperv: VM %q has no virtual disk that can be copied (%s)", v.Name, strings.Join(m.Notes, "; "))
	}
	s.Running = isRunning(v.State)
	s.RCT = rctUsable(v)
	s.job, s.vmName, s.final = o.Job, v.Name, o.Final
	paths := map[string]string{}
	for _, p := range read {
		paths[p.d.slot()] = p.d.Path
	}
	if !s.RCT {
		tl.Event(trace.Info, "source.refpoint", "no resilient change tracking for this VM: "+rctTracking(v).Why, trace.F{"version": v.Version})
	}
	if s.Running || s.RCT {
		if strings.EqualFold(v.CheckpointType, "Disabled") {
			// Some makers ask for that: it is not taken for a mistake.
			return nil, fmt.Errorf("hyperv: checkpoints are turned off for VM %q, perhaps on purpose. Copy it while it is shut down, or turn them on (Hyper-V Manager, the VM's Settings, Checkpoints)", v.Name)
		}
		if !s.Running {
			s.note(fmt.Sprintf("VM is %s: read through a recovery checkpoint all the same, so that Hyper-V can say what is written before the next copy", strings.ToLower(v.State)))
			s.noteSaved(v.State)
		}
		if o.Space != nil && s.Running {
			// A checkpoint of a running VM grows on the volumes of its
			// disks: none is taken on a volume that is short of room.
			stores, serr := c.checkpointVolumes(v, pathsOf(paths))
			if serr != nil {
				s.note("the free space of the volumes of the VM's disks could not be read (" + serr.Error() + "): this copy runs without hcimig's look at it")
			} else if low := spaceguard.CheckBefore(*o.Space, v.Name, stores); low != nil {
				low.Final, low.SnapWord = o.Final, "checkpoint"
				return nil, low
			} else {
				for i := range stores {
					// What the checkpoint writes at once is no growth that
					// goes on (spaceguard's forecast starts from here).
					stores[i].Free, stores[i].Memory = stores[i].Free-stores[i].Memory, 0
				}
				s.spaceBefore = stores
			}
		}
		s.before = paths
		o.waits("Hyper-V to take the checkpoint")
		if paths, err = s.checkpoint(ctx, v, prefix, read); err != nil {
			return nil, err
		}
	} else {
		s.note(fmt.Sprintf("VM is %s: disks read directly without a checkpoint", strings.ToLower(v.State)))
		s.noteSaved(v.State)
	}

	// Open every disk file, child first through its parent chain.
	o.waits("")
	sp := tl.Step("disk.open", trace.F{"vm": v.Name, "disks": len(read)})
	byPath := map[string]*Disk{}
	var opened []string
	for i := range m.Disks {
		di := &m.Disks[i]
		slot := strings.TrimPrefix(di.Name, "Hard disk ")
		file := paths[slot]
		vd, err := c.cfg.OpenDisk(file)
		if err != nil {
			return nil, sp.End(s.whyUnreadable(ctx, file, fmt.Errorf("hyperv: VM %q disk %s: opening %s: %w", v.Name, slot, file, err)))
		}
		d := &Disk{vd: vd, file: file, s: s, slot: slot}
		if s.RCT && IsGUID(s.CheckpointID) {
			d.change = rctToken(id, s.CheckpointID, slot)
		}
		s.disks = append(s.disks, d)
		if vd.Size() != di.Size {
			if di.Size != 0 {
				s.note(fmt.Sprintf("disk %s: Hyper-V reports %d bytes, the file holds %d; the file wins", slot, di.Size, vd.Size()))
			}
			di.Size = vd.Size()
		}
		di.Table, di.HasESP, di.Bootable, di.BIOSBoot = inventory.ProbeDisk(d.vd, di.SectorSize)
		di.Encrypted = inventory.ProbeEncrypted(d.vd, di.SectorSize)
		byPath[di.Path] = d
		opened = append(opened, fmt.Sprintf("%s=%s(%s,%s)", slot, file, transfer.Human(di.Size), di.Table))
	}
	sp.Set("opened", opened)
	sp.EndMsg(nil, fmt.Sprintf("%d virtual disk file(s) opened", len(opened)))
	m.Disks = inventory.OrderBootFirst(m.Disks)
	for _, di := range m.Disks {
		d := byPath[di.Path]
		d.info = di
		s.Disks = append(s.Disks, d)
	}
	if s.backup != nil {
		s.note(guestBackupNote(*s.backup, s.guestSystem()))
	}
	m.Notes = append(m.Notes, s.Notes...)
	return s, nil
}

func (s *Session) note(n string) { s.Notes = append(s.Notes, n) }

// noteSaved: what the guest of a saved VM still held in memory is not on its
// disks.
func (s *Session) noteSaved(state string) {
	if strings.HasPrefix(strings.ToLower(state), "saved") {
		s.note("the VM is in saved state: what its guest still held in memory is not on its disks, so the copy is like a machine that lost power. Before the final copy, start the VM and shut it down from inside the guest")
	}
}

// checkpoint takes the pass checkpoint and returns, per slot, the file to
// read: the parent of the differencing file each disk got.
func (s *Session) checkpoint(ctx context.Context, v *psVMInfo, prefix string, read []diskPlan) (map[string]string, error) {
	c := s.c
	s.CheckpointName = prefix + time.Now().UTC().Format("20060102T150405Z")
	if !safeName.MatchString(s.CheckpointName) {
		return nil, fmt.Errorf("hyperv: checkpoint name %q is not safe", s.CheckpointName)
	}
	s.own = askedCheckpoint{VM: s.vm, VMName: v.Name, Job: s.job, Name: s.CheckpointName, Asked: time.Now().UTC()}
	for _, cp := range v.Checkpoints {
		s.own.Before = append(s.own.Before, cp.ID)
	}
	if err := c.askedSave(s.own); err != nil {
		s.tl.Event(trace.Info, "source.snapshot", "the checkpoint is not on this host's record while it is made ("+err.Error()+")", nil)
	}
	s.kept = c.askedKeep(s.own)
	s.taken = true // from here on Close looks for it
	var r psCheckpointResult
	op, script, limit := "checkpoint", scriptCheckpoint(s.vm, s.CheckpointName), c.cfg.CallTimeout
	ask := c.askGuest(v, s.final)
	if s.RCT {
		// Asked for up to three times in one call, each with a guest that
		// may take minutes to flush.
		op, script, limit = "rct-checkpoint", scriptRCTCheckpoint(s.vm, s.CheckpointName, ask), 3*limit
	}
	said, err := c.runFor(ctx, s.tl, op, script, &r, limit)
	s.own.HvJob = lastHvJob(said)
	if err != nil {
		c.askedSave(s.own)
		return nil, s.whyRefused(ctx, fmt.Errorf("hyperv: taking checkpoint %q of %q: %w", s.CheckpointName, v.Name, err))
	}
	var cp *psCheckpoint
	for i := range r.Found {
		if r.Found[i].Name == s.CheckpointName {
			if cp != nil {
				return nil, fmt.Errorf("hyperv: two checkpoints named %q", s.CheckpointName)
			}
			cp = &r.Found[i]
		}
	}
	s.CheckpointID = r.CheckpointID
	if cp != nil {
		if s.CheckpointID == "" {
			s.CheckpointID = cp.ID
		}
		s.CheckpointType = cp.Type
	}
	if s.CheckpointID == "" && len(r.Unsure) > 0 {
		return nil, fmt.Errorf("hyperv: Hyper-V made the checkpoint of %q but did not say which of %d new ones it is (%s)", v.Name, len(r.Unsure), strings.Join(r.Unsure, ", "))
	}
	if s.CheckpointID == "" || !IsGUID(s.CheckpointID) {
		s.CheckpointID = ""
		return nil, fmt.Errorf("hyperv: Checkpoint-VM gave no checkpoint id for %q", s.CheckpointName)
	}
	s.own.ID = s.CheckpointID
	c.askedSave(s.own)
	ct := r.CheckpointType
	if ct == "" {
		ct = v.CheckpointType
	}
	switch strings.ToLower(ct) {
	case "recovery":
		if !s.Running {
			// No guest runs that could help, refuse or record a backup; Open
			// has said what state the VM is in.
			n := fmt.Sprintf("recovery checkpoint %q; after the copy it is kept as a reference point, so the next copy reads only what was written", s.CheckpointName)
			if r.Refused != "" {
				n += ". Hyper-V had refused an earlier try: " + psError(r.Refused)
			}
			s.note(n)
			break
		}
		s.Consistency = r.Consistency
		if ask {
			c.guestHelped(s.vm, r.Consistency != "crash")
		}
		if r.Consistency == "crash" {
			s.CrashConsistent = true
			why := fmt.Sprintf("Hyper-V could not take it with the guest's help (%s), so it was taken without", psError(r.Refused))
			if !ask {
				why = "this Linux guest could not help with an earlier one and still runs none of Hyper-V's daemons, so it was not asked again (for the final copy it is)"
			}
			s.note(fmt.Sprintf("recovery checkpoint %q, crash-consistent: %s: the disks are as after a power loss, which a journaling file system and a database recover from at their next start. For a checkpoint the guest prepares, it needs Hyper-V's backup service running (Linux: the hyperv-daemons package, service hv_vss_daemon; Windows: the integration service \"Backup (volume shadow copy)\"). After the copy it is kept as a reference point, so the next copy reads only what was written", s.CheckpointName, why))
			break
		}
		s.note(fmt.Sprintf("recovery checkpoint %q (the kind backup products take; the guest is asked to flush its disks where its integration services allow it); after the copy it is kept as a reference point, so the next copy reads only what was written", s.CheckpointName))
		s.backup = &r
	case "production", "productiononly":
		s.Consistency = "application"
		s.note(fmt.Sprintf("production checkpoint %q (the guest flushed its disks through its integration services)", s.CheckpointName))
	case "":
		s.Consistency = "crash"
		s.note(fmt.Sprintf("standard checkpoint %q (this host has no production checkpoints): the disks are crash-consistent, like a machine that lost power", s.CheckpointName))
	default:
		s.note(fmt.Sprintf("standard checkpoint %q (the VM's checkpoint type is %s): the disks are crash-consistent, like a machine that lost power", s.CheckpointName, ct))
	}
	for _, w := range r.Warnings {
		w = strings.TrimSpace(w)
		if w == "" {
			continue
		}
		s.tl.Event(trace.Warn, "source.snapshot", "Hyper-V: "+w, trace.F{"checkpoint": s.CheckpointName})
		if strings.Contains(strings.ToLower(w), "standard") {
			s.note("the production checkpoint fell back to a standard checkpoint: " + w)
		} else {
			s.note("Hyper-V warned while taking the checkpoint: " + w)
		}
	}
	// chain: per slot the file that holds the disk as it was at the
	// checkpoint (the parent of the differencing file the disk got).
	// moved: Hyper-V's two accounts of it do not agree (yet).
	diffs := map[string]string{}
	s.diffs = diffs
	chain := func(drives []psDrive, cp *psCheckpoint) (out map[string]string, moved string, err error) {
		now := map[string]psDrive{}
		for _, d := range drives {
			now[d.slot()] = d
		}
		atCP := map[string]string{}
		if cp != nil {
			for _, d := range cp.Drives {
				atCP[d.slot()] = d.Path
			}
		}
		out = map[string]string{}
		for _, p := range read {
			slot := p.d.slot()
			d, ok := now[slot]
			if !ok {
				return nil, "", fmt.Errorf("hyperv: disk %s of %q is gone after the checkpoint", slot, v.Name)
			}
			if d.Parent == "" || strings.EqualFold(d.Path, s.before[slot]) {
				return nil, "", fmt.Errorf("hyperv: disk %s of %q did not get a differencing file from checkpoint %q (path %s); its state at the checkpoint cannot be found", slot, v.Name, s.CheckpointName, d.Path)
			}
			if want := atCP[slot]; want != "" && !strings.EqualFold(want, d.Parent) {
				moved = fmt.Sprintf("disk %s of %q: the checkpoint holds %s but the parent of the new file is %s", slot, v.Name, want, d.Parent)
			}
			out[slot] = d.Parent
			diffs[slot] = d.Path
		}
		return out, moved, nil
	}
	out, moved, err := chain(r.Drives, cp)
	if err != nil {
		return nil, err
	}
	if moved == "" {
		return out, nil
	}
	// Hyper-V merged an older differencing file in the same moment (one a
	// merge that failed earlier had left: a checkpoint operation makes it
	// try again). The list of the checkpoint was read in the middle of
	// that. It is read again until both accounts agree; the copy does not
	// fail on it (the lab, 2026-12-07: the pass after a failed merge
	// stopped here, and its rerun half a minute later ran).
	s.tl.Event(trace.Info, "source.snapshot", "Hyper-V changed the chain of disk files while the checkpoint was taken (it merged an older file): "+moved+". The list is read again", trace.F{"checkpoint": s.CheckpointName})
	deadline := time.Now().Add(chainWait)
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(c.cfg.PollEvery):
		}
		var st psStatus
		if rerr := c.run(ctx, s.tl, "status-disks", scriptStatusDisks(s.vm), &st); rerr == nil {
			var cpNow *psCheckpoint
			for i := range st.Checkpoints {
				if strings.EqualFold(st.Checkpoints[i].ID, s.CheckpointID) {
					cpNow = &st.Checkpoints[i]
				}
			}
			if cpNow != nil {
				if out, moved, err = chain(st.Drives, cpNow); err != nil {
					return nil, err
				}
				if moved == "" {
					return out, nil
				}
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("hyperv: %s, still so after %s; not reading either", moved, chainWait)
		}
	}
}

// chainWait: how long a checkpoint waits for Hyper-V's two accounts of the
// disk files to agree again (see checkpoint).
var chainWait = 2 * time.Minute

// Sound ends the reading and says what makes this copy worthless: somebody
// started a VM that was off while it was read (ErrStartedDuringRead). nil: nothing
// does. Another error: that is not known. Close, which sees to the checkpoint and
// can take long over that, goes by the same look.
func (s *Session) Sound() error {
	s.soundOnce.Do(func() {
		atomic.StoreInt32(&s.closed, 1)
		var reads, bytes int64
		for _, d := range s.disks {
			atomic.StoreInt32(&d.closed, 1)
			d.close()
			reads += atomic.LoadInt64(&d.reads)
			bytes += atomic.LoadInt64(&d.bytes)
		}
		if len(s.disks) > 0 {
			secs := time.Since(s.opened).Seconds()
			s.tl.Event(trace.Info, "hyperv.read", fmt.Sprintf("disk reads: %d requests, %s in %.0fs", reads, transfer.Human(bytes), secs),
				trace.F{"reads": reads, "bytes": bytes, "seconds": int64(secs), "disks": len(s.disks)})
		}
		// Read from a checkpoint, a copy is sound whatever the VM did; but the
		// final copy of a VM that was off is what its new VM starts from, and one
		// started meanwhile writes on.
		if s.Machine == nil || s.Running || s.taken && (!s.final || s.nothing) {
			return
		}
		if st, err := s.c.status(context.Background(), s.tl, s.vm); err != nil {
			s.unsound = fmt.Errorf("hyperv: could not check that the VM stayed off: %w", err)
		} else if isRunning(st.State) {
			s.tl.Event(trace.Error, "source.snapshot", ErrStartedDuringRead.Error(), trace.F{"state": st.State})
			s.unsound = ErrStartedDuringRead
		}
	})
	return s.unsound
}

// Close closes the files and removes the pass checkpoint (only that one, by
// its id) waiting for Hyper-V to merge it; for a VM that was off it checks
// that the VM is still off (Sound). It is idempotent.
func (s *Session) Close() error {
	s.once.Do(func() {
		if s.kept != nil {
			defer s.kept()
		}
		ctx, bad := context.Background(), s.Sound()
		switch {
		case s.taken && s.RCT:
			if bad != nil {
				s.nothing = true // the last good copy's point stays the one to go on from
			}
			s.noteMerge()
			if s.closeErr = s.convertOwn(ctx); s.closeErr == nil {
				s.c.askedForget(s.own)
			}
		case s.taken:
			if s.closeErr = s.removeOwn(ctx); s.closeErr == nil {
				s.c.askedForget(s.own)
			}
		}
		if bad != nil {
			s.closeErr = bad
		}
	})
	return s.closeErr
}

// removeOwn removes the pass checkpoint, retrying, and waits until each
// disk is back on the file it had before (the merge was accepted).
func (s *Session) removeOwn(ctx context.Context) error {
	id := s.CheckpointID
	if id == "" {
		// The answer of Checkpoint-VM was lost.
		var err error
		if id, err = s.findOwn(ctx); err != nil {
			return s.leftOn("", err)
		}
		if id == "" {
			s.tl.Event(trace.Info, "source.snapshot-remove", fmt.Sprintf("checkpoint %q was never created; nothing to remove", s.CheckpointName), nil)
			return nil
		}
	}
	// A final copy does not wait for the merge: its cutover goes on, or, when it
	// could not open the disks, its source is given back.
	beside := s.final && (!s.nothing || len(s.Disks) == 0)
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(s.c.cfg.PollEvery)
		}
		if last = s.c.removeCheckpoint(ctx, s.tl, s.vm, id, s.before, s.diffs, beside); last == nil {
			return nil
		}
	}
	return s.leftOn(id, fmt.Errorf("hyperv: the checkpoint %q (%s) was not removed, delete it in Hyper-V Manager: %w", s.CheckpointName, id, last))
}

// removeCheckpoint removes one checkpoint by id and waits for the merge:
// the checkpoint is no longer listed and, when before is given, each of
// those slots is back on its earlier file. A merge that takes longer than
// MergeTimeout is left to Hyper-V with a warning. beside: the merge is
// watched beside the caller (a final copy, whose cutover goes on).
func (c *Client) removeCheckpoint(ctx context.Context, tl *trace.Logger, vm, cpID string, before, diffs map[string]string, beside bool) error {
	if !IsGUID(cpID) {
		return fmt.Errorf("hyperv: %q is not a checkpoint id", cpID)
	}
	var r psRemoveResult
	sent := time.Now()
	if err := c.run(ctx, tl, "remove-checkpoint", scriptRemove(vm, cpID), &r); err != nil {
		return err
	}
	if bool(r.Missing) {
		tl.Event(trace.Info, "source.snapshot-remove", "checkpoint "+cpID+" is already gone", nil)
		return nil
	}
	if beside {
		c.goOnLater(vm, func(ctx context.Context) {
			if err := c.waitMerged(ctx, tl, vm, cpID, before, diffs, sent); err != nil {
				tl.Event(trace.Warn, "source.snapshot-remove", err.Error(), trace.F{"checkpoint": cpID})
			}
		})
		return nil
	}
	return c.waitMerged(ctx, tl, vm, cpID, before, diffs, sent)
}

// waitMerged waits until checkpoint cpID is no longer listed and its
// differencing files are merged (see removeCheckpoint).
func (c *Client) waitMerged(ctx context.Context, tl *trace.Logger, vm, cpID string, before, diffs map[string]string, sent time.Time) error {
	_, _, err := c.waitMergedState(ctx, tl, vm, cpID, before, diffs, sent)
	return err
}

// How long a merge is waited for before Hyper-V's own log is asked whether
// it failed, and how often it is asked again after that.
var mergeAskAfter, mergeAskEvery = 30 * time.Second, 30 * time.Second

// scriptMergeFailed looks in Hyper-V's own log (VMMS, Admin) for "background
// disk merge failed to complete" (event 19100) and "background disk merge
// has been interrupted" (19090) of this VM in the last seconds, and takes it
// only when it is the newest word: when a merge started (19070) or finished
// (19080) after it, Hyper-V has made it good since or is at it (the lab,
// 2026-12-07: the pass after a failed merge quoted the old failure although
// both merges had just finished). The caller asks only about the time since
// it sent its own operation.
//
// Why at all: Hyper-V does not try such a merge again by itself until the next
// checkpoint operation or a stop of the VM, so waiting for it is waiting
// for nothing (the lab: a copy pass held for half an hour, twice). The
// event carries the VM's id as its second value, in upper case (seen on
// Windows Server 2022); Get-VM says "Operating normally" all the while.
func scriptMergeFailed(vm string, seconds int) string {
	return prelude + `$since = (Get-Date).AddSeconds(-` + strconv.Itoa(seconds) + `)
$ev = @(Get-WinEvent -FilterHashtable @{ LogName='Microsoft-Windows-Hyper-V-VMMS-Admin'; Id=19070,19080,19090,19100; StartTime=$since } -ErrorAction SilentlyContinue | Where-Object { ($_.Properties.Count -gt 1 -and [string]$_.Properties[1].Value -ieq '` + vm + `') -or [string]$_.Message -match '` + vm + `' } | Sort-Object TimeCreated -Descending | Select-Object -First 1)
if($ev.Count -gt 0 -and ($ev[0].Id -eq 19100 -or $ev[0].Id -eq 19090)){ Out-Json @{ failed=$true; text=[string]$ev[0].Message } } else { Out-Json @{ failed=$false; text='' } }
`
}

type psMergeFailed struct {
	Failed flag   `json:"failed"`
	Text   string `json:"text"`
}

// waitMergedState is waitMerged that also says whether the merge ended:
// false when it was still running at MergeTimeout, or when Hyper-V's log
// says it failed (both said in the record; neither is an error of the copy:
// the machine runs on, on its differencing file, and Hyper-V merges at the
// next checkpoint operation, which the next copy is).
//
// Only the disks still attached to the VM are waited for. A disk that was
// taken out of the VM while the checkpoint held it never comes back to its
// slot, and Hyper-V does not merge its differencing file (diffs names it):
// the lab, 2026-12-11, waited here for half an hour, the next copy was
// answered only "still busy", and the file stayed on the host. Such a disk
// is named in the record with the file left; hcimig deletes no file of a
// disk it no longer sees attached.
//
// A checkpoint that somebody else took meanwhile (a backup product, a
// person) lies on top: the drive then writes to that one's file, and never
// comes back to its earlier one while it is there. The merge of hcimig's own
// file is over when that file is gone. While it is still there and Hyper-V is
// not merging, there is nothing to wait for: Hyper-V does it when the other
// checkpoint goes.
//
// When ctx ends, so does the wait (goOnLater), without a word.
//
// now: the file each drive writes to when the wait is over, by slot.
func (c *Client) waitMergedState(ctx context.Context, tl *trace.Logger, vm, cpID string, before, diffs map[string]string, sent time.Time) (merged bool, now map[string]string, err error) {
	start := time.Now()
	if sent.IsZero() || sent.After(start) {
		sent = start
	}
	deadline := start.Add(c.cfg.MergeTimeout)
	nextAsk := start.Add(mergeAskAfter)
	told := map[string]bool{}
	// The disks that left the VM are said when the wait is over, with
	// whether their differencing file is still on the host: Hyper-V may
	// merge it when the disk is taken out (the lab, 2026-12-11: the record
	// named a file Hyper-V had merged at the detach).
	var gone []string
	defer func() {
		sort.Strings(gone)
		for _, slot := range gone {
			c.sayGone(context.Background(), tl, slot, before[slot], diffs[slot], cpID)
		}
	}()
	for {
		asked := time.Now()
		st, err := c.status(ctx, tl, vm)
		took := time.Since(asked)
		if ctx.Err() != nil {
			return false, now, nil
		}
		if err == nil {
			listed := false
			for _, cp := range st.Checkpoints {
				listed = listed || strings.EqualFold(cp.ID, cpID)
			}
			back := true
			var covered []string // hcimig's own files with another checkpoint's on top
			own := false         // a drive still writes to hcimig's own file
			if before != nil {
				now = map[string]string{}
				for _, d := range st.Drives {
					now[d.slot()] = d.Path
				}
				for slot, p := range before {
					if now[slot] == "" {
						if !told[slot] {
							told[slot] = true
							gone = append(gone, slot)
						}
						continue
					}
					// Back on its earlier file, or on a file that is no
					// differencing file at all: Hyper-V merged further
					// than this checkpoint (an older file a failed merge
					// had left went with it), and waiting for the earlier
					// name would be waiting for nothing.
					if strings.EqualFold(now[slot], p) || !isDiffFile(now[slot]) {
						continue
					}
					back = false
					if d := diffs[slot]; d != "" && !strings.EqualFold(now[slot], d) {
						covered = append(covered, d)
					} else {
						own = true
					}
				}
			} else {
				back = !st.merging()
			}
			if !listed && !own && len(covered) > 0 {
				back = c.filesGone(ctx, tl, covered)
				if !back && !st.merging() && time.Now().After(nextAsk) {
					tl.Event(trace.Info, "source.snapshot-remove", fmt.Sprintf("another checkpoint was taken on the VM while hcimig's held its disks (a backup, or a person's): Hyper-V merges the file of hcimig's checkpoint %s when that one goes, and this copy does not wait for it. The machine runs on, and nothing of it is lost", cpID), trace.F{"checkpoint": cpID, "files": covered})
					return false, now, nil
				}
			}
			if !listed && back {
				return true, now, nil
			}
			if !listed && IsGUID(vm) && time.Now().After(nextAsk) {
				nextAsk = time.Now().Add(mergeAskEvery)
				var mf psMergeFailed
				if c.run(ctx, tl, "merge-failed", scriptMergeFailed(vm, int(time.Since(sent).Seconds())+2), &mf) == nil && bool(mf.Failed) {
					tl.Event(trace.Warn, "source.snapshot-remove", fmt.Sprintf("Hyper-V could not merge the file of checkpoint %s back into the disk, in its own words: %s. The machine runs on, on that differencing file, and nothing of it is lost. Hyper-V merges it at its next checkpoint operation (the next copy makes one) or when the machine is shut down; this copy does not wait for it. If the file is still there after the migration, merge it in Hyper-V Manager (Edit Disk, Merge) with the machine off",
						cpID, strings.TrimSpace(mf.Text)), trace.F{"checkpoint": cpID, "waited_s": int(time.Since(start).Seconds())})
					return false, now, nil
				}
			}
		}
		if time.Now().After(deadline) {
			if err != nil {
				return false, now, fmt.Errorf("hyperv: checkpoint %s removal sent, but its state cannot be read: %w", cpID, err)
			}
			tl.Event(trace.Info, "source.snapshot-remove", fmt.Sprintf("Hyper-V is still merging the files of checkpoint %s after %s. It goes on by itself and is not waited for any longer; the next copy begins when it is over", cpID, c.cfg.MergeTimeout), nil)
			return false, now, nil
		}
		select {
		case <-ctx.Done():
			return false, now, nil
		case <-time.After(askonce.Pause(c.cfg.PollEvery, 4*took)): // a look costs its host seconds of work, a merge can take an hour
		}
	}
}

// filesGone: none of these files is on the host any more (looked at; a look
// that fails says no).
func (c *Client) filesGone(ctx context.Context, tl *trace.Logger, files []string) bool {
	var fe psFilesExist
	if c.run(ctx, tl, "files-exist", scriptFilesExist(files), &fe) != nil || len(fe.Exists) != len(files) {
		return false
	}
	for _, x := range fe.Exists {
		if x != "no" {
			return false
		}
	}
	return true
}

// Disk is one virtual disk of a session.
type Disk struct {
	info   inventory.Disk
	mu     sync.RWMutex // vd, file and left: the files can become others under a copy (AskPart)
	vd     VirtualDisk
	file   string
	left   []VirtualDisk // what vd was before; a read can be under way in it
	s      *Session
	slot   string          // "SCSI 0:0"
	change string          // ChangeToken; "" = not tracked
	_      [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	reads  int64
	bytes  int64
	closed int32
}

// ErrClosed is returned by reads after Close.
var ErrClosed = errors.New("hyperv: session closed")

// Info implements transfer.SourceDisk.
func (d *Disk) Info() inventory.Disk { return d.info }

// File is the virtual disk file read (the checkpoint's parent for a running VM).
func (d *Disk) File() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.file
}

func (d *Disk) disk() VirtualDisk {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.vd
}

// ReadAt implements transfer.SourceDisk.
func (d *Disk) ReadAt(p []byte, off int64) (int, error) {
	if atomic.LoadInt32(&d.closed) != 0 {
		return 0, ErrClosed
	}
	n, err := d.disk().ReadAt(p, off)
	atomic.AddInt64(&d.reads, 1)
	atomic.AddInt64(&d.bytes, int64(n))
	return n, err
}

// ProbeRead (transfer.SharedDisk): how long a VM on the storage of this disk
// waits for one small read right now (vhdx.Disk.ProbeRead).
func (d *Disk) ProbeRead(off int64) (time.Duration, error) {
	p, ok := d.disk().(interface {
		ProbeRead(off int64) (time.Duration, error)
	})
	if !ok {
		return 0, errors.New("hyperv: this disk file has no read past the file cache")
	}
	if atomic.LoadInt32(&d.closed) != 0 {
		return 0, ErrClosed
	}
	return p.ProbeRead(off)
}

// DiskLoad (transfer.SharedDisk): the host counts its own requests only, and on
// a cluster's volume the other hosts' VMs are at work too. No count, then: the
// VMs are always taken to be at work.
func (d *Disk) DiskLoad() (transfer.DiskLoad, bool) { return transfer.DiskLoad{}, false }

// Allocated passes the virtual disk's allocation map on: unallocated blocks
// of a dynamic or differencing file are skipped without reading.
func (d *Disk) Allocated() ([]transfer.Extent, bool) {
	if h, ok := d.disk().(transfer.AllocHinter); ok {
		return h.Allocated()
	}
	return nil, false
}

var (
	_ transfer.AllocHinter = (*Disk)(nil)
	_ transfer.SharedDisk  = (*Disk)(nil)
	_ transfer.PartAsker   = (*Disk)(nil)
)

// isDiffFile: a differencing file of a checkpoint by its name (.avhdx, .avhd).
func isDiffFile(p string) bool {
	l := strings.ToLower(p)
	return strings.HasSuffix(l, ".avhdx") || strings.HasSuffix(l, ".avhd")
}

// askGuest: whether the guest of v is asked to help with the checkpoint. One that
// could not when it was last asked is not asked again while it is a Linux in which
// Hyper-V's daemons do not run: it cannot, and Hyper-V writes errors into its own log
// each time (scriptRCTCheckpoint). For a final copy it is asked in any case.
func (c *Client) askGuest(v *psVMInfo, final bool) bool {
	c.helpMu.Lock()
	defer c.helpMu.Unlock()
	return final || !v.silent || !c.noHelp[strings.ToLower(v.ID)]
}

// guestHelped keeps whether the guest of a VM could help when it was asked. A
// program that is started anew asks once more.
func (c *Client) guestHelped(id string, could bool) {
	c.helpMu.Lock()
	defer c.helpMu.Unlock()
	if c.noHelp == nil {
		c.noHelp = map[string]bool{}
	}
	c.noHelp[strings.ToLower(id)] = !could
}

// guestSystem: "windows" or "linux" by the file systems on the VM's disks
// as the checkpoint holds them, the boot disk first; "" when they do not
// say. The disks are asked, not the guest (guest.go), which may say nothing.
func (s *Session) guestSystem() string {
	for _, sd := range s.Disks {
		d, ok := sd.(*Disk)
		if !ok {
			continue
		}
		if sys := inventory.ProbeSystem(d.disk(), d.info.SectorSize); sys != "" {
			return sys
		}
	}
	return ""
}

// guestBackupNote says what kind of backup the guest's backup service was
// asked for when a recovery checkpoint was taken with its help, and what
// that means in the guest (system: "windows", "linux", "" not known). A
// Windows guest takes the checkpoint as a backup of its own: its
// applications' writers see one, and Active Directory notes a backup time
// (event 1917). A Linux guest's backup daemon (hv_vss_daemon) only freezes
// its file systems for it (the lab, 2026-12-11: a Debian guest was given
// the Windows text at every copy).
func guestBackupNote(r psCheckpointResult, system string) string {
	if system == "linux" {
		return "the guest's backup daemon (hv_vss_daemon) froze its file systems for the checkpoint and let them go on; nothing in a Linux guest records it as a backup"
	}
	if system != "windows" {
		what := "the guest's backup service was asked for a backup of the type copy, and the host took it"
		switch {
		case r.CopyRefused != "":
			what = "Hyper-V refused a backup of the type copy in the guest (" + psError(r.CopyRefused) + "); the guest's own backup type was used"
		case r.GuestBackupType != "copy":
			what = "this Hyper-V has no setting for the guest's backup type (Windows Server 2016 and later have it); the guest's backup service chose its own"
		}
		return what + "; a Windows guest's applications take it for a backup (Active Directory and SQL Server record one), a Linux guest's file systems are only frozen for it"
	}
	const inside = "; inside a Windows guest the applications take it for a backup: Active Directory records a backup at each copy (event 1917; repadmin /showbackup shows the copy's time), so a migration copy resets its warning about a directory without a backup, and SQL Server adds a row to its backup history"
	switch {
	case r.GuestBackupType == "copy":
		// Run on the lab (2026-12-11): the host took the type copy; SQL
		// Server's rows were copy-only, and Active Directory still noted a
		// backup at every copy. Said as it is, not as avoided.
		return "the guest's backup service was asked for a backup of the type copy, and the host took it: SQL Server records the copy as copy-only (no log truncated, no differential base moved); " +
			"Active Directory records a backup all the same (event 1917; repadmin /showbackup shows this copy's time), so every migration copy on this route resets its warning about a directory without a backup: keep your own backups of a domain controller going"
	case r.CopyRefused != "":
		return "Hyper-V refused a backup of the type copy in the guest (" + psError(r.CopyRefused) + "); the checkpoint was taken with the guest's own backup type, which may truncate application logs (SQL Server, Exchange)" + inside
	default:
		return "this Hyper-V has no setting for the guest's backup type (Windows Server 2016 and later have it); the guest's backup service chose its own" + inside
	}
}

// scriptFilesExist: for each path, "yes" when the file is there.
func scriptFilesExist(paths []string) string {
	return prelude + `$p = @(` + psStrings(paths) + `)
Out-Json @{ exists = @($p | ForEach-Object { if(Test-Path -LiteralPath $_ -PathType Leaf){ 'yes' } else { 'no' } }) }
`
}

type psFilesExist struct {
	Exists list[string] `json:"exists"`
}

// sayGone says what became of a disk that left the VM while checkpoint
// cpID held it: its differencing file left on the host, or merged by
// Hyper-V when the disk was taken out (looked at, not assumed).
func (c *Client) sayGone(ctx context.Context, tl *trace.Logger, slot, file, diff, cpID string) {
	f := trace.F{"slot": slot, "left": diff, "checkpoint": cpID}
	if diff != "" {
		var fe psFilesExist
		err := c.run(ctx, tl, "files-exist", scriptFilesExist([]string{diff}), &fe)
		switch {
		case err == nil && len(fe.Exists) == 1 && fe.Exists[0] == "no":
			f["left"], f["merged"] = "", true
			tl.Event(trace.Info, "source.snapshot-remove", goneMergedText(slot, file, diff, cpID), f)
			return
		case err == nil && len(fe.Exists) == 1 && fe.Exists[0] == "yes":
			f["seen"] = true
		default:
			f["seen"] = false // could not look: said as left, the safe word
		}
	}
	tl.Event(trace.Warn, "source.snapshot-remove", goneDiskText(slot, file, diff, cpID), f)
}

// goneMergedText: a disk left the VM while a checkpoint held it, and Hyper-V
// merged its differencing file at that moment: nothing is left of it.
func goneMergedText(slot, file, diff, cpID string) string {
	return fmt.Sprintf("disk %s (%s) is no longer attached to the VM: it was taken out while checkpoint %s held it. Its differencing file %s is not on the host any more: merged by Hyper-V when the disk was taken out, so nothing of it is left to delete. The other disks are merged as usual",
		slot, file, cpID, diff)
}

// goneDiskText: a disk left the VM while a checkpoint of hcimig held it.
func goneDiskText(slot, file, diff, cpID string) string {
	left := diff
	if left == "" {
		left = "the differencing file (.avhdx) of " + file
	}
	return fmt.Sprintf("disk %s (%s) is no longer attached to the VM: it was taken out while checkpoint %s held it, so Hyper-V does not merge its differencing file back. Left on the host: %s; it belongs to a disk no longer attached; delete it when you are sure (it holds what was written to that disk after the checkpoint; hcimig does not delete a file of a disk it no longer sees attached). The other disks are merged as usual",
		slot, file, cpID, left)
}

// NothingCopied tells the session that its pass leaves nothing to go on from
// (refused, failed): Close removes its checkpoint instead of keeping it as a
// reference point. A pass whose data did not reach the new VM must not
// become the point the next copy reads from, and with at most two points
// kept per job, refused tries pushed out the last good copy's (the lab,
// 2026-12-11: the next copy compared 48 GiB in full). The last good
// copy's point stays, and the next copy reads what was written since it.
func (s *Session) NothingCopied() { s.nothing, s.unfinished = true, nil }

// unfinishedEnd is how a pass that did not finish ended, for its
// reference point: "paused", "stopped" or "broken off", and per slot how far
// it had compared.
type unfinishedEnd struct {
	how   string
	reach map[string]int64
}

// KeepUnfinished tells the session that its pass was paused by the manager,
// stopped by a person or broken off (the connection to the new VM was lost,
// the free-space watch ended it) part way, after it had compared the whole
// blocks that reach names (transfer.Unfinished.Reach): Close keeps its checkpoint
// as a reference point marked unfinished, so that the next copy of the
// same reader can go on from it (AskChangedSince). It is never a good
// copy's: the reference points of the last good copies stay as they are.
// how: "paused", "stopped" or "broken off". A pass that was refused, whose
// VM could not be read, or that had compared nothing calls NothingCopied
// instead; so does an empty reach here.
func (s *Session) KeepUnfinished(how string, reach []transfer.DiskReach) {
	m := map[string]int64{}
	for _, r := range reach {
		if r.Kept > 0 {
			m[strings.TrimPrefix(r.Name, "Hard disk ")] = r.UpTo
		}
	}
	if len(m) == 0 {
		s.NothingCopied()
		return
	}
	s.nothing, s.unfinished = false, &unfinishedEnd{how: how, reach: m}
}
