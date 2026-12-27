package nutanix

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/iscsi"
	"hcimig/internal/platform"
	"hcimig/internal/spaceguard"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// Options controls Open.
type Options struct {
	// TaskTimeout bounds each snapshot and image task (default 30 minutes;
	// creating an image copies metadata, not data, but a busy cluster can
	// queue tasks). Deleting gets the same bound.
	TaskTimeout time.Duration
	// Trace receives the steps source.snapshot, source.image (one per disk)
	// and source.snapshot-remove; use the pass's logger (job and pass set).
	// nil uses Config.Trace.
	Trace *trace.Logger
	Logf  func(format string, args ...interface{})
	// Now overrides the clock used in object names (tests).
	Now func() time.Time
	// Owner: the id of the manager this reader works for. Its snapshots and
	// images are named hcimig-<vm>-m<Owner>-<time>, and only its own
	// leftovers (and those of Adopt) are removed; another manager's mean
	// that manager copies the VM, and Open stops (OtherManagerError).
	// Names without an id (before ids existed) stay leftovers anyone
	// removes, so an upgrade does not leave them behind.
	Owner string
	Adopt []string
	// TrackChanges: keep the snapshot of each pass on the cluster for a
	// later pass to ask Prism which regions changed since
	// (Disk.ChangedSince), so it reads only those. At most two snapshots of
	// earlier passes are kept per VM and Owner: the one of the last pass
	// that ended well and the one of the last pass that opened (see the
	// top of changes.go for when each goes).
	TrackChanges bool
	// LastPass: with TrackChanges, this pass still compares with a kept
	// snapshot, but its own is removed at Close. The kept snapshot it asked
	// about stays (the pass may be run again with the same token); it goes
	// with Client.RemoveKept when the VM is no longer read.
	LastPass bool
	// NoISCSI: read through the image download only, never over iSCSI, which has no
	// encryption (manager.Command.EncryptedOnly).
	NoISCSI bool
	// ISCSIDial connects to an iSCSI portal or the controller VM it hands
	// the session to (tests, tunnels); nil dials TCP directly.
	ISCSIDial func(ctx context.Context, addr string) (net.Conn, error)
	// ISCSIInitiator overrides the iSCSI initiator name (tests).
	ISCSIInitiator string
	// ProtectionDomain: read the pass through a snapshot of a protection
	// domain, so that Prism can say which regions changed since the last
	// pass (pd.go): PDAuto (hcimig's own domain for a VM in none, removed
	// by Client.RemoveKept), PDExisting (also the domain a VM is already
	// in, changing nothing of it but adding snapshots), PDOff or "" (as
	// before: no protection-domain route). Its snapshots are kept between
	// passes as with TrackChanges, whatever TrackChanges says; LastPass
	// applies. When the route cannot be used the pass reads a plain
	// snapshot and says why.
	ProtectionDomain PDMode
	// IgnoreAllocated: do not say which regions of a disk hold data
	// (Disk.Allocated); the list was caught wrong for this machine.
	IgnoreAllocated bool
	// Space: the free space kept on the storage containers of a running VM's
	// disks (space.go); below it Open gives a *spaceguard.LowError. nil: no
	// look.
	Space *spaceguard.Config
}

var ownerRe = regexp.MustCompile(`^m([0-9a-f]{8})-`)

// nameOwner: the manager id in an object name that starts with prefix.
func nameOwner(name, prefix string) string {
	if m := ownerRe.FindStringSubmatch(strings.TrimPrefix(name, prefix)); m != nil {
		return m[1]
	}
	return ""
}

// Way: how the disks are read.
func (s *Session) Way() platform.Way {
	if s.clear {
		return platform.Way{How: platform.WayISCSI, Clear: true, From: s.iscsiAt}
	}
	return platform.Way{How: platform.WayHTTPS}
}

// OtherManagerError: the VM has a snapshot or image of another manager.
type OtherManagerError struct{ VM, Object, Owner string }

func (e *OtherManagerError) Error() string {
	return fmt.Sprintf("manager %s is copying this VM: VM %q has its %s. Nothing was removed. If that manager is gone for good, take this machine over from it (Take over, or: hcimig ctl takeover <job> %s)",
		e.Owner, e.VM, e.Object, e.Owner)
}

// Session is an opened VM: a snapshot, one temporary image per disk, and
// the disks ready to read. Close must always be called; it is also run by
// itself when the context given to OpenContext is cancelled.
type Session struct {
	Machine *inventory.Machine
	Disks   []transfer.SourceDisk
	// WasOff: the VM was off when it was read, before its snapshot.
	WasOff bool

	c       *Client
	vm      string
	vmName  string
	tl      *trace.Logger
	logf    func(format string, args ...interface{})
	timeout time.Duration

	ctx    context.Context // cancelled by Close: stops reads in flight
	cancel context.CancelFunc

	snap object // the snapshot (of the protection domain on the pdRoute)
	// pdRoute: this pass reads a snapshot of protection domain pd (pd.go).
	pdRoute     bool
	iscsiAt     string     // where the volume groups are reached (iscsiAddress)
	clear       bool       // the disks are read from there
	pd          string     // the protection domain read through
	pdForeign   bool       // pd is the VM's own domain, not hcimig's (PDExisting)
	vmAlone     bool       // snap is one of this VM alone, not of pd (vmsnap.go)
	pdVMs       int        // how many VMs pd holds (pdForeign)
	adoptMu     sync.Mutex // keptPD
	ignoreAlloc bool       // Options.IgnoreAllocated
	spaceBefore []spaceguard.Store
	spaceDisks  []vdisk
	now         func() time.Time
	images      []*object
	vgs         []*object        // volume groups made for the iSCSI route, one per disk (vg.go; under objMu)
	logins      []*iscsi.Session // their iSCSI sessions (under objMu)
	track       bool             // Options.TrackChanges
	keep        bool             // the snapshot stays at Close (under objMu)
	opened      bool             // Open succeeded (under objMu)
	owner       string           // Options.Owner
	kept        []*object        // snapshots of earlier passes kept to compare with, newest first (at most maxKept)
	asked       map[string]bool  // uuids of kept snapshots named by a ChangedSince token (under objMu)
	objMu       sync.Mutex
	closed      int32
	once        sync.Once
	done        chan struct{}
	err         error
	removed     []string
}

