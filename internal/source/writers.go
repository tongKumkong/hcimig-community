package source

// Which programs write to this machine's disks, and the service each belongs
// to.
//
// A person who wants a database closed for the final copy has to name its
// service (job setting stop_services). hcimig knows a few databases by name
// (inventory/roles.go) and there are hundreds: so the names are offered by
// what the system counts for every process, whatever the product is. They
// are only offered; nothing is stopped because it writes.
//
// Linux (/proc/<pid>/io, below) and Windows (winwrote.go) say how much a process
// has written since it started. The first look gives the average since then, each
// later one what came in between; nothing waits for a second look. What is told
// changes only when it is another order of size, so an agent does not send its
// inventory every five minutes because a rate moved.

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
)

const (
	// writerLeast: what a program has written since it started before it is
	// worth a line.
	writerLeast = 1 << 20
	// writersMost: how many are told.
	writersMost = 6
	// writersEvery: looks closer together than this say nothing new.
	writersEvery = time.Minute
	// userHZ: the unit of a process's start time in /proc/<pid>/stat.
	userHZ = 100
)

// notData: services that write on every machine and hold no application's
// data; stopping them for a copy helps nobody.
var notData = []string{"hcimig*", "systemd-*", "user@*", "getty@*", "init", "rsyslog", "syslog", "syslog-ng", "auditd", "ssh", "sshd", "cron", "crond", "atd", "dbus", "dbus-broker",
	"polkit", "NetworkManager", "chronyd", "ntpd", "ntp", "snapd", "packagekit", "apt-daily*", "unattended-upgrades", "dnf-*", "yum-cron", "tuned", "udev", "multipathd", "iscsid", "lvm2-*",
	"qemu-guest-agent", "open-vm-tools", "vmtoolsd", "vmware-tools", "logrotate", "man-db", "mlocate-updatedb", "plocate-updatedb", "sysstat*"}

// wrote is a program that has written, as one look finds it.
type wrote struct {
	pid     int
	start   int64   // a process number is used again: the start tells them apart
	age     float64 // seconds since the start
	bytes   uint64  // since the start
	name    string
	service string // "": none
}

// writersLook keeps the last look, for the rates of the next.
type writersLook struct {
	mu   sync.Mutex
	at   time.Time
	last map[int]wrote
	told map[string]int64 // the rate last told, by service or program
	out  []inventory.Writer
}

var localWriters writersLook

// take makes the list from what a look finds, at most every writersEvery.
func (w *writersLook) take(now time.Time, look func() []wrote) []inventory.Writer {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.last != nil && now.Sub(w.at) < writersEvery {
		return w.out
	}
	type sum struct {
		w    inventory.Writer
		rate float64
		by   map[string]uint64
	}
	sums, seen := map[string]*sum{}, map[int]wrote{}
	for _, p := range look() {
		seen[p.pid] = p
		bytes, seconds := p.bytes, p.age
		if was, ok := w.last[p.pid]; ok && was.start == p.start && p.bytes >= was.bytes {
			bytes, seconds = p.bytes-was.bytes, 0
		}
		if w.last != nil {
			seconds = math.Max(seconds, now.Sub(w.at).Seconds())
		}
		key := p.service
		if key == "" {
			key = "program " + p.name
		}
		s := sums[key]
		if s == nil {
			s = &sum{w: inventory.Writer{Service: p.service}, by: map[string]uint64{}}
			sums[key] = s
		}
		s.rate += float64(bytes) / math.Max(seconds, 1)
		s.by[p.name] += p.bytes
	}
	told := map[string]int64{}
	var out []inventory.Writer
	for key, s := range sums {
		var most uint64
		for n, b := range s.by {
			if b > most || b == most && n < s.w.Program {
				most, s.w.Program = b, n
			}
		}
		s.w.PerSec = roundRate(s.rate, w.told[key])
		told[key] = s.w.PerSec
		out = append(out, s.w)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Service != "") != (b.Service != "") {
			return a.Service != "" // what can be stopped first
		}
		if a.PerSec != b.PerSec {
			return a.PerSec > b.PerSec
		}
		return a.Service+a.Program < b.Service+b.Program
	})
	if len(out) > writersMost {
		out = out[:writersMost]
	}
	w.at, w.last, w.told, w.out = now, seen, told, out
	return out
}

// procWrites: the programs of the Linux below root ("/": this machine).
func procWrites(root string) []wrote {
	var out []wrote
	up, _ := strconv.ParseFloat(strings.Fields(readSmall(filepath.Join(root, "proc/uptime")) + " 0")[0], 64)
	dirs, _ := filepath.Glob(filepath.Join(root, "proc/[0-9]*"))
	for _, d := range dirs {
		pid, err := strconv.Atoi(filepath.Base(d))
		if err != nil {
			continue
		}
		bytes := ioWrote(readSmall(filepath.Join(d, "io")))
		if bytes < writerLeast {
			continue
		}
		name, start := procStat(readSmall(filepath.Join(d, "stat")))
		if name == "" || strings.HasPrefix(name, "hcimig") || readSmall(filepath.Join(d, "cmdline")) == "" {
			continue // gone meanwhile, this program, or the kernel's own
		}
		svc := cgroupService(readSmall(filepath.Join(d, "cgroup")))
		if svc == dockerService && liveRestore(root) {
			svc = ""
		} else if svc == "" {
			svc = initScriptOf(root, name)
		}
		if !skipWriter(svc) {
			out = append(out, wrote{pid: pid, start: start, age: up - float64(start)/userHZ, bytes: bytes, name: name, service: svc})
		}
	}
	return out
}

