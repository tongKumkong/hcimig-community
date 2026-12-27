package scp_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/nbd"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/transfer"
)

// disksRig: a VM with some disks of 1 MB; "boot" have a partition table.
type disksRig struct {
	f    *scptest.Fake
	c    *scp.Client
	vm   string
	boot map[string]bool
	size map[string]int64 // what the port says, where it is not what the record says

	mu     sync.Mutex
	lines  []string
	conns  []*memPort
	dialNo int // dials that fail from now on
}

func newDisks(t *testing.T, n int) *disksRig {
	r := &disksRig{f: scptest.New(t), boot: map[string]bool{"ide0": true}, size: map[string]int64{}}
	r.vm = r.f.AddServer("db01", scptest.PoolA, "fe:fc:fe:00:00:02", 4, 8192, 1)
	for i := 1; i < n; i++ {
		r.f.AddDisk(r.vm, 1)
	}
	r.f.Start("db01")
	r.f.SetTracking(r.vm, true)
	c, err := scp.New(scp.Config{URL: r.f.URL(), AccessKey: scptest.AccessKey, SecretKey: scptest.SecretKey, Fingerprint: r.f.Fingerprint(),
		PollEvery: time.Millisecond, ReadsPerMinute: 600000, WritesPerMinute: 600000})
	if err != nil {
		t.Fatal(err)
	}
	r.c = c
	return r
}

// bootable is a sector with a boot signature and one active partition.
func bootable(p []byte) {
	copy(p, []byte{0xEB, 0x63, 0x90})
	p[446], p[450] = 0x80, 0x83
	binary.LittleEndian.PutUint32(p[454:], 128)
	binary.LittleEndian.PutUint32(p[458:], 1024)
	p[510], p[511] = 0x55, 0xAA
}

func (r *disksRig) open(o scp.SourceOptions) (*scp.SourceSession, error) {
	o.EnableTracking = true
	if o.PortEvery == 0 {
		o.PortEvery = time.Millisecond
	}
	if o.PortWait == 0 {
		o.PortWait = 40 * time.Millisecond
	}
	o.Logf = func(f string, a ...interface{}) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.lines = append(r.lines, fmt.Sprintf(f, a...))
	}
	o.DialDisk = func(ctx context.Context, addr string, no nbd.Options) (scp.DiskConn, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.dialNo > 0 {
			r.dialNo--
			return nil, errors.New("connection refused")
		}
		disk := strings.SplitN(strings.TrimPrefix(no.Token, "tok/"+r.vm+"/"), "@", 2)[0]
		n := r.size[disk]
		if n == 0 {
			n = 1 << 20
		}
		data := make([]byte, n)
		if r.boot[disk] {
			bootable(data)
		}
		copy(data[4096:], disk)
		m := &memPort{data: data}
		r.conns = append(r.conns, m)
		return m, nil
	}
	return r.c.OpenSource(context.Background(), r.vm, o)
}

func (r *disksRig) said(words string) (n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.lines {
		if strings.Contains(l, words) {
			n++
		}
	}
	return n
}

// readDisk reads a disk as a copy does: from its start to its end, and then
// says that it is done with it.
func readDisk(d transfer.SourceDisk) error {
	p := make([]byte, 64<<10)
	for off := int64(0); off < d.Info().Size; off += int64(len(p)) {
		if _, err := d.ReadAt(p, off); err != nil {
			return err
		}
		if off == 0 && strings.TrimRight(string(p[4096:4104]), "\x00") != d.Info().Name {
			return fmt.Errorf("disk %s holds %q", d.Info().Name, p[4096:4104])
		}
	}
	d.(transfer.ReadEnder).EndRead()
	return nil
}

func names(ds []transfer.SourceDisk) string {
	var l []string
	for _, d := range ds {
		l = append(l, d.Info().Name)
	}
	return strings.Join(l, " ")
}

