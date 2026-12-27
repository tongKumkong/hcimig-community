package transfer

import (
	"bytes"
	"crypto/tls"
	"errors"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
)

// pair returns an authenticated sender/receiver connection over real TLS.
func pair(t *testing.T, serverToken, clientToken string) (snd, rcv *proto.Conn, err error) {
	t.Helper()
	cert, fp, e := proto.SelfSigned()
	if e != nil {
		t.Fatal(e)
	}
	ln, e := tls.Listen("tcp", "127.0.0.1:0", proto.ServerTLS(cert))
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	type res struct {
		c   *proto.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, e := ln.Accept()
		if e != nil {
			ch <- res{nil, e}
			return
		}
		pc := proto.NewConn(c)
		_, _, e = proto.ServerHandshake(pc, fp, func(role, job string) (string, bool) { return serverToken, job == "job1" })
		ch <- res{pc, e}
	}()
	c, seen, e := proto.DialTLS(ln.Addr().String(), 5*time.Second)
	if e != nil {
		t.Fatal(e)
	}
	snd = proto.NewConn(c)
	cerr := proto.ClientHandshake(snd, proto.RoleSender, "job1", clientToken, seen)
	r := <-ch
	if cerr != nil {
		return nil, nil, cerr
	}
	return snd, r.c, r.err
}

