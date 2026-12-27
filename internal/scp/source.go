package scp

// A VM on SCP (or on an HCI cluster behind it) read as a source while it
// runs: nothing is installed in the guest and the VM is not stopped.
//
// What a pass does to the platform, in order (OpenSource), and takes away
// again (SourceSession.Close):
//
//  1. changed-block tracking is switched on for the VM when it is off and
//     the operator did not forbid it. It stays on: a later pass asks what
//     was written since this one. Tracking that was already on is never
//     reset or switched off.
//  2. a snapshot named hcimig-m<manager>-<time> is taken; removed at Close.
//  3. the VM is locked "for backup" (the platform shows "Backing up");
//     the lock is extended while reading and ended at Close, and ends by
//     itself a few minutes after a reader that died.
//  4. a read-only port is opened on a cluster node (NBD, encrypted when the
//     platform offers it) for each disk the pass reads, when the copy comes
//     to that disk, and closed when the disk is done (ports.go).
//
// The platform's own backup and disaster-recovery policies are left
// alone. When the platform says the VM is being backed up right now, the
// pass waits its turn (SourceOptions.BusyWait) instead of getting in the
// way.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/nbd"
	"hcimig/internal/platform"
	"hcimig/internal/spaceguard"
	"hcimig/internal/transfer"
)

// SnapshotPrefix starts the name of every snapshot a reader takes.
const SnapshotPrefix = "hcimig-"

// MinSourceVersion is the first SCP and HCI release with the calls a
// running VM is read through.
const MinSourceVersion = "6.11.3"

var (
	ownSnapRe   = regexp.MustCompile(`^hcimig-(?:m([0-9a-f]{8})-)?\d{8}-\d{6}$`)
	ownerFormat = regexp.MustCompile(`^[0-9a-f]{8}$`)
)

// ErrNoLiveRead: the platform does not have the calls (older than
// MinSourceVersion), or says this VM cannot be read through them.
// ErrOnVMware: the VM is VMware's; SCP only manages it.
var ErrOnVMware = errors.New("this VM runs on VMware, which SCP only manages: add its vCenter or ESXi as a VMware source to migrate it")

// ErrEncryptedVM: a copy of such disks is of use to nobody but the platform
// that holds the key.
var ErrEncryptedVM = errors.New("the platform encrypts this VM's disks, and from outside they can only be read encrypted. Use the agent inside the VM")

// VersionBefore reports whether release v ("6.11.3", "6.12.0 R1") is older
// than min. A version that cannot be read is not called older.
func VersionBefore(v, min string) bool {
	num := func(s string) ([]int, bool) {
		s = strings.TrimSpace(s)
		if i := strings.IndexAny(s, " -_"); i > 0 {
			s = s[:i]
		}
		var out []int
		for _, p := range strings.Split(s, ".") {
			n, err := strconv.Atoi(p)
			if err != nil {
				return nil, false
			}
			out = append(out, n)
		}
		return out, len(out) > 0
	}
	a, ok1 := num(v)
	b, ok2 := num(min)
	if !ok1 || !ok2 {
		return false
	}
	for i := 0; i < len(a) || i < len(b); i++ {
		x, y := 0, 0
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x < y
		}
	}
	return false
}

var ErrNoLiveRead = errors.New("this SCP or HCI cannot hand out a running VM's disks to a reader (it needs " + MinSourceVersion + " or newer)")

// OtherManagerError: a snapshot of another hcimig manager is on the VM,
// which means that manager is copying it.
type OtherManagerError struct{ VM, Snapshot, Owner string }

func (e *OtherManagerError) Error() string {
	return fmt.Sprintf("VM %s carries the snapshot %s of another hcimig manager (%s): two managers must not copy one VM. Remove the machine there, or delete that snapshot in the platform if that manager is gone", e.VM, e.Snapshot, e.Owner)
}

// SourceOptions controls OpenSource.
type SourceOptions struct {
	// EnableTracking switches changed-block tracking on when it is off.
	// Without it (and with tracking off) every pass compares whole disks.
	EnableTracking bool
	// NoTracking never asks the platform what was written or what holds
	// data: everything is read and compared.
	NoTracking bool
	// IgnoreAllocated reads every byte of a first copy even when the
	// platform could say which areas hold data (set when a sample showed
	// such a list to be wrong). What changed between two copies is still
	// asked.
	IgnoreAllocated bool
	// Plain reads the disks without TLS even when the platform offers it.
	Plain bool
	// EncryptedOnly: never without TLS (manager.Command.EncryptedOnly).
	EncryptedOnly bool
	// Disks: the disks this pass reads, by name (none: all). Only they get a
	// port on the platform; the others are named in the machine's record.
	Disks []string
	// Short: the pass is taken to read little of each disk, because a good
	// copy came before it: the ports of several disks are opened at once.
	Short bool
	// Found is told what lies on a disk once its port was opened, which for
	// most disks is after OpenSource has returned.
	Found func(inventory.Disk)
	// PortWait: how long the platform is asked again for a disk's port that
	// it does not give, while the pass waits for that disk (default 5
	// minutes); PortEvery: the first pause between two askings (default 10 s,
	// up to a minute).
	PortWait, PortEvery time.Duration
	// Space: the free space to keep on the datastores of the VM's disks (nil:
	// not looked at). Final: the pass is a cutover's last one.
	Space *spaceguard.Config
	Final bool
	// Owner: the id of the manager this reader works for (8 hex digits),
	// part of the snapshot's name. Only its own leftovers are removed.
	Owner string
	// BusyWait: how long to wait for the platform's own backup of the VM
	// to end before giving up (default 30 minutes).
	BusyWait time.Duration
	// BusyEvery: how often to look again while waiting (default 20 s).
	BusyEvery time.Duration
	// LockSeconds: how long the backup lock lasts without being extended
	// (default 300). It is how long the VM stays "Backing up" after a
	// reader that died.
	LockSeconds int
	// Waits is told what the opening waits for, each time that changes ("SCP to
	// take the snapshot").
	Waits func(what string)
	// Stopped: a person stopped the copy. Asked before each order and in every
	// wait: nothing more is ordered then, and what was is taken back.
	Stopped func() bool
	// DialDisk replaces nbd.Dial (tests).
	DialDisk func(ctx context.Context, addr string, o nbd.Options) (DiskConn, error)
	Now      func() time.Time
	Logf     func(format string, args ...interface{})
}

