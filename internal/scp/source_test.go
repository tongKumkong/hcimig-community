package scp_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/nbd"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/transfer"
)

// memPort stands in for a disk port: the content of one disk.
type memPort struct {
	data   []byte
	closed bool
	failAt int64
}

func (m *memPort) Size() int64 { return int64(len(m.data)) }
func (m *memPort) ReadAt(p []byte, off int64) (int, error) {
	if m.closed {
		return 0, errors.New("closed")
	}
	if m.failAt > 0 && off <= m.failAt && m.failAt < off+int64(len(p)) {
		return 0, &nbd.Error{Errno: 5}
	}
	return copy(p, m.data[off:]), nil
}
func (m *memPort) Close() error { m.closed = true; return nil }

// rig: a fake SCP with one running VM "web01" (one 64 MB disk) and a
// dialer that hands out its content to whoever shows the right token.
type rig struct {
	t     *testing.T
	f     *scptest.Fake
	c     *scp.Client
	vm    string
	data  []byte
	mu    sync.Mutex
	dials []string
	tls   []*tls.Config
	fail  error
}

const diskBytes = 64 << 20

func newRig(t *testing.T) *rig {
	f := scptest.New(t)
	r := &rig{t: t, f: f, data: make([]byte, diskBytes)}
	copy(r.data[1<<20:], bytes.Repeat([]byte("data"), 1<<18))
	r.vm = f.AddServer("web01", scptest.PoolA, "fe:fc:fe:00:00:01", 2, 4096, diskBytes>>20)
	f.Start("web01")
	f.SetAllocated(r.vm, "ide0", [2]int64{0, 65536}, [2]int64{1 << 20, 1 << 20})
	c, err := scp.New(scp.Config{URL: f.URL(), AccessKey: scptest.AccessKey, SecretKey: scptest.SecretKey, Fingerprint: f.Fingerprint(),
		PollEvery: time.Millisecond, ReadsPerMinute: 600000, WritesPerMinute: 600000})
	if err != nil {
		t.Fatal(err)
	}
	r.c = c
	return r
}

func (r *rig) opts(o scp.SourceOptions) scp.SourceOptions {
	o.DialDisk = func(ctx context.Context, addr string, no nbd.Options) (scp.DiskConn, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.dials = append(r.dials, addr)
		r.tls = append(r.tls, no.TLS)
		if r.fail != nil {
			return nil, r.fail
		}
		if !strings.HasPrefix(addr, scptest.DiskHost+":") {
			return nil, fmt.Errorf("dialled %s", addr)
		}
		if !strings.HasPrefix(no.Token, "tok/"+r.vm+"/ide0@") || !no.SkipZero {
			return nil, fmt.Errorf("token or options wrong: %+v", no.SkipZero)
		}
		return &memPort{data: r.data}, nil
	}
	o.BusyEvery = 5 * time.Millisecond
	o.PortEvery, o.PortWait = time.Millisecond, 100*time.Millisecond
	o.Logf = r.t.Logf
	return o
}

var snapNameRe = regexp.MustCompile(`^hcimig-m0a0a0a0a-\d{8}-\d{6}$`)

