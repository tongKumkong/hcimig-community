package source

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"hcimig/internal/inventory"
)

// localRoles: what this Linux is used for where that decides how it may be
// migrated (inventory/roles.go): a database that starts with the system or
// is running now. Nothing is changed and no program is asked anything.
func localRoles([]inventory.Listen) []inventory.Role { return linuxFacts("/").Roles() }

// linuxFacts reads them below root ("/" for the running system): the
// units and init scripts set to start, the names of running processes,
// and whether /etc/oratab names a database.
func linuxFacts(root string) inventory.GuestFacts {
	var f inventory.GuestFacts
	seen := map[string]bool{}
	unit := func(n string) {
		if inventory.InterestingUnit(n) && !seen[n] {
			seen[n] = true
			f.Units = append(f.Units, n)
		}
	}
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
	partner := func(kind, why string) {
		if f.Partners == nil {
			f.Partners = map[string]string{}
		}
		if f.Partners[kind] == "" {
			f.Partners[kind] = why
		}
	}
	// Running processes (a running system only: an offline look has none).
	pseen := map[string]bool{}
	comms, _ := filepath.Glob(filepath.Join(root, "proc/[0-9]*/comm"))
	for _, c := range comms {
		b, err := os.ReadFile(c)
		if err != nil {
			continue
		}
		n := strings.TrimSpace(string(b))
		if inventory.InterestingProc(n) && !pseen[n] {
			pseen[n] = true
			f.Procs = append(f.Procs, n)
		}
		if n == "postgres" || n == "postmaster" {
			// Each of its processes says in its command line what it does.
			line, _ := os.ReadFile(filepath.Join(filepath.Dir(c), "cmdline"))
			if kind, why := inventory.PartnerProc(string(line)); kind != "" {
				partner(kind, why)
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(root, "etc/mongod.conf")); err == nil && mongoReplSet.Match(b) {
		partner(inventory.RoleMongo, "/etc/mongod.conf names a replica set")
	}
	f.Oratab = oratabNames(filepath.Join(root, "etc/oratab"))
	dirs, _ := filepath.Glob(filepath.Join(root, "usr/sap/*/SYS"))
	for _, d := range dirs {
		if id := filepath.Base(filepath.Dir(d)); inventory.SAPID(id) {
			f.SAP = append(f.SAP, id)
		}
	}
	return f
}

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