// ErrStopped: SourceOptions.Stopped said so.
var ErrStopped = errors.New("scp: the copy was stopped")

// halted: nothing more is to be ordered for this pass.
func (o SourceOptions) halted(ctx context.Context) error {
	if o.Stopped != nil && o.Stopped() {
		return ErrStopped
	}
	return ctx.Err()
}

// wanted is ctx until the copy is stopped: for what needs no taking back.
func (o SourceOptions) wanted(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	if o.Stopped != nil {
		go func() {
			for sleep(ctx, 200*time.Millisecond) == nil {
				if o.Stopped() {
					cancel()
				}
			}
		}()
	}
	return ctx, cancel
}

// DiskConn is an opened disk port.
type DiskConn interface {
	Size() int64
	ReadAt(p []byte, off int64) (int, error)
	Close() error
}

// Way: how the disks were read, once some were.
func (s *SourceSession) Way() platform.Way {
	s.mu.Lock()
	defer s.mu.Unlock()
	return platform.Way{How: platform.WayNBD, Clear: !s.Encrypted, From: strings.Join(s.nodes, ", ")}
}

// SourceSession is an opened VM. Close must always be called.
type SourceSession struct {
	Machine *inventory.Machine
	Disks   []transfer.SourceDisk
	// Server is the VM as SCP listed it when the pass opened.
	Server Server
	// Enabled: this pass switched changed-block tracking on.
	Enabled bool
	// Encrypted: the disks are read through TLS.
	Encrypted bool

	c        *Client
	o        SourceOptions
	vm       string
	kit      string // the version of the reader's interface
	tls      *tls.Config
	nodes    []string // under mu: the cluster nodes whose disk ports were opened
	snap     string
	snapName string
	lock     string // under mu while keepLocked runs
	logf     func(string, ...interface{})
	// unsure: names of snapshots that may be on the VM although this pass does
	// not read them: SCP did not say whether it took them, or did not remove
	// them when it was asked to. Close looks for them.
	unsure []string
	// late: those of them that SCP may still take. One that comes is used
	// instead of asking for another.
	late []string
	// again: see LookAgain.
	again []inventory.Left
	// mayLock: SCP did not say whether it locked the VM for this pass. Nobody
	// can end such a lock, and it ends by itself.
	mayLock bool

	stopKeep  chan struct{}
	keepDone  chan struct{}
	lockSecs  int
	closeOnce sync.Once
	closeErr  error

	spaceBefore []spaceguard.Store

	// ctx ends the waits of the work on the ports, works counts that work.
	ctx    context.Context
	cancel context.CancelFunc
	works  sync.WaitGroup

	mu       sync.Mutex
	timings  map[string]int64
	disks    []*SourceDisk // all of the VM that can be read
	order    []*SourceDisk // those the pass reads, in the order it does
	opened   bool          // OpenSource is through
	closed   bool
	unclosed []openPort    // ports the platform did not take back yet
	slowest  time.Duration // the longest opening of a port so far
	rate     float64       // bytes per second, of the disk read last
	read     time.Time     // the last read of any disk
	arranged time.Time     // when arrange last looked
	// The platform refused a port that no read waited for: when it is asked for
	// one again, the last pause before that, and for which disk it was.
	askAt    time.Time
	askPause time.Duration
	no       *SourceDisk

	toldLimit bool // the platform's limit for one disk was named in the record
}

// LookAgain names, once the session is closed, the snapshots that the VM did not
// have any more, or not yet, without a word of SCP's that they are gone or will not
// come. After the last copy no other one looks for them.
func (s *SourceSession) LookAgain() []inventory.Left { return s.again }

// remove deletes a snapshot of the VM.
func (s *SourceSession) remove(ctx context.Context, name, id string) error {
	seen, err := s.c.deleteSnapshot(ctx, s.vm, id)
	if seen {
		s.again = append(s.again, inventory.Left{Kind: "snapshot", Name: name, ID: id})
	}
	return err
}

// SnapshotName is the name of the pass's snapshot.
func (s *SourceSession) SnapshotName() string { return s.snapName }

// Takes names what Close removes from the VM: the snapshot, and those that SCP may
// have made without saying so.
func (s *SourceSession) Takes() []inventory.Left {
	var l []inventory.Left
	if s.snap != "" {
		l = append(l, inventory.Left{Kind: "snapshot", Name: s.snapName, ID: s.snap})
	}
	for _, n := range s.unsure {
		l = append(l, inventory.Left{Kind: "snapshot", Name: n})
	}
	return l
}

func snapName(owner string, now time.Time) string {
	n := SnapshotPrefix
	if owner != "" {
		n += "m" + owner + "-"
	}
	return n + now.UTC().Format("20060102-150405")
}

// ProtectionNote says, in words for the operator, what the platform itself
// does with this VM regularly ("" when nothing).
func (s Server) ProtectionNote() string {
	var parts []string
	if s.Protected {
		p := "a protection policy of the platform covers this VM"
		if s.ProtectionName != "" {
			p = fmt.Sprintf("the platform's policy %q covers this VM", s.ProtectionName)
		}
		if s.ProtectionType != "" {
			p += " (" + s.ProtectionType + ")"
		}
		parts = append(parts, p)
	}
	if s.Schedules > 0 {
		p := fmt.Sprintf("%d policies take snapshots of it on a schedule", s.Schedules)
		if s.Schedules == 1 {
			p = "a policy takes snapshots of it on a schedule"
		}
		parts = append(parts, p)
	}
	if s.BackupFiles > 0 {
		parts = append(parts, fmt.Sprintf("backups of it on the platform: %d", s.BackupFiles))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "; ") + ". hcimig changes nothing of that, and waits while the platform backs the VM up"
}

// OfABackup: SCP refused an order because the VM is locked for a backup, its own or a copy
// of hcimig's. It is the only sign of that for a VM that is off: the record of such a VM says
// "stopped" all the while, and only the list says "backup" (SCP 6.12, 2026-12-27).
func OfABackup(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "(backing up)")
}

