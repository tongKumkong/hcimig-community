//go:build linux

package track

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"hcimig/internal/platform"
)

// Start sets up the private tracing instance and starts reading it. The
// error says in plain words why tracking is not possible here.
func Start(cfg Config) (*Tracker, error) {
	cfg = cfg.withDefaults()
	if os.Geteuid() != 0 {
		return nil, errors.New("tracing block I/O needs root")
	}
	boot := readTrim(filepath.Join(cfg.Proc, "sys/kernel/random/boot_id"))
	if boot == "" {
		return nil, errors.New("the kernel gives no boot id")
	}
	k, err := openKernel(cfg)
	if err != nil {
		return nil, err
	}
	t := newTracker(cfg, k, boot)
	if err := t.ping(3 * time.Second); err != nil {
		t.Close()
		return nil, err
	}
	return t, nil
}

// openKernel: a tracing instance, or, where the kernel is too old for one, its perf
// events (perf_linux.go).
func openKernel(cfg Config) (kernel, error) {
	release := readTrim(filepath.Join(cfg.Proc, "sys/kernel/osrelease"))
	if platform.OldLinux(release) {
		if !cfg.PerfEvents {
			return nil, errors.New(platform.LinuxOldOff)
		}
		if cfg.Tracing == "" { // it has no instances: nothing is mounted to look for them
			k, err := openPerf(cfg)
			if err != nil {
				return nil, err // not a nil *perfTrace
			}
			return k, nil
		}
	}
	root, mounted, err := findTracefs(cfg)
	if err != nil {
		return nil, err
	}
	k, err := openInstance(root, cfg, release)
	if err != nil {
		if mounted != "" {
			syscall.Unmount(mounted, 0)
		}
		return nil, err
	}
	k.mounted = mounted
	return k, nil
}

// findTracefs returns the tracefs root that has instances, mounting tracefs
// (or, on kernels before 4.1, debugfs) if nothing is mounted. mounted is
// what was mounted here, to be unmounted again at Close.
func findTracefs(cfg Config) (root, mounted string, err error) {
	ok := func(r string) bool {
		st, err := os.Stat(filepath.Join(r, "instances"))
		return err == nil && st.IsDir()
	}
	if cfg.Tracing != "" {
		if ok(cfg.Tracing) {
			return cfg.Tracing, "", nil
		}
		return "", "", fmt.Errorf("%s has no tracing instances", cfg.Tracing)
	}
	for _, r := range []string{"/sys/kernel/tracing", "/sys/kernel/debug/tracing"} {
		if ok(r) {
			return r, "", nil
		}
	}
	if err := syscall.Mount("nodev", "/sys/kernel/tracing", "tracefs", 0, ""); err == nil {
		if ok("/sys/kernel/tracing") {
			return "/sys/kernel/tracing", "/sys/kernel/tracing", nil
		}
		syscall.Unmount("/sys/kernel/tracing", 0)
	}
	if err := syscall.Mount("nodev", "/sys/kernel/debug", "debugfs", 0, ""); err == nil {
		if ok("/sys/kernel/debug/tracing") {
			return "/sys/kernel/debug/tracing", "/sys/kernel/debug", nil
		}
		syscall.Unmount("/sys/kernel/debug", 0)
	}
	return "", "", errors.New("the kernel's tracing file system is not available (no tracefs with instances, kernel older than 3.10, or tracing not built in)")
}

// StopLeftover removes the tracing instance that an hcimig which ended without
// closing it has left: killed, or started anew by its own update. The kernel
// records every write into it until the machine restarts. One that another
// process reads stays, with an error. A kernel without instances has taken away by
// itself what such an hcimig had there (perf_linux.go). was: there was one.
func StopLeftover(cfg Config) (was bool, err error) {
	cfg = cfg.withDefaults()
	roots := []string{"/sys/kernel/tracing", "/sys/kernel/debug/tracing"}
	if cfg.Tracing != "" {
		roots = []string{cfg.Tracing}
	}
	for _, r := range roots {
		if _, err := os.Stat(filepath.Join(r, "instances")); err != nil {
			continue
		}
		dir := filepath.Join(r, "instances", cfg.Instance)
		if _, err := os.Stat(dir); err != nil {
			return false, nil // both places show one file system; a look into the second mounts it there
		}
		for i := 0; i < 20; i++ {
			if err = syscall.Rmdir(dir); err == nil || err == syscall.ENOENT {
				return true, nil
			}
			time.Sleep(50 * time.Millisecond)
		}
		return true, fmt.Errorf("the tracing instance %s is in use by another process (%v)", dir, err)
	}
	return false, nil
}