func TestSourceTwoPasses(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	s, err := r.c.OpenSource(ctx, r.vm, r.opts(scp.SourceOptions{EnableTracking: true, Owner: "0a0a0a0a"}))
	if err != nil {
		t.Fatal(err)
	}
	st := r.f.Backup(r.vm)
	if !st.Tracking || st.Enabled != 1 || !st.Locked || st.Ports != 1 || len(st.Snapshots) != 1 || !snapNameRe.MatchString(st.Snapshots[0]) {
		t.Fatalf("while open: %+v", st)
	}
	for _, part := range []string{"look", "snapshot_lock", "open_ports"} {
		if _, ok := s.Timings()[part]; !ok {
			t.Errorf("no timing for %q: %v", part, s.Timings())
		}
	}
	if !s.Enabled || s.Encrypted {
		t.Errorf("enabled %v encrypted %v", s.Enabled, s.Encrypted)
	}
	m := s.Machine
	if m.Hostname != "web01" || m.Platform != "scp" || m.CPUs != 2 || m.MemoryMB != 4096 || m.Firmware != "uefi" || len(m.Disks) != 1 ||
		m.Disks[0].Size != diskBytes || !m.Disks[0].Boot || len(m.NICs) != 1 || m.NICs[0].MAC != "fe:fc:fe:00:00:01" {
		t.Fatalf("machine: %+v", m)
	}
	if m.NICs[0].Seat != "pci:0000:00:12.0 1af4:" {
		t.Fatalf("where the system finds the card: %q", m.NICs[0].Seat)
	}
	for _, n := range m.Notes {
		if strings.Contains(n, "powered off") {
			t.Errorf("a running VM is called powered off: %q", n)
		}
	}
	if m.Tracking == nil || !m.Tracking.Short {
		t.Fatalf("tracking: %+v", m.Tracking)
	}
	d := s.Disks[0]
	ext, ok := d.(transfer.AllocHinter).Allocated()
	if want := []transfer.Extent{{Offset: 0, Length: 65536}, {Offset: 1 << 20, Length: 1 << 20}}; !ok || !reflect.DeepEqual(ext, want) {
		t.Fatalf("allocated: %v %v", ext, ok)
	}
	p := make([]byte, 8)
	if _, err := d.ReadAt(p, 1<<20); err != nil || string(p) != "datadata" {
		t.Fatalf("read: %q %v", p, err)
	}
	tok1 := d.(transfer.ChangeTracker).ChangeToken()
	if tok1 == "" {
		t.Fatal("no change token although the VM is tracked")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if st := r.f.Backup(r.vm); !st.Tracking || st.Locked || st.Ports != 0 || len(st.Snapshots) != 0 {
		t.Fatalf("after Close: %+v (tracking must stay on, everything else must be gone)", st)
	}
	if _, err := d.ReadAt(p, 0); err == nil {
		t.Error("a read after Close worked")
	}

	// The guest writes; the second pass is told exactly that.
	r.f.GuestWrites(r.vm, "ide0", 5<<20, 65536)
	r.f.GuestWrites(r.vm, "ide0", 9<<20, 131072)
	s2, err := r.c.OpenSource(ctx, r.vm, r.opts(scp.SourceOptions{EnableTracking: true, Owner: "0a0a0a0a"}))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.Enabled || r.f.Backup(r.vm).Enabled != 1 {
		t.Error("tracking that was on was switched on again")
	}
	ct := s2.Disks[0].(transfer.ChangeTracker)
	got, err := ct.ChangedSince(tok1)
	if want := []transfer.Extent{{Offset: 5 << 20, Length: 65536}, {Offset: 9 << 20, Length: 131072}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("changed since pass 1: %v %v", got, err)
	}
	if tok2 := ct.ChangeToken(); tok2 == tok1 || tok2 == "" {
		t.Errorf("tokens: %q then %q", tok1, tok2)
	}
	if _, err := ct.ChangedSince("vmware-change-id-52 aa"); err == nil {
		t.Error("another platform's token was taken")
	}
}

// Tracking switched off and on again on the platform: the old checkpoint is
// "not known", never "nothing changed".
func TestSourceStaleCheckpoint(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	s, err := r.c.OpenSource(ctx, r.vm, r.opts(scp.SourceOptions{EnableTracking: true}))
	if err != nil {
		t.Fatal(err)
	}
	tok := s.Disks[0].(transfer.ChangeTracker).ChangeToken()
	s.Close()
	r.f.SetTracking(r.vm, false)
	r.f.SetTracking(r.vm, true)
	s2, err := r.c.OpenSource(ctx, r.vm, r.opts(scp.SourceOptions{EnableTracking: true}))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if ext, err := s2.Disks[0].(transfer.ChangeTracker).ChangedSince(tok); err == nil {
		t.Fatalf("a checkpoint from before the reset answered %v", ext)
	}
}

// A disk put in the slot of another between two copies has that one's id, and
// the checkpoint is one for the whole VM. The platform did not record the new
// disk's writes until this copy switched that on: whatever it answers for the
// checkpoint of the copy before, it does not say how the two disks differ.
func TestSourceDiskExchangedInItsSlot(t *testing.T) {
	r := newRig(t)
	pass := func() (*scp.SourceSession, transfer.ChangeTracker) {
		s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{EnableTracking: true}))
		if err != nil {
			t.Fatal(err)
		}
		return s, s.Disks[0].(transfer.ChangeTracker)
	}
	s, d := pass()
	tok := d.ChangeToken()
	s.Close()
	r.f.ExchangeDisk(r.vm, "ide0")
	s, d = pass()
	if ext, err := d.ChangedSince(tok); err == nil {
		t.Errorf("another disk stands in the slot, and written since the last copy is %v", ext)
	}
	// The copy after this one goes by the record again.
	tok = d.ChangeToken()
	s.Close()
	r.f.GuestWrites(r.vm, "ide0", 5<<20, 65536)
	s, d = pass()
	defer s.Close()
	if ext, err := d.ChangedSince(tok); err != nil || len(ext) != 1 || ext[0].Offset != 5<<20 {
		t.Errorf("the copy after: %v %v", ext, err)
	}
}

