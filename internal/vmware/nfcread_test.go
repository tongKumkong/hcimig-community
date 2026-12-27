package vmware

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/vmware/nfc"
)

// fakeNFC stands in for the host's NFC service: disks by their descriptor
// path, and a log of what happened, shared with the fake server's snapshot
// removals.
type fakeNFC struct {
	mu      sync.Mutex
	disks   map[string][]byte
	opens   []string
	asked   []nfc.Options // what each session was opened with
	closes  int
	refuse  error // nfcOpen and nfcAsk fail with it
	refused int   // how often nfcOpen did
	looks   int   // sessions asked for without a disk
	removed func() int
	// removedAtClose: how many snapshots were removed when each session
	// was closed (0: closed before the snapshot went).
	removedAtClose []int
	failNext       int // reads that fail with the session dead
	// memory: the bytes of buffers the host has. A session beyond them is
	// opened and then ended at its first read (seen on real hosts). 0: no end.
	memory, used int64
	refuseBig    error         // a session that asks for buffers is not opened
	refuseRead   error         // a read that leaves zeros out is refused, the session goes on
	quiet        chan struct{} // the host does not answer an opening any more; closed when one waits
	delay        time.Duration // per read
	closing      time.Duration // a closed session's memory is back only after it
	small        bool          // a host with little NFC memory
	reads        map[int]int   // by session
}

type fakeNFCConn struct {
	f    *fakeNFC
	id   int
	o    nfc.Options
	data []byte
	dead error
	size int64
}

func (c *fakeNFCConn) Start(h, off uint64, buf []byte) (func() error, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if c.dead != nil {
		return nil, c.dead
	}
	if off%512 != 0 || len(buf)%512 != 0 || len(buf) > nfc.IOChunk {
		return nil, fmt.Errorf("an NFC request of %d bytes at %d", len(buf), off)
	}
	var err error
	switch {
	case off+uint64(len(buf)) > uint64(len(c.data)):
		return nil, fmt.Errorf("%w: a read past the end", nfc.ErrRefused)
	case c.f.failNext > 0:
		c.f.failNext--
		c.dead = errors.New("connection reset")
	case c.f.memory > 0 && c.f.used > c.f.memory:
		c.dead = fmt.Errorf("%w: %w", nfc.ErrProtocol, nfc.ErrSessionEnded)
	case c.f.refuseRead != nil && c.o.SkipZeros:
		err = c.f.refuseRead
	}
	if c.dead != nil {
		err = c.dead
	}
	if c.f.reads == nil {
		c.f.reads = map[int]int{}
	}
	c.f.reads[c.id]++
	done := make(chan struct{})
	go func() {
		time.Sleep(c.f.delay)
		if err == nil {
			copy(buf, c.data[off:])
		} else {
			copy(buf, "part of an answer that broke off")
		}
		close(done)
	}()
	return func() error { <-done; return err }, nil
}
func (c *fakeNFCConn) Err() error               { c.f.mu.Lock(); defer c.f.mu.Unlock(); return c.dead }
func (c *fakeNFCConn) CloseDisk(h uint64) error { return nil }
func (c *fakeNFCConn) Small() bool              { return c.f.small }
func (c *fakeNFCConn) Close() error {
	time.Sleep(c.f.closing)
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.closes++
	c.f.used -= c.size
	c.f.removedAtClose = append(c.f.removedAtClose, c.f.removed())
	return nil
}

// open: the sessions open now.
func (f *fakeNFC) open() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.opens) - f.closes
}