// object is a snapshot or an image this session created (or asked for).
type object struct {
	kind string // "snapshot" | "image" | "volume group" | "pd snapshot"
	name string
	// pd snapshot: its protection domain, the schedule id it was asked
	// with, and the files of the VM's disks in it by vmdisk uuid.
	pd    string
	sched string
	files map[string]string
	uuid  string // the uuid we asked for
	alt   string // another uuid the cluster reported for it, if different
	sent  bool   // the create request was sent: it may exist
	found bool   // seen on the cluster
	gone  bool
}

func (o *object) String() string {
	s := fmt.Sprintf("%s %q (uuid %s", o.kind, o.name, o.uuid)
	if o.alt != "" && o.alt != o.uuid {
		s += " or " + o.alt
	}
	return s + ")"
}

// SnapshotName is the name of the session snapshot.
func (s *Session) SnapshotName() string { return s.snap.name }

// SnapshotUUID is the uuid of the session snapshot.
func (s *Session) SnapshotUUID() string {
	if s.snap.alt != "" {
		return s.snap.alt
	}
	return s.snap.uuid
}

// ImageNames lists the temporary images of the session.
func (s *Session) ImageNames() []string {
	var out []string
	for _, o := range s.images {
		out = append(out, o.name)
	}
	return out
}

// ShortID is the part of a VM uuid that goes into object names.
func ShortID(vm string) string {
	s := strings.ToLower(strings.ReplaceAll(vm, "-", ""))
	if len(s) > 8 {
		s = s[:8]
	}
	return s
}

// NamePrefix is the start of every object name this package gives for vm.
func NamePrefix(vm string) string { return Prefix + ShortID(vm) + "-" }

// annotation marks an image with the full VM uuid, so that leftover
// cleanup never touches an image made for another VM whose uuid happens to
// start the same way.
func annotation(vm, vmName, disk string) string {
	return fmt.Sprintf("Temporary image made by hcimig from a snapshot of VM %q (vm %s) to copy its disk %s. "+
		"It is deleted when the copy pass ends; if hcimig is no longer running it is safe to delete.", vmName, vm, disk)
}

// Open prepares a VM for one pass: leftovers of earlier runs are removed, a
// snapshot is taken (also of a powered-off VM, which may be started while
// it is read) and every data disk of the snapshot is cloned into a
// temporary image that is read over HTTPS.
func (c *Client) Open(vm string, o Options) (*Session, error) {
	return c.OpenContext(context.Background(), vm, o)
}

