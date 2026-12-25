package manager

// GET /dl/auto: the agent build that fits the machine asking, so an install
// command is one line that nobody has to edit (old kernels and old Windows
// get the legacy build by themselves).

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/trace"
)

// buildRow is one line of the selection table. A machine whose version is
// at least Min (or Min is empty) gets File, an older one or one whose version
// cannot be read gets Legacy. Legacy is also the fallback when File is
// missing from the dist folder (legacy builds run on new systems too).
type buildRow struct {
	OS, Arch string
	Min      string // "3.2" (Linux kernel) or "10.0" (Windows version); "" = any
	File     string
	Legacy   string
	Label    string // for the console's manual download list
}

// buildTable is the one place that decides which file a machine gets.
var buildTable = []buildRow{
	{OS: "linux", Arch: "amd64", Min: "3.2", File: "hcimig-linux-amd64", Legacy: "hcimig-linux-amd64-legacy", Label: "Linux 64-bit (x86_64)"},
	{OS: "linux", Arch: "386", File: "hcimig-linux-386-legacy", Legacy: "hcimig-linux-386-legacy", Label: "Linux 32-bit (i386/i686)"},
	{OS: "linux", Arch: "arm64", File: "hcimig-linux-arm64", Label: "Linux ARM 64-bit (aarch64)"},
	{OS: "windows", Arch: "amd64", Min: "10.0", File: "hcimig-windows-amd64.exe", Legacy: "hcimig-windows-amd64-legacy.exe", Label: "Windows 64-bit"},
	{OS: "windows", Arch: "386", File: "hcimig-windows-386-legacy.exe", Legacy: "hcimig-windows-386-legacy.exe", Label: "Windows 32-bit"},
}

var archAlias = map[string]string{
	"x86_64": "amd64", "amd64": "amd64", "x64": "amd64", "em64t": "amd64", "ia32e": "amd64",
	"i386": "386", "i486": "386", "i586": "386", "i686": "386", "x86": "386", "386": "386",
	"aarch64": "arm64", "arm64": "arm64", "armv8": "arm64", "armv8l": "arm64",
}

var reVer = regexp.MustCompile(`^\s*(\d+)\.(\d+)`)

// atLeast compares the leading major.minor of v with min; false when v
// cannot be read.
func atLeast(v, min string) bool {
	a, b := reVer.FindStringSubmatch(v), reVer.FindStringSubmatch(min)
	if a == nil || b == nil {
		return false
	}
	am, _ := strconv.Atoi(a[1])
	an, _ := strconv.Atoi(a[2])
	bm, _ := strconv.Atoi(b[1])
	bn, _ := strconv.Atoi(b[2])
	return am > bm || am == bm && an >= bn
}

// linuxTooOld: the agent cannot run on this kernel at all (it needs Linux
// 2.6.32: the legacy build stops at start on anything older, seen on
// CentOS 5.4 with "epollcreate failed with 38"). False when the release
// cannot be read: such a machine gets the legacy build as before.
var reKernel3 = regexp.MustCompile(`^\s*(\d+)\.(\d+)(?:\.(\d+))?`)

func linuxTooOld(kernel string) bool {
	k := reKernel3.FindStringSubmatch(kernel)
	if k == nil {
		return false
	}
	a, _ := strconv.Atoi(k[1])
	b, _ := strconv.Atoi(k[2])
	c, _ := strconv.Atoi(k[3])
	return a < 2 || a == 2 && (b < 6 || b == 6 && c < 32)
}

// tooOldText is what such a machine is told, by /dl/auto and by the
// install command itself (which checks before it downloads anything).
const tooOldText = "this system is older than the agent can run on (it needs Linux 2.6.32 or newer). A VM: in the console choose Add a machine and its platform, and it stays on while it is copied. Any other machine: Add a machine, Powered-off machine, and start it from the boot image"

// pickBuild chooses the file for a machine. ver is the kernel release
// (Linux) or the Windows version. It returns the row too (for the fallback).
func pickBuild(osName, arch, ver string) (string, *buildRow, error) {
	o := strings.ToLower(strings.TrimSpace(osName))
	a := archAlias[strings.ToLower(strings.TrimSpace(arch))]
	if o == "linux" && linuxTooOld(ver) {
		return "", nil, fmt.Errorf("Linux %s: %s", strings.TrimSpace(ver), tooOldText)
	}
	for i := range buildTable {
		r := &buildTable[i]
		if r.OS != o || r.Arch != a {
			continue
		}
		if r.Min == "" || atLeast(ver, r.Min) || r.Legacy == "" {
			return r.File, r, nil
		}
		return r.Legacy, r, nil
	}
	var have []string
	for _, r := range buildTable {
		have = append(have, r.OS+"/"+r.Arch)
	}
	return "", nil, fmt.Errorf("no hcimig build for os=%q arch=%q; builds exist for %s", osName, arch, strings.Join(have, ", "))
}