func useFakeNFC(t *testing.T, f *fakeNFC) {
	if f.removed == nil {
		f.removed = func() int { return 0 }
	}
	old := nfcOpen
	nfcOpen = func(ctx context.Context, c *Client, vm moRef, path string, o nfc.Options) (nfcConn, uint64, string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		where := "esx01.example:902"
		if f.quiet != nil {
			close(f.quiet)
			f.mu.Unlock()
			<-ctx.Done()
			f.mu.Lock()
			return nil, 0, where, ctx.Err()
		}
		if f.refuse != nil {
			f.refused++
			return nil, 0, where, f.refuse
		}
		if f.refuseBig != nil && o.AIOBufSize > 0 {
			return nil, 0, where, f.refuseBig
		}
		d, ok := f.disks[path]
		if !ok {
			return nil, 0, where, errors.New("no such disk " + path)
		}
		size := int64(o.AIOBufSize) * int64(o.AIOBufCount)
		if size == 0 {
			size = 4 * 64 << 10
		}
		f.opens, f.asked, f.used = append(f.opens, path), append(f.asked, o), f.used+size
		return &fakeNFCConn{f: f, id: len(f.opens), o: o, data: d, size: size}, 7, where, nil
	}
	ask := nfcAsk
	nfcAsk = func(ctx context.Context, c *Client, vm moRef) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.looks++
		return f.refuse
	}
	t.Cleanup(func() { nfcOpen, nfcAsk = old, ask })
}

// soon waits until ok.
func soon(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not within 10 s: %s", what)
		}
	}
}

