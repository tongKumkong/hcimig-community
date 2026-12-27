package source

// What a system starts by itself at certain times (inventory.Scheduled), read from its files: the
// timers of systemd and the cron tables of a Linux, the scheduled tasks of a Windows. The same for
// the running system and for one whose disk is mounted somewhere. Nothing is started or changed.
//
// Told is what somebody set up on this machine. What came with the system or one of its packages
// (rotating logs, looking for updates, checking a RAID set) starts again another day, and nobody
// waits for it: it is left out by where it lies and by what it runs, not by a list of names. Not
// told, because their hour does not show without asking the system's packages: scripts that
// somebody put into /etc/cron.daily and the like.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/schedule"
)

// scheduledWait: so long the inventory waits for these files.
const scheduledWait = 5 * time.Second

var scheduledSeen lastRead[*inventory.Scheduled]

// LinuxScheduled: that of the Linux at root. show asks its systemd how long they ran; nil: it does
// not run.
func LinuxScheduled(root string, show func(args ...string) string, now time.Time) *inventory.Scheduled {
	return inventory.CleanScheduled(&inventory.Scheduled{Zone: linuxZone(root, now), Jobs: append(timersBelow(root, show), cronBelow(root)...)})
}

// timersBelow: the timers that start with the system and that somebody wrote for it: their files are
// in /etc, not where packages put theirs.
func timersBelow(root string, show func(args ...string) string) (out []inventory.ScheduledJob) {
	const etc = "/etc/systemd/system/"
	seen, units := map[string]bool{}, map[string]int{}
	links, _ := filepath.Glob(filepath.Join(root, etc, "*.*/*.timer")) // *.wants, *.requires
	for _, l := range links {
		name := filepath.Base(l)
		if seen[name] || strings.HasPrefix(name, "hcimig") {
			continue
		}
		seen[name] = true
		file := InRoot(root, etc+name, false)
		if at := strings.IndexByte(name, '@'); file == "" && at > 0 { // one of a template
			file = InRoot(root, etc+name[:at+1]+".timer", false)
		}
		if in, err := filepath.Rel(root, file); file == "" || err != nil || strings.HasPrefix(in, "usr/lib/") || strings.HasPrefix(in, "lib/") {
			continue
		}
		text := settingsIn(file)
		more, _ := filepath.Glob(filepath.Join(root, etc, name+".d", "*.conf"))
		for _, f := range more {
			text += "\n" + settingsIn(f)
		}
		j := inventory.ScheduledJob{Name: strings.TrimSuffix(name, ".timer")}
		var starts string
		if j.Times, j.CatchesUp, starts = schedule.Timer(text); len(j.Times) == 0 {
			continue
		}
		if starts == "" {
			starts = j.Name + ".service"
		}
		units[starts] = len(out)
		out = append(out, j)
	}
	if show == nil || len(units) == 0 {
		return out
	}
	args := []string{"show", "-p", "Id", "-p", "InactiveExitTimestampMonotonic", "-p", "InactiveEnterTimestampMonotonic", "--"}
	for u := range units {
		args = append(args, u)
	}
	for _, b := range strings.Split(show(args...), "\n\n") {
		p := map[string]string{}
		for _, l := range strings.Split(b, "\n") {
			k, v, _ := strings.Cut(l, "=")
			p[k] = strings.TrimSpace(v)
		}
		began, _ := strconv.ParseInt(p["InactiveExitTimestampMonotonic"], 10, 64) // in microseconds
		ended, _ := strconv.ParseInt(p["InactiveEnterTimestampMonotonic"], 10, 64)
		if i, ok := units[p["Id"]]; ok && began > 0 && ended > began {
			out[i].TookS = (ended - began + 999999) / 1e6
		}
	}
	return out
}

// settingsIn: a small file with settings, "" for a large one or none.
func settingsIn(p string) string {
	if st, err := os.Stat(p); p == "" || err != nil || !st.Mode().IsRegular() || st.Size() > 256<<10 {
		return ""
	}
	return readSmall(p)
}

// cronBelow: what its cron tables start, where a cron starts with the system.
func cronBelow(root string) (out []inventory.ScheduledJob) {
	runs := false
	for _, p := range []string{"etc/systemd/system/*.wants/*cron*.service", "etc/rc[2-5].d/S*cron*", "etc/rc.d/rc[2-5].d/S*cron*", "etc/init/*cron*.conf", "etc/runlevels/default/*cron*"} {
		l, _ := filepath.Glob(filepath.Join(root, p))
		runs = runs || len(l) > 0
	}
	if !runs {
		return nil
	}
	by := map[string]int{}
	add := func(l schedule.Line) {
		name := schedule.NameOf(l.Command)
		if i, ok := by[name]; ok { // more than one line for it
			out[i].Times = append(out[i].Times, l.Times)
		} else if name != "" {
			by[name] = len(out)
			out = append(out, inventory.ScheduledJob{Name: name, Times: []inventory.JobTimes{l.Times}})
		}
	}
	for _, l := range schedule.Table(settingsIn(InRoot(root, "/etc/crontab", false)), true) {
		if !schedule.Housekeeping(l.Command) {
			add(l)
		}
	}
	var packaged map[string]bool
	for _, f := range tablesIn(InRoot(root, "/etc/cron.d", false)) {
		n := filepath.Base(f)
		if n[0] == '.' || strings.HasSuffix(n, "~") || strings.Contains(n, ".rpm") || strings.Contains(n, ".dpkg-") {
			continue // cron does not read these
		}
		for _, l := range schedule.Table(settingsIn(f), true) {
			if schedule.Housekeeping(l.Command) {
				continue
			}
			if packaged == nil {
				packaged = ofPackages(root, "/etc/cron.d/")
			}
			if !packaged["/etc/cron.d/"+n] {
				add(l)
			}
		}
	}
	// The tables of its users: Debian, SUSE, Red Hat, Alpine.
	read := map[string]bool{}
	for _, d := range []string{"/var/spool/cron/crontabs", "/var/spool/cron/tabs", "/var/spool/cron", "/etc/crontabs"} {
		dir := InRoot(root, d, false)
		if read[dir] {
			continue
		}
		read[dir] = true
		for _, f := range tablesIn(dir) {
			for _, l := range schedule.Table(settingsIn(f), false) {
				if !strings.Contains(l.Command, "run-parts") {
					add(l)
				}
			}
		}
	}
	return out
}

