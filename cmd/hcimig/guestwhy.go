package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"hcimig/internal/hive"
	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/source"
)

// guestWhyMain: what the disks of a new VM that does not start say about that. The boot
// image asks it when it only looks (probe-guest with HCIMIG_PROBE_WHY).
//
//	hcimig guest-why --task FILE [--dev DEVICE] [--update] ROOT [CLASS: DRIVER ...]
//	hcimig guest-why --task FILE --none [DEVICE REASON ...]
//
// ROOT: where the system's disk DEVICE is mounted, read-only. --update, CLASS: DRIVER: what
// probe-guest read of a Windows: it waits for a restart to finish an update, and what stands
// in front of its disks and is gone. --none: no system was found, and these file systems
// could not be opened. FILE: the manager's answer that says what to look for, as hcimig role
// kept it. Prints whyFacts as JSON. Nothing is written.
func guestWhyMain(args []string) {
	fs := flag.NewFlagSet("guest-why", flag.ExitOnError)
	file := fs.String("task", "", "the manager's answer")
	dev := fs.String("dev", "", "the device that is mounted at ROOT")
	update := fs.Bool("update", false, "the Windows at ROOT waits for a restart to finish an update")
	none := fs.Bool("none", false, "no system was found on the disks")
	fs.Parse(args)
	task, err := readLookTask(*file)
	if err != nil || fs.NArg() == 0 && !*none {
		fmt.Fprintln(os.Stderr, "usage: hcimig guest-why --task FILE [--dev DEVICE] [--update] ROOT [CLASS: DRIVER ...] | --none [DEVICE REASON ...]")
		os.Exit(2)
	}
	json.NewEncoder(os.Stdout).Encode(guestWhy(whyAsked{task: task, none: *none, dev: *dev, update: *update, args: fs.Args(), run: runTool}))
}

// whyAsked is what guest-why is asked.
type whyAsked struct {
	task         manager.LookTask
	none, update bool
	dev          string
	args         []string
	run          tool
}

// readLookTask reads the manager's answer as role.go kept it.
func readLookTask(file string) (manager.LookTask, error) {
	var a manager.RoleAnswer
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &a)
	}
	if err != nil || a.Look == nil {
		return manager.LookTask{}, fmt.Errorf("the manager's answer cannot be read: %v", err)
	}
	return *a.Look, nil
}

// whyFacts is what was found on the disk: parts of a manager.LookReport.
type whyFacts struct {
	Found   []manager.LookFound `json:"found,omitempty"`
	Log     string              `json:"log,omitempty"`
	LogFrom string              `json:"log_from,omitempty"`
	Bus     string              `json:"bus,omitempty"`
}

func (w *whyFacts) add(code string, args ...string) {
	f := manager.LookFound{Code: code, Args: map[string]string{}}
	for i := 0; i+1 < len(args); i += 2 {
		f.Args[args[i]] = args[i+1]
	}
	w.Found = append(w.Found, f)
}

// tool runs a program of the boot image and gives what it printed, at most the first toolMost
// bytes; "" when it could not be run.
type tool func(name string, args ...string) string

const toolMost = 4 << 20

func runTool(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	var out bytes.Buffer
	c.Stdout = &firstBytes{w: &out, left: toolMost}
	c.Run()
	return out.String()
}

// firstBytes takes the first bytes and then refuses: the program that writes them ends.
type firstBytes struct {
	w    io.Writer
	left int
}

func (f *firstBytes) Write(b []byte) (int, error) {
	if len(b) > f.left {
		n, _ := f.w.Write(b[:f.left])
		f.left = 0
		return n, io.ErrShortWrite
	}
	f.left -= len(b)
	return f.w.Write(b)
}

// Whether a start of the system was that of the new VM is told by when it began: what the
// source wrote last can be newer than the new VM's start, where the source's clock is ahead,
// but the source began long before.
const (
	// whySlack: what the times may be off by all the same (hcimig role has corrected the
	// manager's by the clock of this VM).
	whySlack = 2 * time.Minute
	// whyUnsure: a start in this time before the new VM's can be the source's, which was
	// restarted for the migration, or the new VM's with a wrong clock. Nothing is said of it.
	whyUnsure = 24 * time.Hour
	// repairSlack: Windows' repair system takes the clock of the VM for the time of its own
	// time zone, which is not that of the Windows it repairs.
	repairSlack = 16 * time.Hour
	// unrunAfter: how long after its start a Windows has begun hcimig's script, slow ones too.
	unrunAfter = 5 * time.Minute
	whyClock   = "2006-01-02 15:04 UTC"
	whyLines   = 40
	fullMB     = 50 // with less room than this on its disk a system does not do much
)