// tracefsInstance is the real kernel side: a directory under
// <tracefs>/instances.
type tracefsInstance struct {
	dir     string
	pipeF   *os.File
	markF   *os.File
	events  []string // event directories enabled
	filter  string   // the kernel filter that took, "" = reads filtered here
	kb      int      // the buffer of each CPU
	proc    string
	mounted string
	// statF: per_cpu/cpu*/stats, kept open: a final copy asks for them
	// hundreds of times (Step), on machines with a hundred CPUs.
	statMu sync.Mutex
	statF  []*os.File
}

// traceEvents are enabled in the instance. block_bio_queue sees every write
// as it is handed to a disk (with partition I/O already moved to the whole
// disk), block_rq_complete sees it again when it is done.
var traceEvents = []string{"block/block_bio_queue", "block/block_rq_complete"}

// remapEvent shows what a device hands on to the disk below it. Partitions and
// every dm volume cause it too, for writes that the other two show already: it is
// switched on for the few devices only whose writes they do not show (handsOn).
const remapEvent = "block/block_bio_remap"

// readFilters are tried in order to keep reads out of the trace buffer, on
// the kernels where they mean "rwbs does not start with R". The filter
// parser understands "!" from 4.17 and character classes in globs from
// 4.10; on 3.10 a "[" in a glob is taken literally, so a class there would
// silently match nothing and is never tried.
func readFilters(release string) []string {
	if noKernelFilter {
		return nil
	}
	maj, min := kernelVersion(release)
	var out []string
	if maj > 4 || (maj == 4 && min >= 17) {
		out = append(out, `!(rwbs ~ "R*")`)
	}
	if maj > 4 || (maj == 4 && min >= 10) {
		out = append(out, `rwbs ~ "[!R]*"`)
	}
	return out
}

// noKernelFilter makes the tests run the path of kernels that refuse every
// filter.
var noKernelFilter = false

func kernelVersion(release string) (maj, min int) {
	f := strings.SplitN(release, ".", 3)
	if len(f) < 2 {
		return 0, 0
	}
	maj, _ = strconv.Atoi(f[0])
	digits := f[1]
	if i := strings.IndexFunc(f[1], func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		digits = f[1][:i]
	}
	min, _ = strconv.Atoi(digits)
	return maj, min
}

func writeFile(p, v string) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(v)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// openInstance creates the instance (removing one left by an earlier run
// that crashed), sizes its buffer, sets the filters, enables the events and
// opens the pipe and the marker.
func openInstance(root string, cfg Config, release string) (*tracefsInstance, error) {
	dir := filepath.Join(root, "instances", cfg.Instance)
	if _, err := os.Stat(dir); err == nil {
		// Left by an earlier run. The kernel refuses to remove an instance
		// whose files are open: then another process is using it.
		if err := syscall.Rmdir(dir); err != nil {
			return nil, fmt.Errorf("the tracing instance %s is in use by another process (%v)", dir, err)
		}
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, fmt.Errorf("cannot create a tracing instance (%v): this kernel may not support them", err)
	}
	k := &tracefsInstance{dir: dir, proc: cfg.Proc}
	fail := func(err error) (*tracefsInstance, error) {
		k.close()
		return nil, err
	}
	kb := cfg.BufferKB
	if kb <= 0 {
		total, free := memKB(filepath.Join(cfg.Proc, "meminfo"))
		kb = startKB(runtime.NumCPU(), total, free)
	}
	if err := writeFile(filepath.Join(dir, "buffer_size_kb"), strconv.Itoa(kb)); err != nil {
		return fail(fmt.Errorf("cannot size the trace buffer: %v", err))
	}
	k.kb = kb
	for _, e := range traceEvents {
		if _, err := os.Stat(filepath.Join(dir, "events", e, "enable")); err != nil {
			return fail(fmt.Errorf("this kernel has no %s trace event", e))
		}
	}
	// The kernel filter: the same on every event, or none (reads are
	// filtered here then; they are only more lines to read).
	for _, flt := range readFilters(release) {
		took := true
		for _, e := range traceEvents {
			p := filepath.Join(dir, "events", e, "filter")
			if writeFile(p, flt) != nil || readTrim(p) != flt {
				took = false
				break
			}
		}
		if took {
			k.filter = flt
			break
		}
		for _, e := range traceEvents {
			writeFile(filepath.Join(dir, "events", e, "filter"), "0")
		}
	}
	writeFile(filepath.Join(dir, "tracing_on"), "1")
	for _, e := range traceEvents {
		p := filepath.Join(dir, "events", e, "enable")
		if err := writeFile(p, "1"); err != nil || readTrim(p) != "1" {
			return fail(fmt.Errorf("cannot enable the trace event %s: %v", e, err))
		}
		k.events = append(k.events, e)
	}
	fd, err := syscall.Open(filepath.Join(dir, "trace_pipe"), syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fail(fmt.Errorf("cannot open the trace: %v", err))
	}
	// In this order Go leaves the waiting to tracePipe.
	k.pipeF = os.NewFile(uintptr(fd), "trace_pipe")
	if err := syscall.SetNonblock(fd, true); err != nil {
		return fail(fmt.Errorf("cannot read the trace: %v", err))
	}
	if k.markF, err = os.OpenFile(filepath.Join(dir, "trace_marker"), os.O_WRONLY, 0); err != nil {
		return fail(err)
	}
	return k, nil
}

