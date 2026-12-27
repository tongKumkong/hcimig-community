//go:build linux

package source

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/transfer"
)

// A running machine with three disks (ext4, XFS, Btrfs) and programs at work on
// all of them is copied with hcimig's own code: a first copy, then a final copy
// at 2 MB/s, or as fast as the programs write, without a pause. What arrives is
// then started as a new machine would start it: every file system has to be whole,
// every file readable, and what the programs wrote has to end at one moment, over
// all three disks.
// Needs root, tracefs and loop devices: scripts/test-live-linux.sh runs it.
// HCIMIG_LIVE_AS=before makes the final copy as it was made before
// 2026-12-24 (nothing read again), which has to be found damaged;
// HCIMIG_LIVE_AS=paused has the writes paused for the last moment (only on the
// test's own file systems); HCIMIG_LIVE_AS=services has the programs stopped
// when little is left to read, and what arrives has to hold all that they left,
// file by file; HCIMIG_LIVE_AS=trimmed has the file systems mounted with
// "discard" and trims them before the final copy and all the while it runs, which
// must neither damage it nor have it read their free space; HCIMIG_LIVE_AS=whole
// makes a final copy that compares whole disks. What is free is left out by that
// one and by every first copy.
func TestRealKernelFinalCopyOfLiveFileSystems(t *testing.T) {
	if os.Getenv("HCIMIG_LIVE") == "" {
		t.Skip("scripts/test-live-linux.sh runs it")
	}
	as := os.Getenv("HCIMIG_LIVE_AS")
	machines, _ := strconv.Atoi(os.Getenv("HCIMIG_LIVE"))
	defer StopTracking()
	damaged := 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	for k := 0; k < machines; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			faults, note := liveMachine(t, k, as)
			mu.Lock()
			defer mu.Unlock()
			t.Logf("machine %d: %s: %s", k, note, map[bool]string{true: "whole", false: strings.Join(faults, "; ")}[len(faults) == 0])
			if len(faults) > 0 {
				damaged++
			}
		}(k)
	}
	wg.Wait()
	t.Logf("%d of %d copies of a machine at work are damaged", damaged, machines)
	if as != "before" && damaged > 0 {
		t.Fail()
	}
	if as == "before" && damaged == 0 {
		t.Error("the check finds no damage where there has to be some")
	}
}

var liveKinds = []struct {
	fs    string
	make  []string
	check []string
}{
	// None of them clears the disk first (nodiscard, -K): liveOld has to stay.
	{"ext4", []string{"mkfs.ext4", "-q", "-F", "-E", "nodiscard"}, []string{"e2fsck", "-fn"}},
	// Without what kernels before 6.14 do not mount.
	{"xfs", []string{"mkfs.xfs", "-q", "-f", "-K", "-m", "metadir=0", "-i", "exchange=0,nrext64=0", "-n", "parent=0"}, []string{"xfs_repair", "-n"}},
	{"btrfs", []string{"mkfs.btrfs", "-q", "-f", "-K", "-O", "^block-group-tree"}, []string{"btrfs", "check", "--readonly"}},
}

