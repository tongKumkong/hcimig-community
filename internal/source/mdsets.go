//go:build linux

package source

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"hcimig/internal/inventory"
)

// mdSet is one md RAID set of a running Linux, as /sys shows it.
type mdSet struct {
	Name     string   // md0
	Level    string   // raid1
	Want     int      // members the set is made for (raid_disks); 0: not said
	Members  []string // sdb1, sdc1
	Faulty   []string // those of Members the set has marked faulty
	Rebuild  []string // those of Members a degraded set is filling again
	Disks    []string // the whole disks under the members: sdb, sdc
	State    string   // array_state: clean, active, inactive, ...
	Degraded int      // members missing now
}

// mdSets reads the md RAID sets from a /sys tree (sys: "/sys"). The disks
// are copied whole, so a set arrives as it is and the new VM's system puts
// it together again; this only says which sets there are and on which
// disks, for the pre-check and for a copy that leaves one of them out.
func mdSets(sys string) []mdSet {
	dirs, _ := filepath.Glob(filepath.Join(sys, "block", "md*", "md"))
	var out []mdSet
	for _, d := range dirs {
		read := func(name string) string {
			b, _ := os.ReadFile(filepath.Join(d, name))
			return strings.TrimSpace(string(b))
		}
		s := mdSet{Name: filepath.Base(filepath.Dir(d)), Level: read("level"), State: read("array_state")}
		s.Want, _ = strconv.Atoi(read("raid_disks"))
		s.Degraded, _ = strconv.Atoi(read("degraded"))
		slaves, _ := os.ReadDir(filepath.Join(filepath.Dir(d), "slaves"))
		seen := map[string]bool{}
		for _, sl := range slaves {
			m := sl.Name()
			s.Members = append(s.Members, m)
			// A member that failed stays among the slaves until it is
			// taken out; its own state says so.
			// One that was put back is a "spare" until the set has filled
			// it again (lab: it was counted as a whole member, "2 of 2",
			// beside "1 member(s) missing or faulty").
			switch st := read(filepath.Join("dev-"+m, "state")); {
			case strings.Contains(st, "faulty"):
				s.Faulty = append(s.Faulty, m)
			case strings.Contains(st, "spare") && s.Degraded > 0:
				s.Rebuild = append(s.Rebuild, m)
			}
			if disk := wholeDiskOf(sys, m); !seen[disk] {
				seen[disk] = true
				s.Disks = append(s.Disks, disk)
			}
		}
		sort.Slice(s.Members, func(i, j int) bool { return numLess(s.Members[i], s.Members[j]) })
		sort.Slice(s.Faulty, func(i, j int) bool { return numLess(s.Faulty[i], s.Faulty[j]) })
		sort.Slice(s.Rebuild, func(i, j int) bool { return numLess(s.Rebuild[i], s.Rebuild[j]) })
		sort.Slice(s.Disks, func(i, j int) bool { return natLess(s.Disks[i], s.Disks[j]) })
		if s.Level == "" && len(s.Members) == 0 {
			continue // an md device that is not set up
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return numLess(out[i].Name, out[j].Name) })
	return out
}

// numLess orders md2 before md10 and sdb1 before sdb10: by the name
// without its trailing number, then by the number.
func numLess(a, b string) bool {
	pa, pb := strings.TrimRight(a, "0123456789"), strings.TrimRight(b, "0123456789")
	if pa != pb {
		return natLess(pa, pb)
	}
	na, _ := strconv.Atoi(a[len(pa):])
	nb, _ := strconv.Atoi(b[len(pb):])
	return na < nb
}

// wholeDiskOf: the whole disk a member of a set lies on (the member itself
// when it is a whole disk or nothing says otherwise). /sys/block/<disk>/
// <partition> is there on every kernel; /sys/class/block only from 2.6.25.
func wholeDiskOf(sys, member string) string {
	if m, _ := filepath.Glob(filepath.Join(sys, "block", "*", member)); len(m) > 0 {
		return filepath.Base(filepath.Dir(m[0]))
	}
	if _, err := os.Stat(filepath.Join(sys, "block", member)); err == nil {
		return member
	}
	if t, err := filepath.EvalSymlinks(filepath.Join(sys, "class", "block", member)); err == nil {
		if _, err := os.Stat(filepath.Join(t, "partition")); err == nil {
			return filepath.Base(filepath.Dir(t))
		}
	}
	return member
}

