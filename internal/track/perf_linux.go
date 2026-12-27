//go:build linux

package track

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// Kernels before 3.10 have no tracing instances. Until 2026-12-26 such a machine
// (Red Hat 6 above all) had no record at all: every pass compared whole disks, the
// last one too, while its services stood still.
//
// The two trace events of an instance are there already, but the kernel's one trace
// buffer is everybody's. It also gives a program events of its own, those of the
// tool perf: perfTrace asks for the two on each CPU, the kernel writes what they say
// into memory that it shares with this process, and perfTrace gives it to the
// tracker as the lines and marks of an instance (perf.go).
//
// The kernel has a block trace for each disk as well, that of the program blktrace.
// It is not used: it goes on for good when its program is killed, and in these
// kernels its end frees the buffers while another CPU may still write into them
// (CVE-2019-19768 names one way). What is used here ends with the process, however
// that ends: the kernel takes the events away, waits until no CPU is in them, and
// frees the memory.
//
// Nothing is overwritten before it was read. An event is lost only while its buffer
// is full, and that is seen when the buffer is read next (take). The kernel also
// counts the events, those that found no room too: that shows whether anything else
// is missing (perfCount). When a CPU is switched off the kernel ends the events there,
// for good and without a word; what it says of how long it has recorded shows that
// (lives). Then the record ends (errCPUOff).
type perfTrace struct {
	events []perfEvent
	mem    string        // /proc/meminfo
	wake   chan struct{} // holds one: a mark came, larger buffers are wanted, or it is over

	mu     sync.Mutex // held for moments only: the reader waits for it
	marks  []perfMark
	larger *perfLarger
	read   uint64 // events
	lost   uint64
	full   bool // a buffer of these was too small
	kb     int  // the buffer of each CPU
	num    int  // of CPUs
	shut   bool

	reading sync.Mutex // held while Read runs; what follows is the reader's
	cpus    []*perfCPU
	online  string    // what the kernel said of the CPUs that run when these were begun
	looked  time.Time // when it was asked last
	came    time.Time // since when it says that others run as well
	void    uint64    // of lost: of the CPUs before these, and one for each time others came
	part    int       // of the round: 0 up to the moment, 1 the moment itself, 2 none
	at      int       // the CPU it has come to
	first   []string
	last    []string
	out     []byte // lines and marks, and how much of them was given
	given   int
}

// perfMark is a mark, or the two of a cut: before the first comes all that was
// recorded up to one moment, and after the second only what was recorded later.
// (What was recorded while the CPUs were asked how far they are comes between them.)
type perfMark struct{ first, last string }

type perfLarger struct {
	kb   int
	done chan bool
}

// perfCPU is the two events of one CPU, and their buffer.
type perfCPU struct {
	cpu    int
	fds    []int // that of the first event has the buffer
	mem    []byte
	in     perfStream
	count  perfCount
	total  uint64    // what the kernel had counted before the round; 0: it was not asked
	until  [2]uint64 // the ends of the parts of the round
	ran    uint64    // for how long it had recorded when it was asked after the last moment
	ranAt  time.Time // and when that was
	lives  bool      // it has recorded since
	still  int       // how often it was asked since then and had not
	full   uint64    // how often the buffer was full
	before bool      // others take its place after this round
}

// perfStill: where the kernel has not recorded for so long, and was asked more than ten times
// meanwhile, it has ended the events. (Its clock can stand still from one timer interrupt to
// the next. And all of a VM can stand still for longer than that, between two questions.)
const perfStill = 100 * time.Millisecond

// perfPiece: lines that are given at once, about.
const perfPiece = 256 << 10

// perfRoom: no record is longer.
const perfRoom = 4096

// perfAttr is struct perf_event_attr as it was in the first kernels that had one.
type perfAttr struct {
	kind, size                     uint32
	config, period, sample, format uint64
	flags                          uint64
	wakeup, _                      uint32
	_                              uint64
}