func run(name string, a ...string) (string, error) {
	out, err := exec.Command(name, a...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

const liveSize = 512 << 20

// liveTrace names a tracing instance that only this run of the tests uses. All
// containers share those of the kernel, and of two runs at one time the second one
// found the first one's in use: its copies had no record, compared whole disks at 2
// MB/s and looked as if they hung. What stopped runs have left is removed; the
// kernel refuses that for one that is in use.
func liveTrace(name string) string {
	old, _ := filepath.Glob("/sys/kernel/tracing/instances/hcimig-live*")
	for _, dir := range old {
		if st, err := os.Stat(dir); err == nil && time.Since(st.ModTime()) > time.Minute { // else it may be about to be used
			syscall.Rmdir(dir)
		}
	}
	return fmt.Sprintf("hcimig-live%s-%d", name, liveRun)
}

var liveRun = time.Now().UnixNano()

// liveDisk attaches an image as a loop device; part is its one partition.
func liveDisk(img string) (loop, part string, err error) {
	loop, err = run("losetup", "-P", "-f", "--show", img)
	if err != nil {
		return "", "", fmt.Errorf("losetup: %s", loop)
	}
	name := filepath.Base(loop)
	for i := 0; i < 100; i++ {
		var major, minor uint64
		b, _ := os.ReadFile("/sys/block/" + name + "/" + name + "p1/dev")
		if n, _ := fmt.Sscanf(string(b), "%d:%d", &major, &minor); n == 2 {
			part = loop + "p1"
			os.Remove(part)
			return loop, part, syscall.Mknod(part, syscall.S_IFBLK|0o600, int(major<<8|minor&0xff|(minor&^0xff)<<12))
		}
		time.Sleep(20 * time.Millisecond)
	}
	return loop, "", fmt.Errorf("no partition on %s", loop)
}

func liveMachine(t *testing.T, k int, as string) (faults []string, note string) {
	fail := func(f string, a ...interface{}) { faults = append(faults, fmt.Sprintf(f, a...)) }
	dir := t.TempDir()
	s := &Session{Machine: &inventory.Machine{Hostname: "live", Platform: "linux", Firmware: "bios"}}
	var mounts, parts, images []string
	defer func() {
		for _, mnt := range mounts {
			run("umount", mnt) // still there when the machine could not be set up
		}
	}()
	var targets []transfer.TargetDisk
	for i, kind := range liveKinds {
		img := filepath.Join(dir, fmt.Sprintf("src%d", i))
		mbr := make([]byte, 512)
		mbr[446+4] = 0x83
		binary.LittleEndian.PutUint32(mbr[446+8:], 2048)
		binary.LittleEndian.PutUint32(mbr[446+12:], liveSize/512-2048)
		mbr[510], mbr[511] = 0x55, 0xAA
		if err := liveOld(img, mbr); err != nil {
			return []string{"filling the disk of the " + kind.fs + ": " + err.Error()}, ""
		}
		loop, part, err := liveDisk(img)
		if err != nil {
			return []string{err.Error()}, ""
		}
		defer run("losetup", "-d", loop)
		if out, err := run(kind.make[0], append(kind.make[1:], part)...); err != nil {
			return []string{kind.make[0] + ": " + out}, ""
		}
		mnt := filepath.Join(dir, fmt.Sprintf("mnt%d", i))
		os.Mkdir(mnt, 0o700)
		opts := "rw"
		if as == "trimmed" {
			opts = "discard"
		}
		if out, err := run("mount", "-t", kind.fs, "-o", opts, part, mnt); err != nil {
			return []string{"mount " + kind.fs + ": " + out}, ""
		}
		mounts, parts = append(mounts, mnt), append(parts, part)
		s.Machine.Disks = append(s.Machine.Disks, inventory.Disk{Name: filepath.Base(loop), Path: loop, Size: liveSize, SectorSize: 512, Boot: i == 0, Bootable: i == 0})
		dst := filepath.Join(dir, fmt.Sprintf("dst%d", i))
		tg, err := transfer.OpenImageTarget(dst, liveSize)
		if err != nil {
			return []string{err.Error()}, ""
		}
		targets, images = append(targets, tg), append(images, dst)
	}
	stop := make(chan struct{})
	var once sync.Once
	var work sync.WaitGroup
	end := func() { once.Do(func() { close(stop) }); work.Wait() }
	for i, mnt := range mounts {
		work.Add(1)
		go func(i int, mnt string) { defer work.Done(); liveFiles(mnt, int64(k*10+i), stop) }(i, mnt)
	}
	work.Add(1)
	go func() { defer work.Done(); livePayments(mounts, stop) }()
	time.Sleep(3 * time.Second)

	trim := func() {
		for i, mnt := range mounts {
			if err := liveTrim(mnt); err != nil {
				t.Errorf("fstrim of the %s: %v", liveKinds[i].fs, err)
			}
		}
	}
	r := &transfer.Receiver{Disks: targets}
	var memo *transfer.PassMemo
	limit := int64(2e6)
	pass := func(final bool) error {
		z := &Session{Machine: s.Machine}
		o := Options{TrackWrites: true, TrackName: liveTrace(as), Final: final && as != "before", Logf: func(string, ...interface{}) {}}
		if final && as == "services" {
			o.Stop = func() error { return fmt.Errorf("the programs are stopped before the copy reads") }
		}
		if err := openLocal(z, &o); err != nil {
			return err
		}
		defer z.Close()
		if z.LateStop {
			z.Settle = &liveStop{Settler: z.Settle, end: end}
		}
		if st, ok := z.Settle.(*settler); ok && as == "paused" {
			st.late, st.freeze = true, func() (func(), func() error, error) {
				thaw := func() {
					for i := len(mounts) - 1; i >= 0; i-- {
						ioctlFS(mounts[i], fiThaw)
					}
				}
				for _, mnt := range mounts {
					if err := ioctlFS(mnt, fiFreeze); err != nil {
						thaw()
						return nil, nil, err
					}
				}
				return thaw, nil, nil
			}
		}
		snd, rcv, err := livePair()
		if err != nil {
			return err
		}
		served := make(chan struct{})
		go func() { defer close(served); defer rcv.Close(); r.Serve(rcv) }()
		so := transfer.SendOptions{Last: memo, Final: final, Compress: true}
		if as == "whole" {
			so.Last = nil
		}
		if final {
			so.LimitBytesPerSec, so.Settle, so.RefuseMixed = limit, z.Settle, true
		}
		t0 := time.Now()
		res, err := transfer.Send(snd, z.Machine, z.Disks, so)
		snd.Close()
		<-served
		if res != nil {
			for i, d := range res.Disks {
				if d.RecordMissed > 0 {
					fail("%s: the record was called wrong, over %d block(s): whole disks were compared (final copy: %v)", liveKinds[i].fs, d.RecordMissed, final)
				}
			}
		}
		if err != nil {
			return err
		}
		for i, d := range res.Disks {
			if (!final || as == "whole") && d.FSFree < 10 {
				fail("%s: %d blocks of free space were left out (final copy: %v)", liveKinds[i].fs, d.FSFree, final)
			}
		}
		if final && as == "trimmed" {
			for i, sd := range z.Disks {
				var gone int64
				for _, e := range sd.(*localDisk).LiveAreas() {
					gone += e.Length
				}
				if named := res.Disks[i].Named; named > liveSize/4 || gone < liveSize/4 {
					fail("%s: %s given up, and %s to read", liveKinds[i].fs, transfer.Human(gone), transfer.Human(named))
				}
			}
		}
		if memo = res.Memo; final {
			if note = fmt.Sprintf("final copy in %s at %s/s", time.Since(t0).Round(100*time.Millisecond), transfer.Human(limit)); res.Moment != nil {
				note += fmt.Sprintf(", %d round(s), %s read again, exact %v, apart %d ms, paused %d ms", res.Moment.Rounds, transfer.Human(res.Moment.Again), res.Moment.Exact, res.Moment.SpanMS, res.Moment.PausedMS)
			}
			if st, ok := z.Settle.(*liveStop); ok {
				note += fmt.Sprintf(", programs stopped after %s", st.at.Sub(t0).Round(100*time.Millisecond))
			}
		}
		return nil
	}
	err := pass(false)
	if err == nil {
		// A copy that is slower than the programs write comes to no end, and is
		// refused: rightly, but that is not what is tested here.
		had := liveWritten(s.Machine.Disks)
		time.Sleep(5 * time.Second)
		if rate := (liveWritten(s.Machine.Disks) - had) / 5; rate > limit {
			limit = rate
		}
		for i, mnt := range mounts {
			if err := liveScattered(mnt); err != nil {
				fail("writing here and there on the %s: %v", liveKinds[i].fs, err)
			} else if n := liveShows(filepath.Join(dir, fmt.Sprintf("src%d", i)), images[i]); n < 10 {
				fail("the %s has %d block(s) that would show a record taken for more than it says: this tests nothing", liveKinds[i].fs, n)
			}
		}
		if as == "trimmed" {
			trim()
			work.Add(1)
			go func() {
				defer work.Done()
				for {
					select {
					case <-stop:
						return
					case <-time.After(200 * time.Millisecond):
						trim()
					}
				}
			}()
		}
		err = pass(true)
	}
	end()
	if why := livePaymentsWhole(mounts); why != "" { // a file system that ran full, say: the copy is not to blame
		t.Errorf("machine %d: the source's own programs did not get on: %s", k, why)
	}
	left := make([]map[string]string, len(mounts))
	for i, mnt := range mounts {
		left[i], _ = liveTree(mnt)
		held, err := liveUnmount(mnt)
		if held != "" {
			t.Logf("machine %d: the source's %s: %s", k, liveKinds[i].fs, held)
		}
		if err != nil {
			t.Errorf("machine %d: the source's %s: %v", k, liveKinds[i].fs, err)
		}
		if liveKinds[i].fs == "btrfs" { // or the kernel takes the source's newer state for the copy's
			run("btrfs", "device", "scan", "--forget", parts[i])
		}
		os.Remove(parts[i])
		targets[i].(io.Closer).Close()
	}
	if err != nil {
		return append(faults, err.Error()), note
	}

	// The new machine.
	var up []string
	for i, img := range images {
		kind := liveKinds[i]
		loop, part, err := liveDisk(img)
		if err != nil {
			return append(faults, err.Error()), note
		}
		defer run("losetup", "-d", loop)
		defer os.Remove(part)
		if kind.fs == "ext4" { // what its start does first
			run("e2fsck", "-p", part)
		}
		mnt := filepath.Join(dir, fmt.Sprintf("new%d", i))
		os.Mkdir(mnt, 0o700)
		if out, err := run("mount", "-t", kind.fs, part, mnt); err != nil {
			fail("%s does not mount: %s", kind.fs, out)
			continue
		}
		up = append(up, mnt)
		has, bad := liveTree(mnt)
		if bad > 0 {
			fail("%s: %d file(s) cannot be read", kind.fs, bad)
		}
		if as == "services" && !reflect.DeepEqual(has, left[i]) {
			fail("%s: its %d file(s) are not the %d that the programs left", kind.fs, len(has), len(left[i]))
		}
	}
	if len(up) == len(images) {
		if why := livePaymentsWhole(up); why != "" {
			fail("%s", why)
		}
	}
	for i := range images {
		mnt := filepath.Join(dir, fmt.Sprintf("new%d", i))
		dev, _ := run("findmnt", "-n", "-o", "SOURCE", mnt)
		run("umount", mnt)
		if dev == "" {
			continue
		}
		if out, err := run(liveKinds[i].check[0], append(liveKinds[i].check[1:], dev)...); err != nil {
			l := strings.Split(out, "\n")
			fail("%s: the check finds faults (%v): %s", liveKinds[i].fs, err, strings.TrimSpace(l[len(l)-1]))
		}
	}
	return faults, note
}

// liveUnmount takes a file system of the source off and waits until the kernel has let
// go of it: of two XFS with one UUID the second one is refused, and a copy was once
// called damaged for that. Another machine beside this one can have it open for a
// moment: when services have stopped, hcimig writes out every file system it sees
// (flushDisks). held: what stood in the way at first.
func liveUnmount(mnt string) (held string, err error) {
	dev, _ := run("findmnt", "-n", "-o", "SOURCE", mnt)
	began := time.Now()
	for {
		out, err := run("umount", mnt)
		if err == nil {
			break
		}
		if held == "" {
			held = out
			open, _ := filepath.Glob("/proc/[0-9]*/fd/*")
			for _, fd := range open {
				if l, _ := os.Readlink(fd); l == mnt || strings.HasPrefix(l, mnt+"/") {
					held += fmt.Sprintf("; open: %s, by %s (this is %d)", l, fd, os.Getpid())
				}
			}
		}
		if time.Since(began) > 2*time.Minute {
			return held, fmt.Errorf("it cannot be unmounted, so its copy is not tested: %s", out)
		}
		time.Sleep(100 * time.Millisecond)
	}
	for off := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat("/sys/fs/xfs/" + filepath.Base(dev)); err != nil {
			break // gone, or no XFS
		}
		if held == "" {
			held = "unmounted here, and mounted somewhere else still"
		}
		if time.Since(off) > 2*time.Minute {
			return held, fmt.Errorf("the kernel does not let go of it, so its copy is not tested")
		}
	}
	if held != "" {
		held = fmt.Sprintf("off after %s: %s", time.Since(began).Round(10*time.Millisecond), held)
	}
	return held, nil
}

// liveWritten is what has been written to the disks, by the kernel's count.
func liveWritten(disks []inventory.Disk) (n int64) {
	for _, d := range disks {
		b, _ := os.ReadFile("/sys/block/" + d.Name + "/stat")
		if f := strings.Fields(string(b)); len(f) > 6 {
			sectors, _ := strconv.ParseInt(f[6], 10, 64)
			n += sectors * 512
		}
	}
	return n
}

// liveOld makes a disk that has been in use: whatever a file system does not write there
// holds old data. A copy that leaves free space out brings zeros for it, and that is no
// write the record missed. It is text: the final copies here send little per second, and
// blocks go over with what is left in them.
func liveOld(img string, mbr []byte) error {
	f, err := os.Create(img)
	if err != nil {
		return err
	}
	defer f.Close()
	b := bytes.Repeat([]byte("deleted "), 1<<17)
	for i := 0; i < liveSize>>20; i++ {
		if _, err := f.Write(b); err != nil {
			return err
		}
	}
	_, err = f.WriteAt(append(mbr, make([]byte, 1<<20-len(mbr))...), 0)
	return err
}

// liveScattered makes a file whose room is there before anything is written to it, as
// databases do, and writes a page in every second MiB of it: each lies in a block that
// was free, beside old data that nobody has written over.
func liveScattered(mnt string) error {
	f, err := os.Create(mnt + "/scattered")
	if err != nil {
		return err
	}
	defer f.Close()
	const room = liveSize / 8 // it stays taken, and a Btrfs of this size is soon full
	if err := syscall.Fallocate(int(f.Fd()), 0, 0, room); err != nil {
		return err
	}
	for at := int64(0); at < room; at += 2 << 20 {
		if _, err := f.WriteAt(bytes.Repeat([]byte("a page. "), 512), at); err != nil {
			return err
		}
	}
	return f.Sync()
}

// liveShows counts the blocks that the first copy left out and that have a page of
// liveScattered since, with old data beside it. If one of them is taken for a block that
// is the same on both sides but for that page, the record is called wrong.
func liveShows(src, dst string) (n int) {
	s, err := os.Open(src)
	if err != nil {
		return 0
	}
	defer s.Close()
	d, err := os.Open(dst)
	if err != nil {
		return 0
	}
	defer d.Close()
	has, got, zeros := make([]byte, 1<<20), make([]byte, 1<<20), make([]byte, 1<<20)
	for off := int64(0); off < liveSize; off += 1 << 20 {
		if _, err := s.ReadAt(has, off); err != nil {
			return n
		}
		if _, err := d.ReadAt(got, off); err == nil && bytes.Equal(got, zeros) &&
			bytes.Contains(has, []byte("a page. a page. ")) && bytes.Contains(has, []byte("deleted deleted ")) {
			n++
		}
	}
	return n
}

// liveTrim is fstrim.
func liveTrim(mnt string) error {
	f, err := os.Open(mnt)
	if err != nil {
		return err
	}
	defer f.Close()
	r := [3]uint64{0, 1<<64 - 1, 0} // from, how much, the smallest worth it
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 0xC0185879, uintptr(unsafe.Pointer(&r))); e != 0 {
		return e
	}
	return nil
}