func (k *tracefsInstance) remaps(from []devNum) error {
	var l []string
	for _, d := range from {
		l = append(l, fmt.Sprintf("old_dev == %d", uint64(d.major)<<20|uint64(d.minor))) // the kernel's own form
	}
	flt := strings.Join(l, " || ")
	if k.filter != "" {
		flt = "(" + flt + ") && " + k.filter
	}
	p := filepath.Join(k.dir, "events", remapEvent, "filter")
	if writeFile(p, flt) != nil {
		writeFile(p, "0") // then all of them: only more lines to read
	}
	p = filepath.Join(k.dir, "events", remapEvent, "enable")
	if err := writeFile(p, "1"); err != nil || readTrim(p) != "1" {
		return fmt.Errorf("cannot enable the trace event %s: %v", remapEvent, err)
	}
	for _, e := range k.events {
		if e == remapEvent {
			return nil
		}
	}
	k.events = append(k.events, remapEvent)
	return nil
}

func (k *tracefsInstance) pipe() io.Reader { return tracePipe{k.pipeF} }

// tracePipe waits for the trace on the thread that reads it. A file of os.Open
// is waited for by Go, with one of its other threads, which have the agent's low
// priority. And a read that waits by itself looks only every 100 ms on 3.10.
type tracePipe struct{ f *os.File }

func (p tracePipe) Read(b []byte) (int, error) {
	for {
		n, err := p.f.Read(b)
		if !errors.Is(err, syscall.EAGAIN) {
			return n, err
		}
		c, err := p.f.SyscallConn()
		if err != nil {
			return 0, err
		}
		// A second at the most: the file may have been closed meanwhile.
		err = c.Control(func(fd uintptr) {
			ev := struct {
				fd              int32
				events, revents int16
			}{int32(fd), 1, 0} // POLLIN
			ts := syscall.NsecToTimespec(int64(time.Second))
			syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&ev)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
		})
		if err != nil {
			return 0, err
		}
	}
}

func (k *tracefsInstance) mark(msg ...string) error {
	_, err := k.markF.WriteString(strings.Join(msg, "\n") + "\n")
	return err
}

func (k *tracefsInstance) cpuStats(only []bool) ([]cpuStat, error) {
	k.statMu.Lock()
	defer k.statMu.Unlock()
	if k.statF == nil {
		f, err := openCPUStats(filepath.Join(k.dir, "per_cpu"))
		if err != nil {
			return nil, err
		}
		k.statF = f
	}
	return readCPUStats(k.statF, only)
}

// startKB: the buffer of each CPU at the start, 8 MiB. On a machine with many of
// them that is much, but it is there that a few do all the writing: so as much
// of it as stays below 1/256 of the memory and 1/32 of what is free, and no less
// than 64 MiB for all or 1 MiB for each. Until 2026-12-24 it was those 64 MiB, and
// a machine with 64 CPUs lost its record first.
func startKB(cpus, total, free int) int {
	kb := total / 256 / cpus
	if n := free / 32 / cpus; kb > n {
		kb = n
	}
	if n := 64 << 10 / cpus; kb < n {
		kb = n
	}
	if kb < 1<<10 {
		kb = 1 << 10
	}
	if kb > 8<<10 {
		kb = 8 << 10
	}
	return kb
}

// growMostKB: the largest buffer of one CPU: what the busiest writers seen
// (140,000 writes a second) fill in half a second.
const growMostKB = 32 << 10

