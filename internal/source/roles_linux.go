package source

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// sendsAndTakes: what a database with inventory.LinkBoth does.
const sendsAndTakes = "it sends its changes to another server and takes those of one"

// localRoles: what this Linux is used for where that decides how it may be
// migrated (inventory/roles.go): a database that starts with the system or
// is running now. Nothing is changed and no program is asked anything.
func localRoles([]inventory.Listen) []inventory.Role { return linuxFacts("/").Roles() }

func localWrites(*inventory.Machine) []wrote { return procWrites("/") }

// linuxFacts reads them below root ("/" for the running system): the
// units and init scripts set to start, the names of running processes,
// and whether /etc/oratab names a database.
func linuxFacts(root string) inventory.GuestFacts {
	f := inventory.GuestFacts{Units: startedUnits(root)}
	// What a database is to other servers: one that sends its changes is asked for
	// more than one that takes them.
	partner := func(kind, link, why string) {
		if _, told := f.Partners[kind]; told {
			switch was := f.Links[kind]; {
			case was == inventory.LinkFollows && link == "", was == "" && link == inventory.LinkFollows:
				link, why = inventory.LinkBoth, sendsAndTakes
			case link != "" || was == "" || was == inventory.LinkBoth:
				return
			}
		}
		if f.Partners == nil {
			f.Partners, f.Links = map[string]string{}, map[string]string{}
		}
		if f.Partners[kind], f.Links[kind] = why, link; link == "" {
			delete(f.Links, kind)
		}
	}
	with := func(kind string, more ...string) {
		if f.With == nil {
			f.With = map[string][]string{}
		}
		for _, a := range more {
			if a != "" && !contains(f.With[kind], a) && len(f.With[kind]) < 16 {
				f.With[kind] = append(f.With[kind], a)
			}
		}
	}
	// Running processes (a running system only: an offline look has none).
	pseen, eseen, all := map[string]bool{}, map[string]bool{}, []string(nil)
	var flexnet []string
	comms, _ := filepath.Glob(filepath.Join(root, "proc/[0-9]*/comm"))
	for _, c := range comms {
		b, err := os.ReadFile(c)
		if err != nil {
			continue
		}
		n := strings.TrimSpace(string(b))
		all = append(all, n)
		if inventory.InterestingProc(n) && !pseen[n] {
			pseen[n] = true
			f.Procs = append(f.Procs, n)
		}
		if inventory.InterestingProc(n) && !inventory.LicenceProc(n) {
			// Its unit may have a name of its owner's; Docker's stops its container.
			if u := cgroupService(readSmall(filepath.Join(filepath.Dir(c), "cgroup"))); u != "" && (u != dockerService || !liveRestore(root)) && !eseen[n+" "+u] {
				eseen[n+" "+u] = true
				f.Engines = append(f.Engines, inventory.Engine{Program: n, Service: u})
			}
		}
		if link, why := inventory.OraclePartner(n); why != "" {
			partner(inventory.RoleOracle, link, why)
		}
		if strings.HasPrefix(n, "ora_pmon_") {
			with(inventory.RoleOracle, dialledTo(filepath.Dir(c), oracleAccount(filepath.Dir(c)))...)
		}
		switch n {
		case "lmgrd":
			flexnet = append(flexnet, flexNetProc(filepath.Dir(c))...)
		case "mongod":
			with(inventory.RoleMongo, dialledTo(filepath.Dir(c), "")...)
		case "postgres", "postmaster":
			// Each of its processes says in its command line what it does.
			line, _ := os.ReadFile(filepath.Join(filepath.Dir(c), "cmdline"))
			if link, why := inventory.PartnerProc(string(line)); why != "" {
				partner(inventory.RolePostgres, link, why)
				if with(inventory.RolePostgres, inventory.SenderTo(string(line))); link != "" {
					with(inventory.RolePostgres, dialledTo(filepath.Dir(c), "")...)
				}
			}
		case "mysqld", "mariadbd":
			if link, why := mysqlLink(filepath.Dir(c)); why != "" {
				partner(inventory.RoleMySQL, link, why)
				with(inventory.RoleMySQL, dialledTo(filepath.Dir(c), "")...)
			}
			// It works in its data directory.
			tables, size := oldTables(filepath.Join(filepath.Dir(c), "cwd")+"/", time.Now())
			f.OldTables, f.OldTablesSize = f.OldTables+tables, f.OldTablesSize+size
		}
	}
	if by := inventory.DeciderOf(all); by != "" && f.Partners[inventory.RolePostgres] != "" {
		f.Partners[inventory.RolePostgres], f.Links[inventory.RolePostgres] = by+" settles between its servers which one is in charge", inventory.LinkNode
	}
	for _, n := range all {
		if strings.HasPrefix(n, "ora_lms") {
			delete(f.With, inventory.RoleOracle) // the other instances of one database (RAC)
		}
	}
	host, _ := os.Hostname()
	if len(flexnet) > 0 {
		f.LicenceHosts = liveHosts.read(flexnet, host, func(p string) string { return p })
	}
	f.VMHost, f.VMs = inventory.VMHostOf("linux", all)
	if b, err := os.ReadFile(filepath.Join(root, "etc/mongod.conf")); err == nil && mongoReplSet.Match(b) {
		partner(inventory.RoleMongo, "", "/etc/mongod.conf names a replica set")
	}
	f.Mirrored, f.MirrorStop = mirroredTo(root, host, true)
	f.Oratab = oratabNames(filepath.Join(root, "etc/oratab"))
	dirs, _ := filepath.Glob(filepath.Join(root, "usr/sap/*/SYS"))
	for _, d := range dirs {
		if id := filepath.Base(filepath.Dir(d)); inventory.SAPID(id) {
			f.SAP = append(f.SAP, id)
		}
	}
	return f
}

