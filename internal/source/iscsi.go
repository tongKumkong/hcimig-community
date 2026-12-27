package source

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"hcimig/internal/inventory"
)

var (
	iscsiSession = regexp.MustCompile(`/(session[0-9]+)/`)
	iscsiAuto    = regexp.MustCompile(`(?m)^node\.(startup|conn\[[0-9]+\]\.startup)\s*=\s*(automatic|onboot)\s*$`)
)

// iscsiTargets: which of the disks (all of this Linux's, copied or not) come
// from iSCSI storage, by target, and whether the system signs in to it by
// itself. root: "/" for this machine.
func iscsiTargets(root string, disks []inventory.Disk) []inventory.ISCSI {
	var out []inventory.ISCSI
	at, lun := map[string]int{}, map[string]int{}
	for _, d := range disks {
		for _, name := range diskDevs(root, d.Name) {
			dev, _ := filepath.EvalSymlinks(filepath.Join(root, "sys/block", name))
			m := iscsiSession.FindStringSubmatch(dev)
			if m == nil {
				continue
			}
			t := strings.TrimSpace(readSmall(filepath.Join(root, "sys/class/iscsi_session", m[1], "targetname")))
			if t == "" {
				continue
			}
			i, ok := at[t]
			if !ok {
				i = len(out)
				at[t] = i
				out = append(out, inventory.ISCSI{Target: t, Auto: iscsiSignsIn(root, t)})
			}
			// The same LUN by another path has the same identifier.
			id := strings.TrimSpace(readSmall(filepath.Join(dev, "device/wwid")))
			if id == "" {
				id = d.Name
			}
			k, ok := lun[t+" "+id]
			if !ok {
				k = len(out[i].LUNs)
				lun[t+" "+id] = k
				out[i].LUNs = append(out[i].LUNs, nil)
			}
			if l := out[i].LUNs[k]; len(l) == 0 || l[len(l)-1] != d.Name {
				out[i].LUNs[k] = append(l, d.Name)
			}
		}
	}
	return out
}

// iscsiOfWindows: the same for a Windows. from: of a disk the target that it comes from,
// as its iSCSI initiator says it; favourites: the targets that are signed in to again when
// the initiator's service starts, starts: that is so with Windows. Of a disk whose target
// is not known it goes by the service alone: a target is a favourite unless the person who
// connected it said no.
func iscsiOfWindows(disks []inventory.Disk, from map[string]string, favourites []string, starts bool) (out []inventory.ISCSI) {
	at := map[string]int{}
	for _, d := range disks {
		if d.Bus != "iscsi" {
			continue
		}
		t := strings.ToLower(from[d.Name])
		i, ok := at[t]
		if !ok {
			i = len(out)
			at[t] = i
			auto := t == ""
			for _, f := range favourites {
				auto = auto || f == t
			}
			out = append(out, inventory.ISCSI{Target: t, Auto: auto && starts})
		}
		out[i].LUNs = append(out[i].LUNs, []string{d.Name})
	}
	return out
}

// diskDevs: the kernel's devices of a disk: itself, or its paths where the
// system's multipath service has made one disk of several (mapper/mpatha). The
// paths can lead to different targets.
func diskDevs(root, name string) (out []string) {
	m := strings.TrimPrefix(name, "mapper/")
	if m == name {
		return []string{strings.ReplaceAll(name, "/", "!")}
	}
	files, _ := filepath.Glob(filepath.Join(root, "sys/block/dm-*/dm/name"))
	for _, f := range files {
		if strings.TrimSpace(readSmall(f)) == m {
			ents, _ := os.ReadDir(filepath.Join(filepath.Dir(filepath.Dir(f)), "slaves"))
			for _, e := range ents {
				out = append(out, e.Name())
			}
		}
	}
	return out
}

// iscsiSignsIn: does the system's own list of targets tell it to sign in to
// this one at every start?
func iscsiSignsIn(root, target string) bool {
	auto := false
	for _, dir := range []string{"var/lib/iscsi/nodes", "etc/iscsi/nodes"} {
		_ = filepath.WalkDir(filepath.Join(root, dir, target), func(p string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				if b, err := os.ReadFile(p); err == nil && iscsiAuto.Match(b) {
					auto = true
				}
			}
			return nil
		})
	}
	return auto
}