// OpenContext is Open with a context that bounds the whole session: when it
// is cancelled during Open, Open removes what it created and fails; when it
// is cancelled later, the session closes itself (reads fail, the images and
// the snapshot are deleted) and Close returns the outcome.
func (c *Client) OpenContext(ctx context.Context, vm string, o Options) (*Session, error) {
	if o.TaskTimeout <= 0 {
		o.TaskTimeout = 30 * time.Minute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	logf := o.Logf
	if logf == nil {
		logf = c.logf
	}
	tl := o.Trace
	if tl == nil {
		tl = c.cfg.Trace
	}
	sctx, cancel := context.WithCancel(ctx)
	s := &Session{c: c, vm: vm, tl: tl, logf: logf, timeout: o.TaskTimeout, ctx: sctx, cancel: cancel, done: make(chan struct{}), track: o.TrackChanges, owner: o.Owner, now: o.Now,
		ignoreAlloc: o.IgnoreAllocated}
	c.sign.copies.Add(1)
	ok := false
	defer func() {
		if !ok {
			if err := s.Close(); err != nil {
				logf("%v", err)
			}
		}
	}()

	v, err := c.vmInfo(sctx, vm)
	if err != nil {
		return nil, err
	}
	s.vmName = v.cfg.Name
	if len(v.disks) == 0 {
		return nil, fmt.Errorf("nutanix: VM %q has no data disks to copy (CD-ROMs and volume-group disks are not copied)", v.cfg.Name)
	}
	var probs []string
	for _, d := range v.disks {
		switch {
		case d.Size <= 0:
			probs = append(probs, fmt.Sprintf("disk %s: Prism reports no size for it (vm_disk_info[].size)", d.Label))
		case d.Bus == "" || d.Index < 0:
			probs = append(probs, fmt.Sprintf("disk %s: Prism reports no bus/index for it (disk_address)", d.Label))
		}
	}
	if len(probs) > 0 {
		return nil, fmt.Errorf("nutanix: VM %q cannot be read:\n  %s", v.cfg.Name, strings.Join(probs, "\n  "))
	}
	if o.Space != nil {
		var low *spaceguard.LowError
		if s.spaceBefore, low = c.checkSpace(sctx, v, *o.Space, o.LastPass); low != nil {
			// What is kept for this VM holds space there too. Not given up
			// when only this copy's own growth would not fit any more: a copy
			// without it reads the whole disk and holds its snapshot longer.
			if low.Store.Free < low.Floor-low.Need {
				if err := c.RemoveKept(sctx, vm, o.Owner); err != nil {
					logf("%v", err)
				}
			}
			return nil, low
		}
		s.spaceDisks = v.disks
	}
	m := v.machine()
	upgrading := make(chan bool, 1)
	go func() { upgrading <- c.upgrading(sctx) }() // side by side with the lists of removeLeftovers

	// 1. Snapshot (after removing our own leftovers).
	stamp := o.Now().UTC().Format("20060102T150405Z")
	own := ""
	if o.Owner != "" {
		own = "m" + o.Owner + "-"
	}
	name := NamePrefix(vm) + own + stamp
	s.snap = object{kind: "snapshot", name: name, uuid: newUUID()}
	sp := tl.Step("source.snapshot", trace.F{"vm": v.cfg.Name, "vm_uuid": vm, "power": strings.ToUpper(v.cfg.PowerState),
		"snapshot": s.snap.name, "cluster": c.about.Name})
	mine := map[string]bool{o.Owner: true, "": true}
	for _, a := range o.Adopt {
		mine[a] = true
	}
	keepN := 0
	if o.TrackChanges {
		keepN = maxKept
	}
	n, kept, other := c.removeLeftovers(sctx, v, vm, s.snap.name, mine, keepN, c.confirmed(vm, o.Owner), o.Owner, logf, sp, o.TaskTimeout)
	if other != nil {
		other.VM = v.cfg.Name
		return nil, sp.End(other)
	}
	if <-upgrading {
		n := "the cluster is being upgraded: its controller VMs restart one after the other, and a copy waits for each of them. Wait for the end of the upgrade before the cutover"
		logf("nutanix: %s", n)
		m.Notes = append(m.Notes, n)
	}
	if n != "" {
		m.Notes = append(m.Notes, n)
	}
	// Protection domains of hcimig for this VM, from the list vmInfo read:
	// an earlier run's go (the one in use stays). Nothing is asked of the
	// cluster when there is none.
	inUse := ""
	if o.ProtectionDomain.On() {
		inUse = pdName(vm, o.Owner)
	}
	if probs, other := c.pdLeftovers(sctx, v.pds, vm, inUse, mine, logf); other != nil {
		other.VM = v.cfg.Name
		return nil, sp.End(other)
	} else if len(probs) > 0 {
		pn := "leftover protection domains of hcimig could not all be removed (remove the VM from them and delete them in Prism > Data Protection): " + strings.Join(probs, "; ")
		logf("nutanix: %s", pn)
		sp.Warnf("%s", pn)
		m.Notes = append(m.Notes, pn)
	}
	if len(kept) > 0 {
		s.kept = kept
		var names []string
		for _, k := range kept {
			names = append(names, k.name)
		}
		sp.Set("kept_snapshot", strings.Join(names, ", "))
		logf("nutanix: snapshot(s) %s of earlier passes kept to ask what changed since", strings.Join(names, ", "))
	}
	// With the option, the pass reads a snapshot of a protection domain
	// (pd.go); when that cannot be done it reads as without it.
	var disks []*Disk
	route := ""
	if o.ProtectionDomain.On() {
		var pdDisks []*Disk
		var pdKept []*object
		var err error
		if why := c.pdFailed(vm, o.Owner); why != "" && o.LastPass {
			err = fmt.Errorf("the copy before could not do it (%s), and a final copy does not try again", why)
		} else {
			pdDisks, pdKept, err = s.openPD(sctx, o, v, m.Disks, maxKept, logf)
			if sctx.Err() == nil {
				c.pdNote(vm, o.Owner, err)
			}
		}
		if err != nil {
			if sctx.Err() != nil {
				return nil, sp.End(sctx.Err())
			}
			s.objMu.Lock()
			s.pdRoute = false
			s.snap = object{kind: "snapshot", name: name, uuid: newUUID()}
			s.objMu.Unlock()
			logf("nutanix: not tracking changes through a protection domain for this copy (%v); a plain snapshot is read and the whole disk compared", err)
			sp.Warnf("not read through a protection-domain snapshot (%v): a plain snapshot is read, the whole disk compared", err)
			m.Notes = append(m.Notes, "changes were not tracked through a protection domain for this copy ("+err.Error()+"): a plain snapshot was read and the whole disk compared")
		} else {
			disks = pdDisks
			s.kept, s.track = pdKept, true
			s.clear = true
			route = fmt.Sprintf("iSCSI, which is not encrypted, from temporary volume groups of snapshot %s %s (Data Services IP %s)", s.snap.uuid, s.snap.of(), s.iscsiAt)
			if !s.vmAlone {
				sp.Set("protection_domain", s.pd)
			}
			sp.Set("pd_snapshot", s.snap.uuid)
			var names []string
			for _, k := range pdKept {
				names = append(names, k.uuid)
			}
			if len(names) > 0 {
				sp.Set("kept_snapshot", strings.Join(names, ", "))
				logf("nutanix: snapshot(s) %s %s kept from earlier passes to ask what changed since", strings.Join(names, ", "), s.snap.of())
			}
			m.Tracking = &inventory.Tracking{Short: true, How: PDTrackingHow, Why: s.pdWords()}
		}
	}
	if !o.ProtectionDomain.On() && len(c.vmSnapsOf(vm, o.Owner)) > 0 {
		// The setting was switched off since the last copy.
		for _, p := range c.removeVMSnaps(sctx, vm, o.Owner) {
			logf("nutanix: not removed: %s (it expires by itself)", p)
		}
	}
	var snap *snapshotDTO
	var snapDisks map[string]vmDiskInfo
	if snap == nil && !s.pdRoute {
		var err error
		snap, err = s.createSnapshot(sctx)
		if err != nil {
			return nil, sp.End(err)
		}
		sp.Set("snapshot_uuid", s.SnapshotUUID())
		logf("nutanix: took snapshot %q (%s) of %q", s.snap.name, s.SnapshotUUID(), v.cfg.Name)
	}
	sp.End(nil)

	if !s.pdRoute {
		// 2. Find each disk in the snapshot.
		// Its bus/index names it; failing that (a snapshot may give only the
		// vmdisk of its own copy), the bus/index or the vmdisk of the live disk
		// it came from (source_disk_address).
		liveByVMDisk := map[string]string{}
		for _, d := range v.disks {
			if d.VMDiskUUID != "" {
				liveByVMDisk[d.VMDiskUUID] = diskKey(d.Bus, d.Index)
			}
		}
		if snapDisks == nil {
			snapDisks = snapshotDisks(snap.VMCreateSpec.specDisks(), liveByVMDisk)
		}
		if len(snapDisks) == 0 {
			return nil, fmt.Errorf("nutanix: snapshot %q (%s) lists no disks (GET v2.0/snapshots/%s: no non-CD-ROM entry with a disk_address in vm_create_spec.vm_disk_info or vm_disks; the cluster sent: %s)",
				s.snap.name, s.SnapshotUUID(), s.SnapshotUUID(), snap.specShown())
		}

		// 3. Check every disk against the snapshot.
		for _, d := range v.disks {
			sd, okd := snapDisks[diskKey(d.Bus, d.Index)]
			if !okd {
				return nil, fmt.Errorf("nutanix: disk %s of VM %q is not in snapshot %q; the VM's disks changed while the snapshot was taken, run again",
					d.Label, v.cfg.Name, s.snap.name)
			}
			if sd.DiskAddress == nil || sd.DiskAddress.VMDiskUUID == "" {
				return nil, fmt.Errorf("nutanix: snapshot %q reports disk %s without a vmdisk_uuid; it cannot be cloned (the cluster sent: %s)", s.snap.name, d.Label, snap.specShown())
			}
			if sd.DiskAddress.VMDiskUUID == d.VMDiskUUID && snap.GroupUUID == "" {
				return nil, fmt.Errorf("nutanix: snapshot %q names disk %s by the VM's live vmdisk_uuid but gives no group_uuid; a clone of it would copy the running disk, not the snapshot", s.snap.name, d.Label)
			}
			if sz := sd.size(); sz > 0 && sz != d.Size {
				return nil, fmt.Errorf("nutanix: disk %s is %d bytes in the snapshot but %d bytes in the VM configuration", d.Label, sz, d.Size)
			}
		}

		// 4. Read the disks: over iSCSI from a volume group of the snapshot
		// (vg.go) when that works, else through one temporary image per disk.
		if o.NoISCSI {
			route = "the image download over HTTPS (this connection is read encrypted only, and iSCSI is not)"
		} else if vd, err := s.openVGs(sctx, o, v, snap, snapDisks, m.Disks); err == nil {
			disks, s.clear = vd, true
			route = fmt.Sprintf("iSCSI, which is not encrypted, from temporary volume groups (Data Services IP %s)", s.iscsiAt)
		} else {
			if sctx.Err() != nil {
				return nil, sctx.Err()
			}
			route = "the image download, because iSCSI could not be used: " + err.Error()
			logf("nutanix: not reading over iSCSI: %v; reading through the image download instead", err)
			tl.Event(trace.Warn, "source.volume-group", "not read over iSCSI, read through the image download instead: "+err.Error(), trace.F{"error": err.Error()})
		}
		if disks == nil {
			disks = make([]*Disk, len(v.disks))
			for i, d := range v.disks {
				sd := snapDisks[diskKey(d.Bus, d.Index)]
				if sd.DiskAddress.VMDiskUUID == d.VMDiskUUID {
					logf("nutanix: disk %s: the image is cloned from vmdisk %s as it is in snapshot group %s", d.Label, d.VMDiskUUID, snap.GroupUUID)
				}
				img := &object{kind: "image", name: s.snap.name + "-" + d.Label, uuid: newUUID()}
				s.objMu.Lock()
				s.images = append(s.images, img)
				s.objMu.Unlock()
				isp := tl.Step("source.image", trace.F{"vm": v.cfg.Name, "disk": d.Label, "image": img.name, "size": d.Size,
					"snapshot": s.snap.name})
				dd, err := s.makeImage(sctx, img, d, sd, snap.GroupUUID, m.Disks[i])
				if err != nil {
					return nil, isp.End(err)
				}
				isp.Set("image_uuid", dd.imageUUID)
				isp.Set("ranged", !dd.streaming())
				isp.End(nil)
				disks[i] = dd
			}
		}
		for i, d := range v.disks {
			sd := snapDisks[diskKey(d.Bus, d.Index)]
			disks[i].snapUUID, disks[i].snapPath = s.SnapshotUUID(), sd.DiskAddress.NDFSFilepath
			disks[i].key, disks[i].liveVMDisk = diskKey(d.Bus, d.Index), d.VMDiskUUID
		}
	} // !s.pdRoute
	m.Notes = append(m.Notes, "disks read through "+route)

	// Look at the contents: partition table, ESP, bootability. A boot disk
	// named in the VM's boot configuration wins; otherwise the first
	// bootable disk, falling back to the lowest bus/index.
	//
	// Seen on AOS 7.3.0.6 (2026-12-09): the image download ignores Range,
	// so a disk is one forward stream. The encryption check reads the first
	// sector of every partition, and a recovery partition near the end of
	// a 200 GB disk made opening it stream nearly the whole disk, after
	// which the copy started the download again from byte 0. On a streamed
	// disk these checks see only the first probeStreamLimit bytes.
	explicitBoot := v.boot >= 0
	for i, dd := range disks {
		di := &m.Disks[i]
		var r io.ReaderAt = dd
		if dd.streaming() {
			r = &capReader{r: dd, lim: probeStreamLimit}
		}
		di.Table, di.HasESP, di.Bootable, di.BIOSBoot = inventory.ProbeDisk(r, 512)
		di.Encrypted = inventory.ProbeEncrypted(r, 512)
		if cr, ok := r.(*capReader); ok && cr.cut {
			m.Notes = append(m.Notes, fmt.Sprintf("disk %s: Prism sends it only as one stream from the start (no HTTP Range), so partitions that start after the first %s were not checked for BitLocker/LUKS before the copy",
				dd.info.Name, transfer.Human(probeStreamLimit)))
		}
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
	if s.WasOff = strings.EqualFold(v.cfg.PowerState, "OFF"); s.WasOff {
		m.Notes = append(m.Notes, "VM is powered off; it was still read from a snapshot, so starting it meanwhile is harmless")
	}
	if s.pdRoute {
		m.Notes = append(m.Notes, "read from a snapshot of "+s.pdWords()+"; the regions changed since hcimig's snapshot of the last copy are asked from Prism; when the answer is not usable the whole disk is read and only differing blocks are sent")
	} else if o.TrackChanges {
		m.Notes = append(m.Notes, "changed regions between the snapshots of two passes are asked from Prism; when the answer is not usable the whole disk is read and only differing blocks are sent")
	} else {
		m.Notes = append(m.Notes, "changed regions are not tracked: every pass reads the whole disk and only differing blocks are sent")
	}
	for _, dd := range disks {
		if dd.streaming() {
			m.Notes = append(m.Notes, fmt.Sprintf("disk %s: the cluster ignored HTTP Range requests; the image is read as one stream (a backward jump restarts it from the beginning)", dd.info.Name))
		}
	}
	s.Machine = m
	s.objMu.Lock()
	s.opened = true
	s.keep = !o.LastPass && (s.pdRoute || o.TrackChanges)
	s.objMu.Unlock()
	ok = true
	go func() {
		select {
		case <-sctx.Done():
			if atomic.LoadInt32(&s.closed) == 0 {
				logf("nutanix: interrupted; removing the images and snapshot of %q", s.vmName)
				if err := s.Close(); err != nil {
					logf("%v", err)
				}
			}
		case <-s.done:
		}
	}()
	return s, nil
}

// probeStreamLimit bounds the checks at open of a disk that can only be
// streamed (tunable in tests).
var probeStreamLimit int64 = 1 << 30

// capReader serves reads below lim and answers EOF beyond it, noting that
// it did.
type capReader struct {
	r   io.ReaderAt
	lim int64
	cut bool
}

func (c *capReader) ReadAt(p []byte, off int64) (int, error) {
	if off >= c.lim {
		c.cut = true
		return 0, io.EOF
	}
	if max := c.lim - off; int64(len(p)) > max {
		c.cut = true
		n, err := c.r.ReadAt(p[:max], off)
		if err == nil {
			err = io.EOF
		}
		return n, err
	}
	return c.r.ReadAt(p, off)
}

// snapshotDisks keys the non-CD-ROM disks of a snapshot's spec by the
// bus.index of the VM disk each one copies: its own disk_address, else
// source_disk_address, else the live disk whose vmdisk_uuid
// source_disk_address names.
func snapshotDisks(l []vmDiskInfo, liveByVMDisk map[string]string) map[string]vmDiskInfo {
	out := map[string]vmDiskInfo{}
	for _, d := range l {
		if d.cdrom() || (d.SourceDiskAddress != nil && d.SourceDiskAddress.IsCDROM) {
			continue
		}
		key := ""
		for _, a := range []*diskAddress{d.DiskAddress, d.SourceDiskAddress} {
			if a != nil && a.bus() != "" && a.index() >= 0 {
				key = diskKey(a.bus(), a.index())
				break
			}
		}
		if key == "" && d.SourceDiskAddress != nil {
			key = liveByVMDisk[d.SourceDiskAddress.VMDiskUUID]
		}
		if key != "" {
			out[key] = d
		}
	}
	return out
}

// snapshotDTO is get.dto.acropolis.SnapshotInfoDTO.
type snapshotDTO struct {
	UUID         string    `json:"uuid"`
	Name         string    `json:"snapshot_name"`
	GroupUUID    string    `json:"group_uuid"`
	Deleted      bool      `json:"deleted"`
	CreatedTime  num       `json:"created_time"`
	VMCreateSpec *vmConfig `json:"vm_create_spec"`
	// raw is vm_create_spec as the cluster sent it, for the error when no
	// disk can be found in it.
	raw json.RawMessage
}

func (s *snapshotDTO) UnmarshalJSON(b []byte) error {
	type plain snapshotDTO
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	var r struct {
		Spec json.RawMessage `json:"vm_create_spec"`
	}
	_ = json.Unmarshal(b, &r)
	*s = snapshotDTO(p)
	s.raw = r.Spec
	return nil
}

// specShown is vm_create_spec as sent (it holds names, uuids and file
// paths, no secrets), cut to 4 KB.
func (s *snapshotDTO) specShown() string {
	t := strings.TrimSpace(string(s.raw))
	if t == "" || t == "null" {
		return "no vm_create_spec at all"
	}
	if len(t) > 4096 {
		t = t[:4096] + "...(cut)"
	}
	return t
}

func (s *Session) createSnapshot(ctx context.Context) (*snapshotDTO, error) {
	c := s.c
	body := map[string]interface{}{"snapshot_specs": []map[string]interface{}{{
		"vm_uuid": s.vm, "snapshot_name": s.snap.name, "uuid": s.snap.uuid,
	}}}
	s.objMu.Lock()
	s.snap.sent = true // from here on Close looks for it
	s.objMu.Unlock()
	what := fmt.Sprintf("creating snapshot %q of VM %q", s.snap.name, s.vmName)
	task, err := c.startTask(ctx, "POST", "/snapshots", body)
	if err != nil {
		return nil, fmt.Errorf("nutanix: %s: %w", what, err)
	}
	t, err := c.waitTask(ctx, task, what, s.timeout)
	if err != nil {
		return nil, fmt.Errorf("nutanix: %w", err)
	}
	// The snapshot should carry the uuid we asked for; the task's entity
	// list is the fallback.
	var snap snapshotDTO
	ids := []string{s.snap.uuid}
	for _, e := range t.EntityList {
		if strings.EqualFold(e.Type, "SNAPSHOT") && e.ID != "" && e.ID != s.snap.uuid {
			ids = append(ids, e.ID)
		}
	}
	var lastErr error
	for _, id := range ids {
		_, err := c.call(ctx, "GET", v2Base, "/snapshots/"+url0(id), nil, nil, &snap)
		if err == nil {
			s.objMu.Lock()
			s.snap.found = true
			if id != s.snap.uuid {
				s.snap.alt = id
			}
			s.objMu.Unlock()
			break
		}
		lastErr = err
	}
	if !s.snap.found {
		return nil, fmt.Errorf("nutanix: snapshot task %s succeeded but the snapshot cannot be read (tried uuid %s): %w",
			task, strings.Join(ids, ", "), lastErr)
	}
	if snap.Deleted {
		return nil, fmt.Errorf("nutanix: snapshot %q (%s) is marked deleted right after it was taken", s.snap.name, s.SnapshotUUID())
	}
	if snap.Name != "" && snap.Name != s.snap.name {
		return nil, fmt.Errorf("nutanix: GET v2.0/snapshots/%s returned snapshot %q, expected %q", s.SnapshotUUID(), snap.Name, s.snap.name)
	}
	if snap.VMCreateSpec != nil && snap.VMCreateSpec.UUID != "" && snap.VMCreateSpec.UUID != s.vm {
		return nil, fmt.Errorf("nutanix: snapshot %q belongs to VM %s, not %s", s.snap.name, snap.VMCreateSpec.UUID, s.vm)
	}
	return &snap, nil
}

// imageDTO is get.dto.acropolis.ImageInfoDTO.
type imageDTO struct {
	UUID       string `json:"uuid"`
	Name       string `json:"name"`
	Annotation string `json:"annotation"`
	Deleted    bool   `json:"deleted"`
	State      string `json:"image_state"`
	Type       string `json:"image_type"`
	VMDiskID   string `json:"vm_disk_id"`
	VMDiskSize *num   `json:"vm_disk_size"`
}

// makeImage clones one snapshot disk into an image (POST v2.0 /images with
// vm_disk_clone_spec), checks its size and opens it for reading.
func (s *Session) makeImage(ctx context.Context, img *object, d vdisk, sd vmDiskInfo, group string, info inventory.Disk) (*Disk, error) {
	c := s.c
	clone := map[string]interface{}{"disk_address": map[string]interface{}{"vmdisk_uuid": sd.DiskAddress.VMDiskUUID}}
	if group != "" {
		clone["snapshot_group_uuid"] = group
	}
	// Required by the v2.0 spec when the source is a snapshot vmdisk: the
	// container the image is made in (the disk's own).
	if ct := sd.StorageContainerUUID; ct != "" {
		clone["storage_container_uuid"] = ct
	} else if d.Container != "" {
		clone["storage_container_uuid"] = d.Container
	} else {
		return nil, fmt.Errorf("nutanix: neither the snapshot nor the VM names the storage container of disk %s (storage_container_uuid); Prism needs it to clone a snapshot disk into an image", d.Label)
	}
	body := map[string]interface{}{
		"uuid": img.uuid, "name": img.name, "annotation": annotation(s.vm, s.vmName, d.Label),
		"image_type": "DISK_IMAGE", "vm_disk_clone_spec": clone,
	}
	s.objMu.Lock()
	img.sent = true
	s.objMu.Unlock()
	what := fmt.Sprintf("creating image %q from disk %s of snapshot %q", img.name, d.Label, s.snap.name)
	task, err := c.startTask(ctx, "POST", "/images", body)
	if err != nil {
		return nil, fmt.Errorf("nutanix: %s: %w", what, err)
	}
	t, err := c.waitTask(ctx, task, what, s.timeout)
	if err != nil {
		return nil, fmt.Errorf("nutanix: %w", err)
	}
	ids := []string{img.uuid}
	for _, e := range t.EntityList {
		if strings.EqualFold(e.Type, "IMAGE") && e.ID != "" && e.ID != img.uuid {
			ids = append(ids, e.ID)
		}
	}
	q := url.Values{}
	q.Set("include_vm_disk_sizes", "true")
	var im imageDTO
	var lastErr error
	for _, id := range ids {
		var x imageDTO
		_, err := c.call(ctx, "GET", v2Base, "/images/"+url0(id), q, nil, &x)
		if err == nil {
			im = x
			s.objMu.Lock()
			img.found = true
			if id != img.uuid {
				img.alt = id
			}
			s.objMu.Unlock()
			break
		}
		lastErr = err
	}
	if !img.found {
		return nil, fmt.Errorf("nutanix: image task %s succeeded but the image cannot be read (tried uuid %s): %w", task, strings.Join(ids, ", "), lastErr)
	}
	id := img.uuid
	if img.alt != "" {
		id = img.alt
	}
	if im.Deleted {
		return nil, fmt.Errorf("nutanix: image %q (%s) is marked deleted right after it was created", img.name, id)
	}
	if im.VMDiskSize != nil && int64(*im.VMDiskSize) != d.Size {
		return nil, fmt.Errorf("nutanix: image %q (%s) is %d bytes (vm_disk_size) but disk %s is %d bytes in the VM configuration",
			img.name, id, int64(*im.VMDiskSize), d.Label, d.Size)
	}
	if im.VMDiskSize == nil {
		s.logf("nutanix: GET v2.0/images/%s reported no vm_disk_size; the size is checked against the download instead", id)
	}
	dd := &Disk{c: c, s: s, info: info, imageUUID: id, imageName: img.name, size: d.Size,
		url: c.base + v3Base + "/images/" + url0(id) + "/file"}
	if err := dd.probe(ctx); err != nil {
		return nil, fmt.Errorf("nutanix: image %q (%s) of disk %s: %w", img.name, id, d.Label, err)
	}
	return dd, nil
}

// Close makes further reads fail and deletes the images and the snapshot.
// It is idempotent, safe to call concurrently (later callers wait for the
// first), and tries hard: a failed deletion is retried and, in the end,
// named in the error so a person can delete it in Prism.
func (s *Session) Close() error {
	s.once.Do(func() {
		atomic.StoreInt32(&s.closed, 1)
		if s.cancel != nil {
			s.cancel()
		}
		for _, d := range s.Disks {
			if dd, ok := d.(*Disk); ok {
				dd.close()
			}
		}
		s.err = s.cleanup()
		s.c.sign.copies.Add(-1)
		close(s.done)
	})
	<-s.done
	return s.err
}

// Takes names what Close deletes on the cluster.
func (s *Session) Takes() []inventory.Left {
	s.objMu.Lock()
	defer s.objMu.Unlock()
	objs, _ := s.goes()
	var l []inventory.Left
	for _, o := range objs {
		l = append(l, o.left())
	}
	return l
}

// goes: what cleanup deletes, the images and volume groups first; so many they
// are. s.objMu held.
func (s *Session) goes() (objs []*object, images int) {
	for _, o := range s.vgs {
		if o.sent && !o.gone {
			objs = append(objs, o)
		}
	}
	for _, o := range s.images {
		if o.sent && !o.gone {
			objs = append(objs, o)
		}
	}
	images = len(objs)
	if s.snap.sent && !s.snap.gone && !s.keep {
		objs = append(objs, &s.snap) // images first: they were cloned from it
	}
	// Snapshots of earlier passes that no later pass can be told to compare
	// with go once this pass opened (see retainedLocked). When Open failed
	// they all stay, as they were.
	if s.opened {
		r := s.retainedLocked()
		for _, o := range s.kept {
			if !o.gone && !r[o] {
				objs = append(objs, o)
			}
		}
	}
	return objs, images
}

func (s *Session) cleanup() error {
	s.closeISCSI() // before the volume groups are closed for it
	s.objMu.Lock()
	objs, nImages := s.goes()
	keep := s.keep
	s.objMu.Unlock()
	if keep {
		s.logf("nutanix: snapshot %q is kept until the next pass, to ask what changes in between", s.snap.name)
		if s.vmAlone {
			snap := s.snap
			s.c.keepVMSnap(s.vm, s.owner, &snap)
		}
	}
	if len(objs) == 0 {
		return nil
	}
	f := trace.F{"vm": s.vmName, "vm_uuid": s.vm, "snapshot": s.snap.name, "images": nImages}
	if keep {
		f["kept"] = s.snap.name
	}
	sp := s.tl.Step("source.snapshot-remove", f)
	var failed []string
	var left []inventory.Left
	for _, o := range objs {
		if err := s.c.removeObject(o, s.timeout, s.logf); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", o, err))
			left = append(left, o.left())
			continue
		}
		s.removed = append(s.removed, o.name)
	}
	s.c.flushReads(true)
	if len(failed) > 0 {
		err := fmt.Errorf("nutanix: not removed on the cluster %q, delete it yourself in Prism (VM %q):\n  %s", s.c.about.Name, s.vmName, strings.Join(failed, "\n  "))
		return sp.End(&inventory.LeftError{Left: left, Err: err})
	}
	sp.Set("removed", s.removed)
	sp.End(nil)
	return nil
}

// removeObject deletes one snapshot or image, retrying; an object whose
// create result was never seen is also looked up by its unique name.
func (c *Client) removeObject(o *object, timeout time.Duration, logf func(string, ...interface{})) error {
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	var last error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(c.backoff << uint(attempt))
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout+5*time.Minute)
		if o.kind == pdKind {
			err := c.removePDSnap(ctx, o)
			cancel()
			if err == nil {
				o.gone = true
				logf("nutanix: removed snapshot %s %s", orWhat(o.uuid, "asked with schedule "+o.sched), o.of())
				return nil
			}
			last = err
			logf("nutanix: removing snapshot %s %s failed (attempt %d): %v", orWhat(o.uuid, "asked with schedule "+o.sched), o.of(), attempt+1, err)
			continue
		}
		ids := []string{o.uuid}
		if o.alt != "" {
			ids = append(ids, o.alt)
		}
		if !o.found {
			// Maybe created under another uuid: find it by name.
			more, err := c.findByName(ctx, o)
			if err != nil {
				last = err
				cancel()
				logf("nutanix: looking for %s failed (attempt %d): %v", o, attempt+1, err)
				continue
			}
			ids = append(ids, more...)
		}
		var err error
		for _, id := range uniq(ids) {
			if err = c.deleteOne(ctx, o.kind, id, o.name, timeout); err != nil {
				break
			}
		}
		cancel()
		if err == nil {
			o.gone = true
			logf("nutanix: removed %s", o)
			return nil
		}
		last = err
		logf("nutanix: removing %s failed (attempt %d): %v", o, attempt+1, err)
	}
	return last
}

