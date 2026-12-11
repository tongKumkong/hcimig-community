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
//  4. one read-only disk port per disk is opened on a cluster node (NBD,
//     encrypted when the platform offers it); closed at Close.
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
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/nbd"
	"hcimig/internal/trace"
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
	// DialDisk replaces nbd.Dial (tests).
	DialDisk func(ctx context.Context, addr string, o nbd.Options) (DiskConn, error)
	Now      func() time.Time
	Logf     func(format string, args ...interface{})
}

// DiskConn is an opened disk port.
type DiskConn interface {
	Size() int64
	ReadAt(p []byte, off int64) (int, error)
	Close() error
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
	// Timings: how long each part of opening and closing took on the
	// platform, in milliseconds (for the step record: this is time a
	// cutover spends before and after reading).
	Timings map[string]int64

	c        *Client
	vm       string
	snap     string
	snapName string
	lock     string
	disks    []*SourceDisk
	logf     func(string, ...interface{})

	stopKeep  chan struct{}
	keepDone  chan struct{}
	lockSecs  int
	closeOnce sync.Once
	closeErr  error
}

// SnapshotName is the name of the pass's snapshot.
func (s *SourceSession) SnapshotName() string { return s.snapName }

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
		parts = append(parts, fmt.Sprintf("%d scheduled-snapshot policies", s.Schedules))
	}
	if s.BackupFiles > 0 {
		parts = append(parts, fmt.Sprintf("the platform keeps %d backups of it", s.BackupFiles))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "; ") + ". hcimig leaves them as they are and waits when the platform is backing the VM up"
}