// liveStop has the programs stopped where a final copy has services stopped.
type liveStop struct {
	transfer.Settler
	end func()
	at  time.Time
}

func (l *liveStop) WillStop() bool { return l.at.IsZero() }
func (l *liveStop) Stop() error    { l.end(); l.at = time.Now(); return nil }

// liveTree is what the files of a file system hold, and how many of them
// cannot be read.
func liveTree(root string) (has map[string]string, bad int) {
	has = map[string]string{}
	filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			bad++
		} else if fi.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				bad++
			}
			has[p[len(root):]] = fmt.Sprintf("%x", sha256.Sum256(b))
		}
		return nil
	})
	return has, bad
}

func livePair() (snd, rcv *proto.Conn, err error) {
	cert, fp, err := proto.SelfSigned()
	if err != nil {
		return nil, nil, err
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", proto.ServerTLS(cert))
	if err != nil {
		return nil, nil, err
	}
	defer ln.Close()
	ch := make(chan *proto.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			ch <- nil
			return
		}
		pc := proto.NewConn(c)
		proto.ServerHandshake(pc, fp, func(role, job string) (string, bool) { return "s", true })
		ch <- pc
	}()
	c, seen, err := proto.DialTLS(ln.Addr().String(), 5*time.Second)
	if err != nil {
		return nil, nil, err
	}
	snd = proto.NewConn(c)
	if err := proto.ClientHandshake(snd, proto.RoleSender, "job1", "s", seen); err != nil {
		return nil, nil, err
	}
	return snd, <-ch, nil
}