func orWhat(s, alt string) string {
	if s == "" {
		return alt
	}
	return s
}

func uniq(l []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range l {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// deleteOne deletes by uuid and waits for the task. 404 means gone.
func (c *Client) deleteOne(ctx context.Context, kind, id, name string, timeout time.Duration) error {
	if kind == "volume group" {
		return c.deleteVG(ctx, id, name, timeout)
	}
	path := "/images/" + url0(id)
	if kind == "snapshot" {
		path = "/snapshots/" + url0(id)
	}
	task, err := c.startTask(ctx, "DELETE", path, nil)
	if err != nil {
		if IsStatus(err, 404) {
			return nil
		}
		return err
	}
	_, err = c.waitTask(ctx, task, fmt.Sprintf("deleting %s %q", kind, name), timeout)
	return err
}

// findByName returns the uuids of objects of o's kind that carry exactly
// o's name (names include a timestamp and the VM's short id).
func (c *Client) findByName(ctx context.Context, o *object) ([]string, error) {
	var ids []string
	if o.kind == "snapshot" {
		snaps, err := c.listSnapshots(ctx, "")
		if err != nil {
			return nil, err
		}
		for _, sn := range snaps {
			if sn.Name == o.name && sn.UUID != "" && !sn.Deleted {
				ids = append(ids, sn.UUID)
			}
		}
		return ids, nil
	}
	if o.kind == "volume group" {
		vgs, err := c.listVGs(ctx)
		if err != nil {
			return nil, err
		}
		for _, g := range vgs {
			if g.Name == o.name && g.UUID != "" {
				ids = append(ids, g.UUID)
			}
		}
		return ids, nil
	}
	imgs, err := c.listImages(ctx)
	if err != nil {
		return nil, err
	}
	for _, im := range imgs {
		if im.Name == o.name && im.UUID != "" && !im.Deleted {
			ids = append(ids, im.UUID)
		}
	}
	return ids, nil
}

func (c *Client) listSnapshots(ctx context.Context, vm string) ([]snapshotDTO, error) {
	var q url.Values
	if vm != "" {
		q = url.Values{}
		q.Set("vm_uuid", vm)
	}
	var l struct {
		Entities []snapshotDTO `json:"entities"`
	}
	if _, err := c.call(ctx, "GET", v2Base, "/snapshots", q, nil, &l); err != nil {
		return nil, fmt.Errorf("listing snapshots: %w", err)
	}
	return l.Entities, nil
}

func (c *Client) listImages(ctx context.Context) ([]imageDTO, error) {
	var l struct {
		Entities []imageDTO `json:"entities"`
	}
	if _, err := c.call(ctx, "GET", v2Base, "/images", nil, nil, &l); err != nil {
		return nil, fmt.Errorf("listing images: %w", err)
	}
	return l.Entities, nil
}

// removeLeftovers deletes snapshots and images of earlier, interrupted runs
// for this VM: names starting with "hcimig-<short id>-", snapshots taken of
// this VM (vm_uuid filter and vm_create_spec.uuid) and images whose
// annotation carries this VM's full uuid. Nothing else is touched. It
// returns a note when something could not be removed.
//
// With keepN > 0, up to keepN snapshots of owner are not removed but
// returned, newest first: the snapshots earlier passes kept to compare with
// (Options.TrackChanges). prefer (a snapshot uuid) is among them when it is
// there; the rest are the newest.
//
// v is what a copy has read of the VM just now, its list of volume groups with
// it (nil: that list is read here).
func (c *Client) removeLeftovers(ctx context.Context, v *vmInfo, vm, current string, mine map[string]bool, keepN int, prefer, owner string, logf func(string, ...interface{}), sp *trace.Span, timeout time.Duration) (string, []*object, *OtherManagerError) {
	prefix := NamePrefix(vm)
	var objs []*object
	var problems []string
	var (
		wg         sync.WaitGroup
		snaps      []snapshotDTO
		vgs        []vgDTO
		serr, verr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		snaps, serr = c.listSnapshots(ctx, vm)
	}()
	go func() {
		defer wg.Done()
		if v != nil {
			vgs, verr = v.vgs, v.vgErr
		} else {
			vgs, verr = c.listVGs(ctx)
		}
	}()
	imgs, err := c.listImages(ctx)
	wg.Wait()
	if err != nil {
		problems = append(problems, err.Error())
	}
	for _, im := range imgs {
		if im.Deleted || im.UUID == "" || !strings.HasPrefix(im.Name, prefix) || im.Name == current {
			continue
		}
		if !strings.Contains(im.Annotation, "vm "+vm+")") {
			logf("nutanix: image %q (%s) has this VM's name prefix but not its uuid in the description; left alone", im.Name, im.UUID)
			continue
		}
		if id := nameOwner(im.Name, prefix); !mine[id] {
			return "", nil, &OtherManagerError{Object: fmt.Sprintf("image %q", im.Name), Owner: id}
		}
		objs = append(objs, &object{kind: "image", name: im.Name, uuid: im.UUID, found: true, sent: true})
	}
	if verr != nil {
		problems = append(problems, verr.Error())
	}
	for _, g := range vgs {
		if g.UUID == "" || !strings.HasPrefix(g.Name, prefix) || g.Name == current {
			continue
		}
		if !strings.Contains(g.Description, "vm "+vm+")") {
			logf("nutanix: volume group %q (%s) has this VM's name prefix but not its uuid in the description; left alone", g.Name, g.UUID)
			continue
		}
		if id := nameOwner(g.Name, prefix); !mine[id] {
			return "", nil, &OtherManagerError{Object: fmt.Sprintf("volume group %q", g.Name), Owner: id}
		}
		objs = append(objs, &object{kind: "volume group", name: g.Name, uuid: g.UUID, found: true, sent: true})
	}
	if serr != nil {
		problems = append(problems, serr.Error())
	}
	for _, sn := range snaps {
		if sn.Deleted || sn.UUID == "" || !strings.HasPrefix(sn.Name, prefix) || sn.Name == current {
			continue
		}
		if sn.VMCreateSpec != nil && sn.VMCreateSpec.UUID != "" && sn.VMCreateSpec.UUID != vm {
			continue // the server ignored the vm_uuid filter: not this VM's
		}
		if id := nameOwner(sn.Name, prefix); !mine[id] {
			return "", nil, &OtherManagerError{Object: fmt.Sprintf("snapshot %q", sn.Name), Owner: id}
		}
		objs = append(objs, &object{kind: "snapshot", name: sn.Name, uuid: sn.UUID, found: true, sent: true})
	}
	var kept []*object
	if keepN > 0 {
		// Names carry the time (hcimig-<vm>-m<owner>-<UTC stamp>): the
		// greater the name of this owner, the newer the snapshot.
		var cand []*object
		for _, o := range objs {
			if o.kind == "snapshot" && nameOwner(o.name, prefix) == owner {
				cand = append(cand, o)
			}
		}
		sort.SliceStable(cand, func(i, j int) bool { return cand[i].name > cand[j].name })
		kept = pickKept(cand, keepN, prefer)
		in := map[*object]bool{}
		for _, k := range kept {
			in[k] = true
		}
		rest := objs[:0:0]
		for _, o := range objs {
			if !in[o] {
				rest = append(rest, o)
			}
		}
		objs = rest
	}
	for _, o := range objs {
		logf("nutanix: removing leftover %s from an earlier run", o)
		if sp != nil {
			sp.Infof("removing leftover %s from an earlier run", o)
		}
		ctx2, cancel := context.WithTimeout(context.Background(), timeout+5*time.Minute)
		err := c.deleteOne(ctx2, o.kind, o.uuid, o.name, timeout)
		cancel()
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", o, err))
		}
	}
	if len(problems) == 0 {
		return "", kept, nil
	}
	n := "leftovers of earlier runs could not all be checked or removed (delete hcimig-" + ShortID(vm) + "-* snapshots/images of this VM in Prism): " +
		strings.Join(problems, "; ")
	logf("nutanix: %s", n)
	if sp != nil {
		sp.Warnf("%s", n)
	}
	return n, kept, nil
}
