//go:build linux

package track

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"hcimig/internal/platform"
	"hcimig/internal/transfer"
)

// A kernel before 3.10 is left alone unless the settings say otherwise; a newer one is
// never asked for perf events.
func TestAnOldKernelIsAskedOnlyWhenAllowed(t *testing.T) {
	for _, c := range []struct {
		release string
		on      bool
		want    string
	}{
		{"2.6.32-754.el6.x86_64", false, platform.LinuxOldOff},
		{"3.0.101-108.129-default", false, platform.LinuxOldOff}, // SLES 11
		{"3.10.0-1160.el7.x86_64", false, "no tracing instances"},
		{"3.10.0-1160.el7.x86_64", true, "no tracing instances"},
		{"", true, "no tracing instances"},
	} {
		proc := t.TempDir()
		if err := os.MkdirAll(filepath.Join(proc, "sys/kernel"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(proc, "sys/kernel/osrelease"), []byte(c.release+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		k, err := openKernel(Config{Proc: proc, Tracing: t.TempDir(), PerfEvents: c.on})
		if k != nil || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q, on %v: %v, %v, want %q", c.release, c.on, k, err, c.want)
		}
	}
}

func TestPowerOfTwo(t *testing.T) {
	for n, want := range map[int]int{0: 1, 1: 1, 2: 2, 3: 2, 2048: 2048, 4095: 2048, 8192: 8192} {
		if got := powerOfTwo(n); got != want {
			t.Errorf("%d: %d, want %d", n, got, want)
		}
	}
}

// A writer as busy as the busiest seen has not filled a buffer when it is looked at
// again, and a small one is not looked at all the time.
func TestHowLongABufferIsLeftAlone(t *testing.T) {
	for kb, want := range map[int]time.Duration{
		8:          5 * time.Millisecond,
		512:        5 * time.Millisecond,
		8 << 10:    62500 * time.Microsecond,
		growMostKB: 250 * time.Millisecond, // half of what fills it
	} {
		if got := perfLook(kb); got != want {
			t.Errorf("%d KiB: %v, want %v", kb, got, want)
		}
	}
}

// What a thread changed for itself ends with it, and it is never the first one, which
// does not end.
func TestOnOwnThread(t *testing.T) {
	var wg sync.WaitGroup
	var ran int64
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			onOwnThread(func() {
				atomic.AddInt64(&ran, 1)
				if syscall.Gettid() == syscall.Getpid() {
					t.Error("that is the first thread")
				}
				// Not in every container; without it the directory is everybody's.
				if syscall.Unshare(syscall.CLONE_FS) == nil {
					syscall.Chdir("/proc")
				}
			})
		}()
	}
	wg.Wait()
	if ran != 200 {
		t.Errorf("%d of 200 ran", ran)
	}
	for i := 0; ; i++ { // a thread takes a moment to end
		in := 0
		l, _ := filepath.Glob("/proc/self/task/*/cwd")
		for _, f := range l {
			if d, _ := os.Readlink(f); d == "/proc" {
				in++
			}
		}
		if in == 0 {
			break
		}
		if i == 100 {
			t.Fatalf("%d of %d threads are still there with a directory of their own", in, len(l))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// perfFiles: how many perf events this process has.
func perfFiles() (n int) {
	l, _ := filepath.Glob("/proc/self/fd/*")
	for _, f := range l {
		if s, _ := os.Readlink(f); strings.Contains(s, "perf_event") {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------------------
// On a real kernel without instances (scripts/test-track-oldkernels.sh)

// oldKernel skips on any other, and where the test may not touch the machine: only a
// test VM has a scratch disk.
func oldKernel(t *testing.T) (name, node, partNode string) {
	t.Helper()
	if realKernel(t) != "" {
		t.Skip("this kernel has tracing instances")
	}
	if os.Getenv("HCIMIG_TRACK_TEST_DISK") == "" {
		t.Skip("only in a test VM")
	}
	return testDisk(t)
}

// damages is what the agent asks a kernel (offDamages). These tests run on the ones it
// keeps away from as well: what can be damaged there is an emulator.
var damages = offDamages

func init() { offDamages = func() bool { return false } }

// Red Hat's kernels say in their number whether they have the cure. The agent does not go
// by that, so it is a check of what it goes by.
func TestOldKernelThatACPUCanDamage(t *testing.T) {
	oldKernel(t)
	release, build := readTrim("/proc/sys/kernel/osrelease"), 0
	fmt.Sscanf(release, "2.6.32-%d", &build)
	if want := strings.Contains(release, ".el6") && build < 526; damages() != want {
		t.Errorf("%s: a CPU that is switched off damages it: %v", release, !want)
	}
	defer func(was func() bool) { offDamages = was }(offDamages)
	offDamages = func() bool { return true }
	if tr, err := Start(Config{PerfEvents: true}); err == nil {
		tr.Close()
		t.Error("it is recorded there")
	}
}

func startOld(t *testing.T, name string, kb int) *Tracker {
	t.Helper()
	tr, err := Start(Config{PerfEvents: true, BufferKB: kb, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })
	if err := tr.Add(name); err != nil {
		t.Fatal(err)
	}
	return tr
}

// writeOn writes on a CPU.
func writeOn(t *testing.T, cpu int, node string, off int64) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	set := func(m *[128]uint64, call uintptr) {
		if _, _, e := syscall.RawSyscall(call, 0, unsafe.Sizeof(*m), uintptr(unsafe.Pointer(m))); e != 0 {
			t.Fatalf("CPU %d: %v", cpu, e)
		}
	}
	var was, here [128]uint64
	set(&was, syscall.SYS_SCHED_GETAFFINITY)
	here[cpu/64] = 1 << (cpu % 64)
	set(&here, syscall.SYS_SCHED_SETAFFINITY)
	defer set(&was, syscall.SYS_SCHED_SETAFFINITY)
	directWrite(t, node, off, 4096)
}

// secondCPU switches the second CPU off and on.
func secondCPU(t *testing.T) func(on string) {
	t.Helper()
	const sw = "/sys/devices/system/cpu/cpu1/online"
	if readTrim(sw) != "1" {
		t.Skip("the second CPU cannot be switched off")
	}
	t.Cleanup(func() { writeFile(sw, "1") })
	return func(on string) {
		t.Helper()
		if err := writeFile(sw, on); err != nil {
			t.Fatal(err)
		}
	}
}

// A CPU that comes gets events of its own. What was written before the next cut is not
// known then, and what comes after it is, on all of them.
func TestOldKernelCPUComes(t *testing.T) {
	name, node, _ := oldKernel(t)
	turn := secondCPU(t)
	turn("0")
	tr := startOld(t, name, 0)
	at := int64(8 << 20)
	write := func(last string, cpu int) (string, []transfer.Extent, error) {
		t.Helper()
		at += 1 << 20
		writeOn(t, cpu, node, at)
		tok := mustCutOf(t, tr, name)
		e, err := tr.Since(name, last)
		return tok, e, err
	}
	known := func(what, last string, cpu int) string {
		t.Helper()
		tok, e, err := write(last, cpu)
		if err != nil || !reflect.DeepEqual(e, []transfer.Extent{{Offset: at, Length: 4096}}) {
			t.Errorf("%s: written at %d: %v %v", what, at, e, err)
		}
		return tok
	}
	tok := known("without it", mustCutOf(t, tr, name), 0)
	turn("1")
	tok, e, err := write(tok, 1)
	if err == nil {
		t.Errorf("it came: taken for complete: %v", e)
	} else {
		t.Logf("it came: %v", err)
	}
	for i := 0; i < 10; i++ {
		tok = known("with it", tok, i%2)
	}
}

// One that goes ends the record for good, also where it is back before anybody looks.
func TestOldKernelCPUGoes(t *testing.T) {
	name, node, _ := oldKernel(t)
	turn := secondCPU(t)
	for _, back := range []bool{false, true} {
		tr := startOld(t, name, 0)
		tok := mustCutOf(t, tr, name)
		turn("0")
		if back {
			turn("1") // it is the same list of CPUs again: seen at the next cut
		} else {
			for i := 0; perfFiles() != 0; i++ { // seen without one
				if i == 60 {
					t.Fatalf("%d events are left after a CPU was switched off", perfFiles())
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
		for i := 0; i < 2; i++ {
			directWrite(t, node, 8<<20, 4096)
			if next, err := tr.Cut(name); err == nil {
				e, err := tr.Since(name, tok)
				t.Errorf("back %v: a CPU was switched off, and it goes on: %q %v %v", back, next, e, err)
			} else if !strings.Contains(err.Error(), errCPUOff.Error()) {
				t.Errorf("back %v: %v", back, err)
			}
		}
		if e, err := tr.Since(name, tok); err == nil {
			t.Errorf("back %v: taken for complete: %v", back, e)
		}
		if n := perfFiles(); n != 0 {
			t.Errorf("back %v: %d events are left", back, n)
		}
		tr.Close()
		if !back {
			turn("1")
		}
	}
}

func mustCutOf(t *testing.T, tr *Tracker, name string) string {
	t.Helper()
	tok, err := tr.Cut(name)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// How much a full buffer lacks the kernel says with the next event of that CPU. Where none
// came it is asked before a cut, so that the cut finds nothing new: one loss costs one
// whole compare.
func TestOldKernelALossIsFoundOnce(t *testing.T) {
	name, node, _ := oldKernel(t)
	if runtime.NumCPU() < 2 {
		t.Skip("one CPU")
	}
	tr := startOld(t, name, 8)
	t1 := mustCutOf(t, tr, name)
	tr.mu.Lock() // the reader waits
	for i := 0; i < 200; i++ {
		writeOn(t, 1, node, int64(i)<<12)
	}
	tr.mu.Unlock()
	time.Sleep(5 * perfMissing)
	t2 := mustCutOf(t, tr, name)
	if _, err := tr.Since(name, t1); err == nil {
		t.Error("nothing was lost")
	}
	directWrite(t, node, 8<<20, 4096)
	mustCutOf(t, tr, name)
	if e, err := tr.Since(name, t2); err != nil || len(e) != 1 {
		t.Errorf("one write later: %v %v", e, err)
	}
}

// An agent that is killed leaves nothing behind: the kernel takes its events and
// their buffers away with it.
func TestOldKernelTakesAwayWhatAKilledAgentHad(t *testing.T) {
	if os.Getenv("HCIMIG_TRACK_CHILD") != "" {
		tr, err := Start(Config{PerfEvents: true, BufferKB: 16 << 10})
		if err == nil {
			err = tr.Add(os.Getenv("HCIMIG_TRACK_TEST_DISK"))
		}
		fmt.Println("CHILD", err)
		time.Sleep(time.Minute)
		return
	}
	_, node, _ := oldKernel(t)
	online, err := cpuList(readTrim("/sys/devices/system/cpu/online"))
	if err != nil {
		t.Fatal(err)
	}
	buffers := len(online) * 16 << 10 // KiB
	free := func() int {
		_, kb := memKB("/proc/meminfo")
		return kb
	}
	for i := 0; i < 5; i++ {
		before := free()
		c := exec.Command(os.Args[0], "-test.run", "^TestOldKernelTakesAwayWhatAKilledAgentHad$")
		c.Env = append(os.Environ(), "HCIMIG_TRACK_CHILD=1")
		out, err := c.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 200)
		n, _ := out.Read(b)
		if !strings.Contains(string(b[:n]), "CHILD <nil>") {
			c.Process.Kill()
			t.Fatalf("the other agent: %q", b[:n])
		}
		directWrite(t, node, 5<<20, 64<<10)
		took := before - free()
		c.Process.Signal(syscall.SIGKILL)
		c.Wait()
		left := before - free()
		for i := 0; i < 50 && left > buffers/4; i++ {
			time.Sleep(20 * time.Millisecond)
			left = before - free()
		}
		t.Logf("buffers of %d KiB: %d KiB less free with them, %d KiB after the end", buffers, took, left)
		if took < buffers/2 || left > buffers/4 {
			t.Errorf("the memory of a killed agent: %d KiB of %d were taken, and %d are still gone", took, buffers, left)
		}
	}
	directWrite(t, node, 5<<20, 64<<10)
}

// Debugfs is mounted where nobody else sees it: it is in no list of mount points while
// the events are looked up, by several at once too, and it does not stay. And this process
// still sees what the machine mounts later: the agent asks /proc for that.
func TestOldKernelIsAskedUnseen(t *testing.T) {
	oldKernel(t)
	mounts := func() string {
		b, err := os.ReadFile("/proc/mounts")
		if err != nil {
			t.Error(err)
		}
		return string(b)
	}
	before := mounts()
	if strings.Contains(before, " /sys/kernel/debug ") {
		t.Fatal("debugfs is mounted here already")
	}
	var asking sync.WaitGroup
	for k := 0; k < 3; k++ {
		asking.Add(1)
		go func() {
			defer asking.Done()
			for i := 0; i < 30; i++ {
				if l, err := perfEvents(); err != nil || len(l) != len(traceEvents) {
					t.Errorf("%d events (%v)", len(l), err)
				}
			}
		}()
	}
	done := make(chan struct{})
	go func() { asking.Wait(); close(done) }()
	looks := 0
	for asked := false; !asked; looks++ {
		select {
		case <-done:
			asked = true
		default:
		}
		if now := mounts(); now != before {
			t.Fatalf("look %d: these are mounted now:\n%s\nand were before:\n%s", looks, now, before)
		}
	}
	dir := t.TempDir()
	if err := syscall.Mount("nodev", dir, "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	defer syscall.Unmount(dir, 0)
	if !strings.Contains(mounts(), " "+dir+" ") {
		t.Errorf("after %d looks this process does not see what is mounted", looks)
	}
}

// Beside the trace of another program, the kernel's own and that of blktrace, the
// record is complete, and neither ends the other's.
func TestOldKernelBesideOtherTraces(t *testing.T) {
	name, node, _ := oldKernel(t)
	const debugfs = "/sys/kernel/debug"
	if syscall.Mount("nodev", debugfs, "debugfs", 0, "") == nil {
		defer syscall.Unmount(debugfs, 0)
	}
	on := func(v string) {
		if err := writeFile(debugfs+"/tracing/events/block/enable", v); err != nil {
			t.Fatal(err)
		}
	}
	on("1")
	defer on("0")
	f, err := os.Open(node)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// What blktrace does: struct blk_user_trace_setup, 72 bytes on 64 bit.
	const setup, start, stop, teardown = 0xC0481273, 0x1274, 0x1275, 0x1276
	var s [72]byte
	le := binary.LittleEndian
	le.PutUint16(s[32:], 0xffff)
	le.PutUint32(s[36:], 4096)
	le.PutUint32(s[40:], 4)
	theirs := unsafe.Sizeof(uintptr(0)) == 8 && ioctl(f.Fd(), setup, uintptr(unsafe.Pointer(&s[0]))) == nil
	if theirs {
		if err := ioctl(f.Fd(), start, 0); err != nil {
			t.Fatal(err)
		}
	} else {
		t.Log("no block trace here")
	}
	for i := 0; i < 3; i++ {
		tr := startOld(t, name, 0)
		tok := mustCutOf(t, tr, name)
		for k := int64(0); k < 100; k++ {
			directWrite(t, node, 8<<20+k<<13, 4096)
		}
		mustCutOf(t, tr, name)
		if e, err := tr.Since(name, tok); err != nil || len(e) != 100 {
			t.Errorf("beside other traces: %d areas, want 100 (%v)", len(e), err)
		}
		if err := tr.Close(); err != nil {
			t.Error(err)
		}
		if n := perfFiles(); n != 0 {
			t.Errorf("%d perf events are left", n)
		}
	}
	if theirs {
		if v := readTrim(filepath.Join("/sys/block", name, "trace", "enable")); v != "1" {
			t.Errorf("the block trace of the other program has ended (%s)", v)
		}
		ioctl(f.Fd(), stop, 0)
		ioctl(f.Fd(), teardown, 0)
	}
	if v := readTrim(debugfs + "/tracing/events/block/enable"); v != "1" {
		t.Errorf("the kernel's own trace has ended (%s)", v)
	}
	if b, _ := os.ReadFile(debugfs + "/tracing/trace"); !strings.Contains(string(b), "block_bio_queue: ") {
		t.Error("the kernel's own trace shows no writes")
	}
}

// dmCall is a call of the device mapper; targets are "start length type params".
func dmCall(t *testing.T, call uint32, name string, targets ...string) error {
	t.Helper()
	const control = "/dev/mapper/control"
	if _, err := os.Stat(control); err != nil {
		os.MkdirAll("/dev/mapper", 0o755)
		misc, _ := os.ReadFile("/proc/misc")
		for _, l := range strings.Split(string(misc), "\n") {
			if f := strings.Fields(l); len(f) == 2 && f[1] == "device-mapper" {
				var minor uint32
				fmt.Sscan(f[0], &minor)
				syscall.Mknod(control, syscall.S_IFCHR|0o600, mkdev(10, minor))
			}
		}
	}
	f, err := os.OpenFile(control, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	b := make([]byte, 16384)
	le := binary.LittleEndian
	le.PutUint32(b, 4)
	le.PutUint32(b[12:], uint32(len(b)))
	le.PutUint32(b[16:], 312)
	le.PutUint32(b[20:], uint32(len(targets)))
	copy(b[48:], name)
	at := 312
	for _, s := range targets {
		var start, length uint64
		var kind string
		fmt.Sscan(s, &start, &length, &kind)
		params := s[strings.Index(s, kind)+len(kind)+1:]
		le.PutUint64(b[at:], start)
		le.PutUint64(b[at+8:], length)
		copy(b[at+24:], kind)
		copy(b[at+40:], params)
		next := (40 + len(params) + 8) &^ 7
		le.PutUint32(b[at+20:], uint32(next))
		at += next
	}
	return ioctl(f.Fd(), uintptr(0xC138FD00|call), uintptr(unsafe.Pointer(&b[0])))
}

// volume makes a volume of the device mapper, as LVM does, and returns its name in
// /sys/block and its node; "" where there is no device mapper.
func volume(t *testing.T, name string, targets ...string) (dm, node string) {
	t.Helper()
	const create, remove, resume, load = 3, 4, 6, 9
	if err := dmCall(t, create, name); err != nil {
		t.Logf("no volumes: %v", err)
		return "", ""
	}
	t.Cleanup(func() {
		for i := 0; i < 50 && dmCall(t, remove, name) == syscall.EBUSY; i++ {
			time.Sleep(20 * time.Millisecond)
		}
	})
	if err := dmCall(t, load, name, targets...); err != nil {
		t.Fatalf("the device mapper takes no table %q: %v", targets, err)
	}
	if err := dmCall(t, resume, name); err != nil {
		t.Fatal(err)
	}
	ents, _ := filepath.Glob("/sys/block/dm-*")
	for _, e := range ents {
		if readTrim(filepath.Join(e, "dm", "name")) == name {
			dm = filepath.Base(e)
			return dm, blockNode(t, e, dm)
		}
	}
	t.Fatalf("the volume %s does not show in /sys/block", name)
	return "", ""
}

// Programs write to the disk, to its partition and to a linear and a striped
// volume on it, each place once, so that no later write can hide one that was
// missed. The disk and the linear volume are cut all the time. Whatever was
// finished before a cut began is named by it, on the disk it lies on. Volumes
// only on the scratch disk of a test VM: nobody else's device mapper is touched.
func TestRealKernelNamesEveryWrite(t *testing.T) {
	instances := realKernel(t)
	name, node, partNode := testDisk(t)
	dev, err := readDev(filepath.Join("/sys/block", name, "dev"))
	if err != nil {
		t.Fatal(err)
	}
	on := fmt.Sprintf("%d:%d", dev.major, dev.minor)
	const mib = 2048 // sectors
	var lin, linNode, strNode string
	if os.Getenv("HCIMIG_TRACK_TEST_DISK") != "" {
		lin, linNode = volume(t, "hcimig-test-lin", fmt.Sprintf("0 %d linear %s %d", 8*mib, on, 24*mib), fmt.Sprintf("%d %d linear %s %d", 8*mib, 8*mib, on, 40*mib))
		_, strNode = volume(t, "hcimig-test-str", fmt.Sprintf("0 %d striped 2 16 %s %d %s %d", 16*mib, on, 48*mib, on, 56*mib))
	}

	tr, err := Start(Config{PerfEvents: true, Instance: "hcimig-test", Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	if err := tr.Add(name); err != nil {
		t.Fatal(err)
	}
	names := []string{name}
	if lin != "" {
		if err := tr.Add(lin); err == nil {
			names = append(names, lin)
		} else if instances == "" {
			t.Fatal(err)
		} else {
			t.Logf("the volume is not recorded itself: %v", err)
		}
	}
	toks, errs := tr.CutDisks(names)
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	// Each target: 4 KiB places, where one lies on the disk, and on the volume lin.
	type target struct {
		next   int64 // first: atomic needs it aligned on 32 bits
		node   string
		places int64
		disk   func(place int64) int64
		vol    bool
		order  []int
		mu     sync.Mutex
		done   []int64
	}
	const p = 256 // places in a MiB
	targets := []*target{
		{node: node, places: 16 * p, disk: func(n int64) int64 { return n + 2*p }},
		{node: partNode, places: 4 * p, disk: func(n int64) int64 { return n + p + 18*p }},
		{node: linNode, places: 16 * p, vol: true, disk: func(n int64) int64 {
			if n < 8*p {
				return n + 24*p
			}
			return n - 8*p + 40*p
		}},
		{node: strNode, places: 16 * p, disk: func(n int64) int64 { // stripes of two places
			return []int64{48 * p, 56 * p}[n/2%2] + n/4*2 + n%2
		}},
	}
	if strNode == "" {
		targets = targets[:2]
	}
	var wg sync.WaitGroup
	var writes int64
	for i, g := range targets {
		g.order = rand.New(rand.NewSource(int64(i) + 1)).Perm(int(g.places))
		for w := 0; w < 3; w++ {
			wg.Add(1)
			go func(g *target) {
				defer wg.Done()
				base := int64(0)
				if g.node == partNode {
					base = 18 * p
				}
				if g.node == node {
					base = 2 * p
				}
				f, err := os.OpenFile(g.node, os.O_WRONLY|syscall.O_DIRECT, 0)
				if err != nil {
					t.Error(err)
					return
				}
				defer f.Close()
				b := transfer.AlignedBuf(4096)
				for {
					k := atomic.AddInt64(&g.next, 1) - 1
					if k >= int64(len(g.order)) {
						return
					}
					place := int64(g.order[k])
					if _, err := f.WriteAt(b, (base+place)*4096); err != nil {
						t.Error(err)
						return
					}
					atomic.AddInt64(&writes, 1)
					g.mu.Lock()
					g.done = append(g.done, place)
					g.mu.Unlock()
				}
			}(g)
		}
	}
	all := make(chan struct{})
	go func() { wg.Wait(); close(all) }()
	cuts, missed, unknown := 0, 0, 0
	var longest time.Duration
	named := []map[int64]bool{{}, {}} // on the disk, on the volume lin; by all cuts so far
	for last := false; !last; cuts++ {
		select {
		case <-all:
			last = true
		case <-time.After(20 * time.Millisecond):
		}
		must := make([][]int64, len(targets))
		for i, g := range targets {
			g.mu.Lock()
			must[i] = append([]int64(nil), g.done...)
			g.mu.Unlock()
		}
		t0 := time.Now()
		next, errs := tr.CutDisks(names)
		if d := time.Since(t0); d > longest {
			longest = d
		}
		for i, n := range names {
			if errs[i] != nil {
				t.Fatal(errs)
			}
			ext, err := tr.Since(n, toks[i])
			if err != nil { // a slow machine: this pass reads the whole disk
				unknown++
				t.Logf("cut %d: %s: %v", cuts, n, err)
				ext = []transfer.Extent{{Offset: 0, Length: tr.disks[n].size}}
			}
			for _, e := range ext {
				for at := e.Offset; at < e.Offset+e.Length; at += 4096 {
					named[i][at/4096] = true
				}
			}
		}
		toks = next
		for i, g := range targets {
			for _, place := range must[i] {
				if !named[0][g.disk(place)] || g.vol && len(names) > 1 && !named[1][place] {
					if missed++; missed < 5 {
						t.Errorf("cut %d: place %d of %s was written before it, and it does not name %d", cuts, place, g.node, g.disk(place))
					}
				}
			}
		}
	}
	t.Logf("%d writes, %d cuts while they were made, %d missed, the longest cut %s", atomic.LoadInt64(&writes), cuts, missed, longest.Round(10*time.Microsecond))
	if unknown == cuts*len(names) {
		t.Error("no cut knew what was written")
	}
	tr.mu.Lock()
	for _, n := range names {
		d := tr.disks[n]
		t.Logf("%s: %d sectors queued, %d completed, request events %v; the kernel counted %d", n, d.bioSum, d.rqSum, d.sawRQ, d.statLast-d.stat0)
	}
	tr.mu.Unlock()
}