// hAutoDownload serves /dl/auto?os=linux&arch=x86_64&kernel=3.10.0 or
// ?os=windows&arch=AMD64&ver=6.1.7601. Errors are one plain-text line with
// 404, so "curl -f" fails instead of saving a page as the program.
func (m *Manager) hAutoDownload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	osName, arch := q.Get("os"), q.Get("arch")
	ver := q.Get("kernel")
	if ver == "" {
		ver = q.Get("ver")
	}
	clip := func(s string) string {
		if len(s) > 64 {
			s = s[:64]
		}
		return s
	}
	f := trace.F{"remote": r.RemoteAddr, "os": clip(osName), "arch": clip(arch), "version": clip(ver), "public": isPublicReq(r)}
	// Nobody signs in for this route: one event per address and outcome a
	// minute, the requests in between counted, so a flood of requests
	// cannot push the manager's own record out of its log files.
	event := func(lvl, outcome, msg string) {
		log, supp := m.guard.shouldLog("dl-auto-"+outcome, hostOf(r.RemoteAddr))
		if !log {
			return
		}
		if supp > 0 {
			f["suppressed_before"] = supp
			msg += fmt.Sprintf(" (and %d more such requests from this address in the last minute)", supp)
		}
		m.tr.Event(lvl, "download", msg, f)
	}
	name, row, err := pickBuild(osName, arch, ver)
	if err == nil {
		if _, serr := os.Stat(filepath.Join(m.cfg.DistDir, name)); serr != nil {
			if row.Legacy != "" && row.Legacy != name {
				if _, lerr := os.Stat(filepath.Join(m.cfg.DistDir, row.Legacy)); lerr == nil {
					f["wanted"], f["fallback"] = name, true
					event(trace.Warn, "fallback", fmt.Sprintf("%s is not in the dist folder; serving %s (it runs there too)", name, row.Legacy))
					delete(f, "suppressed_before")
					name = row.Legacy
				} else {
					err = fmt.Errorf("%s (and %s) are not in the manager's dist folder", name, row.Legacy)
				}
			} else {
				err = fmt.Errorf("%s is not in the manager's dist folder", name)
			}
		}
	}
	if err != nil {
		f["error"] = err.Error()
		event(trace.Warn, "refused", "automatic download refused: "+err.Error())
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintln(w, "hcimig: "+err.Error())
		return
	}
	f["served"] = name
	// An agent that updates itself fetches it here too (Go's own client):
	// nobody waits for that one to sign in.
	if r.Method == http.MethodGet && !strings.HasPrefix(r.UserAgent(), "Go-http-client/") {
		m.fetches.asked(hostOf(r.RemoteAddr), true, m.now())
	}
	event(trace.Info, "served", fmt.Sprintf("%s downloaded %s (asked os=%s arch=%s version=%s)", r.RemoteAddr, name, clip(osName), clip(arch), clip(ver)))
	w.Header().Set("X-Hcimig-File", name)
	// The program's checksum: a self-update (an agent, the Hyper-V host
	// service) checks its download against it before it puts it in place.
	if sum := buildSumOf(filepath.Join(m.cfg.DistDir, name)); sum != "" {
		w.Header().Set(BuildSumHeader, sum)
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	pubDownloadDeadline(w, r, filepath.Join(m.cfg.DistDir, name))
	http.ServeFile(w, r, filepath.Join(m.cfg.DistDir, name))
}

// fetchLog remembers for a quarter of an hour which addresses fetched the
// program: what the page with an install command says while it waits.
// Nobody signs in for the download, so there is one entry per address and
// the oldest gives way.
type fetchLog struct {
	mu   sync.Mutex
	from map[string]programFetch
}

// programFetch is one of them. Waits: an install command fetched it and no
// machine has signed in from that address since.
type programFetch struct {
	IP    string    `json:"ip"`
	At    time.Time `json:"at"`
	Waits bool      `json:"waits,omitempty"`
}