const (
	perfTracepoint = 2       // kind
	perfRaw        = 1 << 10 // sample: the fields of the trace event
	perfTimes      = 1 | 2   // format: for how long it was enabled, and has recorded
	perfDisabled   = 1 << 0  // flags: at first
	perfWatermark  = 1 << 14 // flags: wakeup is in bytes

	perfEnable    = 0x2400 // ioctl
	perfSetOutput = 0x2405
)

func openPerf(cfg Config) (*perfTrace, error) {
	if offDamages() {
		return nil, errors.New("this kernel can damage its own memory when a CPU is switched off while writes are recorded, as those of Red Hat 6.0 to 6.6 can")
	}
	k := &perfTrace{mem: filepath.Join(cfg.Proc, "meminfo"), wake: make(chan struct{}, 1), part: 2}
	var err error
	if k.events, err = perfEvents(); err != nil {
		return nil, err
	}
	if err := k.begin(cfg.BufferKB); err != nil {
		return nil, err
	}
	k.tell()
	return k, nil
}

// offDamages: this kernel can damage its own memory when a CPU is switched off while it
// records for a program. The kernels of Red Hat 6 before 6.7 do: they give the memory of
// that CPU's table of events back first, and take the events out of it afterwards. When
// the program that switches the CPU off has to wait between the two, that memory is
// somebody else's by then, and two places in it are set to zero (seen in an emulator, with
// the kernels of 6.4 and 6.6). Nothing here can prevent that, so nothing is recorded there.
//
// Its number does not say so. What does: trace events are in that table (elsewhere each
// has a list of its own, perf_trace_add), and perf_event_open does not know a flag that
// came to Red Hat 6 together with the cure. A test replaces it.
var offDamages = func() bool {
	const cloexec = 1 << 3
	_, _, e := syscall.Syscall6(syscall.SYS_PERF_EVENT_OPEN, 0, 0, 0, ^uintptr(0), cloexec, 0)
	if e != syscall.EINVAL {
		return false // it knows the flag, and finds the rest of this call wrong
	}
	f, err := os.Open("/proc/kallsyms")
	if err != nil {
		return true // it does not say
	}
	defer f.Close()
	table := false
	for s := bufio.NewScanner(f); s.Scan(); {
		switch f := strings.Fields(s.Text()); {
		case len(f) < 3:
		case f[2] == "perf_trace_add":
			return false
		case f[2] == "swevent_hlist_get":
			table = true
		}
	}
	return table
}

// perfEvents reads in debugfs how this kernel writes the two events, and what their
// numbers are. Most machines have not mounted it. So one thread mounts it where nobody
// else sees that: in mount points of its own, which end with it. Nothing is left when this
// process is killed meanwhile, and no other program finds debugfs mounted or gone.
func perfEvents() (l []perfEvent, err error) {
	const debugfs = "/sys/kernel/debug"
	onOwnThread(func() {
		if err = syscall.Unshare(syscall.CLONE_NEWNS); err != nil {
			err = fmt.Errorf("debugfs cannot be mounted: %v", err)
			return
		}
		// Where / is shared (systemd) the others would see it. And the rest is theirs: a
		// disk that they unmount now must not stay in use here.
		if err = syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_SLAVE, ""); err != nil {
			err = fmt.Errorf("debugfs cannot be mounted: %v", err)
			return
		}
		if e := syscall.Mount("nodev", debugfs, "debugfs", 0, ""); e != nil && e != syscall.EBUSY { // it is there
			err = fmt.Errorf("debugfs cannot be mounted: %v", e)
			return
		}
		l, err = readPerfEvents(filepath.Join(debugfs, "tracing/events"))
	})
	return l, err
}

// onOwnThread runs f on a thread that ends with it.
func onOwnThread(f func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		if syscall.Gettid() == syscall.Getpid() {
			// The first thread does not end, and what /proc/self says is what it sees.
			onOwnThread(f) // on another, as this one is taken
			runtime.UnlockOSThread()
			return
		}
		f()
	}()
	<-done
}

