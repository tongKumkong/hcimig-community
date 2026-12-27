package source

import (
	"os"
	"path/filepath"
	"strings"

	"hcimig/internal/inventory"
)

// A sharedFolder is a folder that this machine offers to others over the network.
type sharedFolder struct{ Name, Path string }

// sharesMost: so many shared folders are looked for on the disks of the machine itself.
// Each is opened, at every look at the machine, and a file server has thousands.
const sharesMost = 200

// nameShares notes on the disks that the system does not start from which shared
// folders lie there: they are missing on the new VM when such a disk is not copied, or
// is new and empty there. on: the names of the disks that a folder lies on, none when
// that cannot be told.
func nameShares(disks []inventory.Disk, folders func() []sharedFolder, on func(path string) []string) {
	at, aside := map[string]*inventory.Disk{}, false
	for i, d := range disks {
		if !d.Boot || d.Aside {
			at[d.Name] = &disks[i]
			aside = aside || d.Aside
		}
	}
	if len(at) == 0 {
		return
	}
	for i, f := range folders() {
		if i >= sharesMost && !aside {
			return
		}
		for _, n := range on(f.Path) {
			if d := at[n]; d != nil {
				d.Shares = append(d.Shares, f.Name)
			}
		}
	}
}

// sharesKey is where Windows keeps the folders and printers that somebody
// shared: one value each, with lines such as "Path=D:\Data" and "Type=0". The
// shares Windows makes by itself at each start (C$, ADMIN$, IPC$) are not
// there.
const sharesKey = `SYSTEM\CurrentControlSet\Services\LanmanServer\Shares`

// sharedFolders: the folders among them that people save files in.
func sharedFolders(vals []fntsValue) (out []sharedFolder) {
	for _, v := range vals {
		if path, ok := inventory.SharedFolder(v.Name, v.Lines); ok {
			out = append(out, sharedFolder{v.Name, path})
		}
	}
	return out
}

// sambaShares: the folders that the Samba of the system under root offers: the
// sections of its settings that name a path, and what its users shared themselves
// (net usershare). None where the server is not installed: its settings file is
// there with the client's programs as well.
func sambaShares(root string) (out []sharedFolder) {
	if _, err := os.Stat(filepath.Join(root, "usr/sbin/smbd")); err != nil {
		return nil
	}
	at := map[string]int{} // section, in small letters -> its place in out
	section := ""
	var read func(file string, depth int)
	read = func(file string, depth int) {
		b, err := os.ReadFile(filepath.Join(root, file))
		if err != nil || len(b) > 4<<20 || depth > 4 {
			return
		}
		// A line that ends with a backslash goes on in the next one.
		for _, l := range strings.Split(strings.ReplaceAll(strings.ReplaceAll(string(b), "\r\n", "\n"), "\\\n", ""), "\n") {
			l = strings.TrimSpace(l)
			if l == "" || l[0] == '#' || l[0] == ';' {
				continue
			}
			if l[0] == '[' {
				section = strings.TrimSpace(strings.TrimSuffix(l[1:], "]"))
				continue
			}
			k, v, _ := strings.Cut(l, "=")
			v = strings.Trim(strings.TrimSpace(v), `"`)
			// Samba takes no notice of blanks and of capitals in a name.
			switch strings.ToLower(strings.ReplaceAll(k, " ", "")) {
			case "include":
				read(v, depth+1)
			case "path", "directory":
				switch strings.ToLower(section) {
				case "", "global", "homes", "printers", "print$":
					continue
				}
				if i := strings.IndexByte(v, '%'); i >= 0 {
					v = v[:i] // one folder for each user, or machine: they lie side by side
				}
				name := strings.ToLower(section)
				if i, ok := at[name]; ok {
					out[i].Path = v
				} else if v != "" {
					at[name] = len(out)
					out = append(out, sharedFolder{section, v})
				}
			}
		}
	}
	read("etc/samba/smb.conf", 0)
	files, _ := filepath.Glob(filepath.Join(root, "var/lib/samba/usershares/*"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		s := sharedFolder{Name: filepath.Base(f)}
		for _, l := range strings.Split(string(b), "\n") {
			if k, v, _ := strings.Cut(strings.TrimSpace(l), "="); k == "path" {
				s.Path = v
			} else if k == "sharename" && v != "" {
				s.Name = v
			}
		}
		if s.Path != "" {
			out = append(out, s)
		}
	}
	return out
}