// WouldRefuse says that the platform is backing the VM up right now, so that a
// copy would wait for that; nil when it is not, and when it cannot be asked
// (OpenSource says it then). Asked before the VM goes off for a final copy.
// Nothing is changed.
func (c *Client) WouldRefuse(ctx context.Context, serverID string) error {
	srv, err := c.Server(ctx, serverID)
	if err != nil || !srv.BackingUp() {
		return nil
	}
	return fmt.Errorf("scp: %s: the platform is backing VM %s up right now", transfer.HeldText, srv.Name)
}

// OpenSource opens the VM serverID for one pass. An error also names what could
// not be taken off the VM again (inventory.LeftError).
func (c *Client) OpenSource(ctx context.Context, serverID string, o SourceOptions) (_ *SourceSession, err error) {
	logf := o.Logf
	if logf == nil {
		logf = func(string, ...interface{}) {}
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	if o.Owner != "" && !ownerFormat.MatchString(o.Owner) {
		return nil, fmt.Errorf("scp: owner id %q is not 8 hex digits", o.Owner)
	}
	if o.LockSeconds <= 0 {
		o.LockSeconds = 300
	}
	if o.BusyWait <= 0 {
		o.BusyWait = 30 * time.Minute
	}
	if o.BusyEvery <= 0 {
		o.BusyEvery = 20 * time.Second
	}
	if o.PortWait <= 0 {
		o.PortWait = 5 * time.Minute
	}
	if o.PortEvery <= 0 {
		o.PortEvery = 10 * time.Second
	}
	if o.DialDisk == nil {
		o.DialDisk = func(ctx context.Context, addr string, no nbd.Options) (DiskConn, error) {
			return nbd.Dial(ctx, addr, no)
		}
	}

	if o.Waits == nil {
		o.Waits = func(string) {}
	}

	last := time.Now()
	o.Waits("SCP to answer")
	// What SCP carried out without saying so, and what is waited for, goes to
	// the copy's record. An SCP that answers nothing is asked for 3 minutes.
	ctx = Patient(Telling(ctx, func(m string) { logf("%s", m) }), 9*o.BusyEvery)
	wanted, cancel := o.wanted(ctx)
	defer cancel()
	// ahead: at a final copy the source may be off, and SCP takes 1 to 3 s for each answer
	// (longer right after the order that switched the VM off): what does not wait for
	// another answer is asked at once, three questions at a time. Any other copy asks in turn.
	ahead := func(ask func()) (answer func()) {
		if !o.Final {
			return ask
		}
		done := make(chan struct{})
		go func() { defer close(done); ask() }()
		return func() { <-done }
	}
	var sup BackupSupport
	var snaps []SnapshotInfo
	var tr Tracking
	var supErr, snapErr, trErr error
	support := ahead(func() { sup, supErr = c.BackupSupport(wanted, serverID) })
	askTaken := func() { snaps, snapErr = c.Snapshots(wanted, serverID) }
	askTracking := func() { tr, trErr = c.Tracking(wanted, serverID) }
	taken, tracking := askTaken, askTracking
	if o.Final {
		taken = ahead(func() {
			if askTaken(); !o.NoTracking {
				askTracking()
			}
		})
		tracking = taken
	}
	srv, err := c.Server(wanted, serverID)
	if err != nil {
		return nil, err
	}
	if srv.OnVMware() {
		return nil, ErrOnVMware
	}
	if srv.Encrypted {
		return nil, transfer.Final(fmt.Errorf("VM %s: %w. Nothing was done to the VM", srv.Name, ErrEncryptedVM))
	}
	kept := srv.keptDisks()
	for _, id := range o.Disks {
		if what := kept.what(id); what != "" {
			return nil, transfer.Final(fmt.Errorf("VM %s: disk %s is %s: leave it out (\"Disks to copy\") and copy again. Nothing was done to the VM", srv.Name, id, what))
		}
	}
	if support(); supErr != nil {
		if IsNotFound(supErr) {
			return nil, fmt.Errorf("%w: SCP answered that it does not know the call", ErrNoLiveRead)
		}
		return nil, supErr
	}
	if !sup.Plain() && !sup.Encrypted() {
		return nil, fmt.Errorf("%w: SCP offers no way to read VM %s", ErrNoLiveRead, srv.Name)
	}
	kit := ""
	if len(sup.Versions) > 0 {
		kit = sup.Versions[len(sup.Versions)-1]
	}
	useTLS := sup.Encrypted() && (!o.Plain || o.EncryptedOnly)
	if !useTLS && o.EncryptedOnly {
		return nil, transfer.Final(ErrClearOnly)
	}
	if !useTLS && !sup.Plain() {
		return nil, fmt.Errorf("SCP reads VM %s only encrypted and this reader was told to read in the clear", srv.Name)
	}

	s := &SourceSession{c: c, o: o, vm: serverID, kit: kit, Server: srv, logf: logf, lockSecs: o.LockSeconds, Encrypted: useTLS, timings: map[string]int64{}}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	mark := func(part string) {
		s.took(part, last)
		last = time.Now()
	}

	// Leftovers of this manager's earlier passes go; another manager's
	// snapshot stops the pass.
	var brokenOff time.Time // until when a lock of an earlier pass can last
	if taken(); snapErr == nil {
		for _, sn := range snaps {
			m := ownSnapRe.FindStringSubmatch(sn.Name)
			if m == nil {
				continue
			}
			if m[1] != o.Owner && m[1] != "" && o.Owner != "" {
				return nil, &OtherManagerError{VM: srv.Name, Snapshot: sn.Name, Owner: m[1]}
			}
			if m[1] != o.Owner {
				continue
			}
			if err := o.halted(ctx); err != nil {
				return nil, err
			}
			logf("removing snapshot %s left by an earlier pass", sn.Name)
			o.Waits("SCP to remove the snapshot of an earlier copy")
			err := c.DeleteSnapshot(Optional(wanted, 15*o.BusyEvery), serverID, sn.ID)
			if OfABackup(err) && brokenOff.IsZero() {
				// The reader of that copy died (the manager was restarted), and its lock
				// lasts until its time is over. Nothing can begin before that.
				brokenOff = now().Add(time.Duration(o.LockSeconds)*time.Second + o.BusyEvery)
				logf("VM %s is still locked for the copy that was broken off. SCP ends that by itself within %d s, and this copy goes on then", srv.Name, o.LockSeconds)
				o.Waits("SCP to end the copy that was broken off")
			}
			for OfABackup(err) && now().Before(brokenOff) {
				if sleep(wanted, o.BusyEvery) != nil {
					return nil, o.halted(ctx)
				}
				err = c.DeleteSnapshot(Optional(wanted, 15*o.BusyEvery), serverID, sn.ID)
			}
			if err != nil {
				logf("snapshot %s could not be removed now (%v); the next pass tries again", sn.Name, err)
				if Unsure(err) {
					break // it may be under way: no second one beside it
				}
			}
		}
	}

	// Room for what the VM writes while the snapshot is held. (After the
	// leftovers: one of them may be what takes it.)
	if o.Space != nil && !srv.Off() {
		if s.spaceBefore, err = c.stores(wanted, srv, 0); err != nil {
			logf("the free space of the datastores of VM %s could not be read (%v): this copy would not notice when one of them runs short", srv.Name, err)
		} else if low := spaceguard.CheckBefore(*o.Space, srv.Name, s.spaceBefore); low != nil {
			low.Final = o.Final
			return nil, low
		}
	}

	// Changed-block tracking. recorded: the disks whose writes were on record
	// before this copy had to switch that on.
	tracked, recorded := false, map[string]bool{}
	if !o.NoTracking {
		tracking()
		if err := o.halted(ctx); err != nil {
			return nil, err
		}
		switch {
		case trErr != nil:
			logf("changed-block tracking: its state could not be read (%v); this pass compares everything", trErr)
		case tr.Enabled:
			tracked = true
		case o.EnableTracking:
			logf("switching changed-block tracking on for VM %s (it stays on for the later passes)", srv.Name)
			o.Waits("SCP to switch changed-block tracking on")
			var read []string
			for _, d := range srv.Disks {
				if kept.what(d.ID) == "" && (len(o.Disks) == 0 || nameIn(o.Disks, d.ID)) {
					read = append(read, d.ID)
				}
			}
			err := c.EnableTracking(Optional(wanted, 15*o.BusyEvery), serverID, read...)
			if e := o.halted(ctx); e != nil {
				return nil, e
			} else if err != nil {
				logf("changed-block tracking could not be switched on (%v); this pass compares everything", err)
			} else {
				tracked, s.Enabled, recorded = true, true, tr.Disks
			}
		}
	}

	// The snapshot and the lock. When the platform is backing the VM up
	// itself, wait for it.
	mark("look")
	ok := false
	defer func() {
		if !ok {
			err = withLeft(saidSilent(err), s.Close())
		}
	}()
	began := now()
	deadline := began.Add(o.BusyWait)
	// What SCP puts off gets as long, also in a final copy: at least the time a lock can last.
	until := began.Add(time.Duration(o.LockSeconds)*time.Second + o.BusyEvery)
	if until.Before(deadline) {
		until = deadline
	}
	said, again, lost := false, false, 0
	for {
		if err := o.halted(ctx); err != nil {
			return nil, err
		}
		err := s.snapshotAndLock(ctx, snapName(o.Owner, now()), tracked, func() bool { return now().Before(until) })
		if err == nil {
			mark("snapshot_lock")
			break
		}
		s.count("snapshot_refused")
		mark("snapshot_wait")
		noWord := s.snap == "" && Unsure(err) // on the snapshot
		s.dropSnapshot(ctx)
		if err := o.halted(ctx); err != nil {
			return nil, err
		}
		if noWord && !o.Final && lost < len(lostPauses) {
			// SCP is overloaded: not at once.
			wait := lostPauses[lost] * o.BusyEvery / 20
			lost++
			logf("%v. The VM does not have it now: it is looked for again in %s, and asked for again if it has not come", err, wait)
			o.Waits("SCP, which did not answer when it was asked for the snapshot; it is asked again in between")
			if sleep(wanted, wait) != nil {
				return nil, o.halted(ctx)
			}
			continue
		}
		if s.mayLock {
			// Then this copy, and no backup, is what the VM is "Backing up"
			// for. To give up before that ends would end a cutover whose
			// source is off already.
			s.mayLock = false
			if t := now().Add(time.Duration(o.LockSeconds)*time.Second + o.BusyEvery); t.After(deadline) {
				deadline = t
			}
			logf("%v. If it did lock VM %s, that ends by itself within %d s, and this copy goes on then", err, srv.Name, o.LockSeconds)
		}
		cur, serr := c.Server(wanted, serverID)
		switch {
		case serr != nil:
			return nil, err
		case Later(err) && !cur.BackingUp():
			// SCP has other work on this VM, or too much of it altogether.
			if !now().Before(until) {
				return nil, fmt.Errorf("scp: %s: SCP has put off what the copy of VM %s needs for longer than %s. Nothing was read: %v", transfer.HeldText, srv.Name, until.Sub(began).Round(time.Minute), err)
			}
			logf("%v. It is asked for again in %s", err, o.BusyEvery)
			o.Waits("SCP to be done with something else on this VM")
			if sleep(wanted, o.BusyEvery) != nil {
				return nil, o.halted(ctx)
			}
			continue
		case !cur.BackingUp() && !OfABackup(err):
			// Not (or no longer) being backed up: the backup may have
			// ended between the refusal and this look. One more try.
			if again {
				return nil, err
			}
			again = true
			if len(s.unsure) > 0 {
				// SCP may still be busy with the snapshot it did not answer for.
				if sleep(wanted, o.BusyEvery) != nil {
					return nil, o.halted(ctx)
				}
			}
			continue
		case !now().Before(deadline):
			// Not the end of this copy: the manager tries it again later.
			return nil, fmt.Errorf("scp: %s: the platform has been backing VM %s up for longer than %s. Nothing was read: %v", transfer.HeldText, srv.Name, o.BusyWait, err)
		}
		again = false
		if !said {
			said = true
			logf("the platform is backing VM %s up right now; waiting for it to finish (up to %s)", srv.Name, o.BusyWait)
			o.Waits("the platform's own backup of the VM to end")
		}
		if sleep(wanted, o.BusyEvery) != nil {
			return nil, o.halted(ctx)
		}
	}
	s.stopKeep, s.keepDone = make(chan struct{}), make(chan struct{})
	go s.keepLocked()

	var lk BackupLock
	var lkErr error
	lock := func() {}
	if useTLS {
		lock = ahead(func() { lk, lkErr = c.BackupLock(wanted, s.lockID()) })
	}
	info, err := c.Snapshot(wanted, serverID, s.snap)
	if err != nil {
		return nil, err
	}
	mark("snapshot_info")
	sm := info.Machine
	if len(sm.Disks) == 0 {
		return nil, fmt.Errorf("VM %s has no disk in its snapshot", srv.Name)
	}
	checkpoint := ""
	if tracked {
		checkpoint = info.Checkpoint
	}

	if lock(); useTLS {
		if lkErr != nil {
			return nil, lkErr
		}
		s.tls, err = clusterTLS(lk.CACert)
		if err != nil {
			return nil, fmt.Errorf("the certificate authority SCP gave for VM %s's disk ports: %v", srv.Name, err)
		}
	}

	m := &inventory.Machine{Hostname: orText(sm.Name, srv.Name), Platform: "scp", Host: srv.Node(), Arch: "x86_64",
		CPUs: sm.Cores * maxInt(sm.Sockets, 1), MemoryMB: sm.MemoryMB, Firmware: "bios"}
	if sm.UEFI {
		m.Firmware = "uefi"
	}
	m.TPM = srv.TPM // from the VM's record (recordTPM); "" not known
	m.HardwareID = inventory.NewHardwareID(srv.UUID, false)
	if m.CPUs == 0 {
		m.CPUs, m.MemoryMB = srv.Cores, srv.MemoryMB
	}
	m.OS = strings.TrimSpace(orText(srv.OSName, strings.TrimSpace(sm.OSName+" "+sm.OSKernel)))
	for i, cd := range sm.Cards {
		n := inventory.NIC{Name: fmt.Sprintf("net%d", i), MAC: strings.ToLower(cd.MAC)}
		for _, c := range srv.Cards { // the snapshot does not say the card's number
			if strings.EqualFold(c.MAC, cd.MAC) {
				n.Seat = c.seat()
			}
		}
		m.NICs = append(m.NICs, n)
	}

	for i, d := range sm.Disks {
		if kept.what(d.ID) != "" {
			continue
		}
		if d.Bytes <= 0 {
			return nil, fmt.Errorf("VM %s: disk %s has no size in the snapshot", srv.Name, d.ID)
		}
		size := d.Bytes
		if v, ok := c.portSizes.Load(serverID + "/" + d.ID); ok && v.(portSize).record == size {
			size = v.(portSize).port
		}
		sd := &SourceDisk{s: s, id: d.ID, at: -1, recorded: d.Bytes, checkpoint: checkpoint, newRecord: s.Enabled && !recorded[d.ID], noHints: checkpoint == "" || o.IgnoreAllocated,
			info: inventory.Disk{Index: i, Name: d.ID, Path: d.ID, Size: size, SectorSize: 512, Bus: strings.ToLower(d.Adapter)}}
		s.disks = append(s.disks, sd)
		if len(o.Disks) == 0 || nameIn(o.Disks, d.ID) {
			sd.at = len(s.order)
			s.order = append(s.order, sd)
		}
	}
	m.Notes = append(m.Notes, kept.notes()...)
	if len(s.disks) == 0 {
		return nil, transfer.Final(fmt.Errorf("VM %s has no disk that the platform hands to a reader: %s", srv.Name, strings.Join(m.Notes, "; ")))
	}
	if err := o.halted(ctx); err != nil {
		return nil, err
	}
	o.Waits("SCP to open the first disk for reading")
	boot, err := s.findBoot(wanted)
	if err != nil {
		return nil, err
	}
	mark("disks")
	s.setOrder(m, boot)

	if srv.Off() {
		m.Notes = append(m.Notes, "VM is powered off; it was still read from a snapshot, so starting it meanwhile is harmless")
	}
	if n := srv.ProtectionNote(); n != "" {
		m.Notes = append(m.Notes, n)
	}
	switch {
	case checkpoint != "":
		m.Tracking = &inventory.Tracking{Short: true, How: "Sangfor changed-block tracking",
			Why: "the platform records what the VM writes; a later copy reads only that", Proven: true}
		if s.Enabled {
			m.Notes = append(m.Notes, "changed-block tracking was switched on for this VM by this copy and stays on")
		}
	case o.NoTracking:
		m.Tracking = &inventory.Tracking{How: "Sangfor changed-block tracking", Why: "changed-block tracking is switched off in hcimig's settings: every copy compares the whole disk"}
	default:
		m.Tracking = &inventory.Tracking{How: "Sangfor changed-block tracking", Why: "changed-block tracking is off for this VM on the platform: every copy compares the whole disk. Switch it on in the VM's settings, or let hcimig do it (Settings)"}
	}
	if !useTLS {
		m.Notes = append(m.Notes, "the disks are read from the cluster node without encryption (the platform offers none, or it was switched off)")
	}
	s.Machine = m
	mark("rest")
	ok = true
	return s, nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func toExtents(a []Area) []transfer.Extent {
	out := make([]transfer.Extent, 0, len(a))
	for _, x := range a {
		out = append(out, transfer.Extent{Offset: x.Start, Length: x.Length})
	}
	return out
}

// clusterTLS trusts exactly the cluster's own authority. The ports answer
// with the cluster's node certificate, whose names are not the address the
// reader connects to, so the chain is checked and the name is not.
func clusterTLS(ca string) (*tls.Config, error) {
	ca = strings.TrimSpace(ca)
	if ca == "" {
		return nil, errors.New("none given")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(ca)) {
		der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(ca), ""))
		if err != nil {
			return nil, errors.New("neither PEM nor base64")
		}
		if b, _ := pem.Decode(der); b != nil {
			der = b.Bytes
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, err
		}
		pool.AddCert(cert)
	}
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // the name is not checked; the chain is, below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("the disk port sent no certificate")
			}
			leaf, err := x509.ParseCertificate(raw[0])
			if err != nil {
				return err
			}
			inter := x509.NewCertPool()
			for _, r := range raw[1:] {
				if c, err := x509.ParseCertificate(r); err == nil {
					inter.AddCert(c)
				}
			}
			_, err = leaf.Verify(x509.VerifyOptions{Roots: pool, Intermediates: inter, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
			if err != nil {
				return fmt.Errorf("the disk port's certificate is not from this cluster's authority: %v", err)
			}
			return nil
		},
	}, nil
}