func whyTime(t time.Time) string { return t.UTC().Format(whyClock) }

func guestWhy(a whyAsked) (w whyFacts) {
	disks := blockDevices(a.run)
	have := 0
	for _, d := range disks {
		if d.Type == "disk" && d.Tran != "usb" && !strings.HasPrefix(d.Label, "HCIMIG") && !notADisk.MatchString(d.Name) {
			have++
		}
	}
	if len(disks) > 0 && have < a.task.Disks {
		w.add("disks", "have", fmt.Sprint(have), "want", fmt.Sprint(a.task.Disks))
	}
	if a.none {
		w.noSystem(disks, a.args)
		return w
	}
	root := a.args[0]
	// The second line of df: the room in KB is the fourth word.
	if l := strings.Split(a.run("df", "-Pk", root), "\n"); len(l) > 1 {
		if f := strings.Fields(l[1]); len(f) > 3 {
			if kb, err := strconv.ParseInt(f[3], 10, 64); err == nil && kb < fullMB<<10 {
				where := "/"
				if windowsAt(root) != "" {
					where = "C:"
				}
				w.add("full", "free", fmt.Sprint(kb>>10), "where", where)
			}
		}
	}
	if win := windowsAt(root); win != "" {
		w.windows(root, win, a)
	} else {
		w.linux(root, disks, a)
	}
	return w
}

// notADisk: what lsblk calls a disk and is none.
var notADisk = regexp.MustCompile(`^/dev/(fd|zram|ram|loop)`)

func windowsAt(root string) string {
	for _, d := range []string{"/Windows", "/WINNT"} {
		if win := source.InRoot(root, d, true); win != "" && source.InRoot(win, "/System32/config", true) != "" {
			return win
		}
	}
	return ""
}

// noSystem: neither Windows nor Linux was found. closed: a file system that could not be
// opened, and why, in turns.
func (w *whyFacts) noSystem(disks []blockDevice, closed []string) {
	for _, d := range disks {
		switch d.Fstype {
		case "BitLocker":
			w.add("bitlocker")
			return
		case "crypto_LUKS":
			w.add("luks", "dev", d.Name)
			return
		}
	}
	for i := 0; i+1 < len(closed); i += 2 {
		w.add("unread", "dev", closed[i], "why", closed[i+1])
	}
	if len(closed) == 0 {
		w.add("no-system")
	}
}

// ---------------------------------------------------------------------------
// Windows

type stopSeen struct {
	code string // "0x7B"
	at   time.Time
}

func (w *whyFacts) windows(root, win string, a whyAsked) {
	since := a.task.Since
	from := since.Add(-whySlack)
	ev := windowsEvents(win, from)
	stops := ev.stops
	dumps := []string{source.InRoot(root, "/pagefile.sys", true), source.InRoot(win, "/MEMORY.DMP", true)}
	mini, _ := filepath.Glob(filepath.Join(source.InRoot(win, "/Minidump", true), "*.[dD][mM][pP]"))
	for _, f := range append(dumps, mini...) {
		if s := dumpStop(f); s.code != "" {
			stops = append(stops, s)
		}
	}
	last := stopSeen{}
	for _, s := range stops {
		// The new VM's: since it was started, or after all else that this Windows wrote down.
		if (s.at.After(from) || !ev.last.IsZero() && s.at.After(ev.last)) && s.at.After(last.at) {
			last = s
		}
	}
	if last.code != "" {
		w.add("stop", "code", last.code, "at", whyTime(last.at))
	}
	repaired := false
	if trail := source.InRoot(win, "/System32/LogFiles/Srt/SrtTrail.txt", true); trail != "" && changed(trail).After(since.Add(-repairSlack)) {
		code, cause, words := repairTrail(readText(trail, 256<<10))
		if code != "" && code != last.code {
			w.add("stop-undated", "code", code)
		} else if cause != "" && code == "" {
			w.add("repair", "cause", cause)
		}
		if repaired = words != ""; repaired {
			w.Log, w.LogFrom = words, "SrtTrail.txt"
		}
	}
	// hcimig's scripts for the first start: only the new Windows runs them.
	newest, at := "", from.Add(-whyUnsure)
	logs, _ := filepath.Glob(filepath.Join(source.InRoot(win, "/Temp", true), "hcimig-*.log"))
	for _, f := range logs {
		if t := changed(f); t.After(at) {
			newest, at = f, t
		}
	}
	if newest != "" {
		text := lastLines(readText(newest, 256<<10), whyLines)
		if l := lastLines(text, 1); l != "" {
			w.add("first-start", "line", filepath.Base(newest)+": "+l)
		}
		if w.Log == "" {
			w.Log, w.LogFrom = text, filepath.Base(newest)
		}
	}
	began := ev.start.After(from)
	if a.update {
		w.add("update")
	}
	if !began && newest == "" {
		for _, f := range a.args[1:] { // "disks: name"
			if class, driver, ok := strings.Cut(f, ": "); ok {
				w.add("filter", "class", class, "driver", driver)
			}
		}
	}
	waits := source.InRoot(win, "/Temp/hcimig-firstboot/hcimig-run.cmd", true) != ""
	switch {
	case last.code != "" || repaired: // that says more than how far it came
	case began:
		w.add("ran-windows", "to", whyTime(ev.last))
		// The script takes itself away when it has run, and writes from its first line on.
		if waits && newest == "" && ev.last.Sub(ev.start) >= unrunAfter {
			w.add("unrun")
		}
	case newest == "" && !ev.last.IsZero() && (waits || ev.start.Before(from.Add(-whyUnsure))):
		w.add("mute-windows")
	}
	config := source.InRoot(win, "/System32/config", true)
	w.Bus = lastBus(&diskRegistry{dir: config, hives: map[string]*hive.Tree{}}, from)
}