// OpenSource opens the VM serverID for one pass.
func (c *Client) OpenSource(ctx context.Context, serverID string, o SourceOptions) (*SourceSession, error) {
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
	dial := o.DialDisk
	if dial == nil {
		dial = func(ctx context.Context, addr string, no nbd.Options) (DiskConn, error) {
			return nbd.Dial(ctx, addr, no)
		}
	}

	timings, last := map[string]int64{}, time.Now()
	mark := func(part string) {
		timings[part] += time.Since(last).Milliseconds()
		last = time.Now()
	}
	srv, err := c.Server(ctx, serverID)
	if err != nil {
		return nil, err
	}
	if srv.OnVMware() {
		return nil, ErrOnVMware
	}
	sup, err := c.BackupSupport(ctx, serverID)
	if err != nil {
		if IsNotFound(err) {
			return nil, fmt.Errorf("%w: SCP answered that it does not know the call", ErrNoLiveRead)
		}
		return nil, err
	}
	if !sup.Plain() && !sup.Encrypted() {
		return nil, fmt.Errorf("%w: SCP offers no way to read VM %s", ErrNoLiveRead, srv.Name)
	}
	kit := ""
	if len(sup.Versions) > 0 {
		kit = sup.Versions[len(sup.Versions)-1]
	}
	useTLS := sup.Encrypted() && !o.Plain
	if !useTLS && !sup.Plain() {
		return nil, fmt.Errorf("SCP reads VM %s only encrypted and this reader was told to read in the clear", srv.Name)
	}

	s := &SourceSession{c: c, vm: serverID, Server: srv, logf: logf, lockSecs: o.LockSeconds, Encrypted: useTLS}

	// Leftovers of this manager's earlier passes go; another manager's
	// snapshot stops the pass.
	if snaps, err := c.Snapshots(ctx, serverID); err == nil {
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
			logf("removing snapshot %s left by an earlier pass", sn.Name)
			if err := c.DeleteSnapshot(ctx, serverID, sn.ID); err != nil {
				logf("snapshot %s could not be removed now (%v); the next pass tries again", sn.Name, err)
			}
		}
	}

	// Changed-block tracking.
	tracked := false
	if !o.NoTracking {
		tr, err := c.Tracking(ctx, serverID)
		switch {
		case err != nil:
			logf("changed-block tracking: its state could not be read (%v); this pass compares everything", err)
		case tr.Enabled:
			tracked = true
		case o.EnableTracking:
			logf("switching changed-block tracking on for VM %s (it stays on for the later passes)", srv.Name)
			if err := c.EnableTracking(ctx, serverID); err != nil {
				logf("changed-block tracking could not be switched on (%v); this pass compares everything", err)
			} else {
				tracked, s.Enabled = true, true
			}
		}
	}

	// The snapshot and the lock. When the platform is backing the VM up
	// itself, wait for it.
	s.Timings = timings
	mark("look")
	deadline := now().Add(o.BusyWait)
	said, again := false, false
	for {
		err := s.snapshotAndLock(ctx, snapName(o.Owner, now()))
		if err == nil {
			mark("snapshot_lock")
			break
		}
		timings["snapshot_refused"]++
		mark("snapshot_wait")
		s.dropSnapshot(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		cur, serr := c.Server(ctx, serverID)
		switch {
		case serr != nil:
			return nil, err
		case !cur.BackingUp():
			// Not (or no longer) being backed up: the backup may have
			// ended between the refusal and this look. One more try.
			if again {
				return nil, err
			}
			again = true
			continue
		case !now().Before(deadline):
			return nil, fmt.Errorf("the platform has been backing VM %s up for longer than %s; the pass did not start: %v", srv.Name, o.BusyWait, err)
		}
		again = false
		if !said {
			said = true
			logf("the platform is backing VM %s up right now; waiting for it to finish (up to %s)", srv.Name, o.BusyWait)
		}
		if err := sleep(ctx, o.BusyEvery); err != nil {
			return nil, err
		}
	}
	ok := false
	defer func() {
		if !ok {
			s.Close()
		}
	}()
	s.stopKeep, s.keepDone = make(chan struct{}), make(chan struct{})
	go s.keepLocked()

	info, err := c.Snapshot(ctx, serverID, s.snap)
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

	var tlsCfg *tls.Config
	if useTLS {
		lk, err := c.BackupLock(ctx, s.lock)
		if err != nil {
			return nil, err
		}
		tlsCfg, err = clusterTLS(lk.CACert)
		if err != nil {
			return nil, fmt.Errorf("the certificate authority SCP gave for VM %s's disk ports: %v", srv.Name, err)
		}
	}

	m := &inventory.Machine{Hostname: orText(sm.Name, srv.Name), Platform: "scp", Host: srv.HostName, Arch: "x86_64",
		CPUs: sm.Cores * maxInt(sm.Sockets, 1), MemoryMB: sm.MemoryMB, Firmware: "bios"}
	if sm.UEFI {
		m.Firmware = "uefi"
	}
	m.TPM = srv.TPM // from the VM's record (recordTPM); "" not known
	if m.CPUs == 0 {
		m.CPUs, m.MemoryMB = srv.Cores, srv.MemoryMB
	}
	m.OS = strings.TrimSpace(orText(srv.OSName, strings.TrimSpace(sm.OSName+" "+sm.OSKernel)))
	for i, cd := range sm.Cards {
		m.NICs = append(m.NICs, inventory.NIC{Name: fmt.Sprintf("net%d", i), MAC: strings.ToLower(cd.MAC)})
	}

	for i, d := range sm.Disks {
		if d.Bytes <= 0 {
			return nil, fmt.Errorf("VM %s: disk %s has no size in the snapshot", srv.Name, d.ID)
		}
		s.disks = append(s.disks, &SourceDisk{s: s, id: d.ID, dial: dial, tls: tlsCfg, kit: kit, checkpoint: checkpoint, noHints: o.NoTracking || !tracked,
			info: inventory.Disk{Index: i, Name: d.ID, Path: d.ID, Size: d.Bytes, SectorSize: 512, Bus: strings.ToLower(d.Adapter), Boot: i == 0}})
	}
	// Each disk: its port, the areas that hold data, a look at what is on
	// it. A VM with many disks would spend minutes on this one after the
	// other (each port is a task on the platform), so four at a time.
	var tmu sync.Mutex
	part := func(name string, since time.Time) {
		tmu.Lock()
		timings[name] += time.Since(since).Milliseconds()
		tmu.Unlock()
	}
	prepare := func(sd *SourceDisk) error {
		t0 := time.Now()
		if err := sd.open(ctx); err != nil {
			return fmt.Errorf("VM %s, disk %s: %w", srv.Name, sd.id, err)
		}
		part("open_ports", t0)
		if got := sd.conn.Size(); got != sd.info.Size {
			if got <= 0 {
				return fmt.Errorf("VM %s: the port of disk %s reports no size", srv.Name, sd.id)
			}
			// the port is the truth about what can be read
			sd.info.Size = got
		}
		t0 = time.Now()
		if !sd.noHints && !o.IgnoreAllocated {
			areas, err := c.ChangedAreas(ctx, serverID, sd.id, s.snap, "", sd.info.Size)
			if err != nil {
				logf("disk %s: the platform did not say which areas hold data (%v); the whole disk is read", sd.id, err)
			} else {
				sd.alloc, sd.allocOK = toExtents(areas), true
			}
		}
		part("allocated", t0)
		t0 = time.Now()
		sd.info.Table, sd.info.HasESP, sd.info.Bootable, sd.info.BIOSBoot = inventory.ProbeDisk(sd, 512)
		sd.info.Encrypted = inventory.ProbeEncrypted(sd, 512)
		part("probe", t0)
		return nil
	}
	errs := make([]error, len(s.disks))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, sd := range s.disks {
		wg.Add(1)
		go func(i int, sd *SourceDisk) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			errs[i] = prepare(sd)
		}(i, sd)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	for _, sd := range s.disks {
		m.Disks = append(m.Disks, sd.info)
	}
	mark("disks")
	// The first disk of the VM's configuration is its boot disk unless
	// only another one looks bootable.
	anyBoot := false
	for i := range m.Disks {
		if m.Disks[i].Bootable {
			anyBoot = true
		}
	}
	if anyBoot && !m.Disks[0].Bootable {
		for i := range m.Disks {
			m.Disks[i].Boot = false
		}
		for i := range m.Disks {
			if m.Disks[i].Bootable {
				m.Disks[i].Boot = true
				break
			}
		}
	}
	m.Disks = inventory.OrderBootFirst(m.Disks)
	byID := map[string]*SourceDisk{}
	for _, sd := range s.disks {
		byID[sd.id] = sd
	}
	for _, di := range m.Disks {
		sd := byID[di.Path]
		sd.info = di
		s.Disks = append(s.Disks, sd)
	}

	if !srv.Running() {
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

func (s *SourceSession) snapshotAndLock(ctx context.Context, name string) error {
	s.snapName = name
	id, err := s.c.CreateSnapshot(ctx, s.vm, name)
	s.snap = id
	if err != nil {
		return fmt.Errorf("taking the snapshot %s: %w", name, err)
	}
	lock, err := s.c.LockForBackup(ctx, s.vm, s.lockSecs)
	s.lock = lock
	if err != nil {
		return fmt.Errorf("locking the VM for reading: %w", err)
	}
	return nil
}

// dropSnapshot removes what a failed attempt left.
func (s *SourceSession) dropSnapshot(ctx context.Context) {
	if s.lock != "" {
		s.c.UnlockBackup(ctx, s.lock)
		s.lock = ""
	}
	if s.snap != "" {
		if err := s.c.DeleteSnapshot(ctx, s.vm, s.snap); err != nil {
			s.logf("snapshot %s could not be removed (%v); the next pass removes it", s.snapName, err)
		}
		s.snap = ""
	}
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
			if err := s.c.ExtendBackupLock(ctx, s.lock, s.lockSecs); err != nil {
				s.logf("the VM's backup lock could not be extended (%v); trying again", err)
			}
			cancel()
		}
	}
}