// lostPauses: before another snapshot is asked for, in seconds, when SCP does
// not say what became of the last one.
var lostPauses = []time.Duration{30, 60, 120, 300}

// saidSilent is err in the words by which the manager knows an SCP that does
// not say what became of an order, and tries the copy again.
func saidSilent(err error) error {
	if (Unanswered(err) || errors.As(err, new(*TaskStillError))) && !strings.Contains(err.Error(), "SCP did not answer") {
		return fmt.Errorf("SCP did not answer for it in time: %w", err)
	}
	return err
}

func (s *SourceSession) snapshotAndLock(ctx context.Context, name string, tracked bool, more func() bool) error {
	s.snapName, s.snap = name, ""
	if len(s.late) > 0 {
		// One that SCP gave no word on may have come. As long as SCP does not
		// say that none has, no other is asked for.
		sn, err := s.c.snapshotNamed(ctx, s.vm, s.late, 0)
		if err != nil {
			return fmt.Errorf("looking for the snapshot %s: %w", s.late[len(s.late)-1], err)
		}
		if sn.ID != "" {
			silent := &NoAnswerError{Msg: "SCP did not answer for the snapshot " + sn.Name + ": it lists it and does not show it whole"}
			if !s.c.watch(ctx, s.c.snapshotWhole(s.vm, sn.ID, tracked), s.c.taskUnread(), silent) {
				return silent
			}
			s.snapName, s.snap = sn.Name, sn.ID
			s.late, s.unsure = without(s.late, sn.Name), without(s.unsure, sn.Name)
		}
	}
	if s.snap == "" {
		s.o.Waits("SCP to take the snapshot")
		id, err := s.c.CreateSnapshot(Optional(ctx, 15*s.o.BusyEvery), s.vm, name, tracked)
		if err != nil && Unsure(err) {
			// Taken or not, or still to come: looked for by its name.
			s.unsure, s.late = append(s.unsure, name), append(s.late, name)
		} else {
			s.snap = id
		}
		if err != nil {
			return fmt.Errorf("taking the snapshot %s: %w", name, err)
		}
	}
	if err := s.o.halted(ctx); err != nil {
		return err
	}
	s.o.Waits("SCP to lock the VM for reading")
	for pause := s.o.BusyEvery / 4; ; pause *= 2 {
		lock, err := s.c.LockForBackup(ctx, s.vm, s.lockSecs)
		s.lock = lock
		if err == nil {
			return nil
		}
		s.mayLock = lock == "" && Unsure(err)
		err = fmt.Errorf("locking the VM for reading: %w", err)
		if lock != "" || !Later(err) || !more() {
			return err
		}
		// "Virtual machine (...) is creating snapshot. Please try again later.": the snapshot
		// that was waited for for minutes stays, and only the lock is asked for again. (The
		// lab, 2026-12-27, with nine copies at once: the copy failed for good.)
		if pause > s.o.BusyEvery {
			pause = s.o.BusyEvery
		}
		s.logf("%v. The snapshot stays, and the lock is asked for again in %s", err, pause)
		s.o.Waits("SCP to be done with something else on this VM")
		if sleep(ctx, pause) != nil {
			return err
		}
		if err := s.o.halted(ctx); err != nil {
			return err
		}
	}
}