// A copy that goes on from one that did not end asks what was written since that
// one, and reads the whole disk all the same: the answer is not its plan.
func TestSourceAskedForACopyThatGoesOn(t *testing.T) {
	r := newRig(t)
	open := func() (*scp.SourceSession, transfer.SourceDisk) {
		s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{EnableTracking: true}))
		if err != nil {
			t.Fatal(err)
		}
		return s, s.Disks[0]
	}
	s, d := open()
	tok := d.(transfer.ChangeTracker).ChangeToken()
	s.Close()
	r.f.GuestWrites(r.vm, "ide0", 5<<20, 65536)
	s, d = open()
	defer s.Close()
	ask := d.(transfer.ChangeTracker).ChangedSince
	if a, ok := d.(transfer.ChangeAsker); ok {
		ask = a.AskChangedSince
	}
	if ext, err := ask(tok); err != nil || len(ext) != 1 || ext[0].Offset != 5<<20 {
		t.Fatalf("%v %v", ext, err)
	}
	if _, ok := d.(transfer.AllocHinter).Allocated(); !ok {
		t.Error("the disk counts as one of which only that is read")
	}
}

func TestSourceTrackingLeftOff(t *testing.T) {
	r := newRig(t)
	s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{}))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if st := r.f.Backup(r.vm); st.Tracking || st.Enabled != 0 {
		t.Fatalf("tracking was switched on without being asked: %+v", st)
	}
	d := s.Disks[0]
	if tok := d.(transfer.ChangeTracker).ChangeToken(); tok != "" {
		t.Errorf("token %q without tracking", tok)
	}
	if _, ok := d.(transfer.AllocHinter).Allocated(); ok {
		t.Error("allocated areas claimed without tracking")
	}
	if s.Machine.Tracking == nil || s.Machine.Tracking.Short {
		t.Errorf("tracking: %+v", s.Machine.Tracking)
	}
}

func TestSourceOlderSCP(t *testing.T) {
	r := newRig(t)
	r.f.NoBackupAPI()
	_, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{EnableTracking: true}))
	if !errors.Is(err, scp.ErrNoLiveRead) {
		t.Fatalf("got %v", err)
	}
	if st := r.f.Backup(r.vm); st.Tracking || len(st.Snapshots) != 0 || st.Locked {
		t.Fatalf("something was changed on an SCP that cannot do it: %+v", st)
	}
}