func readPerfEvents(dir string) (l []perfEvent, err error) {
	for _, name := range traceEvents {
		f, err := os.Open(filepath.Join(dir, name, "format"))
		if err != nil {
			return nil, fmt.Errorf("this kernel has no %s trace event (%v)", name, err)
		}
		b := make([]byte, 64<<10)
		n, err := f.Read(b) // with one call: Debian 6 answers no second one
		f.Close()
		if err != nil {
			return nil, err
		}
		e, err := parsePerfEvent(filepath.Base(name), string(b[:n]))
		if err != nil {
			return nil, err
		}
		l = append(l, e)
	}
	return l, nil
}

// begin has the kernel record on the CPUs that run, from now on, with buffers of this
// size (0: by the machine's memory). Those of before are read once more, up to a
// moment after that.
func (k *perfTrace) begin(kb int) (err error) {
	online, cpus, err := k.running()
	if err != nil {
		return err
	}
	if kb <= 0 {
		total, free := memKB(k.mem)
		kb = startKB(len(cpus), total, free)
		// These machines can be small, and before 3.14 the kernel does not say how
		// much of its memory is to be had.
		if most := total / 32 / len(cpus); kb > most {
			kb = most
		}
	}
	page := os.Getpagesize()
	pages := powerOfTwo(kb << 10 / page)
	var l []*perfCPU
	defer func() {
		if err != nil {
			closePerf(l)
		}
	}()
	for _, cpu := range cpus {
		c := &perfCPU{cpu: cpu, in: perfStream{events: k.events}, ranAt: time.Now()}
		l = append(l, c)
		for i, e := range k.events {
			a := perfAttr{kind: perfTracepoint, config: e.id, period: 1, sample: perfRaw, format: perfTimes,
				flags: perfDisabled | perfWatermark, wakeup: uint32(pages * page)} // nobody waits (wait): as rarely as can be
			a.size = uint32(unsafe.Sizeof(a))
			syscall.ForkLock.RLock() // no program that is started now gets it as well
			fd, _, e := syscall.Syscall6(syscall.SYS_PERF_EVENT_OPEN, uintptr(unsafe.Pointer(&a)), ^uintptr(0), uintptr(cpu), ^uintptr(0), 0, 0)
			if e == 0 {
				syscall.CloseOnExec(int(fd))
			}
			syscall.ForkLock.RUnlock()
			if e != 0 {
				return fmt.Errorf("the kernel gives no events of CPU %d: %v", cpu, e)
			}
			c.fds = append(c.fds, int(fd))
			if i == 0 {
				if c.mem, err = syscall.Mmap(int(fd), 0, (1+pages)*page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED); err != nil {
					return fmt.Errorf("the kernel gives no buffer of %d KiB for the events of CPU %d: %v", pages*page>>10, cpu, err)
				}
			} else if err := perfCall(int(fd), perfSetOutput, uintptr(c.fds[0])); err != nil {
				return fmt.Errorf("the events of CPU %d cannot share a buffer: %v", cpu, err)
			}
		}
	}
	for _, c := range l {
		for _, fd := range c.fds {
			if err := perfCall(fd, perfEnable, 0); err != nil {
				return fmt.Errorf("the events of CPU %d do not begin: %v", c.cpu, err)
			}
		}
	}
	for _, c := range k.cpus {
		c.before = true
	}
	k.cpus, k.online, k.came = append(k.cpus, l...), online, time.Time{}
	k.mu.Lock()
	k.kb = pages * page >> 10
	k.mu.Unlock()
	return nil
}

// errCPUOff ends the record until the agent starts again: until then every copy compares
// whole disks. Should a kernel that nobody has looked at have the fault of offDamages
// without its marks, it can show once at the most.
var errCPUOff = errors.New("a CPU was switched off, and nothing is recorded until this agent starts again")

// running: the CPUs that run now, and that all of these are still among them.
func (k *perfTrace) running() (online string, cpus []int, err error) {
	online = readTrim("/sys/devices/system/cpu/online")
	if cpus, err = cpuList(online); err != nil {
		return "", nil, fmt.Errorf("the kernel does not say which CPUs run: %v", err)
	}
	runs := map[int]bool{}
	for _, cpu := range cpus {
		runs[cpu] = true
	}
	for _, c := range k.cpus {
		if !runs[c.cpu] {
			return "", nil, errCPUOff
		}
	}
	return online, cpus, nil
}