// largerKB is a buffer up to four times as large as kb: every loss costs a compare
// of whole disks. The machine's memory is its programs': all buffers together
// take a sixty-fourth of it at the most, and what is added an eighth of what is
// free. 0: what there is room for is not worth it.
func largerKB(kb, cpus int, meminfo string) int {
	total, free := memKB(meminfo)
	n := 4 * kb
	for _, most := range []int{growMostKB, total / 64 / cpus, kb + free/8/cpus} {
		if n > most {
			n = most
		}
	}
	if n < 2*kb {
		return 0
	}
	return n
}

// grow makes the buffer larger. tried: the kernel was asked, and may have recorded
// nothing meanwhile.
func (k *tracefsInstance) grow() (kb int, tried bool) {
	cpus, err := k.cpuStats(nil)
	if err != nil || len(cpus) == 0 {
		return 0, false
	}
	if kb = largerKB(k.kb, len(cpus), filepath.Join(k.proc, "meminfo")); kb == 0 {
		return 0, false
	}
	if writeFile(filepath.Join(k.dir, "buffer_size_kb"), strconv.Itoa(kb)) != nil {
		return 0, true // the kernel had no memory for it
	}
	k.kb = kb
	return kb, true
}

// memKB: the machine's memory, and what is available of it (free, on a kernel
// that does not say: before 3.14). Of a 32-bit kernel the low part, less than 1 GiB:
// it takes its buffers from there, and ends programs when that is used up.
func memKB(meminfo string) (total, free int) {
	b, _ := os.ReadFile(meminfo)
	v := map[string]int{}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 1 {
			v[f[0]], _ = strconv.Atoi(f[1])
		}
	}
	if low := v["LowTotal:"]; low > 0 {
		return low, v["LowFree:"]
	}
	if a, ok := v["MemAvailable:"]; ok {
		return v["MemTotal:"], a
	}
	return v["MemTotal:"], v["MemFree:"]
}

func (k *tracefsInstance) old() bool { return false }

func (k *tracefsInstance) describe() string {
	f := "reads filtered by the agent"
	if k.filter != "" {
		f = "reads filtered by the kernel (" + k.filter + ")"
	}
	return fmt.Sprintf("tracing instance %s, events %s, %s", k.dir, strings.Join(k.events, " "), f)
}

func (k *tracefsInstance) close() error {
	for _, e := range k.events {
		writeFile(filepath.Join(k.dir, "events", e, "enable"), "0")
	}
	writeFile(filepath.Join(k.dir, "tracing_on"), "0")
	if k.markF != nil {
		k.markF.Close()
	}
	if k.pipeF != nil {
		k.pipeF.Close()
	}
	k.statMu.Lock()
	for _, f := range k.statF {
		f.Close()
	}
	k.statF = nil
	k.statMu.Unlock()
	var err error
	for i := 0; i < 20; i++ {
		if err = syscall.Rmdir(k.dir); err == nil || err == syscall.ENOENT {
			err = nil
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if k.mounted != "" {
		syscall.Unmount(k.mounted, 0)
	}
	if err != nil {
		return fmt.Errorf("cannot remove the tracing instance %s: %v", k.dir, err)
	}
	return nil
}

// openCPUStats opens per_cpu/cpu*/stats of an instance, in CPU order.
func openCPUStats(dir string) ([]*os.File, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var cpus []int
	for _, e := range ents {
		if n, err := strconv.Atoi(strings.TrimPrefix(e.Name(), "cpu")); err == nil && strings.HasPrefix(e.Name(), "cpu") {
			cpus = append(cpus, n)
		}
	}
	if len(cpus) == 0 {
		return nil, errors.New("no per-CPU statistics")
	}
	sort.Ints(cpus)
	out := make([]*os.File, 0, len(cpus))
	for _, c := range cpus {
		f, err := os.Open(filepath.Join(dir, "cpu"+strconv.Itoa(c), "stats"))
		if err != nil {
			for _, o := range out {
				o.Close()
			}
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// readCPUStats reads them as they are now, those named in only (nil: all): the
// kernel writes the text anew for every read from the start.
func readCPUStats(files []*os.File, only []bool) ([]cpuStat, error) {
	buf := make([]byte, 4096)
	out := make([]cpuStat, len(files))
	for i, f := range files {
		if only != nil && !only[i] {
			continue
		}
		n, err := f.ReadAt(buf, 0)
		if err != nil && err != io.EOF {
			return nil, err
		}
		st, err := parseCPUStats(string(buf[:n]))
		if err != nil {
			return nil, fmt.Errorf("%s: %v", filepath.Base(filepath.Dir(f.Name())), err)
		}
		out[i] = st
	}
	return out, nil
}