// ESXi 7 and later refuse a running VM's disk files over /folder (HTTP 500,
// a site on 8.0.3, 2026-12-08): the frozen base disks are read over NFC,
// by their descriptor path; every byte is the source's; the NFC sessions
// end before the snapshot is removed; the next running VM of this client
// goes to NFC at once.
func TestRunningDiskRefusedOverFolderIsReadOverNFC(t *testing.T) {
	f := newFake(t)
	vm, data := f.webVM("vm-1", "poweredOn")
	f.failReads = true
	nf := &fakeNFC{disks: map[string][]byte{
		"[datastore 1] web01/web01.vmdk":   data[0],
		"[datastore 1] web01/web01_1.vmdk": data[1],
		"[datastore 1] web01/web01_2.vmdk": data[2],
	}}
	nf.removed = func() int { return len(f.removed) }
	useFakeNFC(t, nf)
	c := connect(t, f)
	c.retries = 1
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(vm.snaps) != 1 || len(nf.opens) != 3 {
		t.Fatalf("snapshot %d, NFC opens %v", len(vm.snaps), nf.opens)
	}
	src := map[string][]byte{"Hard disk 1": data[0], "Hard disk 2": data[1], "Hard disk 3": data[2]}
	for _, d := range s.Disks {
		if !bytes.Equal(readAll(t, d), src[d.Info().Name]) {
			t.Fatalf("%s: data differs", d.Info().Name)
		}
	}
	// An unaligned read goes through whole sectors.
	b := make([]byte, 100)
	if _, err := s.Disks[0].ReadAt(b, 1000); err != nil || !bytes.Equal(b, src[s.Disks[0].Info().Name][1000:1100]) {
		t.Fatalf("unaligned read: %v", err)
	}
	if !c.nfcFirst() {
		t.Fatal("the client did not remember that /folder refuses running disks")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if nf.closes != len(nf.opens) || len(f.removed) != 1 {
		t.Fatalf("%d sessions closed of %d, removed %v", nf.closes, len(nf.opens), f.removed)
	}
	for _, r := range nf.removedAtClose {
		if r != 0 {
			t.Fatalf("an NFC session was closed after the snapshot was removed: %v", nf.removedAtClose)
		}
	}
	// The next pass: no /folder try for a running disk any more.
	before := f.rangedGets
	s2, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if f.rangedGets != before {
		t.Fatalf("/folder was tried again for a running disk: %d ranged GETs", f.rangedGets-before)
	}
}

// A session that dies in the middle is opened again with a new ticket and
// the read goes on.
func TestNFCSessionOpenedAgainAfterAFailure(t *testing.T) {
	f := newFake(t)
	_, data := f.webVM("vm-1", "poweredOn")
	f.failReads = true
	nf := &fakeNFC{disks: map[string][]byte{
		"[datastore 1] web01/web01.vmdk": data[0], "[datastore 1] web01/web01_1.vmdk": data[1], "[datastore 1] web01/web01_2.vmdk": data[2],
	}, removed: func() int { return 0 }}
	useFakeNFC(t, nf)
	c := connect(t, f)
	c.retries, c.backoff = 1, 0
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := make([]byte, 4096)
	if _, err := s.Disks[0].ReadAt(b, 0); err != nil {
		t.Fatal(err)
	}
	nf.mu.Lock()
	nf.failNext = 1
	n := len(nf.opens)
	nf.mu.Unlock()
	if _, err := s.Disks[0].ReadAt(b, 1<<20); err != nil {
		t.Fatal(err)
	}
	if len(nf.opens) != n+1 {
		t.Fatalf("sessions opened %d, want one more than %d", len(nf.opens), n)
	}
}

// When NFC fails too, the error names both and what to open.
func TestNFCRefusedToo(t *testing.T) {
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	f.failReads = true
	useFakeNFC(t, &fakeNFC{refuse: errors.New("connect refused"), removed: func() int { return 0 }})
	c := connect(t, f)
	c.retries, c.backoff = 1, 0
	_, err := c.Open("vm-1", Options{})
	if err == nil || !strings.Contains(err.Error(), "ESXi 7 and later") || !strings.Contains(err.Error(), "port 902") || !strings.Contains(err.Error(), "connect refused") {
		t.Fatalf("error: %v", err)
	}
	if len(f.removed) != 1 {
		t.Fatalf("the snapshot was not removed after the failure: %v", f.removed)
	}
}

// A disk on vSAN or vVol has no file to read, and the file of an encrypted
// one holds ciphertext: the host opens them over NFC, running or off.
func TestDisksWithoutAReadableFile(t *testing.T) {
	for name, set := range map[string]func(f *fakeVC, d *fakeDisk){
		"vSAN": func(f *fakeVC, d *fakeDisk) { d.ds, d.file = "datastore-12", "[vsanDatastore] 5a1b/web01_1.vmdk" },
		"vVol": func(f *fakeVC, d *fakeDisk) {
			o := f.objs["datastore-12"]
			o.dsType = "VVOL"
			f.objs["datastore-12"] = o
			d.ds, d.file = "datastore-12", "[vsanDatastore] 5a1b/web01_1.vmdk"
		},
		"encrypted": func(f *fakeVC, d *fakeDisk) { d.extra = "<keyId><keyId>k-1</keyId></keyId>" },
	} {
		for _, power := range []string{"poweredOn", "poweredOff"} {
			t.Run(name+" "+power, func(t *testing.T) {
				f := newFake(t)
				vm, data := f.webVM("vm-1", power)
				set(f, &vm.disks[1])
				nf := &fakeNFC{disks: map[string][]byte{vm.disks[1].file: data[1]}}
				useFakeNFC(t, nf)
				c := connect(t, f)
				c.retries = 0
				if err := c.WouldRefuse("vm-1", Options{}, false); err != nil {
					t.Fatal(err)
				}
				s, err := c.Open("vm-1", Options{})
				if err != nil {
					t.Fatal(err)
				}
				src := map[string][]byte{"Hard disk 1": data[0], "Hard disk 2": data[1], "Hard disk 3": data[2]}
				for _, d := range s.Disks {
					if !bytes.Equal(readAll(t, d), src[d.Info().Name]) {
						t.Fatalf("%s: data differs", d.Info().Name)
					}
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				for _, u := range f.rawURIs {
					if strings.Contains(u, "web01_1-flat") {
						t.Fatalf("the file of this disk was asked for: %s", u)
					}
				}
				if c.nfcFirst() {
					t.Fatal("other VMs' disks would now be read over NFC, though nothing refused them")
				}
				// The host's word is what counts, and what an encrypted
				// disk needs is said.
				nf.refuse = fmt.Errorf("%w: no permission", nfc.ErrRefused)
				_, err = c.Open("vm-1", Options{})
				if err == nil || !strings.Contains(err.Error(), "no permission") || strings.Contains(err.Error(), "Direct Access") != (name == "encrypted") {
					t.Fatalf("refused by the host: %v", err)
				}
				// Not the disk the VM's settings mean.
				nf.refuse, nf.disks[vm.disks[1].file] = nil, data[1][:len(data[1])-512]
				if _, err = c.Open("vm-1", Options{}); err == nil || !strings.Contains(err.Error(), "ends before") {
					t.Fatalf("a shorter disk: %v", err)
				}
			})
		}
	}
}

// nfcVM: a client and the running VM vm-1, whose disks /folder refuses.
func nfcVM(t *testing.T, nf *fakeNFC) (*Client, [][]byte) {
	f := newFake(t)
	_, data := f.webVM("vm-1", "poweredOn")
	f.failReads = true
	nf.disks = map[string][]byte{
		"[datastore 1] web01/web01.vmdk": data[0], "[datastore 1] web01/web01_1.vmdk": data[1], "[datastore 1] web01/web01_2.vmdk": data[2],
	}
	useFakeNFC(t, nf)
	c := connect(t, f)
	c.preferNFC = 1
	return c, data
}

// The disks of a VM are read one after the other: a disk that is not read
// keeps no session with the host, whose NFC memory backups need too.
func TestNFCDisksGiveTheirSessionsBack(t *testing.T) {
	idle := nfcIdle
	nfcIdle = 5 * time.Millisecond
	t.Cleanup(func() { nfcIdle = idle })
	nf := &fakeNFC{}
	c, data := nfcVM(t, nf)
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	src := map[string][]byte{"Hard disk 1": data[0], "Hard disk 2": data[1], "Hard disk 3": data[2]}
	for _, d := range s.Disks {
		if !bytes.Equal(readAll(t, d), src[d.Info().Name]) {
			t.Fatalf("%s: data differs", d.Info().Name)
		}
		soon(t, "the sessions of a disk that was read are closed", func() bool { return nf.open() == 0 })
	}
	for _, o := range nf.asked {
		if o.AIOBufSize != 1<<20 || o.AIOBufCount != 4 || !o.SkipZeros {
			t.Fatalf("a session was asked for with %+v, want 4 buffers of 1 MiB and the zeros left out", o)
		}
	}
}

// Many disks are looked at when the VM is opened, before the first is read:
// their sessions are not all held until then.
func TestNFCLookHoldsNoSessions(t *testing.T) {
	nf := &fakeNFC{}
	c, _ := nfcVM(t, nf)
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	soon(t, "only the first disk keeps its session", func() bool { return nf.open() == 1 })
}

// bigDisk: a pass over NFC with one disk of n MiB, and its reader.
func bigDisk(t *testing.T, nf *fakeNFC, n int, copies int) (*nfcDisk, []byte) {
	data := make([]byte, n<<20)
	for i := range data {
		data[i] = byte(i>>20) ^ byte(i>>9)*31 ^ byte(i)
	}
	nf.disks = map[string][]byte{"[ds] a/a.vmdk": data}
	useFakeNFC(t, nf)
	c := &Client{retries: 5, backoff: time.Millisecond, cfg: Config{Logf: t.Logf}}
	stop := make(chan struct{})
	p := newNFCPass(c, vmRef("vm-1"), stop, copies)
	t.Cleanup(func() {
		raStart.Delete("nfc:[ds] a/a.vmdk")
		close(stop)
		p.close()
		if n := nf.open(); n != 0 {
			t.Errorf("%d sessions are still open after the pass", n)
		}
	})
	return p.disk("[ds] a/a.vmdk"), data
}

// level sets the number of sessions the disk is read with, as if it had
// been found by measuring.
func (n *nfcDisk) level(k int64) {
	n.tune.get()
	n.tune.mu.Lock()
	n.tune.ahead = k
	n.tune.mu.Unlock()
}

func readNFC(t *testing.T, n *nfcDisk, data []byte) {
	t.Helper()
	got := make([]byte, len(data))
	var wg sync.WaitGroup
	for off := 0; off < len(data); off += 8 << 20 {
		end := off + 8<<20
		if end > len(data) {
			end = len(data)
		}
		wg.Add(1)
		go func(off, end int) {
			defer wg.Done()
			if err := n.read(int64(off), got[off:end]); err != nil {
				t.Error(err)
			}
		}(off, end)
	}
	wg.Wait()
	if !bytes.Equal(got, data) {
		t.Fatal("data differs")
	}
}

// The requests are spread over the sessions that pay, opened while the first
// reads; one that breaks leaves its requests to the others.
func TestNFCReadSpreadOverSessions(t *testing.T) {
	nf := &fakeNFC{delay: time.Millisecond}
	n, data := bigDisk(t, nf, 24, 0)
	readNFC(t, n, data)
	if len(nf.opens) != 1 {
		t.Fatalf("%d sessions before anything was measured, want 1", len(nf.opens))
	}
	n.level(4)
	soon(t, "four sessions", func() bool { readNFC(t, n, data); return nf.open() == 4 })
	readNFC(t, n, data)
	for id := 1; id <= 4; id++ {
		if nf.reads[id] == 0 {
			t.Fatalf("requests by session: %v, want some on each of the four", nf.reads)
		}
	}
	nf.mu.Lock()
	nf.failNext = 2
	nf.mu.Unlock()
	readNFC(t, n, data)
	// Fewer pay: the others are given back.
	n.level(1)
	readNFC(t, n, data)
	soon(t, "one session", func() bool { readNFC(t, n, data); return nf.open() == 1 }) // one that was being opened meanwhile goes with the next read
}

// The host's NFC memory is short, because a backup uses it: it ends the
// sessions beyond it. The copy goes on with those it has, and does not ask
// for more again; not even with one, it takes the host's own buffer size.
func TestNFCStepsBackWhenTheHostIsShort(t *testing.T) {
	nf := &fakeNFC{memory: 10 << 20, delay: time.Millisecond}
	n, data := bigDisk(t, nf, 24, 0)
	n.level(4)
	for i := 0; i < 20; i++ {
		readNFC(t, n, data)
	}
	if got := n.tune.get(); got > 2 || got < 1 {
		t.Fatalf("%d sessions at once on a host that has memory for two", got)
	}
	n.p.mu.Lock()
	most := n.p.most
	n.p.mu.Unlock()
	if most > 2 {
		t.Fatalf("up to %d sessions are tried again in this copy", most)
	}
	opened := len(nf.opens)
	readNFC(t, n, data)
	if len(nf.opens) != opened {
		t.Fatal("a session was asked for again")
	}

	nf = &fakeNFC{memory: 1 << 20}
	n, data = bigDisk(t, nf, 24, 0)
	readNFC(t, n, data)
	if last := nf.asked[len(nf.asked)-1]; last.AIOBufSize != 0 || last.SkipZeros {
		t.Fatalf("the last session asked for %+v, want the host's own size", last)
	}
}

// A host that needs a moment to have the memory of a closed session back: the
// next session is opened when it has it, not one for every request meanwhile.
func TestNFCWaitsForTheMemoryOfAClosedSession(t *testing.T) {
	nf := &fakeNFC{memory: 1 << 20, closing: 100 * time.Millisecond}
	n, data := bigDisk(t, nf, 24, 0)
	readNFC(t, n, data)
	nf.mu.Lock()
	asked := len(nf.asked)
	nf.mu.Unlock()
	if asked != 2 {
		t.Fatalf("%d sessions were opened, want 2: the first, and one of the host's own size after it", asked)
	}
}

// A host that takes no session with buffers of our size, or refuses a read
// that leaves zeros out, is read as before these were asked for.
func TestNFCPlainSessionWhenNothingElseIsTaken(t *testing.T) {
	for name, nf := range map[string]*fakeNFC{
		"no session":        {refuseBig: nfc.ErrRefused},
		"no read":           {refuseRead: nfc.ErrRefused},
		"connection closed": {refuseBig: errors.New("nfc: handshake, AIO open session: EOF")},
	} {
		t.Run(name, func(t *testing.T) {
			n, data := bigDisk(t, nf, 10, 0)
			readNFC(t, n, data)
			readNFC(t, n, data)
			plain := 0
			for _, o := range nf.asked {
				if o.AIOBufSize == 0 && !o.SkipZeros {
					plain++
				}
			}
			if plain != 1 {
				t.Fatalf("sessions asked for: %+v, want one plain one that stays", nf.asked)
			}
		})
	}
	// A plain session that refuses a read: no session would do better.
	nf := &fakeNFC{}
	n, _ := bigDisk(t, nf, 1, 0)
	n.p.plain = true
	if err := n.read(0, make([]byte, 512)); err != nil {
		t.Fatal(err)
	}
	if err := n.read(1<<40, make([]byte, 0)); err != nil {
		t.Fatal(err)
	}
}

// The more copies read from the host, the fewer sessions each may have:
// together 32 MiB of its NFC memory for four copies.
func TestNFCSessionsPerCopy(t *testing.T) {
	for copies, want := range map[int]int64{0: 4, 1: 4, 2: 2, 3: 1, 4: 1, 12: 1} {
		if got := newNFCPass(&Client{}, moRef{}, nil, copies).most; got != want {
			t.Errorf("%d copies from the host: %d sessions each at most, want %d", copies, got, want)
		}
	}
}

// A host before 7.0 has a third of the memory, or half: one session.
func TestNFCOneSessionOnASmallHost(t *testing.T) {
	nf := &fakeNFC{small: true}
	n, data := bigDisk(t, nf, 16, 0)
	n.level(4)
	readNFC(t, n, data)
	readNFC(t, n, data)
	if n.tune.get() != 1 || len(nf.opens) != 1 {
		t.Fatalf("%d sessions at once, %d opened, want one", n.tune.get(), len(nf.opens))
	}
}

// The number of sessions is found by measuring: 1, 2, 4. A step stays when
// the host then delivers at least half as much again.
func TestNFCSessionsAreMeasured(t *testing.T) {
	now := time.Unix(1000, 0)
	window := func(tn *raTune, mb float64, busy int) int64 {
		tn.done(0, 0, now)
		now = now.Add(raWindow)
		tn.done(int64(mb*1e6*raWindow.Seconds()), time.Duration(busy)*raWindow, now)
		return tn.get()
	}
	run := func(name string, most int64, steps ...[3]int) {
		tn := &raTune{key: "nfc-test " + name, sessions: most}
		t.Cleanup(func() { raStart.Delete(tn.key) })
		if tn.get() != 1 {
			t.Fatalf("%s: starts with %d sessions", name, tn.get())
		}
		for i, s := range steps { // MB/s, requests out all the time, sessions after it
			if got := window(tn, float64(s[0]), s[1]); got != int64(s[2]) {
				t.Fatalf("%s, window %d (%d MB/s): %d sessions, want %d", name, i+1, s[0], got, s[2])
			}
		}
	}
	// Storage that takes long per read: each session brings its own rate.
	run("slow storage", 4, [3]int{90, 4, 2}, [3]int{180, 4, 4}, [3]int{350, 4, 4}, [3]int{350, 4, 4})
	// The network is full with one: the second is given back, and not
	// tried again soon.
	run("fast storage", 4, [3]int{800, 4, 2}, [3]int{1050, 4, 1}, [3]int{800, 4, 1}, [3]int{790, 4, 1})
	// The destination is what the copy waits for: nothing is asked for.
	run("slow destination", 4, [3]int{50, 1, 1}, [3]int{50, 1, 1})
	// Four copies from this host already.
	run("one allowed", 1, [3]int{90, 4, 1}, [3]int{90, 4, 1})
	// Something else needs the host now: a step back.
	run("busy later", 4, [3]int{90, 4, 2}, [3]int{180, 4, 4}, [3]int{200, 4, 2}, [3]int{190, 4, 2}, [3]int{60, 4, 1})
}

// The end of a copy does not wait for a host that has gone quiet while a
// session was opened: the snapshot is removed at once.
func TestNFCCloseDoesNotWaitForAnOpening(t *testing.T) {
	nf := &fakeNFC{}
	c, _ := nfcVM(t, nf)
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	quiet := make(chan struct{})
	nf.mu.Lock()
	nf.quiet, nf.failNext = quiet, 1
	nf.mu.Unlock()
	read := make(chan error, 1)
	go func() {
		_, err := s.Disks[0].ReadAt(make([]byte, 4096), 0)
		read <- err
	}()
	<-quiet
	t0 := time.Now()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 5*time.Second {
		t.Fatalf("closing took %s", d)
	}
	if err := <-read; !errors.Is(err, ErrClosed) {
		t.Fatalf("the read ended with %v, want ErrClosed", err)
	}
}