func without(l []string, name string) (out []string) {
	for _, x := range l {
		if x != name {
			out = append(out, x)
		}
	}
	return out
}

// dropSnapshot removes what a failed attempt left.
func (s *SourceSession) dropSnapshot(ctx context.Context) {
	if s.lock != "" {
		s.c.UnlockBackup(ctx, s.lock)
		s.lock = ""
	}
	if s.snap != "" {
		if err := s.remove(ctx, s.snapName, s.snap); err != nil {
			s.logf("snapshot %s could not be removed (%v); it is removed when this copy ends", s.snapName, err)
			s.unsure = append(s.unsure, s.snapName)
		}
		s.snap = ""
	}
}

// removeUnsure removes the snapshots that may be on the VM beside the one that
// was read, and returns those that may still be there.
// under: what the last removal ended with. No other is asked for beside one that
// may be under way.
func (s *SourceSession) removeUnsure(ctx context.Context, under error) (left []inventory.Left, err error) {
	if len(s.unsure) == 0 {
		return nil, nil
	}
	snaps, err := s.c.Snapshots(ctx, s.vm)
	if err != nil {
		for _, n := range s.unsure {
			left = append(left, inventory.Left{Kind: "snapshot", Name: n})
		}
		return left, err
	}
	for _, sn := range snaps {
		s.late = without(s.late, sn.Name)
		if sn.ID == s.snap || !nameIn(s.unsure, sn.Name) {
			continue
		}
		if under == nil || !Unsure(under) {
			s.logf("removing snapshot %s, which this copy asked for and did not read", sn.Name)
			under = s.remove(ctx, sn.Name, sn.ID)
		}
		if under != nil {
			left, err = append(left, inventory.Left{Kind: "snapshot", Name: sn.Name, ID: sn.ID}), under
		}
	}
	for _, n := range s.late {
		s.logf("SCP did not say whether it took the snapshot %s, and the VM does not have it now. Should it still come, it is removed a while after this copy, or by the next one", n)
		s.again = append(s.again, inventory.Left{Kind: "snapshot", Name: n})
	}
	return left, err
}