// dialledTo: the machines that a program (proc: its folder in /proc) opened its
// connections to, from the kernel's table of its network. account: that of an
// Oracle, which works in hundreds of processes: those of all of them, as far as they
// go to where an Oracle listens.
func dialledTo(proc, account string) []string {
	inodes, listens := map[string]bool{}, map[int]bool{}
	mine := func(uid, _ string) bool { return uid == account }
	if account == "" {
		fds, _ := os.ReadDir(filepath.Join(proc, "fd"))
		for _, fd := range fds {
			if to, err := os.Readlink(filepath.Join(proc, "fd", fd.Name())); err == nil && strings.HasPrefix(to, "socket:[") {
				inodes[strings.Trim(to[len("socket:"):], "[]")] = true
			}
		}
		mine = func(_, inode string) bool { return inodes[inode] }
	}
	var conns []inventory.Conn
	for _, n := range []string{"net/tcp", "net/tcp6"} {
		if fh, err := os.Open(filepath.Join(proc, n)); err == nil {
			conns = append(conns, inventory.ProcConns(fh, mine, listens)...)
			fh.Close()
		}
	}
	if account == "" {
		return inventory.DialledTo(conns, listens, nil)
	}
	at := map[int]bool{inventory.OraclePort: true}
	for p := range listens {
		at[p] = true // its listener's, where that has another one
	}
	return inventory.DialledTo(conns, listens, at)
}

// oracleAccount: the number of the account that a process runs under.
func oracleAccount(proc string) string {
	for _, l := range strings.Split(readSmall(filepath.Join(proc, "status")), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "Uid:" {
			return f[1]
		}
	}
	return "-"
}

// startedUnits: the units and init scripts below root that are set to start with
// the system and that matter (inventory.InterestingUnit).
func startedUnits(root string) (units []string) {
	seen := map[string]bool{}
	eachStarted(root, func(n string) {
		if inventory.InterestingUnit(n) && !seen[n] {
			seen[n] = true
			units = append(units, n)
		}
	})
	return units
}

// eachStarted: every unit and init script below root that starts with the system,
// one more often than once where several things ask for it.
func eachStarted(root string, unit func(name string)) {
	// systemd: a unit that starts with the system has a link in a
	// *.wants directory.
	for _, pat := range []string{"etc/systemd/system/*.wants/*.service", "etc/systemd/system/*.requires/*.service"} {
		links, _ := filepath.Glob(filepath.Join(root, pat))
		for _, l := range links {
			unit(filepath.Base(l))
		}
	}
	// SysV: S<nn><name> in a runlevel directory.
	for _, pat := range []string{"etc/rc[2-5].d/S[0-9][0-9]*", "etc/rc.d/rc[2-5].d/S[0-9][0-9]*"} {
		links, _ := filepath.Glob(filepath.Join(root, pat))
		for _, l := range links {
			if b := filepath.Base(l); len(b) > 3 {
				unit(b[3:])
			}
		}
	}
}