func mkImage(t *testing.T, dir, name string, size int64, seed int64) string {
	t.Helper()
	p := filepath.Join(dir, name)
	buf := make([]byte, size)
	rng := rand.New(rand.NewSource(seed))
	// A mix of random data, compressible data and holes, like a real disk.
	for off := int64(0); off < size; off += 256 << 10 {
		end := off + 256<<10
		if end > size {
			end = size
		}
		switch rng.Intn(4) {
		case 0: // zeros
		case 1:
			rng.Read(buf[off:end])
		default:
			for i := off; i < end; i++ {
				buf[i] = byte((i / 512) % 251)
			}
		}
	}
	// A fake MBR so the table probe has something to find.
	buf[510], buf[511] = 0x55, 0xaa
	if err := os.WriteFile(p, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func same(t *testing.T, src, dst string, size int64) {
	t.Helper()
	a, _ := os.ReadFile(src)
	b, _ := os.ReadFile(dst)
	if int64(len(b)) < size || !bytes.Equal(a[:size], b[:size]) {
		t.Fatalf("destination %s differs from source %s", dst, src)
	}
}

func runPass(t *testing.T, r *Receiver, srcs []string, o SendOptions) (*SendResult, bool) {
	t.Helper()
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var fin bool
	var rerr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer rcv.Close()
		fin, rerr = r.Serve(rcv)
	}()
	var disks []SourceDisk
	m := &inventory.Machine{Hostname: "test", Platform: "image", OS: "test", Firmware: "bios"}
	for i, p := range srcs {
		d, err := OpenImage(p, i)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		disks = append(disks, d)
	}
	res, err := Send(snd, m, disks, o)
	snd.Close()
	wg.Wait()
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if rerr != nil {
		t.Fatalf("receive: %v", rerr)
	}
	return res, fin
}

func TestFullThenDeltaThenFinal(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	// Disk 0 is not a multiple of the block size: the tail block is short.
	size0, size1 := int64(5<<20+12345*512), int64(2<<20)
	s0 := mkImage(t, dir, "s0.img", size0, 1)
	s1 := mkImage(t, dir, "s1.img", size1, 2)
	// Destination disks are larger than the source and start with garbage,
	// as a reused disk would.
	t0, _ := OpenImageTarget(filepath.Join(dir, "t0.img"), size0+3<<20)
	t1, _ := OpenImageTarget(filepath.Join(dir, "t1.img"), size1+1<<20)
	defer t0.Close()
	defer t1.Close()
	junk := bytes.Repeat([]byte{0xee}, 1<<20)
	t0.WriteAt(junk, 1<<20)

	finalized := 0
	r := &Receiver{Disks: []TargetDisk{t0, t1}, Finalize: func(m *inventory.Machine, tg []TargetInfo, o map[string]string) (string, error) {
		finalized++
		if len(tg) != 2 || o["k"] != "v" {
			return "", errors.New("finalize got wrong arguments")
		}
		return "fixed", nil
	}}

	for _, compress := range []bool{true, false} {
		res, fin := runPass(t, r, []string{s0, s1}, SendOptions{BlockSize: bs, Compress: compress, Workers: 3})
		if fin {
			t.Fatal("non-final pass reported finalized")
		}
		same(t, s0, t0.Name(), size0)
		same(t, s1, t1.Name(), size1)
		if compress {
			// Far less than 64 MiB, and counted all the same: the manager
			// reads from it that a source it does not hear is there.
			if w := r.Status().Written; w <= 0 || w > size0+size1 {
				t.Fatalf("bytes written, as the new VM reports them: %d", w)
			}
			// The destination's own account of its time comes back with
			// each disk: it wrote blocks, so writing took time.
			for _, d := range res.Disks {
				if d.WrittenBytes == 0 || d.WriteMS+d.RecvIdleMS+d.WriteQueueMS <= 0 {
					t.Fatalf("no destination timings in the disk's result: %+v", d)
				}
			}
		}
		if !compress {
			// Second pass over identical data must send nothing.
			for _, d := range res.Disks {
				if d.SentBlocks != 0 || d.ZeroBlocks != 0 || d.Unchanged != d.Blocks {
					t.Fatalf("idle pass sent data: %+v", d)
				}
			}
		} else if res.Disks[0].WireBytes >= res.Disks[0].SentBytes {
			t.Fatalf("compression did not shrink the stream: %+v", res.Disks[0])
		}
	}

	// Change three places on the source, including turning data into zeros
	// and touching the short tail block.
	f, _ := os.OpenFile(s0, os.O_RDWR, 0)
	f.WriteAt([]byte("changed-by-the-running-system"), 3<<20+777)
	f.WriteAt(make([]byte, 200<<10), 1<<20) // now zeros
	f.WriteAt([]byte("tail"), size0-100)
	f.Close()

	res, _ := runPass(t, r, []string{s0, s1}, SendOptions{BlockSize: bs, Compress: true})
	same(t, s0, t0.Name(), size0)
	d0 := res.Disks[0]
	if d0.SentBlocks+d0.ZeroBlocks == 0 || d0.SentBlocks+d0.ZeroBlocks > 8 {
		t.Fatalf("delta pass should send only the changed blocks, sent %d data + %d zero", d0.SentBlocks, d0.ZeroBlocks)
	}
	if res.Disks[1].SentBlocks != 0 {
		t.Fatalf("untouched disk was resent: %+v", res.Disks[1])
	}

	// Something else scribbles on the destination. A normal pass trusts the
	// remembered hashes and misses it; a rehash pass repairs it.
	t0.WriteAt([]byte("corruption"), 2<<20)
	res, _ = runPass(t, r, []string{s0, s1}, SendOptions{BlockSize: bs, Rehash: true})
	same(t, s0, t0.Name(), size0)
	if res.Disks[0].SentBlocks != 1 {
		t.Fatalf("rehash pass should repair exactly one block, sent %d", res.Disks[0].SentBlocks)
	}

	// A brand new receiver process (reboot of the destination) knows nothing
	// and must rebuild its view by reading; nothing needs to be resent.
	r2 := &Receiver{Disks: []TargetDisk{t0, t1}, Finalize: r.Finalize}
	res, fin := runPass(t, r2, []string{s0, s1}, SendOptions{BlockSize: bs, Final: true, FinalizeOptions: map[string]string{"k": "v"}})
	if !fin || !res.FinalizeOK || res.FinalizeLog != "fixed" || finalized != 1 {
		t.Fatalf("final pass: fin=%v res=%+v finalized=%d", fin, res, finalized)
	}
	if res.Disks[0].SentBlocks != 0 || res.Disks[0].ZeroBlocks != 0 {
		t.Fatalf("pass after receiver restart resent data: %+v", res.Disks[0])
	}
}

func TestWrongTokenIsRefused(t *testing.T) {
	if _, _, err := pair(t, "right", "wrong"); err == nil {
		t.Fatal("handshake succeeded with the wrong token")
	}
}

// A sender that talks to an impostor (someone who terminates TLS with a
// different certificate and does not know the token) must notice.
func TestInterceptionIsDetected(t *testing.T) {
	cert, _, _ := proto.SelfSigned()
	_, otherFP, _ := proto.SelfSigned()
	ln, _ := tls.Listen("tcp", "127.0.0.1:0", proto.ServerTLS(cert))
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		// The real receiver signs with ITS certificate fingerprint, which is
		// not the one the client saw.
		proto.ServerHandshake(proto.NewConn(c), otherFP, func(string, string) (string, bool) { return "secret", true })
		c.Close()
	}()
	c, seen, err := proto.DialTLS(ln.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := proto.ClientHandshake(proto.NewConn(c), proto.RoleSender, "job1", "secret", seen); err == nil {
		t.Fatal("handshake succeeded although the certificate was swapped")
	}
}

func TestTooSmallDestinationIsRefused(t *testing.T) {
	dir := t.TempDir()
	s0 := mkImage(t, dir, "s0.img", 2<<20, 3)
	t0, _ := OpenImageTarget(filepath.Join(dir, "t0.img"), 1<<20)
	defer t0.Close()
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	go func() { (&Receiver{Disks: []TargetDisk{t0}}).Serve(rcv); rcv.Close() }()
	d, _ := OpenImage(s0, 0)
	defer d.Close()
	_, err = Send(snd, &inventory.Machine{}, []SourceDisk{d}, SendOptions{BlockSize: 64 << 10})
	if err == nil {
		t.Fatal("sync into a smaller disk was accepted")
	}
	if st, _ := os.Stat(t0.Name()); st.Size() != 1<<20 {
		t.Fatal("destination was modified")
	}
}

// A physical machine whose other disk is on USB lacks a disk for the copy: the
// refusal names the one that was left alone, and how a person can use it.
func TestARefusalNamesTheDisksOnUSB(t *testing.T) {
	dir := t.TempDir()
	var srcs []string
	for i := int64(0); i < 2; i++ {
		srcs = append(srcs, mkImage(t, dir, "s"+string(rune('0'+i)), 1<<20, i+3))
	}
	for _, c := range []struct {
		srcs []string
		want string
	}{
		{srcs, "the source has 2 disks but the destination only has 1. Nothing is written to its disks on USB: sdb (2.0 TiB). To use one of them for the copy, press 7 on the screen of the new machine"},
		{srcs[:1], ""},
	} {
		t0, _ := OpenImageTarget(filepath.Join(dir, "t0.img"), 1<<20)
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan bool)
		go func() {
			(&Receiver{Disks: []TargetDisk{t0}, OnUSB: []DiskRef{{Name: "sdb", Size: 2 << 40}}}).Serve(rcv)
			rcv.Close()
			close(done)
		}()
		var disks []SourceDisk
		for i, p := range c.srcs {
			d, _ := OpenImage(p, i)
			defer d.Close()
			disks = append(disks, d)
		}
		_, err = Send(snd, &inventory.Machine{Platform: "linux"}, disks, SendOptions{BlockSize: 64 << 10})
		snd.Close()
		<-done
		t0.Close()
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.HasSuffix(err.Error(), c.want)) {
			t.Errorf("%d disks: %v, want %q", len(c.srcs), err, c.want)
		}
	}
}