// withLeft is err, with what the closing of the session said is left.
func withLeft(err, closing error) error {
	var le *inventory.LeftError
	if err == nil || !errors.As(closing, &le) {
		return err
	}
	return &inventory.LeftError{Left: le.Left, Err: err}
}

func (s *SourceSession) lockID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lock
}

// extendLock keeps the VM locked. A lock that ran out, because SCP did not
// answer for longer than it lasts, is made anew: the platform opens a port only
// for a VM that is locked, and most of a large VM's disks may still be to come.
func (s *SourceSession) extendLock(ctx context.Context) error {
	id := s.lockID()
	err := s.c.ExtendBackupLock(ctx, id, s.lockSecs)
	if err == nil || Unanswered(err) {
		return err
	}
	if lk, e := s.c.BackupLock(ctx, id); e != nil || lk.Remain > 0 {
		return err
	}
	id, e := s.c.LockForBackup(ctx, s.vm, s.lockSecs)
	if id != "" {
		s.mu.Lock()
		s.lock = id
		s.mu.Unlock()
	}
	if e != nil {
		return fmt.Errorf("%v; nor could the VM be locked again: %w", err, e)
	}
	s.logf("the VM's backup lock had run out: SCP did not answer for longer than it lasts. The VM is locked again")
	return nil
}

