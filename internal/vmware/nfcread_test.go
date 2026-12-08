package vmware

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"
)

// fakeNFC stands in for the host's NFC service: disks by their descriptor
// path, and a log of what happened, shared with the fake server's snapshot
// removals.
type fakeNFC struct {
	mu      sync.Mutex
	disks   map[string][]byte
	opens   []string
	closes  int
	refuse  error // nfcOpen fails with it
	removed func() int
	// removedAtClose: how many snapshots were removed when each session
	// was closed (0: closed before the snapshot went).
	removedAtClose []int
	failNext       int // reads that fail with the session dead
}

type fakeNFCConn struct {
	f    *fakeNFC
	data []byte
	dead error
}

func (c *fakeNFCConn) Read(h, off uint64, buf []byte) error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if c.dead != nil {
		return c.dead
	}
	if c.f.failNext > 0 {
		c.f.failNext--
		c.dead = errors.New("connection reset")
		return c.dead
	}
	if off%512 != 0 || len(buf)%512 != 0 {
		return errors.New("unaligned NFC read")
	}
	copy(buf, c.data[off:])
	return nil
}
func (c *fakeNFCConn) Err() error                { c.f.mu.Lock(); defer c.f.mu.Unlock(); return c.dead }
func (c *fakeNFCConn) CloseDisk(h uint64) error { return nil }
func (c *fakeNFCConn) Close() error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.closes++
	c.f.removedAtClose = append(c.f.removedAtClose, c.f.removed())
	return nil
}

func useFakeNFC(t *testing.T, f *fakeNFC) {
	old := nfcOpen
	nfcOpen = func(c *Client, vm moRef, path string) (nfcConn, uint64, string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.refuse != nil {
			return nil, 0, "esx01.example:902", f.refuse
		}
		f.opens = append(f.opens, path)
		d, ok := f.disks[path]
		if !ok {
			return nil, 0, "esx01.example:902", errors.New("no such disk " + path)
		}
		return &fakeNFCConn{f: f, data: d}, 7, "esx01.example:902", nil
	}
	t.Cleanup(func() { nfcOpen = old })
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
	if nf.closes != 3 || len(f.removed) != 1 {
		t.Fatalf("closes %d, removed %v", nf.closes, f.removed)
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
	nf.mu.Lock()
	nf.failNext = 1
	n := len(nf.opens)
	nf.mu.Unlock()
	b := make([]byte, 4096)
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
