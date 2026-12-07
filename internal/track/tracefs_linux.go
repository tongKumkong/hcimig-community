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
	"syscall"
	"time"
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
	root, mounted, err := findTracefs(cfg)
	if err != nil {
		return nil, err
	}
	k, err := openInstance(root, cfg, readTrim(filepath.Join(cfg.Proc, "sys/kernel/osrelease")))
	if err != nil {
		if mounted != "" {
			syscall.Unmount(mounted, 0)
		}
		return nil, err
	}
	k.mounted = mounted
	t := newTracker(cfg, k, boot)
	if err := t.ping(3 * time.Second); err != nil {
		t.Close()
		return nil, err
	}
	return t, nil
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

// tracefsInstance is the real kernel side: a directory under
// <tracefs>/instances.
type tracefsInstance struct {
	dir     string
	pipeF   *os.File
	markF   *os.File
	events  []string // event directories enabled
	filter  string   // the kernel filter that took, "" = reads filtered here
	mounted string
}

// traceEvents are enabled in the instance. block_bio_queue sees every write
// as it is handed to a disk (with partition I/O already moved to the whole
// disk), block_rq_complete sees it again when it is done.
var traceEvents = []string{"block/block_bio_queue", "block/block_rq_complete"}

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
	k := &tracefsInstance{dir: dir}
	fail := func(err error) (*tracefsInstance, error) {
		k.close()
		return nil, err
	}
	kb := cfg.BufferKB
	if kb <= 0 {
		kb = 64 << 10 / runtime.NumCPU()
		if kb > 8192 {
			kb = 8192
		}
		if kb < 1024 {
			kb = 1024
		}
	}
	if err := writeFile(filepath.Join(dir, "buffer_size_kb"), strconv.Itoa(kb)); err != nil {
		return fail(fmt.Errorf("cannot size the trace buffer: %v", err))
	}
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
	var err error
	if k.pipeF, err = os.Open(filepath.Join(dir, "trace_pipe")); err != nil {
		return fail(err)
	}
	if k.markF, err = os.OpenFile(filepath.Join(dir, "trace_marker"), os.O_WRONLY, 0); err != nil {
		return fail(err)
	}
	return k, nil
}

func (k *tracefsInstance) pipe() io.Reader { return k.pipeF }

func (k *tracefsInstance) mark(msg string) error {
	_, err := k.markF.WriteString(msg + "\n")
	return err
}

func (k *tracefsInstance) cpuStats() ([]cpuStat, error) {
	return readCPUStats(filepath.Join(k.dir, "per_cpu"))
}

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

// readCPUStats reads per_cpu/cpu*/stats of an instance, in CPU order.
func readCPUStats(dir string) ([]cpuStat, error) {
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
	out := make([]cpuStat, 0, len(cpus))
	for _, c := range cpus {
		b, err := os.ReadFile(filepath.Join(dir, "cpu"+strconv.Itoa(c), "stats"))
		if err != nil {
			return nil, err
		}
		st, err := parseCPUStats(string(b))
		if err != nil {
			return nil, fmt.Errorf("cpu%d: %v", c, err)
		}
		out = append(out, st)
	}
	return out, nil
}