// rates: how a rate is told (under the first: 0).
var rates = []int64{1 << 10, 10 << 10, 100 << 10, 1 << 20, 10 << 20, 100 << 20, 1 << 30}

// roundRate is the last of rates that this one reaches, or the one told
// before while that is still about right.
func roundRate(rate float64, before int64) int64 {
	if b := float64(before); before > 0 && rate > b/10 && rate < b*10 {
		return before
	}
	var out int64
	for _, r := range rates {
		if rate >= float64(r) {
			out = r
		}
	}
	return out
}

func skipWriter(svc string) bool {
	b := strings.TrimSuffix(svc, ".service")
	for _, p := range notData {
		if b != "" && inventory.MatchUnit(p, b) {
			return true
		}
	}
	return false
}

func readSmall(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

// ioWrote reads write_bytes off /proc/<pid>/io: what went to a file system
// on a disk (a tmpfs is not counted).
func ioWrote(text string) uint64 {
	for _, l := range strings.Split(text, "\n") {
		if v := strings.TrimPrefix(l, "write_bytes:"); v != l {
			n, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			return n
		}
	}
	return 0
}

// procStat reads a program's name and its start off /proc/<pid>/stat. The
// name stands in brackets and can hold blanks and brackets itself.
func procStat(text string) (name string, start int64) {
	i, k := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
	if i < 0 || k < i {
		return "", 0
	}
	f := strings.Fields(text[k+1:]) // from field 3 on
	if len(f) < 20 {
		return "", 0
	}
	start, _ = strconv.ParseInt(f[19], 10, 64)
	return text[i+1 : k], start
}

// cgroupService: the systemd service a process belongs to, from
// /proc/<pid>/cgroup ("" for a person's session, a container that no service
// of its own runs, or a system without systemd).
func cgroupService(text string) string {
	path := ""
	for _, l := range strings.Split(text, "\n") {
		f := strings.SplitN(l, ":", 3)
		if len(f) != 3 {
			continue
		}
		if f[1] == "name=systemd" {
			path = f[2]
			break
		}
		if f[0] == "0" && f[1] == "" {
			path = f[2]
		}
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for _, p := range parts {
		switch {
		case strings.HasSuffix(p, ".slice"):
			if strings.HasPrefix(p, "kubepods") {
				return "" // kubelet stops, its containers run on
			}
		case strings.HasSuffix(p, ".service"):
			if strings.HasPrefix(p, "user@") {
				return ""
			}
			return p
		case p == "docker" || strings.HasPrefix(p, "docker-"):
			return dockerService
		default:
			return ""
		}
	}
	return ""
}

// dockerService: stopping it stops its containers, unless it is set to leave them
// running (liveRestore).
const dockerService = "docker.service"

func liveRestore(root string) bool {
	return liveRestoreOn.MatchString(readSmall(filepath.Join(root, "etc/docker/daemon.json")))
}

var liveRestoreOn = regexp.MustCompile(`"live-restore"\s*:\s*true`)

// cgroupUnit: the same, or the login the process was started from
// ("session-4.scope").
func cgroupUnit(text string) string {
	if s := cgroupService(text); s != "" {
		return s
	}
	for _, p := range strings.FieldsFunc(text, func(r rune) bool { return r == '/' || r == '\n' }) {
		if strings.HasPrefix(p, "session-") && strings.HasSuffix(p, ".scope") {
			return p
		}
	}
	return ""
}

// initScriptOf: the init script or Upstart job that a program goes by, on a
// system without systemd ("" when none is named like it).
func initScriptOf(root, program string) string {
	if _, err := os.Stat(filepath.Join(root, "run/systemd/system")); err == nil {
		return ""
	}
	names := []string{program, strings.TrimSuffix(program, "d")}
	if len(program) > 4 {
		more, _ := filepath.Glob(filepath.Join(root, "etc/init.d", globQuote(program)+"*")) // postgres: postgresql-9.4
		for _, m := range more {
			names = append(names, filepath.Base(m))
		}
	}
	for _, n := range names {
		if n == "" || strings.ContainsAny(n, "/ ") {
			continue
		}
		for _, p := range []string{"etc/init.d/" + n, "etc/init/" + n + ".conf"} {
			if st, err := os.Stat(filepath.Join(root, p)); err == nil && !st.IsDir() {
				return n
			}
		}
	}
	return ""
}

func globQuote(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(s)
}

// stopCandidates: the services a person is offered to stop before the final
// copy: those that write, and those of a database found here that has
// written too little to be seen.
func stopCandidates(ws []inventory.Writer, roles []inventory.Role) []string {
	var out []string
	for _, w := range ws {
		if w.Service != "" {
			out = append(out, w.Service)
		}
	}
	n := len(out)
	for _, r := range roles {
		seen := false
		for _, s := range out[:n] {
			seen = seen || inventory.UnitOfRole(r.Kind, s)
		}
		for _, s := range r.Stop {
			if !seen && !isOneOf(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// isOneOf: Windows does not tell capitals from small letters in a service's name.
func isOneOf(names []string, name string) bool {
	for _, n := range names {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}