func TestSourceLeftoversAndOtherManager(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.f.AddSnapshot(r.vm, "hcimig-m0a0a0a0a-20260101-000000") // ours, left by a dead pass
	r.f.AddSnapshot(r.vm, "before the upgrade")               // the customer's
	r.f.AddSnapshot(r.vm, "hcimig-probe")                     // looks like ours, is not a pass's name
	s, err := r.c.OpenSource(ctx, r.vm, r.opts(scp.SourceOptions{Owner: "0a0a0a0a"}))
	if err != nil {
		t.Fatal(err)
	}
	names := strings.Join(r.f.Backup(r.vm).Snapshots, "|")
	if strings.Contains(names, "20260101-000000") || !strings.Contains(names, "before the upgrade") || !strings.Contains(names, "hcimig-probe") {
		t.Fatalf("snapshots now: %s", names)
	}
	s.Close()

	r.f.AddSnapshot(r.vm, "hcimig-m0b0b0b0b-20260101-000000")
	_, err = r.c.OpenSource(ctx, r.vm, r.opts(scp.SourceOptions{Owner: "0a0a0a0a"}))
	var om *scp.OtherManagerError
	if !errors.As(err, &om) || om.Owner != "0b0b0b0b" {
		t.Fatalf("got %v", err)
	}
	if st := r.f.Backup(r.vm); st.Locked || len(st.Snapshots) != 3 {
		t.Fatalf("after the refusal: %+v", st)
	}
}

// The platform backs the VM up itself: the pass waits and then runs.
func TestSourceWaitsForThePlatformsBackup(t *testing.T) {
	r := newRig(t)
	r.f.PlatformBacksUp(r.vm, 3)
	s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{}))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if st := r.f.Backup(r.vm); st.Locked || len(st.Snapshots) != 0 {
		t.Fatalf("%+v", st)
	}
	if err := r.c.WouldRefuse(context.Background(), r.vm); err != nil {
		t.Fatalf("no backup runs: %v", err)
	}
	// ... and gives up after BusyWait, leaving nothing.
	r.f.PlatformBacksUp(r.vm, 1000)
	o := r.opts(scp.SourceOptions{})
	o.BusyWait = 30 * time.Millisecond
	if _, err := r.c.OpenSource(context.Background(), r.vm, o); err == nil || !strings.Contains(err.Error(), "backing VM web01 up") || !transfer.IsHeld(err.Error()) {
		t.Fatalf("the manager would not try it again: %v", err)
	}
	// Before a final copy the VM is not switched off to wait for a backup.
	if err := r.c.WouldRefuse(context.Background(), r.vm); err == nil || !transfer.IsHeld(err.Error()) {
		t.Fatalf("asked before a cutover: %v", err)
	}
	r.f.PlatformBacksUp(r.vm, 0)
	if st := r.f.Backup(r.vm); st.Locked || len(st.Snapshots) != 0 {
		t.Fatalf("%+v", st)
	}
}

// The cluster node's port cannot be reached: everything is taken away again.
func TestSourceCleansUpWhenThePortFails(t *testing.T) {
	r := newRig(t)
	r.fail = errors.New("connection refused")
	_, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{EnableTracking: true}))
	if err == nil || !strings.Contains(err.Error(), "must reach the cluster's nodes") || !strings.Contains(err.Error(), scp.PortService) {
		t.Fatalf("got %v", err)
	}
	if st := r.f.Backup(r.vm); st.Locked || st.Ports != 0 || len(st.Snapshots) != 0 {
		t.Fatalf("left behind: %+v", st)
	}
}