// powerOfTwo is the largest that is not more than n: the kernel takes no other
// buffers.
func powerOfTwo(n int) int {
	p := 1
	for 2*p <= n {
		p *= 2
	}
	return p
}

func perfCall(fd int, call, arg uintptr) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), call, arg); e != 0 {
		return e
	}
	return nil
}

func closePerf(l []*perfCPU) {
	for _, c := range l {
		if c.mem != nil {
			syscall.Munmap(c.mem)
		}
		for i := len(c.fds) - 1; i >= 0; i-- {
			syscall.Close(c.fds[i])
		}
	}
}

func (k *perfTrace) pipe() io.Reader { return k }

func (k *perfTrace) old() bool { return true }

// remaps: until 4.12 the kernel shows a bio once more at every device that it is
// handed on to.
func (k *perfTrace) remaps([]devNum) error { return nil }

func (k *perfTrace) describe() string {
	var names []string
	for _, e := range k.events {
		names = append(names, strings.TrimSuffix(e.name, ":"))
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return fmt.Sprintf("perf events of a kernel without tracing instances, %s, %d KiB for each CPU, reads filtered by the agent", strings.Join(names, " "), k.kb)
}

func (k *perfTrace) mark(msg ...string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.shut {
		return errPerfEnded
	}
	m := perfMark{last: msg[len(msg)-1]}
	if len(msg) > 1 {
		m.first = msg[0]
	}
	k.marks = append(k.marks, m)
	k.wakeUp()
	return nil
}

func (k *perfTrace) wakeUp() {
	select {
	case k.wake <- struct{}{}:
	default: // it wakes up already, and has not looked yet
	}
}

var errPerfEnded = errors.New("the kernel's perf events have ended")

// cpuStats: that the reader gets on, and what is lost. Of what waits to be read it
// says nothing: a mark comes after all of it.
func (k *perfTrace) cpuStats([]bool) ([]cpuStat, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.shut {
		return nil, errPerfEnded
	}
	return []cpuStat{{read: k.read, lost: k.lost}}, nil
}

// grow has the reader take larger buffers, by the rule of an instance, when one of
// these was full.
func (k *perfTrace) grow() (kb int, tried bool) {
	k.mu.Lock()
	kb = powerOfTwo(largerKB(k.kb, k.num, k.mem))
	if k.shut || !k.full || kb <= k.kb {
		k.mu.Unlock()
		return 0, false
	}
	want := &perfLarger{kb, make(chan bool, 1)}
	k.larger = want
	k.wakeUp()
	k.mu.Unlock()
	select {
	case ok := <-want.done:
		if !ok {
			kb = 0
		}
	case <-time.After(3 * time.Second):
		kb = 0
	}
	return kb, true
}

// close ends the events. The tracker's reader has gone by then, or comes back at once.
func (k *perfTrace) close() error {
	k.mu.Lock()
	k.shut = true
	k.wakeUp()
	k.mu.Unlock()
	k.reading.Lock()
	defer k.reading.Unlock()
	k.end()
	return nil
}

// end takes everything away. reading held.
func (k *perfTrace) end() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.shut = true
	closePerf(k.cpus)
	k.cpus = nil
}

// ---------------------------------------------------------------------------
// The reader

// Read gives the lines of what was recorded, and the marks between them.
func (k *perfTrace) Read(b []byte) (int, error) {
	k.reading.Lock()
	defer k.reading.Unlock()
	for k.given == len(k.out) {
		k.out, k.given = k.out[:0], 0
		if err := k.round(); err != nil {
			k.end() // nobody reads any more: the kernel need not record
			return 0, err
		}
	}
	n := copy(b, k.out[k.given:])
	k.given += n
	return n, nil
}