const (
	fetchKept = 15 * time.Minute
	fetchMost = 256
)

func (l *fetchLog) asked(ip string, waits bool, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.from == nil {
		l.from = map[string]programFetch{}
	}
	if _, ok := l.from[ip]; !ok && len(l.from) >= fetchMost {
		oldest := ""
		for k, f := range l.from {
			if oldest == "" || f.At.Before(l.from[oldest].At) {
				oldest = k
			}
		}
		delete(l.from, oldest)
	}
	l.from[ip] = programFetch{IP: ip, At: now.UTC().Truncate(time.Second), Waits: waits}
}

// signedIn: a machine enrolled from this address.
func (l *fetchLog) signedIn(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f, ok := l.from[ip]; ok {
		f.Waits = false
		l.from[ip] = f
	}
}

// list: those of the last quarter of an hour, the newest first.
func (l *fetchLog) list(now time.Time) []programFetch {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []programFetch{}
	for k, f := range l.from {
		if now.Sub(f.At) > fetchKept {
			delete(l.from, k)
			continue
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].At.After(out[j].At) || out[i].At.Equal(out[j].At) && out[i].IP < out[j].IP
	})
	return out
}

// downloadsView lists every build for a manual download (the fallback for
// a system that cannot fetch the program itself). base is the URL root.
func downloadsView(base string) []map[string]string {
	out := []map[string]string{}
	seen := map[string]bool{}
	add := func(r buildRow, file, label string) {
		if file == "" || seen[file] {
			return
		}
		seen[file] = true
		id := strings.TrimSuffix(strings.TrimPrefix(file, "hcimig-"), ".exe")
		out = append(out, map[string]string{"id": id, "os": r.OS, "label": label, "url": base + "/dl/" + file})
	}
	for _, r := range buildTable {
		if r.Min != "" {
			what := "kernel"
			if r.OS == "windows" {
				what = "Windows 10 / Server 2016 or newer"
				add(r, r.File, r.Label+" ("+what+")")
				add(r, r.Legacy, r.Label+" (Windows 7, Server 2008 R2 – 2012 R2)")
				continue
			}
			add(r, r.File, r.Label+" ("+what+" "+r.Min+" or newer)")
			add(r, r.Legacy, r.Label+" (older "+what+", e.g. RHEL/CentOS 6)")
			continue
		}
		add(r, r.File, r.Label)
	}
	return out
}

// BuildSumHeader: /dl/auto's header with the SHA-256 of the program served.
const BuildSumHeader = "X-Hcimig-Sha256"

// buildSums caches the SHA-256 of the dist files by size and time, so the
// install command is built without reading the builds each time.
var buildSums struct {
	sync.Mutex
	m map[string]buildSum
}

type buildSum struct {
	size int64
	mod  time.Time
	sum  string
}

// buildSumsFor: the SHA-256 of every build for osName ("linux", "windows")
// /dl/auto can serve from dir (the install commands check the download
// against them).
func buildSumsFor(dir, osName string) []string {
	buildSums.Lock()
	defer buildSums.Unlock()
	if buildSums.m == nil {
		buildSums.m = map[string]buildSum{}
	}
	var out []string
	seen := map[string]bool{}
	for _, r := range buildTable {
		for _, name := range []string{r.File, r.Legacy} {
			if r.OS != osName || name == "" || seen[name] {
				continue
			}
			seen[name] = true
			if sum := buildSumLocked(filepath.Join(dir, name)); sum != "" {
				out = append(out, sum)
			}
		}
	}
	return out
}

// buildSumOf: the SHA-256 of one dist file ("" when it cannot be read).
func buildSumOf(p string) string {
	buildSums.Lock()
	defer buildSums.Unlock()
	if buildSums.m == nil {
		buildSums.m = map[string]buildSum{}
	}
	return buildSumLocked(p)
}

// buildSumLocked: buildSumOf with buildSums held.
func buildSumLocked(p string) string {
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	c, ok := buildSums.m[p]
	if !ok || c.size != st.Size() || !c.mod.Equal(st.ModTime()) {
		f, err := os.Open(p)
		if err != nil {
			return ""
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return ""
		}
		c = buildSum{size: st.Size(), mod: st.ModTime(), sum: hex.EncodeToString(h.Sum(nil))}
		buildSums.m[p] = c
	}
	return c.sum
}