// A disk that the job leaves out is not asked for: a cluster node's shared
// disk, which the platform hands to nobody, ended every copy of the VM, also
// after the operator had left it out.
func TestSourceAsksOnlyForTheDisksOfTheJob(t *testing.T) {
	r := newDisks(t, 3)
	r.f.RefusePort(r.vm, "ide1", -1)
	s, err := r.open(scp.SourceOptions{Disks: []string{"IDE0", "ide2"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := names(s.Disks); got != "ide0 ide1 ide2" || len(s.Machine.Disks) != 3 {
		t.Errorf("disks: %s (the one left out is still named, for the record)", got)
	}
	for _, d := range []transfer.SourceDisk{s.Disks[0], s.Disks[2]} {
		if err := readDisk(d); err != nil {
			t.Error(err)
		}
	}
	if a := strings.Join(r.f.Backup(r.vm).Asked, " "); a != "ide0 ide2" {
		t.Errorf("a port was asked for %s", a)
	}
}

// A first copy of a VM with many disks holds one port or two at a time: the
// platform serves 10 disks of a datastore at once, for every reader there is.
// The first byte does not wait for the ports of the other disks.
func TestSourceHoldsFewPorts(t *testing.T) {
	r := newDisks(t, 12)
	r.f.PortLimit(4)
	for _, short := range []bool{false, true} {
		s, err := r.open(scp.SourceOptions{Short: short})
		if err != nil {
			t.Fatal(err)
		}
		if st := r.f.Backup(r.vm); !short && (st.Ports != 1 || len(st.Asked) != 1) {
			t.Errorf("before the first byte: %d ports, asked for %v", st.Ports, st.Asked)
		}
		for _, d := range s.Disks {
			if err := readDisk(d); err != nil {
				t.Fatalf("short %v: %v", short, err)
			}
		}
		if err := s.Close(); err != nil {
			t.Error(err)
		}
		if st := r.f.Backup(r.vm); st.PortsMost > 4 || st.Ports != 0 {
			t.Errorf("short %v: %d ports at one time, %d left", short, st.PortsMost, st.Ports)
		}
	}
}

// A pass that reads little of each disk opens several ports at once: a final
// copy does not wait half a minute for each disk in turn.
func TestSourceShortPassOpensSeveral(t *testing.T) {
	r := newDisks(t, 6)
	s, err := r.open(scp.SourceOptions{Short: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for end := time.Now().Add(5 * time.Second); r.f.Backup(r.vm).Ports < 4 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if st := r.f.Backup(r.vm); st.Ports != 4 || st.PortsMost != 4 {
		t.Errorf("%d ports, at most %d (want 4)", st.Ports, st.PortsMost)
	}
}

// A refusal is told once and the platform is asked again.
func TestSourceAsksAgainAfterARefusal(t *testing.T) {
	r := newDisks(t, 2)
	r.f.RefusePort(r.vm, "ide0", 2)
	r.f.RefusePort(r.vm, "ide1", 3)
	s, err := r.open(scp.SourceOptions{PortWait: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, d := range s.Disks {
		if err := readDisk(d); err != nil {
			t.Error(err)
		}
	}
	for _, d := range []string{"ide0", "ide1"} {
		if n := r.said("gave no port for disk " + d); n != 1 {
			t.Errorf("%s: the refusal was told %d times: %q", d, n, r.lines)
		}
	}
}

// A disk that gets no port ends the pass with its name and the platform's
// words, after the disks before it were read. When another disk of the VM gets
// a port, it is this disk, and a person has to leave it out. When none does,
// the platform has none to give, and the copy is tried again by itself.
func TestSourceSaysWhichDiskGetsNoPort(t *testing.T) {
	r := newDisks(t, 2)
	r.f.RefusePort(r.vm, "ide1", -1)
	s, err := r.open(scp.SourceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := readDisk(s.Disks[0]); err != nil {
		t.Fatal(err)
	}
	err = readDisk(s.Disks[1])
	if err == nil || !transfer.IsFinal(err) || transfer.IsHeld(err.Error()) {
		t.Fatalf("got %v", err)
	}
	for _, w := range []string{"ide1", scptest.PortWords, "Disks to copy", "shared"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("no word of %q in: %v", w, err)
		}
	}
	s.Close()
	if st := r.f.Backup(r.vm); st.Ports != 0 || st.Locked || len(st.Snapshots) != 0 {
		t.Errorf("left behind: %+v", st)
	}

	r.f.RefusePort(r.vm, "ide0", -1)
	if _, err = r.open(scp.SourceOptions{}); err == nil || !transfer.IsHeld(err.Error()) || !strings.Contains(err.Error(), scptest.PortWords) {
		t.Fatalf("no disk gets a port: %v", err)
	}
	if st := r.f.Backup(r.vm); st.Ports != 0 || st.Locked || len(st.Snapshots) != 0 {
		t.Errorf("left behind: %+v", st)
	}
}

// An SCP that does not answer refuses nothing: no other disk is asked for, and
// the copy ends as one that lost its connection.
func TestSourceMeetsAnSCPThatDoesNotAnswer(t *testing.T) {
	for _, how := range []string{"cut", "502"} {
		r := newDisks(t, 2)
		var asked int32
		r.f.Lose = func(method, path string) string {
			if method == "POST" && strings.HasSuffix(path, "/disk-resources") && atomic.AddInt32(&asked, 1) > 1 {
				return how // from the second disk on
			}
			return ""
		}
		s, err := r.open(scp.SourceOptions{PortWait: 500 * time.Millisecond}) // more than one question takes under the race detector
		if err != nil {
			t.Fatal(err)
		}
		if err := readDisk(s.Disks[0]); err != nil {
			t.Fatal(err)
		}
		err = readDisk(s.Disks[1])
		if err == nil || !transfer.IsFinal(err) || transfer.IsHeld(err.Error()) || !strings.Contains(err.Error(), "SCP did not answer POST") {
			t.Errorf("%s: %v", how, err)
		}
		if err := s.Close(); err != nil {
			t.Errorf("%s: %v", how, err)
		}
		if l := strings.Join(r.lines, "\n"); strings.Contains(l, "serves only so many disks") || strings.Count(l, "SCP did not answer") != 1 {
			t.Errorf("%s: %s", how, l)
		}
	}
}

// The kinds of disk that the platform hands to nobody are left out from the
// start, and the machine's description says so. One that a job names is
// refused before anything is made.
func TestSourceLeavesOutSharedDisks(t *testing.T) {
	r := newDisks(t, 4)
	r.f.SetDiskKind(r.vm, "ide1", "type", "share_disk")
	r.f.SetDiskKind(r.vm, "ide2", "type", "new_disk")
	r.f.SetDiskKind(r.vm, "ide3", "physical_disk_type", "physical_disk")
	note := func(m *inventory.Machine) bool {
		n := strings.Join(m.Notes, "\n")
		return strings.Contains(n, "disk ide1 is not copied: it is a disk shared") && strings.Contains(n, "disk ide3 is not copied: it is a physical disk")
	}
	m, err := r.c.SourceInventory(context.Background(), r.vm)
	if err != nil || len(m.Disks) != 2 || m.Disks[1].Name != "ide2" || !note(m) {
		t.Fatalf("the description: %+v, %v", m, err)
	}
	s, err := r.open(scp.SourceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(s.Disks); got != "ide0 ide2" || !note(s.Machine) {
		t.Errorf("the copy: %s, %q", got, s.Machine.Notes)
	}
	s.Close()
	asked := len(r.f.Calls("POST "))
	_, err = r.open(scp.SourceOptions{Disks: []string{"ide0", "ide1"}})
	if err == nil || !transfer.IsFinal(err) || !strings.Contains(err.Error(), "ide1") || !strings.Contains(err.Error(), "shared") {
		t.Fatalf("a job that names it: %v", err)
	}
	if n := len(r.f.Calls("POST ")); n != asked {
		t.Errorf("%d calls that make something before the refusal", n-asked)
	}
}

// A VM that the platform encrypts would be copied as it lies there: hours of
// ciphertext, and no system on the new VM at the cutover. It is refused before
// anything is made.
func TestSourceEncryptedByThePlatform(t *testing.T) {
	r := newDisks(t, 1)
	r.f.SetEncrypted(r.vm)
	_, err := r.open(scp.SourceOptions{})
	if err == nil || !errors.Is(err, scp.ErrEncryptedVM) || !transfer.IsFinal(err) {
		t.Fatalf("got %v", err)
	}
	if st := r.f.Backup(r.vm); len(st.Snapshots) != 0 || st.Locked || len(r.f.Calls("POST ")) != 0 {
		t.Errorf("something was made on the platform: %+v", st)
	}
}

// Which disk starts the system is found out as before, with no more ports than
// it takes; the disks after it wait for their turn.
func TestSourceLooksForTheBootDisk(t *testing.T) {
	r := newDisks(t, 7)
	r.boot = map[string]bool{"ide2": true}
	s, err := r.open(scp.SourceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(s.Disks); got != "ide2 ide0 ide1 ide3 ide4 ide5 ide6" || !s.Machine.Disks[0].Boot || s.Machine.Disks[1].Boot {
		t.Errorf("order: %s", got)
	}
	if st := r.f.Backup(r.vm); len(st.Asked) == 7 {
		t.Errorf("every disk was opened: %v", st.Asked)
	}
	for _, d := range s.Disks {
		if err := readDisk(d); err != nil {
			t.Error(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Error(err)
	}
}

// What is found on a disk that is opened later is told when it is known.
func TestSourceTellsWhatItFinds(t *testing.T) {
	r := newDisks(t, 2)
	r.boot["ide1"] = true
	var mu sync.Mutex
	found := map[string]inventory.Disk{}
	s, err := r.open(scp.SourceOptions{Found: func(d inventory.Disk) { mu.Lock(); found[d.Name] = d; mu.Unlock() }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, d := range s.Disks {
		if err := readDisk(d); err != nil {
			t.Error(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(found) != 2 || !found["ide1"].Bootable || !s.Disks[1].Info().Bootable {
		t.Errorf("found: %+v", found)
	}
}

// The port says another size than the snapshot's record: the pass has told the
// new VM the record's, so this attempt ends and the next one is right.
func TestSourceSizeOfThePortCounts(t *testing.T) {
	r := newDisks(t, 2)
	r.size["ide1"] = 1<<20 + 512
	s, err := r.open(scp.SourceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := readDisk(s.Disks[0]); err != nil {
		t.Fatal(err)
	}
	if err := readDisk(s.Disks[1]); err == nil || transfer.IsFinal(err) || !strings.Contains(err.Error(), "ide1") {
		t.Errorf("another size than the new VM was told: %v", err)
	}
	if n := s.Disks[1].Info().Size; n != 1<<20+512 {
		t.Errorf("size now %d", n)
	}
	s.Close()
	if s, err = r.open(scp.SourceOptions{}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n := s.Disks[1].Info().Size; n != 1<<20+512 {
		t.Errorf("the next pass starts with size %d", n)
	}
}

// The areas in use are asked for only where the whole disk is read.
func TestSourceAsksForUsedAreasOnlyForAWholeDisk(t *testing.T) {
	r := newDisks(t, 2)
	r.f.SetAllocated(r.vm, "ide0", [2]int64{0, 65536})
	s, err := r.open(scp.SourceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var tok []string
	for _, d := range s.Disks {
		if _, ok := d.(transfer.AllocHinter).Allocated(); !ok {
			t.Error("no list for a disk that is read whole")
		}
		tok = append(tok, d.(transfer.ChangeTracker).ChangeToken())
	}
	s.Close()
	was := r.f.Backup(r.vm).UsedAsked
	r.f.GuestWrites(r.vm, "ide0", 131072, 65536)
	if s, err = r.open(scp.SourceOptions{Short: true}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i, d := range s.Disks {
		if _, err := d.(transfer.ChangeTracker).ChangedSince(tok[i]); err != nil {
			t.Fatal(err)
		}
		if _, ok := d.(transfer.AllocHinter).Allocated(); ok {
			t.Error("a list for a disk of which only the written areas are read")
		}
	}
	if now := r.f.Backup(r.vm).UsedAsked; now["ide0"] != was["ide0"] || now["ide1"] != was["ide1"] {
		t.Errorf("asked for the areas in use: %v, before %v", now, was)
	}
	if ext, ok := s.Disks[0].(transfer.FullAllocHinter).AllocatedForFull(); !ok || len(ext) != 2 {
		t.Errorf("read whole after all: %v %v", ext, ok)
	}
}

// Close ends a wait for a port, and leaves nothing.
func TestSourceCloseEndsTheWaitForAPort(t *testing.T) {
	r := newDisks(t, 2)
	r.f.RefusePort(r.vm, "ide1", -1)
	s, err := r.open(scp.SourceOptions{PortWait: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := readDisk(s.Disks[0]); err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() { got <- readDisk(s.Disks[1]) }()
	for end := time.Now().Add(5 * time.Second); r.said("gave no port") == 0 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	select {
	case err := <-got:
		if err == nil {
			t.Error("a read worked without a port")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read still waits after Close")
	}
	if st := r.f.Backup(r.vm); st.Ports != 0 || st.Locked || len(st.Snapshots) != 0 {
		t.Errorf("left behind: %+v", st)
	}
}

// A port that takes no connection any more is given back, and a new one is
// asked for: the node behind it may be gone.
func TestSourceNewPortWhenTheOldOneIsGone(t *testing.T) {
	r := newDisks(t, 1)
	s, err := r.open(scp.SourceOptions{PortWait: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := make([]byte, 4)
	if _, err := s.Disks[0].ReadAt(p, 4096); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.dialNo = 4
	r.conns[0].closed = true
	r.mu.Unlock()
	if _, err := s.Disks[0].ReadAt(p, 4096); err != nil || string(p) != "ide0" {
		t.Fatalf("after the port was lost: %q %v", p, err)
	}
	if st := r.f.Backup(r.vm); len(st.Asked) != 2 || st.Ports != 1 {
		t.Errorf("asked for %v, %d ports", st.Asked, st.Ports)
	}
}

// beside is a copy that reads several disks at once.
type beside struct {
	t *testing.T
	s *scp.SourceSession
}

func (b beside) ready(d int, ask bool) (now, soon bool) {
	return b.s.Disks[d].(transfer.OpenAhead).Ready(ask)
}

// until asks for a disk again and again, as a copy does.
func (b beside) until(d int, what string, ok func(now, soon bool) bool) {
	b.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(b.ready(d, true)); time.Sleep(200 * time.Microsecond) {
		if time.Now().After(end) {
			b.t.Fatalf("disk %d: %s does not come", d, what)
		}
	}
}

func (b beside) get(d int) {
	b.t.Helper()
	b.until(d, "its port", func(now, _ bool) bool { return now })
	b.s.Disks[d].(transfer.OpenAhead).Rests(false)
}

func (b beside) read(d int) {
	b.t.Helper()
	p := make([]byte, 8)
	if _, err := b.s.Disks[d].ReadAt(p, 4096); err != nil || strings.TrimRight(string(p), "\x00") != b.s.Disks[d].Info().Name {
		b.t.Fatalf("disk %d: %q %v", d, p, err)
	}
}

func times(l []string, what string) (n int) {
	for _, o := range l {
		if o == what {
			n++
		}
	}
	return n
}

// A copy that reads several disks at once asks for one port more while it reads, and never
// has more than four. The port of a disk that is read is not given to another one.
func TestSourceReadsSeveralDisksAtOnce(t *testing.T) {
	r := newDisks(t, 7)
	s, err := r.open(scp.SourceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := beside{t, s}
	if now, soon := b.ready(1, false); now || soon || len(r.f.Backup(r.vm).Asked) != 1 {
		t.Errorf("a disk that nobody asked for: %v %v", now, soon)
	}
	b.read(0)
	for d := 1; d < 4; d++ {
		if now, soon := b.ready(d, true); now || !soon {
			t.Errorf("disk %d, asked for the first time: now %v, soon %v", d, now, soon)
		}
		b.get(d)
		b.read(d)
	}
	time.Sleep(10 * time.Millisecond) // longer than it took to open one
	for i := 0; i < 50; i++ {
		if now, soon := b.ready(4, true); now || soon {
			t.Fatalf("a fifth disk while four are read: %v %v", now, soon)
		}
	}
	// One stands still: its port goes to the next, and comes back for it when another ends.
	s.Disks[2].(transfer.OpenAhead).Rests(true)
	time.Sleep(10 * time.Millisecond)
	b.get(4)
	b.read(4)
	for _, d := range []int{0, 1, 3} {
		b.read(d)
	}
	s.Disks[0].(transfer.ReadEnder).EndRead()
	b.get(2)
	b.read(2)
	st := r.f.Backup(r.vm)
	if st.PortsMost != 4 || strings.Join(st.Asked, " ") != "ide0 ide1 ide2 ide3 ide4 ide2" {
		t.Errorf("%d ports at one time, asked for %v", st.PortsMost, st.Asked)
	}
}

// The last blocks of a disk that has just come to a stop are still read: its port is not
// taken from under them.
func TestSourceLeavesThePortOfADiskThatJustStopped(t *testing.T) {
	r := newDisks(t, 5)
	slow := int32(0)
	r.f.Lose = func(method, path string) string { // opening takes a while
		if method == "POST" && strings.HasSuffix(path, "/disk-resources") && atomic.LoadInt32(&slow) == 0 {
			time.Sleep(50 * time.Millisecond)
		}
		return ""
	}
	s, err := r.open(scp.SourceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := beside{t, s}
	for d := 0; d < 4; d++ {
		b.get(d)
		b.read(d)
	}
	s.Disks[3].(transfer.OpenAhead).Rests(true)
	began := time.Now()
	b.until(4, "a port", func(_, soon bool) bool { return soon })
	if took := time.Since(began); took < 45*time.Millisecond {
		t.Errorf("the port of a disk went to another one %v after its last read", took)
	}
	b.get(4)
}

// A platform that has no port to give is not asked for one at every look: each refusal is
// a failed task in its list. When this pass gives one back, there is one to have.
func TestSourceAsksARefusingPlatformSeldom(t *testing.T) {
	r := newDisks(t, 4)
	r.f.PortLimit(2)
	s, err := r.open(scp.SourceOptions{PortEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := beside{t, s}
	b.read(0)
	b.get(1)
	b.read(1)
	b.until(2, "a refusal", func(now, soon bool) bool { return !now && !soon })
	for i := 0; i < 100; i++ {
		for d := 2; d < 4; d++ {
			if now, soon := b.ready(d, true); now || soon {
				t.Fatalf("disk %d: %v %v", d, now, soon)
			}
		}
		b.read(0)
	}
	if n := len(r.f.Backup(r.vm).Asked); n != 3 {
		t.Errorf("the platform was asked %d times: %v", n, r.f.Backup(r.vm).Asked)
	}
	s.Disks[0].(transfer.ReadEnder).EndRead()
	b.get(2)
	b.read(2)
	b.read(1)
	if n := r.said("gave no port for disk"); n != 1 || r.said("disk ide2 has its port now") != 1 {
		t.Errorf("the record: %q", r.lines)
	}
}

// A disk that the platform never hands out does not keep the others from being read
// beside the first.
func TestSourceReadsOthersBesideARefusedDisk(t *testing.T) {
	r := newDisks(t, 4)
	r.f.RefusePort(r.vm, "ide1", -1)
	s, err := r.open(scp.SourceOptions{PortEvery: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := beside{t, s}
	b.read(0)
	// As sideRun.next asks: for one after the other, until one comes.
	got := map[int]bool{}
	for end := time.Now().Add(5 * time.Second); len(got) < 2 && time.Now().Before(end); time.Sleep(200 * time.Microsecond) {
		ask := true
		for d := 1; d < 4; d++ {
			if got[d] {
				continue
			}
			now, soon := b.ready(d, ask)
			if got[d] = now; !now {
				delete(got, d)
			}
			ask = ask && !soon
		}
	}
	if !got[2] || !got[3] {
		t.Errorf("beside a disk that is refused: %v", got)
	}
	if n := times(r.f.Backup(r.vm).Asked, "ide1"); n > 10 { // and not at every look
		t.Errorf("the refused disk was asked for %d times", n)
	}
	if n := r.said("gave no port for disk ide1"); n != 1 {
		t.Errorf("told %d times", n)
	}
}

// A port that takes no connection and that no read waits for is given back.
func TestSourceGivesBackAPortNobodyCanUse(t *testing.T) {
	r := newDisks(t, 2)
	s, err := r.open(scp.SourceOptions{PortEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := beside{t, s}
	b.read(0)
	r.mu.Lock()
	r.dialNo = 1
	r.mu.Unlock()
	b.until(1, "the end of the try", func(now, soon bool) bool { return !now && !soon })
	if st := r.f.Backup(r.vm); st.Ports != 1 || len(st.Asked) != 2 {
		t.Errorf("%d ports, asked for %v", st.Ports, st.Asked)
	}
}

// A disk that stands still for long gives its port back while another is read, and so does
// one that was asked for and is not read. What comes next is the disk whose turn it is.
func TestSourceGivesBackThePortOfADiskThatStandsStill(t *testing.T) {
	t.Parallel()
	r := newDisks(t, 4)
	r.size["ide0"] = 64 << 20
	s, err := r.open(scp.SourceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s.Close() // this pass learned the size
	if s, err = r.open(scp.SourceOptions{}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := beside{t, s}
	for i, d := range []int{0, 3, 1, 2} {
		s.Disks[d].(transfer.OpenAhead).ComesAs(i)
	}
	b.get(1)
	b.read(1)
	s.Disks[1].(transfer.OpenAhead).Rests(true)
	b.until(2, "its port", func(now, _ bool) bool { return now })
	if n := r.f.Backup(r.vm).Ports; n != 3 {
		t.Fatalf("%d ports", n)
	}
	for end := time.Now().Add(5 * time.Second); r.f.Backup(r.vm).Ports > 1 && time.Now().Before(end); time.Sleep(time.Millisecond) {
		b.read(0)
	}
	if n := r.f.Backup(r.vm).Ports; n != 1 {
		t.Errorf("%d ports while one disk is read for long", n)
	}
	if now, _ := b.ready(1, false); now {
		t.Error("a disk is said to be ready that has no port")
	}
	s.Disks[0].(transfer.ReadEnder).EndRead()
	for end := time.Now().Add(5 * time.Second); len(r.f.Backup(r.vm).Asked) < 5 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if a := r.f.Backup(r.vm).Asked; len(a) < 5 || a[4] != "ide3" {
		t.Errorf("after the first disk: asked for %v", a)
	}
}

// The limit was used up, and it is free again just when it is to be found out whether it
// is this disk: another disk gets a port then, and so does this one. "Leave it out" would
// be wrong.
func TestSourceDoesNotBlameADiskForTheLimit(t *testing.T) {
	// Asked for when the disk before it ends, when the read waits, and once more after
	// that other disk got a port.
	for refusals, want := range map[int]string{2: "", 3: "it is this disk"} {
		r := newDisks(t, 2)
		r.f.RefusePort(r.vm, "ide1", refusals)
		s, err := r.open(scp.SourceOptions{PortWait: 1})
		if err != nil {
			t.Fatal(err)
		}
		if err := readDisk(s.Disks[0]); err != nil {
			t.Fatal(err)
		}
		err = readDisk(s.Disks[1])
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("refused %d times: %v", refusals, err)
		}
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}
}

// A disk that is read and has lost its port gets that of one that stands still.
func TestSourceTakesThePortOfAnIdleDiskForAReadThatWaits(t *testing.T) {
	r := newDisks(t, 3)
	r.f.PortLimit(2)
	s, err := r.open(scp.SourceOptions{PortWait: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := beside{t, s}
	b.read(0)
	b.get(1)
	b.read(1)
	s.Disks[1].(transfer.OpenAhead).Rests(true)
	b.read(2)
	b.read(0)
	if st := r.f.Backup(r.vm); st.Ports != 2 || times(st.Asked, "ide0") != 1 {
		t.Errorf("%d ports, asked for %v", st.Ports, st.Asked)
	}
}

// As long as other disks are read, a disk without a port does not end the copy.
func TestSourceReadsTheOthersFirst(t *testing.T) {
	r := newDisks(t, 2)
	r.f.RefusePort(r.vm, "ide1", -1)
	s, err := r.open(scp.SourceOptions{PortWait: 40 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := beside{t, s}
	got := make(chan error, 1)
	go func() { got <- readDisk(s.Disks[1]) }()
	for end := time.Now().Add(250 * time.Millisecond); time.Now().Before(end); time.Sleep(time.Millisecond) {
		b.read(0)
		select {
		case err := <-got:
			t.Fatalf("the copy ended while a disk was read: %v", err)
		default:
		}
	}
	select {
	case err := <-got:
		if err == nil || !strings.Contains(err.Error(), "it is this disk") {
			t.Errorf("a disk that is refused: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read still waits")
	}
}
