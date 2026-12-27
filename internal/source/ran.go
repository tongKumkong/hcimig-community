package source

// Which services of this machine's own programs run now, for its new VM.
//
// A migration is a restart. What somebody once started by hand is not there after
// it (byhand.go), and a service that starts with the system can fail on the new VM,
// because its licence, its device or its share is not there. Of one that serves a
// port the check after the cutover sees that. One that only calls others, or works
// for the programs of its own machine, nobody missed before its users did.
//
// So the agent lists them when the final copy begins. The new system starts those
// that are set to start by hand, and says which of them all do not run there
// (cmd/hcimig-report, services.go). Left out is what belongs to the system itself,
// to the old platform or to a device of the old machine: that is not on the new VM
// on purpose, or nobody looks after it.

import (
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// ranMost: how many are told to the new system.
const ranMost = 100

// ran is a service that runs now.
type ran struct {
	name  string
	since int64 // when it was started, for the order
	hand  bool  // it is set to start by hand, and nothing else starts it
}

// ranLong: it has run for an hour, or for half the time since the machine was
// started. Others come and go.
func ranLong(age, up time.Duration) bool { return age >= byHandAge || up > 0 && 2*age >= up }

// byStart puts them into the order in which they were started.
func byStart(l []ran) []ran {
	sort.Slice(l, func(i, k int) bool {
		return l[i].since < l[k].since || l[i].since == l[k].since && l[i].name < l[k].name
	})
	return l
}

// parted: those that start with the system, and those set to start by hand.
func parted(l []ran, cluster bool) (auto, hand []string) {
	for _, r := range byStart(l) {
		switch {
		case !r.hand && len(auto) < ranMost:
			auto = append(auto, r.name)
		case r.hand && !cluster && len(hand) < byHandMost: // (a cluster starts its own)
			hand = append(hand, r.name)
		}
	}
	return auto, hand
}

// deviceMakers: who makes servers, their cards and controllers, power supplies and
// virtual machines. A service of theirs looks after one of those, and the new VM has
// it not.
var deviceMakers = []string{"dell", "hewlett", "hp inc", "hpe", "lenovo", "super micro", "vmware", "nutanix", "red hat", "sangfor", "intel", "advanced micro", "nvidia", "matrox", "realtek",
	"broadcom", "lsi ", "avago", "adaptec", "microsemi", "qlogic", "emulex", "marvell", "mellanox", "american power", "schneider electric", "eaton", "cyber power"}

func makesDevices(maker string) bool {
	m := strings.ToLower(maker) + " "
	for _, w := range deviceMakers {
		if strings.HasPrefix(m, w) {
			return true
		}
	}
	return false
}

// winRan is one look at the services of a Windows.
type winRan struct {
	services map[uint32][]string                          // as servicesByPID returns them
	look     func(name string) (start uint32, event bool) // its start type, and whether an event starts it
	needed   func(name string) bool                       // does one that starts with Windows depend on it?
	started  func(pid uint32) (at int64, ok bool)         // in units of 100 ns
	own      func(pid uint32) bool                        // is its program neither a part of Windows nor for a device?
}

// list finds them. stopped: those that hcimig itself stopped for this final copy.
func (w winRan) list(now int64, up time.Duration, stopped []string) (out []ran) {
	const auto, manual = 2, 3
	add := func(n string, at int64) {
		if strings.ContainsAny(n, ";\r\n") { // (the list goes to the new system with a ";" between them)
			return
		}
		start, event := w.look(n)
		if hand := start == manual && !w.needed(n); !event && (hand || start == auto) {
			out = append(out, ran{n, at, hand})
		}
	}
	for _, n := range stopped {
		add(n, 0)
	}
	for pid, l := range w.services {
		at, ok := w.started(pid)
		if !ok || !ranLong(time.Duration(now-at)*100, up) {
			continue
		}
		for _, n := range l {
			if !noDataIn(n) && w.own(pid) {
				add(n, at)
			}
		}
	}
	return byStart(out)
}

// ofDevices: the units of a Linux that look after the machine, its devices or the
// platform under it.
var ofDevices = []string{"smartd", "smartmontools", "mcelog", "rasdaemon", "ipmi*", "openipmi", "lm*sensors", "fancontrol", "hddtemp", "rngd", "rng-tools*", "irqbalance", "thermald", "kdump", "kdump-tools",
	"microcode", "nvidia*", "vgauth*", "hv-*", "hyperv*", "hypervkvpd", "hypervvssd", "xe-*", "waagent", "walinuxagent", "google-guest-*", "google-osconfig-*", "amazon-ssm-*", "oracle-cloud-*", "lldpad", "fcoe", "dataeng", "dsm_*", "instsvcdrv", "srvadmin*", "hp-*", "hpe*", "hp_*", "amsd*", "smad", "cpqscsi*", "cpqide*"}

// ofSystem: these the system starts when they are needed, whatever they are set to.
var ofSystem = []string{"hcimig*", "systemd-*", "user@*", "user-runtime-dir@*", "getty@*", "serial-getty@*"}

func oneOf(unit string, patterns []string) bool {
	b := strings.TrimSuffix(unit, ".service")
	for _, p := range patterns {
		if inventory.MatchUnit(p, b) {
			return true
		}
	}
	return false
}

// unitsRun finds the services that run below root on a Linux with systemd. show asks
// it. stopped: those that hcimig itself stopped for this final copy.
func unitsRun(root string, show func(args ...string) string, up time.Duration, stopped []string) (out []ran) {
	was, ask := map[string]bool{}, []string{}
	for _, n := range stopped {
		if strings.HasSuffix(n, ".service") {
			was[n] = true
			ask = append(ask, n)
		}
	}
	for _, l := range strings.Split(show("list-units", "--type=service", "--state=active", "--no-legend", "--no-pager", "--plain"), "\n") {
		for _, n := range strings.Fields(l) { // (an old systemd puts a mark before the name)
			if strings.HasSuffix(n, ".service") {
				if !was[n] && !oneOf(n, ofSystem) && !oneOf(n, ofDevices) {
					ask = append(ask, n)
				}
				break
			}
		}
	}
	if len(ask) == 0 {
		return nil
	}
	bus := busStarts(root)
next:
	for _, p := range unitsShown(show, []string{"Names", "SubState", "ActiveEnterTimestampMonotonic"}, ask) {
		n := p["Id"]
		at, _ := strconv.ParseInt(p["ActiveEnterTimestampMonotonic"], 10, 64) // in microseconds since the machine was started
		if !was[n] && !ranLong(up-time.Duration(at)*time.Microsecond, up) || n == "" {
			continue
		}
		r := ran{name: n, since: at, hand: !startsWithSystem(p)}
		if was[n] {
			r.since = 0
		}
		if !r.hand {
			// One that is enabled, or an init script. Not the system's own
			// (writers.go), and not one that has done its work and ended.
			enabled := strings.HasPrefix(p["UnitFileState"], "enabled") || p["SourcePath"] != ""
			if enabled && (was[n] || p["SubState"] == "running") && !skipWriter(n) {
				out = append(out, r)
			}
			continue
		}
		if !startable(p) {
			continue
		}
		for _, name := range append(strings.Fields(p["Names"]), n) {
			if bus[name] {
				continue next // whoever needs it has it started
			}
		}
		out = append(out, r)
	}
	return byStart(out)
}

// startable: this unit is there after a restart too, to be started. One of
// systemd-run is not, nor one whose file is gone.
func startable(p map[string]string) bool {
	s := p["UnitFileState"]
	return s != "transient" && (s != "" || p["SourcePath"] != "")
}

// busStarts: the units that D-Bus starts for whoever asks for them.
func busStarts(root string) map[string]bool {
	out := map[string]bool{}
	for _, d := range []string{"usr/share", "usr/local/share", "etc"} {
		files, _ := filepath.Glob(filepath.Join(root, d, "dbus-1/system-services/*.service"))
		for _, f := range files {
			for _, l := range strings.Split(readSmall(f), "\n") {
				if k, v, ok := strings.Cut(l, "="); ok && strings.TrimSpace(k) == "SystemdService" {
					out[strings.TrimSpace(v)] = true
				}
			}
		}
	}
	return out
}
