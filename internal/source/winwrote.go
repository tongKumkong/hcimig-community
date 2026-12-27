package source

import (
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// Which programs of a Windows have written, and the service each belongs to
// (writers.go). Windows counts for every process the bytes it has handed over to
// be written. That holds what goes to another program as well, and not what a
// program writes through a file it has mapped into its memory.

// writerSteady: how long a program without a service has to run before it is
// named. A scheduled task that ends within minutes is not there at the final copy.
const writerSteady = 10 * time.Minute

// notDataWindows: services that write and hold no application's data. The last one
// closes the databases of SQL Server for the shadow copy: it has to run then.
var notDataWindows = []string{"hcimig*", "vmtools", "vgauthservice", "qemu-ga", "windefend", "wdnissvc", "sense", "mdcoresvc", "msmpsvc", "edgeupdate*", "gupdate*", "googleupdate*", "clicktorunsvc", "sqlwriter"}

// winPrograms is what one look at a Windows finds.
type winPrograms struct {
	procs    map[uint32]proc
	services map[uint32][]string // as servicesByPID returns them
	windows  string              // the folder of Windows itself
	offered  []string            // the services of the roles found here: named also when they are a part of Windows
	serving  map[string]bool     // the programs in a person's session that serve others, in small letters

	started func(pid uint32) (at int64, ok bool) // in units of 100 ns
	wrote   func(pid uint32) uint64
	file    func(pid uint32) string  // "" where Windows does not say it
	maker   func(file string) string // the same
	session func(pid uint32) uint32
	canStop func(service string) bool
}

// look finds the programs that have written. now: in units of 100 ns.
func (w winPrograms) look(now int64) []wrote {
	pidOf := map[string]uint32{}
	for pid, names := range w.services {
		for _, n := range names {
			pidOf[n] = pid
		}
	}
	serviceOf := serviceFinder(w.procs, onlyService(w.services), w.started)
	ofWindows := func(pid uint32) bool { return ofWindows(w.file(pid), w.windows, w.maker) }
	var out []wrote
	for pid, p := range w.procs {
		name, bytes := strings.ToLower(p.name), w.wrote(pid)
		at, ok := w.started(pid)
		if !ok || bytes < writerLeast || strings.HasPrefix(name, "hcimig") {
			continue
		}
		found := wrote{pid: int(pid), start: at, age: float64(now-at) / 1e7, bytes: bytes, name: p.name}
		of := w.services[pid]
		if s := serviceOf(pid); s != "" {
			of = []string{s}
		}
		if name == "w3wp" { // the web service's: it is started through another one
			of = []string{"W3SVC"}
		}
		for _, s := range of {
			own := ofWindows(pid) && ofWindows(pidOf[s]) && name != "w3wp" && !isOneOf(w.offered, s)
			if !own && !noDataIn(s) && w.canStop(s) {
				found.service = s
				out = append(out, found)
			}
		}
		if len(of) == 0 && found.age >= writerSteady.Seconds() && (w.session(pid) == 0 || w.serving[name]) && !ofWindows(pid) {
			out = append(out, found)
		}
	}
	return out
}

// ofWindows: is this program file a part of the Windows in that folder? One whose file
// Windows does not say ("") counts as such, and so does one there without a maker.
func ofWindows(file, windows string, maker func(file string) string) bool {
	if file == "" || !strings.HasPrefix(strings.ToLower(file), strings.ToLower(windows)+`\`) {
		return file == ""
	}
	m := maker(file)
	return m == "" || strings.Contains(m, "Microsoft")
}

func noDataIn(service string) bool {
	s := strings.ToLower(service)
	for _, p := range notDataWindows {
		if inventory.MatchUnit(p, s) {
			return true
		}
	}
	return strings.Contains(s, "vss") // another program's part in the shadow copy
}