// Close closes the disk ports, ends the lock and removes the snapshot. It
// always tries every step and reports the first failure; what could not be
// removed is removed by the next pass (the lock ends by itself).
func (s *SourceSession) Close() error {
	s.closeOnce.Do(func() {
		if s.stopKeep != nil {
			close(s.stopKeep)
			<-s.keepDone
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		keep := func(err error) {
			if err != nil && s.closeErr == nil {
				s.closeErr = err
			}
		}
		if s.Timings == nil {
			s.Timings = map[string]int64{}
		}
		last := time.Now()
		mark := func(part string) {
			s.Timings[part] += time.Since(last).Milliseconds()
			last = time.Now()
		}
		// The ports of several disks are given back at once (each is a
		// task on the platform).
		errs := make([]error, len(s.disks))
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for i, d := range s.disks {
			wg.Add(1)
			go func(i int, d *SourceDisk) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				errs[i] = d.close(ctx)
			}(i, d)
		}
		wg.Wait()
		for _, err := range errs {
			keep(err)
		}
		mark("close_ports")
		if s.lock != "" {
			if err := s.c.UnlockBackup(ctx, s.lock); err != nil {
				keep(fmt.Errorf("ending the VM's backup lock: %w (it ends by itself within %d s)", err, s.lockSecs))
			}
		}
		mark("unlock")
		if s.snap != "" {
			// The platform may still show the VM as backing up for a
			// moment after the lock ended: short waits first, a minute in
			// all.
			var err error
			for _, wait := range []time.Duration{2, 3, 5, 10, 10, 15, 15, 0} {
				if err = s.c.DeleteSnapshot(ctx, s.vm, s.snap); err == nil {
					break
				}
				s.Timings["snapshot_remove_refused"]++
				if wait == 0 || sleep(ctx, wait*time.Second) != nil {
					break
				}
			}
			if err != nil {
				keep(fmt.Errorf("removing the snapshot %s: %w (the next pass removes it; or delete it in the platform)", s.snapName, err))
			}
		}
		mark("snapshot_remove")
	})
	return s.closeErr
}