func TestSourceAreasInSeveralAnswers(t *testing.T) {
	r := newRig(t)
	r.f.AreaWindow(1 << 20)
	r.f.SetAllocated(r.vm, "ide0", [2]int64{0, 65536}, [2]int64{(1 << 20) - 4096, 3 << 20}, [2]int64{40 << 20, 4096})
	s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{EnableTracking: true}))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ext, _ := s.Disks[0].(transfer.AllocHinter).Allocated()
	// the area that crosses three answers comes back as one
	want := []transfer.Extent{{Offset: 0, Length: 65536}, {Offset: (1 << 20) - 4096, Length: 3 << 20}, {Offset: 40 << 20, Length: 4096}}
	if !reflect.DeepEqual(ext, want) {
		t.Fatalf("got %v", ext)
	}
}

// The lock is kept alive while the pass is open.
func TestSourceExtendsTheLock(t *testing.T) {
	r := newRig(t)
	o := r.opts(scp.SourceOptions{})
	o.LockSeconds = 3
	s, err := r.c.OpenSource(context.Background(), r.vm, o)
	if err != nil {
		t.Fatal(err)
	}
	// Twice within a time in which an unattended lock had run out; a busy
	// computer is given longer for it.
	end := time.Now().Add(15 * time.Second)
	for r.f.Backup(r.vm).Extended < 2 && time.Now().Before(end) {
		time.Sleep(50 * time.Millisecond)
	}
	if st := r.f.Backup(r.vm); st.Extended < 2 || !st.Locked {
		t.Errorf("with a 3 s lock: %+v", st)
	}
	s.Close()
}

// TLS is used when the platform offers it, unless switched off.
func TestSourceEncryption(t *testing.T) {
	r := newRig(t)
	ca := testCA(t)
	r.f.SetCA(ca, "nbd", "nbd_ssl")
	s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{}))
	if err != nil {
		t.Fatal(err)
	}
	if !s.Encrypted || r.tls[len(r.tls)-1] == nil {
		t.Fatal("the platform offers TLS and the disk was opened in the clear")
	}
	s.Close()
	s, err = r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{Plain: true}))
	if err != nil {
		t.Fatal(err)
	}
	if s.Encrypted || r.tls[len(r.tls)-1] != nil {
		t.Fatal("Plain was asked for")
	}
	if w := s.Way(); !w.Clear || w.How != "NBD" || w.From == "" || !strings.HasPrefix(r.dials[len(r.dials)-1], w.From) {
		t.Errorf("how it was read: %+v (dialled %v)", w, r.dials)
	}
	s.Close()

	// Encrypted only: whatever else is asked for, and not at all where SCP has no such port.
	s, err = r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{Plain: true, EncryptedOnly: true}))
	if err != nil {
		t.Fatal(err)
	}
	if w := s.Way(); w.Clear || r.tls[len(r.tls)-1] == nil {
		t.Errorf("encrypted only, and read in the clear: %+v", w)
	}
	s.Close()
	r.f.SetCA(ca, "nbd")
	before := len(r.dials)
	_, err = r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{EncryptedOnly: true}))
	if err == nil || !transfer.IsFinal(err) || !strings.Contains(err.Error(), "only without encryption") {
		t.Fatalf("SCP offers the disks only in the clear: %v", err)
	}
	if st := r.f.Backup(r.vm); len(r.dials) != before || len(st.Snapshots) != 0 {
		t.Errorf("a disk was opened, or a snapshot left: %v %+v", r.dials[before:], st)
	}
}