func tablesIn(dir string) (out []string) {
	if dir == "" {
		return nil
	}
	l, _ := os.ReadDir(dir)
	for _, e := range l {
		if e.Type().IsRegular() {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// ofPackages: the files below dir that a package of a Debian brought. Its lists are text files; the
// database of an RPM system is not read.
func ofPackages(root, dir string) map[string]bool {
	out := map[string]bool{}
	lists, _ := filepath.Glob(filepath.Join(root, "var/lib/dpkg/info/*.conffiles"))
	for _, f := range lists {
		for _, l := range strings.Split(settingsIn(f), "\n") {
			if l, _, _ = strings.Cut(strings.TrimSpace(l), " "); strings.HasPrefix(l, dir) {
				out[l] = true
			}
		}
	}
	return out
}

// linuxZone: the clock of the Linux at root.
func linuxZone(root string, now time.Time) string {
	if to, err := os.Readlink(filepath.Join(root, "etc/localtime")); err == nil {
		if _, name, ok := strings.Cut(filepath.ToSlash(to), "zoneinfo/"); ok {
			return strings.TrimPrefix(name, "posix/")
		}
	}
	b, err := os.ReadFile(InRoot(root, "/etc/localtime", false))
	if err != nil {
		return "UTC" // as its programs take it
	}
	l, err := time.LoadLocationFromTZData("", b)
	if err != nil {
		return ""
	}
	return now.In(l).Format("-07:00")
}

const taskCache = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Schedule\TaskCache`

// WindowsScheduled: that of the Windows whose tasks lie in dir (System32\Tasks) and whose registry is
// r. runs: whether a service runs; nil: this Windows does not.
func WindowsScheduled(dir string, r inventory.Registry, runs func(service string) bool, now time.Time) *inventory.Scheduled {
	bias := r.Value(`SYSTEM\CurrentControlSet\Control\TimeZoneInformation`, "ActiveTimeBias") // minutes to UTC
	if len(bias) != 4 {
		return nil
	}
	l := time.FixedZone("", -60*int(int32(uint32(bias[0])|uint32(bias[1])<<8|uint32(bias[2])<<16|uint32(bias[3])<<24)))
	out := &inventory.Scheduled{Zone: now.In(l).Format("-07:00")}
	left := 1000 // tasks and folders; a damaged registry can lead in a circle
	var walk func(in string)
	walk = func(in string) {
		for _, n := range r.Keys(taskCache + `\Tree` + in) {
			if left--; left < 0 || in == "" && strings.EqualFold(n, "Microsoft") { // Windows' own
				continue
			}
			p := in + `\` + n
			walk(p)
			id := inventory.RegText(r.Value(taskCache+`\Tree`+p, "Id"))
			if id == "" || strings.HasPrefix(strings.ToLower(n), "hcimig") {
				continue
			}
			ts, later, updates := schedule.Task(n, []byte(settingsIn(InRoot(dir, strings.ReplaceAll(p, `\`, "/"), true))), now, l)
			if len(ts) > 0 && !(later && updates) { // a program that is brought up to date some other time
				out.Jobs = append(out.Jobs, inventory.ScheduledJob{Name: n, Times: ts, CatchesUp: later, TookS: schedule.Took(r.Value(taskCache+`\Tasks\`+id, "DynamicInfo"))})
			}
		}
	}
	walk("")
	// The jobs of a SQL Server Agent are in its database.
	const services = `SYSTEM\CurrentControlSet\Services`
	for _, n := range r.Keys(services) {
		agent, inst, named := strings.Cut(n, "$")
		if !strings.EqualFold(n, "SQLSERVERAGENT") && !(named && strings.EqualFold(agent, "SQLAgent")) {
			continue
		}
		if start := r.Value(services+`\`+n, "Start"); runs != nil && runs(n) || runs == nil && len(start) == 4 && start[0] == 2 {
			j := inventory.ScheduledJob{Name: "SQL Server Agent", Elsewhere: true}
			if named {
				j.Name += " (" + inst + ")"
			}
			out.Jobs = append(out.Jobs, j)
		}
	}
	return inventory.CleanScheduled(out)
}