// keepLocked extends the lock while the session is open: at a third of its
// time, so two extensions may fail before it runs out.
func (s *SourceSession) keepLocked() {
	defer close(s.keepDone)
	every := time.Duration(s.lockSecs) * time.Second / 3
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-s.stopKeep:
			return
		case <-t.C:
			ctx, cancel := context.WithTimeout(context.Background(), every)
			if err := s.extendLock(ctx); err != nil {
				s.logf("the VM's backup lock could not be extended (%v); trying again", err)
			}
			cancel()
		}
	}
}

// openPort: a port that is open on the platform, and the disk it is for.
type openPort struct{ disk, id string }

// Close closes the disk ports, ends the lock and removes the snapshot. It
// always tries every step and reports the first failure; what could not be
// removed is removed by the next pass (the lock ends by itself).
func (s *SourceSession) Close() error {
	s.closeOnce.Do(func() {
		last := time.Now()
		mark := func(part string) {
			s.took(part, last)
			last = time.Now()
		}
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		// Waits for a port end now. A call to the platform that is under way
		// is let through: the number of a port it opens has to be known here.
		s.cancel()
		s.works.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		keep := func(err error) {
			if err != nil && s.closeErr == nil {
				s.closeErr = err
			}
		}
		s.mu.Lock()
		ports := s.unclosed
		for _, d := range s.disks {
			if d.conn != nil {
				d.conn.Close()
				d.conn = nil
			}
			if d.port.ID != "" {
				ports = append(ports, openPort{d.id, d.port.ID})
				d.port = DiskPort{}
			}
		}
		s.mu.Unlock()
		// The ports of several disks are given back at once (each is a
		// task on the platform).
		errs := make([]error, len(ports))
		sem := make(chan struct{}, portsAtOnce)
		var wg sync.WaitGroup
		for i, p := range ports {
			wg.Add(1)
			go func(i int, p openPort) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				if err := s.c.CloseDisk(ctx, p.id); err != nil {
					errs[i] = fmt.Errorf("closing the port of disk %s: %w", p.disk, err)
				}
			}(i, p)
		}
		wg.Wait()
		for _, err := range errs {
			keep(err)
		}
		mark("close_ports")
		if s.stopKeep != nil {
			close(s.stopKeep)
			<-s.keepDone
		}
		if s.lock != "" {
			if err := s.c.UnlockBackup(ctx, s.lock); err != nil {
				keep(fmt.Errorf("ending the VM's backup lock: %w (it ends by itself within %d s)", err, s.lockSecs))
			}
		}
		mark("unlock")
		var left []inventory.Left
		var err error
		if s.snap != "" {
			// The platform may still show the VM as backing up for a
			// moment after the lock ended: short waits first, a minute in
			// all.
			once := false
			for _, wait := range []time.Duration{2, 3, 5, 10, 10, 15, 15, 0} {
				if err = s.remove(ctx, s.snapName, s.snap); err == nil {
					break
				}
				s.count("snapshot_remove_refused")
				// One that may be under way was watched for already: at most
				// one more is asked for after it.
				if wait == 0 || Unsure(err) && once || sleep(ctx, wait*s.o.BusyEvery/20) != nil { // seconds, unless set otherwise
					break
				}
				once = once || Unsure(err)
			}
			if err != nil {
				// Said before anything else that failed: it stays on the VM.
				left = []inventory.Left{{Kind: "snapshot", Name: s.snapName, ID: s.snap}}
				s.closeErr = fmt.Errorf("removing the snapshot %s: %w (the next pass removes it; or delete it in the platform)", s.snapName, err)
			}
		}
		if more, err := s.removeUnsure(ctx, err); len(more) > 0 {
			if len(left) == 0 {
				s.closeErr = fmt.Errorf("removing %s, if SCP made it: %w (the next pass removes it; or delete it in the platform)", inventory.LeftNames(more), err)
			}
			left = append(left, more...)
		}
		if len(left) > 0 {
			s.closeErr = &inventory.LeftError{Left: left, Err: s.closeErr}
		}
		mark("snapshot_remove")
	})
	return s.closeErr
}

// Info describes the disk. What lies on it is known once its port was open.
func (d *SourceDisk) Info() inventory.Disk {
	d.s.mu.Lock()
	defer d.s.mu.Unlock()
	return d.info
}

// linkBreaks: a read that broke the connection this often in a row fails.
const linkBreaks = 10

// ReadAt reads from the snapshot, through the disk's port, which is opened when
// it is not. A broken connection to the port is made again; a read the platform
// answers with an error is an error.
func (d *SourceDisk) ReadAt(p []byte, off int64) (int, error) {
	for broke := 1; ; broke++ {
		conn, err := d.ready(context.Background())
		if err != nil {
			return 0, err
		}
		began := time.Now()
		n, err := conn.ReadAt(p, off)
		if err == nil || n == len(p) || answered(conn, n, off, err) {
			d.did(n, began)
			return n, err
		}
		d.lost(conn, err)
		if broke >= linkBreaks {
			return n, err
		}
	}
}

// ReadErrorsFatal: an area the platform cannot read is not zeros.
func (d *SourceDisk) ReadErrorsFatal() bool { return true }