// A partition table counts in sectors: on a disk with sectors of another
// size it is not found, whatever was copied. One made for 4096 bytes is
// written anew at the cutover, unless the disk is Windows'.
func TestADiskWithOtherSectorsIsRefused(t *testing.T) {
	dir := t.TempDir()
	s0 := mkImage(t, dir, "s0.img", 1<<20, 3)
	win, lin := &inventory.Machine{Platform: "hyperv", OS: "Windows Server 2022 Standard"}, &inventory.Machine{Platform: "linux", OS: "Debian GNU/Linux 12"}
	send := func(m *inventory.Machine, table string, src, dst int) error {
		t.Helper()
		os.Remove(filepath.Join(dir, "t0.img"))
		t0, _ := OpenImageTarget(filepath.Join(dir, "t0.img"), 1<<20)
		defer t0.Close()
		t0.DiskInfo.SectorSize = dst
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan bool)
		go func() { (&Receiver{Disks: []TargetDisk{t0}}).Serve(rcv); rcv.Close(); close(done) }()
		d, _ := OpenImage(s0, 0)
		defer d.Close()
		d.DiskInfo.Name, d.DiskInfo.Table, d.DiskInfo.SectorSize = "PhysicalDrive1", table, src
		c := *m
		_, err = Send(snd, &c, []SourceDisk{d}, SendOptions{BlockSize: 64 << 10})
		snd.Close()
		<-done
		if b, _ := os.ReadFile(t0.Name()); err != nil && !bytes.Equal(b, make([]byte, 1<<20)) {
			t.Fatal("the destination was written before the refusal")
		}
		return err
	}
	for _, table := range []string{"gpt", "mbr"} {
		if err := send(win, table, 4096, 512); err == nil || !strings.Contains(err.Error(), OtherSectors) || !strings.Contains(err.Error(), "PhysicalDrive1") ||
			!strings.Contains(err.Error(), "On the source, move its files to a new disk with 512-byte sectors") {
			t.Fatalf("%s, 4096 onto 512: %v", table, err)
		}
	}
	for _, m := range []*inventory.Machine{win, lin} {
		if err := send(m, "gpt", 512, 4096); err == nil || !strings.Contains(err.Error(), "Give the new machine a disk with 512-byte sectors") || strings.Contains(err.Error(), "On the source") {
			t.Fatalf("%s, 512 onto 4096: %v", m.OS, err)
		}
	}
	for _, c := range []struct {
		m        *inventory.Machine
		table    string
		src, dst int
	}{{win, "gpt", 4096, 4096}, {win, "gpt", 512, 512}, {win, "gpt", 4096, 0}, {win, "gpt", 0, 512}, {win, "none", 4096, 512}, {lin, "gpt", 4096, 512}, {lin, "mbr", 4096, 512}} {
		if err := send(c.m, c.table, c.src, c.dst); err != nil {
			t.Fatalf("%+v: %v", c, err)
		}
	}
	// A VM that is off, or whose guest does not say which system it is: what
	// the disk holds decides, still before anything is written.
	unnamed := &inventory.Machine{Platform: "hyperv", OS: inventory.UnnamedGuest(2)}
	holds := func(fs string) {
		b := make([]byte, 1<<20)
		copy(b[4096:], "EFI PART")
		b[4096+72], b[4096+80], b[4096+84] = 2, 128, 128 // the entries: in sector 2, 128 of 128 bytes
		b[2*4096], b[2*4096+32] = 1, 128                 // one partition, from sector 128
		copy(b[128*4096+3:], fs)
		if err := os.WriteFile(s0, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, fs := range []string{"NTFS    ", "-FVE-FS-", "ReFS\x00\x00\x00\x00"} {
		holds(fs)
		if err := send(unnamed, "gpt", 4096, 512); err == nil || !strings.Contains(err.Error(), OtherSectors) || !strings.Contains(err.Error(), "On the source, move its files to a new disk with 512-byte sectors") {
			t.Fatalf("%q on a system without a name: %v", fs, err)
		}
		if err := send(unnamed, "gpt", 4096, 4096); err != nil {
			t.Fatalf("%q onto a disk with the same sectors: %v", fs, err)
		}
	}
	holds("")
	if err := send(unnamed, "gpt", 4096, 512); err != nil {
		t.Fatalf("a disk without Windows' partitions: %v", err)
	}
}

func TestDisksMatchedBySizeWhenOutOfOrder(t *testing.T) {
	dir := t.TempDir()
	big := mkImage(t, dir, "big.img", 3<<20, 4)
	small := mkImage(t, dir, "small.img", 1<<20, 5)
	tSmall, _ := OpenImageTarget(filepath.Join(dir, "tsmall.img"), 1<<20)
	tBig, _ := OpenImageTarget(filepath.Join(dir, "tbig.img"), 3<<20)
	defer tSmall.Close()
	defer tBig.Close()
	r := &Receiver{Disks: []TargetDisk{tSmall, tBig}}
	runPass(t, r, []string{big, small}, SendOptions{BlockSize: 64 << 10})
	same(t, big, tBig.Name(), 3<<20)
	same(t, small, tSmall.Name(), 1<<20)
}

// allocDisk reports only part of the disk as allocated; the rest must arrive
// as zeros without being read.
type allocDisk struct {
	*FileDisk
	ext   []Extent
	reads int64
	mu    sync.Mutex
}

func (a *allocDisk) Allocated() ([]Extent, bool) { return a.ext, true }
func (a *allocDisk) ReadAt(p []byte, off int64) (int, error) {
	a.mu.Lock()
	a.reads++
	a.mu.Unlock()
	return a.FileDisk.ReadAt(p, off)
}

func TestAllocationHintSkipsReads(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	src := filepath.Join(dir, "s.img")
	data := make([]byte, 4<<20)
	copy(data[1<<20:], bytes.Repeat([]byte("data"), 64<<10))
	os.WriteFile(src, data, 0o600)
	fd, _ := OpenImage(src, 0)
	defer fd.Close()
	ad := &allocDisk{FileDisk: fd, ext: []Extent{{Offset: 1 << 20, Length: 256 << 10}}}
	t0, _ := OpenImageTarget(filepath.Join(dir, "t.img"), 4<<20)
	defer t0.Close()
	t0.WriteAt([]byte("stale"), 3<<20) // must be zeroed although never read on the source

	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	go func() { (&Receiver{Disks: []TargetDisk{t0}}).Serve(rcv); rcv.Close() }()
	res, err := Send(snd, &inventory.Machine{}, []SourceDisk{ad}, SendOptions{BlockSize: bs, Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	same(t, src, t0.Name(), 4<<20)
	// 4 blocks of the allocated extent, and the sample of the 60 blocks
	// reported unused that is read to check the report (the first 16).
	if ad.reads != 4+allocCheckFirst {
		t.Fatalf("expected %d block reads (the allocated extent and the sample), got %d", 4+allocCheckFirst, ad.reads)
	}
	if res.Disks[0].ZeroBlocks != 1 {
		t.Fatalf("expected the stale block to be zeroed, got %+v", res.Disks[0])
	}
	var _ net.Conn
}

// A list of unused areas that is wrong (an area reported unused holds data)
// is caught by the sample and ends the pass: nothing is finalized on a list
// that cannot be trusted.
func TestAllocationHintWrongIsCaught(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	src := filepath.Join(dir, "s.img")
	data := make([]byte, 4<<20)
	copy(data[1<<20:], bytes.Repeat([]byte("data"), 64<<10))
	copy(data[2<<20:], []byte("this was written, whatever the platform says")) // in an area reported unused
	os.WriteFile(src, data, 0o600)
	fd, _ := OpenImage(src, 0)
	defer fd.Close()
	// Only the first megabyte is reported unused before the lie, so the lie
	// (block 32) is among the first 16 unused blocks... it is not: blocks
	// 0-15 are checked first. Report everything but the data extent unused
	// and put the lie early enough to be sampled.
	copy(data[5*bs:], []byte("early lie"))
	os.WriteFile(src, data, 0o600)
	ad := &allocDisk{FileDisk: fd, ext: []Extent{{Offset: 1 << 20, Length: 256 << 10}}}
	t0, _ := OpenImageTarget(filepath.Join(dir, "t.img"), 4<<20)
	defer t0.Close()
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	go func() { (&Receiver{Disks: []TargetDisk{t0}}).Serve(rcv); rcv.Close() }()
	_, err = Send(snd, &inventory.Machine{}, []SourceDisk{ad}, SendOptions{BlockSize: bs, Workers: 1})
	if err == nil || !strings.Contains(err.Error(), "list of unused disk areas is wrong") {
		t.Fatalf("a wrong list must end the pass, got: %v", err)
	}
	if !strings.Contains(err.Error(), "run the copy again") {
		t.Fatalf("the error must say what to do: %v", err)
	}
}

// What happens after the catch. The copy must not need a person: the same
// pass goes on with the list switched off (AuditAlloc) and reads every
// block. The hard case is a destination that already held the right data
// (an earlier full copy): before the catch, the pass zeroed an area on the
// platform's word that the sample did not read. The resume memory must not
// count such a block as delivered, or it would stay zero for good.
func TestWrongAllocationHintIsRepairedByTheSamePass(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 8 << 20
	src := filepath.Join(dir, "s.img")
	data := make([]byte, size)
	copy(data[1<<20:], bytes.Repeat([]byte("data"), 64<<10)) // blocks 16-19: the one extent the platform reports
	// Blocks 24-31: a second reported extent, of data that does not compress
	// and that the destination does not hold yet, so that what the pass
	// sent before the catch really leaves the sender's buffer.
	x := uint32(1)
	for i := 24 * bs; i < 32*bs; i++ {
		x = x*1664525 + 1013904223
		data[i] = byte(x >> 24)
	}
	// Unused blocks are counted 1.. in disk order: blocks 0-15 are the first
	// 16 (all read as the sample), block 20 is the 17th (not read), block 75
	// the 64th (read).
	copy(data[20*bs:], []byte("written, never sampled"))
	copy(data[75*bs:], []byte("written, and the sample reads it"))
	os.WriteFile(src, data, 0o600)
	fd, _ := OpenImage(src, 0)
	defer fd.Close()
	ad := &allocDisk{FileDisk: fd, ext: []Extent{{Offset: 1 << 20, Length: 256 << 10}, {Offset: 24 * bs, Length: 8 * bs}}}
	t0, _ := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	defer t0.Close()
	if _, err := t0.WriteAt(data[:24*bs], 0); err != nil { // an earlier copy delivered this part
		t.Fatal(err)
	}
	if _, err := t0.WriteAt(data[32*bs:], 32*bs); err != nil {
		t.Fatal(err)
	}
	r := &Receiver{Disks: []TargetDisk{t0}}
	seen := NewSeen()
	attempt := func(audit bool) (*SendResult, error) {
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
		res, err := Send(snd, &inventory.Machine{}, []SourceDisk{ad}, SendOptions{BlockSize: bs, Workers: 1, Seen: seen, AuditAlloc: audit})
		snd.Close()
		<-done
		return res, err
	}
	if _, err := attempt(false); !IsAllocWrong(err) {
		t.Fatalf("the sample must catch the list, got: %v", err)
	}
	got := make([]byte, 32)
	t0.ReadAt(got, 20*bs)
	if !IsZero(got) {
		t.Fatal("the test does not exercise the hard case: block 20 was not zeroed before the catch")
	}
	res, err := attempt(true)
	if err != nil {
		t.Fatal(err)
	}
	same(t, src, t0.Name(), size)
	if n := res.Disks[0].AllocWrong; n != 2 {
		t.Fatalf("expected both areas the list got wrong to be counted, got %d (%+v)", n, res.Disks[0])
	}
	if res.Disks[0].Unallocated != 0 {
		t.Fatalf("with the list switched off nothing may be skipped on its word: %+v", res.Disks[0])
	}
}