// SourceDisk is one disk of the snapshot, read through its port.
type SourceDisk struct {
	s          *SourceSession
	id         string
	info       inventory.Disk
	kit        string
	tls        *tls.Config
	dial       func(ctx context.Context, addr string, o nbd.Options) (DiskConn, error)
	checkpoint string
	noHints    bool
	alloc      []transfer.Extent
	allocOK    bool

	mu     sync.Mutex
	port   DiskPort
	conn   DiskConn
	closed bool
	redial int
}

// open asks for the disk's port and connects to it.
func (d *SourceDisk) open(ctx context.Context) error {
	port, err := d.s.c.OpenDisk(ctx, d.s.vm, d.id, d.s.snap, d.kit, d.tls != nil)
	d.port = port
	if err != nil {
		return fmt.Errorf("asking for the disk's port: %w", err)
	}
	trace.Secret(port.Token)
	return d.connect(ctx)
}

func (d *SourceDisk) connect(ctx context.Context) error {
	conn, err := d.dial(ctx, d.port.Addr(), nbd.Options{Token: d.port.Token, TLS: d.tls, SkipZero: true})
	if err != nil {
		return fmt.Errorf("the disk's port %s on the cluster node: %w (the reader must reach the cluster's nodes on the ports the platform hands out)", d.port.Addr(), err)
	}
	d.conn = conn
	return nil
}

func (d *SourceDisk) close(ctx context.Context) error {
	d.mu.Lock()
	d.closed = true
	if d.conn != nil {
		d.conn.Close()
		d.conn = nil
	}
	id := d.port.ID
	d.port.ID = ""
	d.mu.Unlock()
	if id == "" {
		return nil
	}
	if err := d.s.c.CloseDisk(ctx, id); err != nil {
		return fmt.Errorf("closing the port of disk %s: %w", d.id, err)
	}
	return nil
}

// Info describes the disk.
func (d *SourceDisk) Info() inventory.Disk { return d.info }

// maxRedials bounds reconnecting to a port within one pass.
const maxRedials = 20