// liveFiles is a small server at work: logs, files replaced through a rename,
// files deleted, some of it flushed.
func liveFiles(root string, seed int64, stop chan struct{}) {
	r := rand.New(rand.NewSource(seed))
	log, _ := os.OpenFile(root+"/log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	defer log.Close()
	b := make([]byte, 60000)
	r.Read(b)
	for n := 0; ; n++ {
		select {
		case <-stop:
			return
		case <-time.After(25 * time.Millisecond):
		}
		fmt.Fprintf(log, "line %d of a service's log\n", n)
		d := fmt.Sprintf("%s/files/%02d", root, r.Intn(64))
		os.MkdirAll(d, 0o700)
		p := fmt.Sprintf("%s/%d", d, r.Intn(200))
		f, err := os.Create(p + ".tmp")
		if err != nil {
			continue
		}
		f.Write(b[:200+r.Intn(59000)])
		if n%7 == 0 {
			f.Sync()
		}
		f.Close()
		os.Rename(p+".tmp", p)
		if n%3 == 0 {
			os.Remove(fmt.Sprintf("%s/files/%02d/%d", root, r.Intn(64), r.Intn(200)))
		}
	}
}

const livePages = 512

// livePayments writes payment n to the journal on the first disk, then to its
// page on the second, then to its page on the third, each confirmed (fsync)
// before the next is written.
func livePayments(mounts []string, stop chan struct{}) {
	var f [3]*os.File
	for i := range f {
		f[i], _ = os.OpenFile(mounts[i]+"/payments", os.O_CREATE|os.O_RDWR, 0o600)
		defer f[i].Close()
	}
	b := make([]byte, 4096)
	for n := uint64(1); ; n++ {
		binary.LittleEndian.PutUint64(b, n)
		for i := range f {
			f[i].WriteAt(b, livePlace(i, n))
			f[i].Sync()
			select {
			case <-stop:
				return
			default:
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func livePlace(disk int, n uint64) int64 {
	if disk == 0 {
		return int64(n) * 4096 // a journal that grows
	}
	return int64(n%livePages) * 4096
}

// livePaymentsWhole: what is there ends at one moment: every payment up to the
// last one is in the journal, on the other disks up to the last one or the one
// before, each on its page, and none is there that the journal does not know.
func livePaymentsWhole(mounts []string) string {
	last := [3]uint64{}
	var data [3][]byte
	for i := range data {
		data[i], _ = os.ReadFile(mounts[i] + "/payments")
		for o := 0; o+4096 <= len(data[i]); o += 4096 {
			if n := binary.LittleEndian.Uint64(data[i][o:]); n > last[i] {
				last[i] = n
			}
		}
	}
	for i := range data {
		if i > 0 && (last[i] > last[i-1] || last[i]+1 < last[i-1]) {
			return fmt.Sprintf("payments: disk %d ends at %d, disk %d at %d", i, last[i-1], i+1, last[i])
		}
		for back := uint64(0); back < last[i] && back < livePages; back++ {
			n := last[i] - back
			if o := livePlace(i, n); o+8 > int64(len(data[i])) || binary.LittleEndian.Uint64(data[i][o:]) != n {
				return fmt.Sprintf("payments: disk %d has payment %d but not %d in its place", i+1, last[i], n)
			}
		}
	}
	if last[0] == 0 {
		return "payments: none arrived"
	}
	return ""
}