// round reads what the buffers of all CPUs held when it began, and gives the marks
// that had come by then. It stops when there is enough for one time, and goes on
// from there.
func (k *perfTrace) round() error {
	if k.part == 2 {
		if err := k.next(); err != nil {
			return err
		}
	}
	for ; k.part < 2; k.part++ {
		for ; k.at < len(k.cpus); k.at++ {
			c := k.cpus[k.at]
			if all, err := k.take(c, c.until[k.part]); err != nil || !all {
				k.tell()
				return err
			}
		}
		k.at = 0
		if k.part == 0 {
			k.first = k.give(k.first)
		}
	}
	known := true
	var run, before []*perfCPU
	for _, c := range k.cpus {
		all := c.count.compare(&c.in, c.total, time.Now())
		known = known && all
		if c.before {
			k.void += c.count.lost + c.full
			if !all {
				k.void++ // nobody looks for it here again
			}
			before = append(before, c)
		} else {
			run = append(run, c)
		}
	}
	k.cpus = run
	closePerf(before)
	k.tell()
	if len(k.last) == 0 {
		return nil
	}
	lives, err := k.lives()
	if known && lives { // else the marks come with a later round
		k.last = k.give(k.last)
	}
	return err
}

func (k *perfTrace) give(marks []string) []string {
	for _, m := range marks {
		k.out = append(append(k.out, m...), '\n')
	}
	return marks[:0]
}

// tell is what the reader says to cpuStats and grow.
func (k *perfTrace) tell() {
	read, lost, full := uint64(0), k.void, false
	for _, c := range k.cpus {
		read, lost, full = read+c.in.records, lost+c.count.lost+c.full, full || c.full > 0
	}
	k.mu.Lock()
	k.read, k.lost, k.full, k.num = read, lost, full, len(k.cpus)
	k.mu.Unlock()
}

// next waits until there is something to do, and begins a round.
func (k *perfTrace) next() error {
	k.wait()
	k.mu.Lock()
	shut, marks, larger := k.shut, k.marks, k.larger
	k.marks, k.larger = nil, nil
	k.mu.Unlock()
	if shut {
		return io.EOF
	}
	for _, m := range marks {
		if m.first != "" {
			k.first = append(k.first, m.first)
		}
		k.last = append(k.last, m.last)
	}
	// Each CPU is interrupted for this: only when somebody waits for a mark, and when these
	// buffers are read for the last time.
	ask := len(k.last) > 0 || larger != nil || !k.came.IsZero()
	for _, c := range k.cpus {
		if c.total = 0; ask {
			var err error
			if c.total, err = c.counted(); err != nil {
				return err
			}
		}
	}
	if came := k.came; larger != nil || !came.IsZero() {
		kb := k.kb
		if larger != nil {
			kb = larger.kb
		}
		err := k.begin(kb)
		if larger != nil {
			larger.done <- err == nil // without room for them, these go on
		}
		switch {
		case err == errCPUOff:
			return err
		case came.IsZero():
		case err == nil:
			k.void++ // what was written there meanwhile is not known
		case time.Since(came) > time.Second: // before that a CPU can be just on its way
			return err
		}
	}
	// The moment of a cut lies between the first look at all buffers and the second:
	// what the first finds was recorded before it, and what not even the second finds,
	// after it. So a write that was made because another one was done is never on this
	// side of it while that one is on the other.
	for part := 0; part < 2; part++ {
		for _, c := range k.cpus {
			c.until[part] = atomic.LoadUint64(c.head())
		}
	}
	k.part, k.at = 0, 0
	// Are these still the CPUs that run? And for how long have they recorded (lives)?
	if len(marks) > 0 || time.Since(k.looked) > time.Second {
		online, _, err := k.running()
		if err != nil {
			return err
		}
		if k.looked = time.Now(); online != k.online && k.came.IsZero() {
			k.came = k.looked
		}
	}
	if len(marks) == 0 {
		return nil
	}
	for _, c := range k.cpus {
		_, ran, err := perfRead(c.fds[0])
		if err != nil {
			return err
		}
		c.ran, c.ranAt, c.lives, c.still = ran, time.Now(), false, 0
	}
	return nil
}