// A VM with several disks: every disk gets its own port and its own
// content, in the VM's order, and all ports are given back.
func TestSourceSeveralDisks(t *testing.T) {
	f := scptest.New(t)
	vm := f.AddServer("db01", scptest.PoolA, "fe:fc:fe:00:00:02", 4, 8192, 32)
	sizes := map[string]int64{"ide0": 32 << 20}
	for i := 1; i < 7; i++ {
		id := f.AddDisk(vm, 16*(i+1))
		sizes[id] = int64(16*(i+1)) << 20
	}
	f.Start("db01")
	c, err := scp.New(scp.Config{URL: f.URL(), AccessKey: scptest.AccessKey, SecretKey: scptest.SecretKey, Fingerprint: f.Fingerprint(),
		PollEvery: time.Millisecond, ReadsPerMinute: 600000, WritesPerMinute: 600000})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	now, most := 0, 0
	o := scp.SourceOptions{EnableTracking: true, Logf: t.Logf, DialDisk: func(ctx context.Context, addr string, no nbd.Options) (scp.DiskConn, error) {
		// token: tok/<vm>/<disk>@<snapshot>
		rest := strings.TrimPrefix(no.Token, "tok/"+vm+"/")
		disk := strings.SplitN(rest, "@", 2)[0]
		size, ok := sizes[disk]
		if !ok || rest == no.Token {
			return nil, fmt.Errorf("a port was dialled with a token for %q", no.Token)
		}
		mu.Lock()
		now++
		if now > most {
			most = now
		}
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		now--
		mu.Unlock()
		data := make([]byte, size)
		copy(data[4096:], disk)
		return &memPort{data: data}, nil
	}}
	s, err := c.OpenSource(context.Background(), vm, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Disks) != 7 || len(s.Machine.Disks) != 7 || f.Backup(vm).PortsMost > 4 {
		t.Fatalf("%d disks, %d in the machine, %d ports", len(s.Disks), len(s.Machine.Disks), f.Backup(vm).Ports)
	}
	for i, d := range s.Disks {
		id := fmt.Sprintf("ide%d", i)
		p := make([]byte, len(id))
		if _, err := d.ReadAt(p, 4096); err != nil || string(p) != id || d.Info().Size != sizes[id] || s.Machine.Disks[i].Path != id {
			t.Errorf("disk %d: read %q (%v), size %d, path %q", i, p, err, d.Info().Size, s.Machine.Disks[i].Path)
		}
	}
	if most < 2 || most > 4 {
		t.Errorf("ports were opened %d at a time (want several, at most 4)", most)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if st := f.Backup(vm); st.Ports != 0 || st.Locked || len(st.Snapshots) != 0 {
		t.Fatalf("after Close: %+v", st)
	}
}

// With the source off, every question that waits for the one before it is a second or more of
// the interruption: a final copy asks three at a time, and any other copy one, so that many
// machines that are copied by day do not load SCP. Both ask the same.
func TestAFinalCopyAsksAtOnce(t *testing.T) {
	asked := map[bool]string{}
	for _, final := range []bool{false, true} {
		r := newRig(t)
		var mu sync.Mutex
		under, most, open := 0, 0, true
		three := make(chan struct{})
		r.f.Under = func(m, p string) {
			mu.Lock()
			if open = open && m == "GET"; !open { // up to the order for the snapshot
				mu.Unlock()
				return
			}
			if under++; under > most {
				most = under
			}
			if under == 3 && final {
				close(three)
			}
			mu.Unlock()
			if final {
				select {
				case <-three:
				case <-time.After(2 * time.Second):
				}
			}
			mu.Lock()
			under--
			mu.Unlock()
		}
		s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{EnableTracking: false, Final: final}))
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		if want := map[bool]int{false: 1, true: 3}[final]; most != want {
			t.Errorf("final %v: %d questions at a time, want %d", final, most, want)
		}
		mu.Unlock()
		if err := s.Close(); err != nil {
			t.Error(err)
		}
		var calls []string
		for _, c := range r.f.Calls("") {
			if !strings.HasPrefix(c, "GET ") {
				break // the order for the snapshot
			}
			calls = append(calls, strings.ReplaceAll(c, r.vm, "VM"))
		}
		sort.Strings(calls)
		asked[final] = strings.Join(calls, "\n")
	}
	if asked[true] != asked[false] || strings.Count(asked[true], "\n") != 3 {
		t.Errorf("asked before the snapshot of a final copy:\n%s\nand of another:\n%s", asked[true], asked[false])
	}
}
