package source

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

func openRaw(d inventory.Disk) (transfer.SourceDisk, func() error, error) {
	f, err := os.Open(d.Path)
	if err != nil {
		return nil, nil, err
	}
	return &transfer.FileDisk{F: f, DiskInfo: d}, f.Close, nil
}

// fsAt is a file system, by the name of its device, and a folder it is mounted at.
type fsAt struct {
	dev, at string
	num     string // of a system that runs: its number there, "8:17"
	whole   bool   // the file system itself, not one of its folders
	layers  string // of an overlay: where its upper layer lies
}

// mountsNow: what the running system has mounted, by its list.
func mountsNow(info string) (out []fsAt) {
	for _, l := range strings.Split(info, "\n") {
		where, fs, _ := strings.Cut(l, " - ") // "47 28 8:17 / /srv/rec rw,relatime shared:1", "ext4 /dev/sdb1 rw"
		w, f := strings.Fields(where), strings.Fields(fs)
		if len(w) < 5 || len(f) < 2 {
			continue
		}
		m := fsAt{dev: unescapeMount(f[1]), at: unescapeMount(w[4]), num: w[2], whole: w[3] == "/"}
		if f[0] == "overlay" && len(f) > 2 {
			for _, o := range strings.Split(f[2], ",") {
				if v := strings.TrimPrefix(o, "upperdir="); v != o {
					m.layers = unescapeMount(v)
				}
			}
		}
		out = append(out, m)
	}
	return out
}

func disksOf(dev string) (out []string) {
	for _, n := range wholeDisks(dev, 0) {
		out = append(out, strings.ReplaceAll(n, "!", "/"))
	}
	return out
}

// localHolds: the volumes on each disk, each at the first place where it is mounted.
func localHolds() map[string][]inventory.DiskVolume {
	out, seen := map[string][]inventory.DiskVolume{}, map[string]bool{}
	for _, m := range mountsNow(readTrim(mountInfo)) {
		if !strings.HasPrefix(m.dev, "/dev/") || seen[m.dev] {
			continue
		}
		seen[m.dev] = true
		v := inventory.DiskVolume{At: m.at}
		if a, err := inTime("size "+m.dev, holdsLimit, func() (*fsFree, error) {
			var st syscall.Statfs_t
			if err := syscall.Statfs(m.at, &st); err != nil {
				return nil, err
			}
			return &fsFree{size: int64(st.Blocks) * int64(st.Bsize), used: int64(st.Blocks-st.Bfree) * int64(st.Bsize)}, nil
		}); err == nil {
			v.Size, v.Used = a.size, inSteps(a.used, a.size)
		}
		for _, d := range disksOf(m.dev) {
			out[d] = append(out[d], v)
		}
	}
	return out
}

// localNeeds: what the running system needs of a disk.
func localNeeds() func(inventory.Disk) *inventory.Need {
	mounts := mountsNow(readTrim(mountInfo))
	by := map[string]*inventory.Need{}
	for _, n := range append(linuxNeeds("/", mounts), runningNeeds("/proc", mounts)...) {
		n := n
		for _, d := range disksOf(n.Dev) {
			if by[d] == nil {
				by[d] = &n
			}
		}
	}
	return func(d inventory.Disk) *inventory.Need { return by[d.Name] }
}

// DiskNeeds: what the Linux whose disk is mounted at root needs of its other file systems,
// by the names that its own list of them has for their devices.
func DiskNeeds(root string) []inventory.Need {
	var mounts []fsAt
	for _, l := range strings.Split(readSmall(InRoot(root, "/etc/fstab", false)), "\n") {
		if f := strings.Fields(l); len(f) > 2 && !strings.HasPrefix(f[0], "#") && strings.HasPrefix(f[1], "/") {
			mounts = append(mounts, fsAt{dev: unescapeMount(f[0]), at: unescapeMount(f[1])})
		}
	}
	units, _ := filepath.Glob(filepath.Join(root, "etc/systemd/system/*.mount"))
	for _, u := range units {
		var m fsAt
		for _, l := range strings.Split(readSmall(InRoot(root, "/etc/systemd/system/"+filepath.Base(u), false)), "\n") {
			switch k, v, _ := strings.Cut(strings.TrimSpace(l), "="); k {
			case "What":
				m.dev = strings.TrimSpace(v)
			case "Where":
				m.at = strings.TrimSpace(v)
			}
		}
		if m.at != "" {
			mounts = append(mounts, m)
		}
	}
	for i, m := range mounts { // a folder bound to another place, the image of a disk
		if strings.HasPrefix(m.dev, "/") && !strings.HasPrefix(m.dev, "/dev/") && !strings.HasPrefix(m.dev, "//") {
			if on := placeOf(mounts[:i], filepath.Clean(m.dev)); on != nil {
				mounts[i].dev = on.dev
			}
		}
	}
	return linuxNeeds(root, mounts)
}