// lives: the kernel has recorded on all CPUs that run up to the moment of the last
// cut. It has where it still did after it: what it has ended it does not begin again,
// and that CPU was switched off and on.
func (k *perfTrace) lives() (bool, error) {
	all := k.came.IsZero()
	for _, c := range k.cpus {
		if c.lives {
			continue
		}
		_, ran, err := perfRead(c.fds[0])
		if err != nil {
			return false, err
		}
		if c.lives = ran != c.ran; !c.lives {
			all = false
			if c.still++; c.still > 10 && time.Since(c.ranAt) > perfStill {
				return false, errCPUOff
			}
		}
	}
	return all, nil
}

// counted: the events that the kernel has counted on this CPU, those that found no
// room too.
func (c *perfCPU) counted() (all uint64, err error) {
	for _, fd := range c.fds {
		n, _, err := perfRead(fd)
		if err != nil {
			return 0, err
		}
		all += n
	}
	return all, nil
}

// perfRead: how many events the kernel has counted, and for how long it has recorded.
func perfRead(fd int) (n, ran uint64, err error) {
	var v [3]uint64
	b := (*[24]byte)(unsafe.Pointer(&v))[:]
	got, err := syscall.Read(fd, b)
	for err == syscall.EINTR {
		got, err = syscall.Read(fd, b)
	}
	if err != nil || got != len(b) {
		return 0, 0, fmt.Errorf("the kernel does not say how many events it has counted (%d bytes, %v)", got, err)
	}
	return v[0], v[2], nil
}

// head and tail are data_head and data_tail of struct perf_event_mmap_page: how far
// the kernel has written, and from where on it may not write yet.
func (c *perfCPU) head() *uint64 { return (*uint64)(unsafe.Pointer(&c.mem[1024])) }
func (c *perfCPU) tail() *uint64 { return (*uint64)(unsafe.Pointer(&c.mem[1032])) }

// take reads the buffer of a CPU up to there. all: that was all of it.
func (k *perfTrace) take(c *perfCPU, until uint64) (all bool, err error) {
	from, data := *c.tail(), c.mem[os.Getpagesize():]
	if uint32(from) == uint32(until) {
		return true, nil
	}
	var next uint64
	if k.out, next, err = c.in.take(k.out, data, from, until, perfPiece); err != nil {
		return false, fmt.Errorf("CPU %d: %v", c.cpu, err)
	}
	atomic.StoreUint64(c.tail(), next)
	// An event that found no room since the last time did so while the buffer was as
	// full as it is found here, or less.
	if uint64(uint32(atomic.LoadUint64(c.head()))-uint32(from)) > uint64(len(data)-perfRoom) {
		c.full++
	}
	return uint32(next) == uint32(until), nil
}

// perfLook: how long a buffer is left alone. The busiest writers seen (growMostKB) fill
// half of it in that time.
func perfLook(kb int) time.Duration {
	d := time.Duration(kb) * time.Second / (4 * growMostKB)
	if d < 5*time.Millisecond {
		d = 5 * time.Millisecond
	}
	return d
}

// wait waits until it is time to look at the buffers again, or somebody wants something.
//
// Go waits for it, not the thread that reads, as in tracePipe. Go keeps an eye on a thread
// that waits by itself, for 10 ms each time, and wakes up for that some 50 times: that was
// 500 times a second on a machine that did nothing. Where all CPUs are busy the look comes
// some 10 ms later than it would (seen with 4 CPUs); perfLook leaves room for that.
//
// It does not wait for the events. The kernel keeps a list of the events of a buffer
// that somebody waits for, to wake him, and from 3.2 to 3.14 it takes them out of it in a
// way that can leave the CPU which goes through the list at that moment going round in
// it for ever. A buffer also ends when its program is killed, so no order of the steps
// here would do. Red Hat 6 has that from 6.4 on (cured in 2.6.32-754.12.1), SLES 11 from
// SP3 on. Where nobody waits the list is empty.
func (k *perfTrace) wait() {
	d := perfLook(k.kb)
	if len(k.last) > 0 {
		d = perfMissing / 20 // they wait for what is missing
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-k.wake:
	case <-t.C:
	}
}