// lastBus: what the new VM's Windows had its disk on when it ran last, "virtio" or "ide": the
// one that its registry noted a device of last, when that was since from; "": it does not say.
func lastBus(r inventory.Dated, from time.Time) (bus string) {
	const arrived = `\Properties\{83da6326-97a6-4088-9453-a1923f573b29}\0066` // Windows 8 and later
	for _, b := range []struct {
		bus, key string
		is       *regexp.Regexp
	}{
		{"virtio", `SYSTEM\CurrentControlSet\Enum\PCI`, regexp.MustCompile(`(?i)^VEN_1AF4&DEV_(1001|1042)`)},
		{"ide", `SYSTEM\CurrentControlSet\Enum\IDE`, regexp.MustCompile(`(?i)^Disk`)},
	} {
		for _, dev := range r.Keys(b.key) {
			if !b.is.MatchString(dev) {
				continue
			}
			for _, inst := range r.Keys(b.key + `\` + dev) {
				k := b.key + `\` + dev + `\` + inst
				for _, at := range []uint64{r.Written(k), r.Written(k + arrived)} {
					if t := fileTime(at); t.After(from) {
						from, bus = t, b.bus
					}
				}
			}
		}
	}
	return bus
}

// A crash dump begins with "PAGE" and "DUMP" (32 bit) or "DU64". It stands at the head of
// the page file until the next start of Windows makes a file of it. Where the header has
// the stop code and the time of the stop, in 100 ns since 1601:
const (
	dump32Code, dump32Time = 0x28, 0xFC0
	dump64Code, dump64Time = 0x38, 0xFA8
)

func dumpStop(file string) (s stopSeen) {
	f, err := os.Open(file)
	if file == "" || err != nil {
		return s
	}
	defer f.Close()
	b := make([]byte, 4096)
	if _, err := io.ReadFull(f, b); err != nil {
		return s
	}
	code, at := 0, 0
	switch string(b[:8]) {
	case "PAGEDUMP":
		code, at = dump32Code, dump32Time
	case "PAGEDU64":
		code, at = dump64Code, dump64Time
	default:
		return s
	}
	return stopSeen{fmt.Sprintf("0x%X", binary.LittleEndian.Uint32(b[code:])), fileTime(binary.LittleEndian.Uint64(b[at:]))}
}

func fileTime(n uint64) time.Time {
	const to1970 = 116444736000000000
	if n < to1970 || n > to1970+1<<62 {
		return time.Time{}
	}
	n -= to1970
	return time.Unix(int64(n/1e7), int64(n%1e7)*100)
}

// events is what the System log says.
type events struct {
	last  time.Time // of its newest entry; zero: the log cannot be read
	start time.Time // Windows began last then; zero: longer ago than was read
	stops []stopSeen
}

type event struct {
	n    uint64
	at   time.Time
	body []byte
}

// windowsEvents reads the end of the System event log, back to whyUnsure before from.
func windowsEvents(win string, from time.Time) (e events) {
	var l []event
	if f := source.InRoot(win, "/System32/winevt/Logs/System.evtx", true); f != "" {
		l = evtxTail(f, from.Add(-whyUnsure))
	} else if f := source.InRoot(win, "/System32/config/SysEvent.Evt", true); f != "" {
		l = evtTail(readTail(f, 16<<20))
	}
	sort.Slice(l, func(a, b int) bool { return l[a].n < l[b].n })
	for _, x := range l {
		e.last = x.at
		words := latin(x.body)
		if startEvent.MatchString(words) {
			e.start = x.at
		}
		if m := stopEvent.FindStringSubmatch(words); m != nil {
			e.stops = append(e.stops, stopSeen{"0x" + strings.ToUpper(strings.TrimLeft(m[1], "0")), x.at})
		}
	}
	return e
}

// What Windows writes at every start: its version, with this in front of the build (event
// 6009), and after a stop its code (event 1001): "0x0000007e (0xffffffffc0000005, ...)".
var (
	startEvent = regexp.MustCompile(`(Multi|Uni)processor (Free|Checked)`)
	stopEvent  = regexp.MustCompile(`0x([0-9a-fA-F]{8}) \(0x[0-9a-fA-F]+, 0x`)
)

// latin: the plain letters in texts of UTF-16, which may begin at an even or an odd place.
func latin(b []byte) string {
	var out strings.Builder
	for _, from := range []int{0, 1} {
		for i := from; i+1 < len(b); i += 2 {
			if b[i+1] == 0 && b[i] >= ' ' && b[i] < 0x7F {
				out.WriteByte(b[i])
			} else {
				out.WriteByte('\n')
			}
		}
	}
	return out.String()
}

const evtxChunk = 64 << 10

// evtxTail: the newest entries of an event log of Windows Vista and later: a head of 4 KB,
// then chunks of 64 KB with their entries from byte 512 on. The chunks are used in turn:
// the newest is the one with the highest entry number. Read from there back to from.
func evtxTail(file string, from time.Time) (out []event) {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	type chunk struct {
		at    int64
		first event
	}
	var l []chunk
	head := make([]byte, 24)
	for at := int64(4096); ; at += evtxChunk {
		if _, err := f.ReadAt(head, at+512); err != nil {
			break
		}
		if e, _ := evtxEntry(head); !e.at.IsZero() {
			l = append(l, chunk{at, e})
		}
	}
	sort.Slice(l, func(a, b int) bool { return l[a].first.n > l[b].first.n })
	b := make([]byte, evtxChunk)
	for i, c := range l {
		n, _ := f.ReadAt(b, c.at)
		prev := c.first.n
		for p := 512; p+24 <= n; {
			e, size := evtxEntry(b[p:n])
			if size == 0 || e.n < prev { // what follows is from an earlier use of the chunk
				break
			}
			e.body = append([]byte(nil), e.body...)
			out, prev, p = append(out, e), e.n, p+size
		}
		if i == 64 || c.first.at.Before(from) {
			break
		}
	}
	return out
}

func evtxEntry(b []byte) (e event, size int) {
	if len(b) < 24 || string(b[:4]) != "**\x00\x00" {
		return e, 0
	}
	size = int(binary.LittleEndian.Uint32(b[4:]))
	e.n, e.at = binary.LittleEndian.Uint64(b[8:]), fileTime(binary.LittleEndian.Uint64(b[16:]))
	if size < 24 || size > evtxChunk || e.at.IsZero() {
		return event{}, 0
	}
	if size <= len(b) {
		e.body = b[24:size]
	}
	return e, size
}

// evtTail: the entries of an event log of Windows XP and Server 2003: length, "LfLe",
// number, time in seconds since 1970.
func evtTail(b []byte) (out []event) {
	for p := 0; ; {
		i := bytes.Index(b[p:], []byte("LfLe"))
		if i < 0 {
			return out
		}
		p += i
		if p >= 4 && p+12 <= len(b) {
			size := int(binary.LittleEndian.Uint32(b[p-4:]))
			if size >= 56 && size < evtxChunk && p-4+size <= len(b) { // the head of the file has 48
				out = append(out, event{uint64(binary.LittleEndian.Uint32(b[p+4:])), time.Unix(int64(binary.LittleEndian.Uint32(b[p+8:])), 0), b[p+12 : p-4+size]})
			}
		}
		p += 4
	}
}

var (
	trailCode  = regexp.MustCompile(`(?i)bugcheck ([0-9a-f]{1,8})\. Parameters`)
	trailCause = regexp.MustCompile(`(?is)Root cause found:\s*-{3,}\s*(.+?)\r?\n\s*\r?\n`)
)

// repairTrail reads what Windows' automatic repair wrote down: the stop code it met, or
// the cause that it found, and that part of its log. The newest repair is the last.
func repairTrail(s string) (code, cause, said string) {
	all := trailCause.FindAllStringSubmatchIndex(s+"\n\n", -1)
	if len(all) == 0 {
		return "", "", ""
	}
	m := all[len(all)-1]
	cause = strings.Join(strings.Fields((s + "\n\n")[m[2]:m[3]]), " ")
	if c := trailCode.FindStringSubmatch(cause); c != nil {
		code = "0x" + strings.ToUpper(strings.TrimLeft(c[1], "0"))
	}
	return code, strings.TrimSuffix(cause, "."), lastLines(s, whyLines)
}

// ---------------------------------------------------------------------------
// Linux

// blockDevice is one of what lsblk lists.
type blockDevice struct {
	Name, Type, Fstype, UUID, Label, Partuuid, Partlabel, Tran string
}

func blockDevices(run tool) []blockDevice {
	var in struct{ Blockdevices []blockDevice }
	json.Unmarshal([]byte(run("lsblk", "-Jlpo", "NAME,TYPE,FSTYPE,UUID,LABEL,PARTUUID,PARTLABEL,TRAN")), &in)
	return in.Blockdevices
}

var (
	logStopped = regexp.MustCompile(`Timed out waiting for device|Failed to mount |Dependency failed for |Failed to start File System Check|UNEXPECTED INCONSISTENCY`)
	logHelp    = regexp.MustCompile(`(?i)(emergency|rescue) (mode|shell)|(emergency|rescue)\.(target|service)`)
	logUp      = regexp.MustCompile(`Reached target.*(Multi-User|multi-user|Graphical Interface|graphical)`)
	logDone    = regexp.MustCompile(`Startup finished in`) // said at the end of a start into the repair shell too
	logMount   = regexp.MustCompile(`Failed to mount (?:\S+\.mount - )?(/.*?)\.?$`)
	mountSaid  = regexp.MustCompile(`mount\[[0-9]+\]: mount: (.+)$`)
)

func (w *whyFacts) linux(root string, disks []blockDevice, a whyAsked) {
	tab := fstab(root)
	defer openLogs(root, tab, disks, a.run)()
	since := a.task.Since
	from := since.Add(-whySlack)

	b := lastBoot(root, a.run)
	began := b.at.After(from)
	last, cause, help, up, done := time.Time{}, "", "", false, false
	if began {
		for _, l := range strings.Split(b.text, "\n") {
			if t := b.stamp(l); t.After(last) {
				last = t
			}
			switch {
			case logUp.MatchString(l):
				cause, help, up = "", "", true // what it said before did not keep it
			case logDone.MatchString(l):
				done = true
			case cause == "" && logStopped.MatchString(l):
				cause = l
			case help == "" && logHelp.MatchString(l):
				help = l
			}
		}
		up = up || done && help == ""
		if up {
			cause = ""
		}
		w.Log, w.LogFrom = logWith(b.text, cause), b.name
	}
	if !up {
		w.missing(root, tab, disks, a.task.Virtio)
		w.passphrases(root, disks)
		if help != "" {
			if cause != "" {
				help = cause
			}
			if !w.failedMounts(b.text, tab) {
				w.add("stopped", "line", afterStamp(help))
			}
		}
		for _, d := range disks {
			if strings.HasPrefix(d.Fstype, "ext") && marksErrors.MatchString(a.run("dumpe2fs", "-h", d.Name)) {
				w.add("damaged", "dev", d.Name, "why", "it has noted errors in itself")
			}
		}
		if source.InRoot(root, "/.autorelabel", false) != "" {
			w.add("relabel")
		}
	}
	first := ""
	if p := source.InRoot(root, "/var/log/hcimig-vmtools.log", false); p != "" && changed(p).After(from.Add(-whyUnsure)) {
		if first = lastLines(readText(p, 64<<10), 1); first != "" {
			w.add("first-start", "line", first)
		}
	}
	touched, seen := time.Time{}, !b.at.IsZero()
	for _, f := range startFiles {
		t := changed(source.InRoot(root, f, false))
		if seen = seen || !t.IsZero(); t.After(since) && t.After(touched) {
			touched = t
		}
	}
	switch {
	case up:
		w.add("ran-linux", "to", whyTime(last))
	case help != "" || first != "": // that says more than how far it came
	case began:
		w.add("log-ends", "to", whyTime(last), "line", afterStamp(lastLines(b.text, 1)))
	case !touched.IsZero():
		w.add("opened", "to", whyTime(touched))
	case seen && b.at.Before(from.Add(-whyUnsure)):
		w.add("mute-linux")
	}
}

// startFiles: what a Linux writes early in every start, once its disk is open, and the
// adaptation does not: the seed of its random numbers, the record of its starts.
var startFiles = []string{"/var/lib/systemd/random-seed", "/var/lib/random-seed", "/var/lib/urandom/random-seed", "/var/log/wtmp", "/var/log/dmesg"}

var marksErrors = regexp.MustCompile(`(?m)^Filesystem state:.*errors`)

// mountLine is a line of /etc/fstab.
type mountLine struct {
	what, where, kind string
	opts              map[string]string
	fsck              bool // it is checked before it is mounted
}

func fstab(root string) (out []mountLine) {
	for _, l := range strings.Split(readText(source.InRoot(root, "/etc/fstab", false), 256<<10), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || strings.HasPrefix(f[0], "#") {
			continue
		}
		m := mountLine{what: strings.ReplaceAll(f[0], `"`, ""), where: strings.ReplaceAll(f[1], `\040`, " "), kind: f[2], opts: map[string]string{}, fsck: len(f) > 5 && f[5] != "0"}
		if len(f) > 3 {
			for _, o := range strings.Split(f[3], ",") {
				k, v, _ := strings.Cut(o, "=")
				m.opts[k] = v
			}
		}
		out = append(out, m)
	}
	return out
}

func (m mountLine) has(opts ...string) bool {
	for _, o := range opts {
		if _, ok := m.opts[o]; ok {
			return true
		}
	}
	return false
}

// openLogs mounts what the system keeps its logs on, when that is a volume of its own, below
// root: read-only and without the journal of the file system, as probe-guest mounts root. It
// returns what takes them out again.
func openLogs(root string, tab []mountLine, disks []blockDevice, run tool) func() {
	var open []string
	for _, where := range []string{"/var", "/var/log", "/var/log/journal"} {
		for _, m := range tab {
			dev, _ := deviceOf(m.what, disks, true)
			at := source.InRoot(root, where, false)
			if m.where != where || dev == "" || at == "" {
				continue
			}
			opts := "ro"
			switch m.kind {
			case "ext3", "ext4":
				opts += ",noload"
			case "xfs":
				opts += ",norecovery"
			case "btrfs":
				opts += ",rescue=nologreplay"
			}
			for _, o := range []string{"subvol", "subvolid"} {
				if v := m.opts[o]; v != "" {
					opts += "," + o + "=" + v
				}
			}
			run("mount", "-t", m.kind, "-o", opts, dev, at)
			open = append(open, at)
		}
	}
	return func() {
		for i := len(open) - 1; i >= 0; i-- {
			run("umount", open[i])
		}
	}
}

// failedMounts names the lines of /etc/fstab that Linux could not carry out at this start,
// each with mount's own words where the log has them. False: there is none.
func (w *whyFacts) failedMounts(text string, tab []mountLine) (any bool) {
	said := map[string]bool{}
	for _, f := range w.Found {
		said[f.Args["where"]] = f.Code == "fstab"
	}
	l := strings.Split(text, "\n")
	for i, line := range l {
		f := logMount.FindStringSubmatch(line)
		if f == nil || said[f[1]] {
			continue
		}
		for _, m := range tab {
			if strings.TrimRight(m.where, "/") != f[1] || m.has("noauto", "nofail", "nobootwait", "_netdev") {
				continue
			}
			why := afterStamp(line)
			for n := i; n >= 0 && n > i-40; n-- {
				if s := mountSaid.FindStringSubmatch(l[n]); s != nil && (strings.Contains(s[1], f[1]) || strings.Contains(s[1], m.what)) {
					why = strings.TrimPrefix(strings.TrimSpace(s[1]), f[1]+": ")
					break
				}
			}
			w.add("mount", "where", m.where, "line", strings.TrimRight(why, ". "))
			any, said[f[1]] = true, true
			break
		}
	}
	return any
}

// logWith: the end of a log. A line further up that says why it stopped is shown too, with
// what stands around it.
func logWith(text, why string) string {
	const head, after = 12, 3
	end := lastLines(text, whyLines)
	i := strings.Index(text, why)
	if why == "" || i < 0 || strings.Contains(end, lastLines(why, 1)) {
		return end
	}
	to := i + len(why)
	for n := 0; n < after && to < len(text); n++ {
		next := strings.IndexByte(text[to+1:], '\n')
		if next < 0 {
			break
		}
		to += 1 + next
	}
	return lastLines(text[:to], head) + "\n[...]\n" + lastLines(text, whyLines-head-1)
}

// bootLog is what a system wrote down of its last start.
type bootLog struct {
	name, text string
	at         time.Time // it began then; zero: there is no such log
	stamp      func(line string) time.Time
}

func lastBoot(root string, run tool) (b bootLog) {
	b.stamp = isoTime
	if dir := source.InRoot(root, "/var/log/journal", false); dir != "" {
		args := []string{"-D", dir, "--boot=-0", "-q", "--no-pager", "-o", "short-iso"}
		b.name, b.text = "journalctl", run("journalctl", args...)
		b.at = isoTime(b.text)
		if len(b.text) >= toolMost { // that was its beginning only
			b.text = run("journalctl", append(args, "-n", "2000")...)
		}
	}
	zone := time.UTC
	if f := source.InRoot(root, "/etc/localtime", false); f != "" {
		if z, err := time.LoadLocationFromTZData("", readTail(f, 1<<20)); err == nil {
			zone = z
		}
	}
	for _, f := range []string{"/var/log/messages", "/var/log/syslog", "/var/log/kern.log"} {
		p := source.InRoot(root, f, false)
		text, wrote := readText(p, 1<<20), changed(p)
		i := strings.LastIndex(text, " Linux version ")
		if i < 0 {
			continue
		}
		stamp := func(l string) time.Time { return syslogTime(l, zone, wrote) }
		text = text[strings.LastIndexByte(text[:i], '\n')+1:]
		if at := stamp(text); at.After(b.at.Add(time.Minute)) {
			b = bootLog{f, text, at, stamp}
		}
	}
	return b
}

// isoTime: the time at the head of a line, as "journalctl -o short-iso" and newer syslogs
// write it.
func isoTime(line string) time.Time {
	stamp := line
	if i := strings.IndexAny(line, " \n"); i >= 0 {
		stamp = line[:i]
	}
	for _, f := range []string{"2006-01-02T15:04:05-0700", time.RFC3339} {
		if t, err := time.Parse(f, stamp); err == nil {
			return t
		}
	}
	return time.Time{}
}

// syslogTime: the same of a syslog that writes "Dec  6 08:01:02", in the system's own time
// zone and without the year: that is the one in which the file was written last.
func syslogTime(line string, zone *time.Location, wrote time.Time) time.Time {
	if t := isoTime(line); !t.IsZero() || len(line) < 15 {
		return t
	}
	t, err := time.ParseInLocation("2006 Jan _2 15:04:05", fmt.Sprint(wrote.In(zone).Year())+" "+line[:15], zone)
	if err != nil {
		return time.Time{}
	}
	if t.After(wrote.Add(whyUnsure)) { // in December, and the file was written in January
		t = t.AddDate(-1, 0, 0)
	}
	return t
}

// afterStamp: a line of a log without its time and the name of the machine.
func afterStamp(line string) string {
	if i := strings.Index(line, "]: "); i >= 0 {
		return strings.TrimSpace(line[i+3:])
	}
	if i := strings.Index(line, ": "); i >= 0 {
		return strings.TrimSpace(line[i+2:])
	}
	return strings.TrimSpace(line)
}

// missing: the file systems without which Linux stops at its start (systemd: emergency mode)
// and that are on no disk of this VM. Those that it starts without are left out, and a name
// that says nothing here. The scripts of older systems stop only where they check a file
// system before they mount it; the mountall of Ubuntu waits as systemd does.
func (w *whyFacts) missing(root string, tab []mountLine, disks []blockDevice, virtio bool) {
	vda, opened, old := false, map[string]bool{}, true
	for _, f := range []string{"/usr/lib/systemd/systemd", "/lib/systemd/systemd", "/sbin/mountall"} {
		old = old && source.InRoot(root, f, false) == ""
	}
	for _, d := range disks {
		vda = vda || strings.HasPrefix(d.Name, "/dev/vd")
	}
	for _, f := range crypttab(root) {
		opened["/dev/mapper/"+f[0]] = true // Linux opens it at its start
	}
	for _, m := range tab {
		if m.kind == "swap" || m.where == "none" || m.where == "/" || opened[m.what] || old && !m.fsck || m.has("noauto", "nofail", "nobootwait", "_netdev", "bind", "x-systemd.automount") {
			continue
		}
		if dev, known := deviceOf(m.what, disks, vda == virtio); known && dev == "" {
			w.add("fstab", "what", m.what, "where", m.where)
		}
	}
}

// deviceOf: the device that /etc/fstab or /etc/crypttab calls so. names: this image has the
// disks under the names that the system will have. "" with known: it is on none of the disks;
// without: that cannot be told here.
func deviceOf(what string, disks []blockDevice, names bool) (dev string, known bool) {
	key, val, ok := strings.Cut(what, "=")
	for _, by := range []string{"uuid", "label", "partuuid", "partlabel"} {
		if v := strings.TrimPrefix(what, "/dev/disk/by-"+by+"/"); v != what {
			key, val, ok = strings.ToUpper(by), strings.ReplaceAll(v, `\x20`, " "), true
		}
	}
	if ok {
		for _, d := range disks {
			have, named := map[string]string{"UUID": d.UUID, "LABEL": d.Label, "PARTUUID": d.Partuuid, "PARTLABEL": d.Partlabel}[key]
			if !named {
				return "", false
			}
			if have != "" && strings.EqualFold(have, val) {
				return d.Name, true
			}
		}
		return "", len(disks) > 0
	}
	p := strings.Split(what, "/")
	if len(p) < 3 || p[0] != "" || p[1] != "dev" || p[2] == "disk" {
		return "", false
	}
	mapped := what
	if len(p) == 4 && p[2] != "mapper" && p[2] != "md" { // /dev/GROUP/VOLUME
		esc := func(s string) string { return strings.ReplaceAll(s, "-", "--") }
		mapped = "/dev/mapper/" + esc(p[2]) + "-" + esc(p[3])
	}
	for _, d := range disks {
		if d.Name == what || d.Name == mapped {
			return d.Name, names || mapped != what || p[2] == "mapper"
		}
	}
	// A set that Linux put together itself can have another number here.
	return "", len(disks) > 0 && !strings.HasPrefix(p[2], "md") && (names || mapped != what || p[2] == "mapper")
}

// crypttab: the lines of /etc/crypttab.
func crypttab(root string) (out [][]string) {
	for _, l := range strings.Split(readText(source.InRoot(root, "/etc/crypttab", false), 64<<10), "\n") {
		if f := strings.Fields(l); len(f) > 1 && !strings.HasPrefix(f[0], "#") {
			out = append(out, f)
		}
	}
	return out
}

// noPassphrase: options of /etc/crypttab with which Linux asks for none at its start.
var noPassphrase = regexp.MustCompile(`(^|,)(noauto|nofail|plain|swap|tmp|tpm2-device=[^,]*)(,|$)`)

// passphrases: encrypted volumes whose passphrase Linux asks for at its start.
func (w *whyFacts) passphrases(root string, disks []blockDevice) {
	for _, f := range crypttab(root) {
		if len(f) > 2 && f[2] != "none" && f[2] != "-" || len(f) > 3 && noPassphrase.MatchString(f[3]) {
			continue
		}
		if dev, _ := deviceOf(f[1], disks, true); dev != "" {
			w.add("luks", "dev", dev)
		}
	}
}

// ---------------------------------------------------------------------------

func changed(file string) time.Time {
	if st, err := os.Stat(file); err == nil && st.Mode().IsRegular() {
		return st.ModTime()
	}
	return time.Time{}
}

// readTail: the last n bytes of a file.
func readTail(file string, n int64) []byte {
	f, err := os.Open(file)
	if file == "" || err != nil {
		return nil
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil
	} else if st.Size() > n {
		f.Seek(st.Size()-n&^1, io.SeekStart) // an even place: the text may be UTF-16
	}
	b, _ := io.ReadAll(io.LimitReader(f, n))
	return b
}

// readText: the end of a text file, also one in UTF-16 as Windows writes them.
func readText(file string, n int64) string {
	b := readTail(file, n)
	if len(b) > 3 && (b[0] == 0xFF && b[1] == 0xFE || b[1] == 0 && b[3] == 0) {
		var u []uint16
		for i := 0; i+1 < len(b); i += 2 {
			u = append(u, binary.LittleEndian.Uint16(b[i:]))
		}
		return strings.TrimPrefix(string(utf16.Decode(u)), "\uFEFF")
	}
	return string(b)
}

// lastLines: the last n lines that say something.
func lastLines(s string, n int) string {
	const long = 180 // of a longer line the beginning
	var out []string
	l := strings.Split(strings.ReplaceAll(s, "\r", ""), "\n")
	for i := len(l) - 1; i >= 0 && len(out) < n; i-- {
		if t := strings.TrimRight(l[i], " \t"); strings.TrimSpace(t) != "" {
			if len(t) > long {
				t = t[:long]
			}
			out = append(out, t)
		}
	}
	for a, b := 0, len(out)-1; a < b; a, b = a+1, b-1 {
		out[a], out[b] = out[b], out[a]
	}
	return strings.Join(out, "\n")
}