// Allocated returns the areas that hold data in this snapshot, for a disk that
// is read whole. The platform is asked when the copy comes to the disk, and not
// for a disk of which it said what was written: that list is not used then.
func (d *SourceDisk) Allocated() ([]transfer.Extent, bool) {
	d.s.mu.Lock()
	known := d.known
	d.s.mu.Unlock()
	if known {
		return nil, false
	}
	return d.AllocatedForFull()
}

// AllocatedForFull is Allocated for a pass that reads the disk whole although
// the platform said what was written (transfer.FullAllocHinter).
func (d *SourceDisk) AllocatedForFull() ([]transfer.Extent, bool) {
	if d.noHints {
		return nil, false
	}
	d.allocMu.Lock()
	defer d.allocMu.Unlock()
	if size := d.Info().Size; d.allocSize != size {
		s, t0 := d.s, time.Now()
		ctx, cancel := context.WithTimeout(s.ctx, 30*time.Minute)
		defer cancel()
		areas, err := s.c.ChangedAreas(ctx, s.vm, d.id, s.snap, "", size)
		s.took("allocated", t0)
		if err != nil {
			s.logf("disk %s: the platform did not say which areas hold data (%v); the whole disk is read", d.id, err)
		}
		d.alloc, d.allocOK, d.allocSize = toExtents(areas), err == nil, size
	}
	return d.alloc, d.allocOK
}

// tokenPrefix marks a change token of this kind of source.
const tokenPrefix = "scp-checkpoint:"

// ChangeToken names the state this pass reads ("" when the VM is not
// tracked).
func (d *SourceDisk) ChangeToken() string {
	if d.checkpoint == "" {
		return ""
	}
	return tokenPrefix + d.checkpoint
}

// ChangedSince asks the platform what was written between the state token
// names and this pass's snapshot. An error means "not known". The answer is
// what this pass reads of the disk.
func (d *SourceDisk) ChangedSince(token string) ([]transfer.Extent, error) {
	ext, err := d.AskChangedSince(token)
	d.s.mu.Lock()
	d.known, d.asks = err == nil, 0
	for _, e := range ext {
		d.asks += e.Length
	}
	d.s.mu.Unlock()
	return ext, err
}

// AskChangedSince (transfer.ChangeAsker) only asks: a copy that goes on from one
// that did not end may read the whole disk all the same.
func (d *SourceDisk) AskChangedSince(token string) ([]transfer.Extent, error) {
	if d.checkpoint == "" {
		return nil, errors.New("changed-block tracking is off for this VM")
	}
	if !strings.HasPrefix(token, tokenPrefix) || len(token) == len(tokenPrefix) {
		return nil, fmt.Errorf("%q does not name a state of a Sangfor disk", token)
	}
	if d.newRecord {
		return nil, fmt.Errorf("the platform records the writes of disk %s only since this copy had that switched on (the tracking was off, or another disk was put there)", d.id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	areas, err := d.s.c.ChangedAreas(ctx, d.s.vm, d.id, d.s.snap, token[len(tokenPrefix):], d.Info().Size)
	if err != nil {
		return nil, fmt.Errorf("the platform no longer knows the state of the last copy (changed-block tracking was reset or switched off and on): %w", err)
	}
	return toExtents(areas), nil
}

// SourceInventory describes a VM without opening it: what SCP lists about
// it. Nothing is created on the platform. The partition tables and which
// disk boots are known only once a pass has opened the VM.
func (c *Client) SourceInventory(ctx context.Context, serverID string) (*inventory.Machine, error) {
	return c.describe(ctx, serverID, 0, 0)
}

// FirstLook is SourceInventory for a VM that this client has just found (FindVM):
// what it read of the VM then serves.
func (c *Client) FirstLook(ctx context.Context, serverID string) (*inventory.Machine, error) {
	return c.describe(ctx, serverID, time.Minute, 0)
}

// SourceLook is SourceInventory for a reader that waits: one request. Every VM
// has a reader of its own, and SCP takes a second or more for each answer. A
// note about the free space says what was read of the datastores within a day.
func (c *Client) SourceLook(ctx context.Context, serverID string) (*inventory.Machine, error) {
	return c.describe(ctx, serverID, 0, lookStores)
}

// lookStores: how long SourceLook takes the datastores as they were.
const lookStores = 24 * time.Hour

// describe: known and stores are how old what is known of the VM and of the
// datastores may be.
func (c *Client) describe(ctx context.Context, serverID string, known, stores time.Duration) (*inventory.Machine, error) {
	srv, ok := c.Known(serverID, known)
	if !ok {
		var err error
		if srv, err = c.Server(ctx, serverID); err != nil {
			return nil, err
		}
	}
	if srv.OnVMware() {
		return nil, ErrOnVMware
	}
	m := &inventory.Machine{Hostname: srv.Name, Platform: "scp", Host: srv.Node(), Arch: "x86_64", OS: orText(srv.OSName, srv.OSType),
		CPUs: srv.Cores, MemoryMB: srv.MemoryMB, Firmware: "bios"}
	if srv.UEFI {
		m.Firmware = "uefi"
	}
	m.TPM = srv.TPM // from the VM's record (recordTPM); "" not known
	m.HardwareID = inventory.NewHardwareID(srv.UUID, false)
	kept := srv.keptDisks()
	for _, d := range srv.Disks {
		if kept.what(d.ID) == "" {
			i := len(m.Disks)
			m.Disks = append(m.Disks, inventory.Disk{Index: i, Name: d.ID, Path: d.ID, Size: d.SizeMB << 20, SectorSize: 512, Boot: i == 0})
		}
	}
	m.Notes = append(m.Notes, kept.notes()...)
	m.Notes = append(m.Notes, c.spaceNotes(ctx, srv, stores)...)
	for i, cd := range srv.Cards {
		m.NICs = append(m.NICs, inventory.NIC{Name: fmt.Sprintf("net%d", i), MAC: strings.ToLower(cd.MAC), Network: cd.SwitchName, Seat: cd.seat()})
	}
	if n := srv.ProtectionNote(); n != "" {
		m.Notes = append(m.Notes, n)
	}
	return m, nil
}