// placeOf: the file system that a path lies on; of several at one place the last one.
func placeOf(mounts []fsAt, path string) (on *fsAt) {
	for i, m := range mounts {
		if p := strings.TrimSuffix(m.at, "/"); (path == m.at || strings.HasPrefix(path, p+"/")) && (on == nil || len(m.at) >= len(on.at)) {
			on = &mounts[i]
		}
	}
	return on
}

// linuxNeeds: what a Linux whose files lie below root needs of the file systems at these
// places. What is looked at are its settings, so it need not run.
func linuxNeeds(root string, mounts []fsAt) (needs []inventory.Need) {
	seen := map[inventory.Need]bool{}
	add := func(why, who, path string) {
		m := placeOf(mounts, filepath.Clean(path))
		if m == nil || !filepath.IsAbs(path) || m.at == "/" && path != "/" {
			return
		}
		if n := (inventory.Need{Why: why, On: m.at, Who: who, Dev: m.dev}); !seen[n] {
			seen[n] = true
			needs = append(needs, n)
		}
	}
	for _, m := range mounts {
		switch {
		case m.at == "/home":
			add(inventory.NeedHomes, "", m.at)
		case systemPlace(m.at) && strings.HasPrefix(m.at, "/"):
			add(inventory.NeedSystem, "", m.at)
		}
		add(inventory.NeedPrograms, "containers", m.layers)
	}
	for _, l := range append(strings.Split(readSmall(InRoot(root, "/etc/fstab", false)), "\n"), strings.Split(readSmall(filepath.Join(root, "proc/swaps")), "\n")...) {
		// "/srv/swap none swap sw 0 0" in the one, "/srv/swap file 2097148 0 -2" in the other
		f := strings.Fields(l)
		if len(f) < 3 || !strings.HasPrefix(f[0], "/") || strings.HasPrefix(f[0], "/dev/") || strings.HasPrefix(f[0], "//") {
			continue
		}
		switch {
		case f[2] == "swap" || f[1] == "file":
			add(inventory.NeedPaging, "", unescapeMount(f[0]))
		case f[2] != "none" && (len(f) < 4 || !strings.Contains(f[3], "bind")): // the image of a disk
			add(inventory.NeedSystem, "", unescapeMount(f[0]))
		}
	}
	for _, l := range strings.Split(readSmall(InRoot(root, "/etc/passwd", false)), "\n") {
		if f := strings.Split(l, ":"); len(f) == 7 && f[6] != "" && !strings.HasSuffix(f[6], "/nologin") && !strings.HasSuffix(f[6], "/false") {
			add(inventory.NeedHomes, "", f[5])
		}
	}
	eachStarted(root, func(unit string) {
		for _, d := range []string{"etc/systemd/system", "usr/lib/systemd/system", "lib/systemd/system"} {
			text := readSmall(InRoot(root, "/"+d+"/"+unit, false))
			for _, l := range strings.Split(text, "\n") {
				k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
				v = strings.TrimLeft(strings.TrimSpace(v), `-@:+!"'`)
				switch {
				case strings.HasPrefix(k, "ExecStart") && len(strings.Fields(v)) > 0:
					add(inventory.NeedPrograms, unit, strings.Trim(strings.Fields(v)[0], `"'`))
				case k == "WorkingDirectory":
					// The first folder of the volume is there again. One below it is not.
					if m := placeOf(mounts, filepath.Clean(v)); m != nil && m.at != filepath.Clean(v) {
						add(inventory.NeedPrograms, unit, v)
					}
				}
			}
			if text != "" {
				break
			}
		}
	})
	for _, s := range []struct{ file, key, who string }{
		{"/etc/my.cnf", "datadir", "MySQL"}, {"/etc/my.cnf.d/*.cnf", "datadir", "MySQL"},
		{"/etc/mysql/my.cnf", "datadir", "MySQL"}, {"/etc/mysql/*/*.cnf", "datadir", "MySQL"},
		{"/etc/postgresql/*/*/postgresql.conf", "data_directory", "PostgreSQL"},
		{"/etc/mongod.conf", "dbPath", "MongoDB"}, {"/etc/mongod.conf", "dbpath", "MongoDB"},
		{"/etc/redis/redis.conf", "dir", "Redis"}, {"/etc/redis.conf", "dir", "Redis"},
	} {
		files, _ := filepath.Glob(filepath.Join(root, s.file))
		for _, f := range files {
			for _, l := range strings.Split(readSmall(InRoot(root, "/"+strings.TrimPrefix(strings.TrimPrefix(f, root), "/"), false)), "\n") {
				if w := strings.FieldsFunc(l, func(r rune) bool { return strings.ContainsRune(" \t\r=:'\"", r) }); len(w) > 1 && w[0] == s.key {
					add(inventory.NeedData, s.who, w[1])
				}
			}
		}
	}
	for _, l := range strings.Split(readSmall(InRoot(root, "/etc/oratab", false)), "\n") {
		if f := strings.Split(l, ":"); len(f) >= 2 && !strings.HasPrefix(l, "#") { // "ORCL:/u01/app/oracle/product/19c:Y"
			add(inventory.NeedPrograms, "Oracle "+f[0], f[1])
		}
	}
	var docker struct {
		Root string `json:"data-root"`
		Old  string `json:"graph"`
	}
	if json.Unmarshal([]byte(readSmall(InRoot(root, "/etc/docker/daemon.json", false))), &docker) == nil {
		add(inventory.NeedPrograms, "containers", docker.Root)
		add(inventory.NeedPrograms, "containers", docker.Old)
	}
	return needs
}

