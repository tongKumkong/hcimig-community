package vhdx

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
	"unsafe"

	"hcimig/internal/transfer"
)

// strictHandles read as the system does past its cache: what is not aligned is
// refused, and the end of a file comes as a short count.
type strictHandles struct {
	t          *testing.T
	f          *os.File
	refuse     func() bool
	mu         sync.Mutex
	reads      int
	now, most  int
	wait       chan struct{} // closed: go on
	probed     []int64
	closed     bool
	wantAtOnce int
}

func (s *strictHandles) read(p []byte, off int64) (int, error) {
	if off%directAlign != 0 || len(p)%directAlign != 0 || uintptr(unsafe.Pointer(&p[0]))%directAlign != 0 {
		s.t.Errorf("read of %d at %d into %p is not aligned", len(p), off, &p[0])
	}
	s.mu.Lock()
	s.reads++
	if s.now++; s.now > s.most {
		s.most = s.now
	}
	if s.wait != nil && s.now == s.wantAtOnce {
		close(s.wait)
		s.wantAtOnce = 0
	}
	w := s.wait
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.now--; s.mu.Unlock() }()
	if w != nil {
		select {
		case <-w:
		case <-time.After(time.Second):
		}
	}
	if s.refuse != nil && s.refuse() {
		return 0, errors.New("the parameter is incorrect")
	}
	n, err := s.f.ReadAt(p, off)
	if err == io.EOF {
		err = nil
	}
	return n, err
}

func (s *strictHandles) probe(p []byte, off int64) (time.Duration, error) {
	s.probed = append(s.probed, off)
	_, err := s.f.ReadAt(p, off)
	return time.Millisecond, err
}

func (s *strictHandles) close() { s.closed = true }

func openStrict(t *testing.T, path string) (*directFile, *strictHandles) {
	t.Helper()
	a, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	s := &strictHandles{t: t, f: b}
	return &directFile{File: osFile{a}, h: s}, s
}

// Whatever is asked, in whatever buffer, comes byte for byte as through the
// ordinary handle; the system sees only what its rules allow.
func TestDirectReadsAreTheSameBytes(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	want := make([]byte, 3<<20+1234)
	r.Read(want)
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	d, s := openStrict(t, path)
	defer d.Close()
	big := transfer.AlignedBuf(2 << 20)
	for i := 0; i < 400; i++ {
		n, off, at := 1+r.Intn(700<<10), int64(r.Intn(len(want)+9000)), r.Intn(5000)
		if i%3 == 0 { // as the sender asks
			n, off, at = (1+r.Intn(8))*(128<<10), off&^4095, 0
		}
		got, plain := big[at:at+n], make([]byte, n)
		gn, gerr := d.ReadAt(got, off)
		pn, perr := bytes.NewReader(want).ReadAt(plain, off)
		if gn != pn || (gerr == nil) != (perr == nil) || (gerr != nil && gerr != io.EOF) || !bytes.Equal(got[:gn], plain[:pn]) {
			t.Fatalf("read of %d at %d: %d %v, want %d %v", n, off, gn, gerr, pn, perr)
		}
	}
	if s.reads == 0 || d.refused != 0 {
		t.Fatalf("%d reads past the cache, %d refused", s.reads, d.refused)
	}
	before := s.reads
	if _, err := d.ReadAt(big[:4096], 0); err != nil || s.reads != before {
		t.Fatalf("a small read did not go through the cache (%v)", err)
	}
}

// Four workers read at the same time. With one handle they stood in line.
func TestDirectReadsRunAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, make([]byte, 4<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	d, s := openStrict(t, path)
	defer d.Close()
	s.wait, s.wantAtOnce = make(chan struct{}), 4
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			d.ReadAt(transfer.AlignedBuf(1<<20), int64(i)<<20)
		}(i)
	}
	wg.Wait()
	if s.most != 4 {
		t.Fatalf("%d reads at once", s.most)
	}
}

// A system that refuses such reads costs the copy nothing: the ordinary handle
// has the last word, and after a few tries nobody asks any more. A place that
// neither way can read is an error, and no reason to give up the way.
func TestDirectReadsRefused(t *testing.T) {
	want := bytes.Repeat([]byte("hcimig--"), 1<<17)
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	d, s := openStrict(t, path)
	s.refuse = func() bool { return true }
	for i := 0; i < 10; i++ {
		p := make([]byte, 256<<10)
		if n, err := d.ReadAt(p, int64(i)*1000); n != len(p) || err != nil || !bytes.Equal(p, want[i*1000:i*1000+len(p)]) {
			t.Fatalf("%d: %d %v", i, n, err)
		}
	}
	if s.reads != directRefusal {
		t.Fatalf("asked %d times", s.reads)
	}
	d.Close()
	if !s.closed {
		t.Fatal("the handles stay open")
	}
	d2, s2 := openStrict(t, path)
	s2.refuse = func() bool { return true }
	d2.File.Close()
	if n, err := d2.ReadAt(make([]byte, 256<<10), 0); n != 0 || err == nil || d2.refused != 0 {
		t.Fatalf("%d %v, refused %d", n, err, d2.refused)
	}
}

// Whole chains read the same with it, and the small read that tells how long
// the VMs wait goes to the file that holds the data, wherever it is asked.
func TestChainsReadPastTheCache(t *testing.T) {
	dir, want, _, _, grand := diffChain(t)
	var hs []*strictHandles
	d, err := OpenWith(grand, Options{OpenFile: func(p string) (File, error) {
		if _, err := os.Stat(p); err != nil {
			return nil, err
		}
		f, s := openStrict(t, p)
		hs = append(hs, s)
		return f, nil
	}})
	if err != nil {
		t.Fatal(dir, err)
	}
	defer d.Close()
	compareAll(t, d, want)
	if len(hs) != 3 {
		t.Fatalf("%d files", len(hs))
	}
	st, _ := hs[2].f.Stat()
	for _, off := range []int64{0, 4096, st.Size() - 4096, st.Size(), 1 << 40, 1<<40 + 4096} {
		if _, err := d.ProbeRead(off); err != nil {
			t.Fatalf("%d: %v", off, err)
		}
	}
	for _, at := range hs[2].probed {
		if at%4096 != 0 || at < 0 || at+4096 > st.Size() {
			t.Fatalf("probed at %d of %d", at, st.Size())
		}
	}
	if len(hs[2].probed) != 6 || len(hs[0].probed) != 0 {
		t.Fatalf("probed %v %v", hs[0].probed, hs[2].probed)
	}
	plain, err := OpenWith(grand, Options{OpenFile: func(p string) (File, error) {
		f, err := os.Open(p)
		return osFile{f}, err
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if _, err := plain.ProbeRead(0); err != errNoProbe {
		t.Fatal(err)
	}
}