// short: "md0 (raid1)", the set's name where its state does not matter.
func (s mdSet) short() string {
	if s.Level == "" {
		return s.Name
	}
	return s.Name + " (" + s.Level + ")"
}

// text: "md0 (raid1, 2 of 2 members: sdb1, sdc1; state clean)"; a member
// the set has marked faulty is not counted and is named as such: "md9
// (raid1, 1 of 2 members: vdc3; faulty: vdd1; state active)". Nor is one
// the set is filling again: "...; being rebuilt: vdd1; ...".
func (s mdSet) text() string {
	faulty := map[string]bool{}
	for _, f := range s.Faulty {
		faulty[f] = true
	}
	for _, f := range s.Rebuild {
		faulty[f] = true
	}
	var good []string
	for _, m := range s.Members {
		if !faulty[m] {
			good = append(good, m)
		}
	}
	have := len(good)
	n := fmt.Sprintf("%d member(s)", have)
	if s.Want > 0 {
		n = fmt.Sprintf("%d of %d members", have, s.Want)
	}
	level := s.Level
	if level == "" {
		level = "level not said"
	}
	out := fmt.Sprintf("%s (%s, %s", s.Name, level, n)
	if have > 0 {
		out += ": " + strings.Join(good, ", ")
	}
	if len(s.Faulty) > 0 {
		out += "; faulty: " + strings.Join(s.Faulty, ", ")
	}
	if len(s.Rebuild) > 0 {
		out += "; being rebuilt: " + strings.Join(s.Rebuild, ", ")
	}
	if s.State != "" {
		out += "; state " + s.State
	}
	return out + ")"
}

// mdNotes are the pre-check's lines about the md RAID sets: one per set,
// with what is wrong with it now when something is.
func mdNotes(sets []mdSet) []string {
	var out []string
	for _, s := range sets {
		n := "md RAID set " + s.text() + " is copied with its disks (" + strings.Join(s.Disks, ", ") + ") and put together again by the system on the new VM, so every one of these disks must be in the migration"
		switch {
		case s.State == "inactive" || s.State == "clear":
			n += ". It is not started on the source now: it arrives the same way"
		case s.Degraded > 0 && len(s.Rebuild) >= s.Degraded && len(s.Faulty) == 0:
			n += ". It is being rebuilt on the source now: until that has finished it has no spare copy, and a copy taken meanwhile arrives with the rebuild unfinished. Let the rebuild finish before the cutover if you can"
		case s.Degraded > 0:
			n += fmt.Sprintf(". It is degraded on the source now (%d member(s) missing or faulty): it arrives the same way, and has no spare copy while it is migrated. Repair it before the migration if you can", s.Degraded)
		}
		out = append(out, n)
	}
	return out
}

// mdLeftOut: one warning per set that has some of its disks in this copy
// and some not (have: the names of the disks that are copied). A set with
// none of its disks in the copy is the operator's choice and not named.
func mdLeftOut(sets []mdSet, have map[string]bool) []string {
	var out []string
	for _, s := range sets {
		var in, missing []string
		for _, d := range s.Disks {
			if have[d] {
				in = append(in, d)
			} else {
				missing = append(missing, d)
			}
		}
		if len(in) == 0 || len(missing) == 0 {
			continue
		}
		out = append(out, fmt.Sprintf("md RAID set %s has members on %s, which %s not in this migration (copied: %s): on the new VM the set will be degraded or will not start. Add the missing disk(s) to the migration, or take the member out of the set on the source first",
			s.text(), strings.Join(missing, ", "), map[bool]string{true: "is", false: "are"}[len(missing) == 1], strings.Join(in, ", ")))
	}
	return out
}

// localSets: the md RAID sets, for the manager's warning about a migration
// that leaves out one of a set's disks (inventory.LeftOut).
func localSets() []inventory.DiskSet {
	var out []inventory.DiskSet
	for _, s := range mdSets("/sys") {
		if len(s.Disks) > 1 {
			out = append(out, inventory.DiskSet{Name: "md RAID set " + s.short(), Disks: s.Disks})
		}
	}
	return out
}