// runningNeeds: the programs that run from these file systems, and those on which a
// database that runs has files open, by the numbers of the devices: a program in a
// container knows its folders by other names.
func runningNeeds(proc string, mounts []fsAt) (needs []inventory.Need) {
	by, seen := map[string]fsAt{}, map[inventory.Need]bool{}
	for _, m := range mounts {
		if _, known := by[m.num]; !known && strings.HasPrefix(m.dev, "/dev/") {
			by[m.num] = m
		}
	}
	add := func(why, who, file string) {
		var st syscall.Stat_t
		if syscall.Stat(file, &st) != nil {
			return
		}
		dev := uint64(st.Dev)
		num := strconv.FormatUint(dev>>8&0xfff|dev>>32&^0xfff, 10) + ":" + strconv.FormatUint(dev&0xff|dev>>12&^0xff, 10)
		if m, ok := by[num]; ok {
			if n := (inventory.Need{Why: why, On: m.at, Who: who, Dev: m.dev}); !seen[n] {
				seen[n] = true
				needs = append(needs, n)
			}
		}
	}
	comms, _ := filepath.Glob(filepath.Join(proc, "[0-9]*/comm"))
	for _, c := range comms {
		name, dir := readTrim(c), filepath.Dir(c)
		add(inventory.NeedPrograms, name, filepath.Join(dir, "exe"))
		if !inventory.DatabaseProc(name) {
			continue
		}
		fds, _ := os.ReadDir(filepath.Join(dir, "fd"))
		for i, fd := range fds {
			f := filepath.Join(dir, "fd", fd.Name())
			// (Its log may lie on another disk, and is made again.)
			if to, err := os.Readlink(f); err == nil && i < 4096 && strings.HasPrefix(to, "/") && !strings.HasPrefix(to, "/dev/") && !strings.HasSuffix(to, ".log") {
				add(inventory.NeedData, name, f)
			}
		}
	}
	return needs
}