// flexNetProc: the licence files that a running lmgrd (proc: its folder in /proc)
// works with, by their paths for this program: a path of a container leads into it.
func flexNetProc(proc string) (files []string) {
	args := strings.Split(strings.Trim(readSmall(filepath.Join(proc, "cmdline")), "\x00"), "\x00")
	names := inventory.LicenceFiles(`"`+strings.Join(args, `" "`)+`"`, ":")
	for _, e := range strings.Split(readSmall(filepath.Join(proc, "environ")), "\x00") {
		if v := strings.TrimPrefix(e, "LM_LICENSE_FILE="); v != e {
			names = append(names, inventory.LicenceFiles(`-c "`+v+`"`, ":")...)
		}
	}
	for _, n := range names {
		if filepath.IsAbs(n) {
			files = append(files, filepath.Join(proc, "root", n))
		} else {
			files = append(files, filepath.Join(proc, "cwd", n))
		}
	}
	return files
}

// flexNetUnits: the same from the files of the units that start FlexNet, for a
// system that does not run. A path that a script puts together is not found.
func flexNetUnits(root string, units []string) (files []string) {
	for _, u := range units {
		for _, d := range []string{"etc/systemd/system", "usr/lib/systemd/system", "lib/systemd/system", "etc/init.d", "etc/rc.d/init.d"} {
			for _, l := range strings.Split(readSmall(InRoot(root, "/"+d+"/"+u, false)), "\n") {
				if _, v, ok := strings.Cut(l, "LM_LICENSE_FILE="); ok && !strings.HasPrefix(strings.TrimSpace(l), "#") {
					files = append(files, inventory.LicenceFiles("-c "+strings.Trim(strings.TrimSpace(v), `"'`), ":")...)
				}
				if strings.Contains(l, "lmgrd") && !strings.HasPrefix(strings.TrimSpace(l), "#") {
					files = append(files, inventory.LicenceFiles(l, ":")...)
				}
			}
		}
	}
	return files
}

// mysqlLink: what the open files of a running MySQL or MariaDB (proc: its folder in
// /proc) say of other servers. For each that asks for its changes it opens its log
// once more, for reading only; its own handle is for writing. What it takes from
// another server it writes to a relay log. No question is put to the server.
func mysqlLink(proc string) (link, why string) {
	fds, _ := os.ReadDir(filepath.Join(proc, "fd"))
	sends, takes := false, false
	for _, fd := range fds {
		p, err := os.Readlink(filepath.Join(proc, "fd", fd.Name()))
		if err != nil {
			continue
		}
		if filepath.Base(p) == "galera.cache" {
			return inventory.LinkNode, "it is a node of a Galera cluster"
		}
		m := mysqlLog.FindStringSubmatch(filepath.Base(p))
		if m == nil {
			continue
		}
		if strings.Contains(strings.ToLower(m[1]), "relay") {
			takes = true
			continue
		}
		// Beside a log of its own stands the list of its files.
		if _, err := os.Stat(filepath.Join(proc, "root", filepath.Dir(p), m[1]+".index")); err != nil {
			continue
		}
		if f := fdFlags.FindStringSubmatch(readSmall(filepath.Join(proc, "fdinfo", fd.Name()))); f != nil && strings.ContainsAny(f[1], "04") {
			sends = true
		}
	}
	switch {
	case sends && takes:
		return inventory.LinkBoth, sendsAndTakes
	case sends:
		return "", "it sends its changes to another server"
	case takes:
		return inventory.LinkFollows, "it takes the changes of another server"
	}
	return "", ""
}

var (
	mysqlLog = regexp.MustCompile(`^(.+)\.[0-9]{6,}$`)
	// fdFlags: the last octal digit of a handle's flags; 0 (with O_CREAT and the
	// like above it: 4) is reading only.
	fdFlags = regexp.MustCompile(`(?m)^flags:\s*[0-7]*([0-7])$`)
)

// mongoReplSet: the line of a MongoDB's settings that makes it a member of a
// replica set (YAML, and the older form).
var mongoReplSet = regexp.MustCompile(`(?m)^\s*(replSetName\s*:|replSet\s*=)\s*\S`)

// oratabNames: does the file hold a database line (SID:home:Y|N)?
func oratabNames(path string) bool {
	fh, err := os.Open(path)
	if err != nil {
		return false
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if strings.Contains(l, ":") {
			return true
		}
	}
	return false
}