// ReadAt reads from the snapshot. A broken connection to the port is made
// again (the port and its token last as long as the pass); a read the
// platform answers with an error is an error.
func (d *SourceDisk) ReadAt(p []byte, off int64) (int, error) {
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return 0, errors.New("scp: the disk is closed")
		}
		conn := d.conn
		d.mu.Unlock()
		var n int
		var err error
		if conn != nil {
			n, err = conn.ReadAt(p, off)
			var ne *nbd.Error
			if err == nil || err == io.EOF || errors.As(err, &ne) || n == len(p) {
				return n, err
			}
		}
		d.mu.Lock()
		if d.closed || d.redial >= maxRedials {
			d.mu.Unlock()
			if err == nil {
				err = errors.New("scp: the disk's port is not connected")
			}
			return n, err
		}
		if d.conn == conn {
			d.redial++
			if conn != nil {
				conn.Close()
			}
			d.conn = nil
			wait := time.Duration(d.redial) * time.Second
			d.s.logf("disk %s: the connection to its port broke (%v); connecting again in %s", d.id, err, wait)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			if sleep(ctx, wait) == nil {
				if cerr := d.connect(ctx); cerr != nil {
					d.s.logf("disk %s: %v", d.id, cerr)
				}
			}
			cancel()
		}
		d.mu.Unlock()
	}
}

// ReadErrorsFatal: an area the platform cannot read is not zeros.
func (d *SourceDisk) ReadErrorsFatal() bool { return true }

// Allocated returns the areas that hold data in this snapshot.
func (d *SourceDisk) Allocated() ([]transfer.Extent, bool) {
	if !d.allocOK {
		return nil, false
	}
	return d.alloc, true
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
// names and this pass's snapshot. An error means "not known".
func (d *SourceDisk) ChangedSince(token string) ([]transfer.Extent, error) {
	if d.checkpoint == "" {
		return nil, errors.New("changed-block tracking is off for this VM")
	}
	if !strings.HasPrefix(token, tokenPrefix) || len(token) == len(tokenPrefix) {
		return nil, fmt.Errorf("%q does not name a state of a Sangfor disk", token)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	areas, err := d.s.c.ChangedAreas(ctx, d.s.vm, d.id, d.s.snap, token[len(tokenPrefix):], d.info.Size)
	if err != nil {
		return nil, fmt.Errorf("the platform no longer knows the state of the last copy (changed-block tracking was reset or switched off and on): %w", err)
	}
	return toExtents(areas), nil
}

// SourceInventory describes a VM without opening it: what SCP lists about
// it. Nothing is created on the platform. The partition tables and which
// disk boots are known only once a pass has opened the VM.
func (c *Client) SourceInventory(ctx context.Context, serverID string) (*inventory.Machine, error) {
	var raw map[string]json.RawMessage
	if err := c.call(ctx, http.MethodGet, "/janus/20220725/servers/"+url.PathEscape(serverID), nil, nil, &raw); err != nil {
		return nil, err
	}
	srv, err := c.Server(ctx, serverID)
	if err != nil {
		return nil, err
	}
	if srv.OnVMware() {
		return nil, ErrOnVMware
	}
	m := &inventory.Machine{Hostname: srv.Name, Platform: "scp", Host: srv.HostName, Arch: "x86_64", OS: orText(srv.OSName, srv.OSType),
		CPUs: srv.Cores, MemoryMB: srv.MemoryMB, Firmware: "bios"}
	if strings.Contains(strings.ToUpper(biosType(raw)), "UEFI") {
		m.Firmware = "uefi"
	}
	m.TPM = srv.TPM // from the VM's record (recordTPM); "" not known
	for i, d := range srv.Disks {
		m.Disks = append(m.Disks, inventory.Disk{Index: i, Name: d.ID, Path: d.ID, Size: d.SizeMB << 20, SectorSize: 512, Boot: i == 0})
	}
	for i, cd := range srv.Cards {
		m.NICs = append(m.NICs, inventory.NIC{Name: fmt.Sprintf("net%d", i), MAC: strings.ToLower(cd.MAC), Network: cd.SwitchName})
	}
	if n := srv.ProtectionNote(); n != "" {
		m.Notes = append(m.Notes, n)
	}
	return m, nil
}
