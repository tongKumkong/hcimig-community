package drives

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"hcimig/internal/inventory"
)

// Now says it of this Linux.
func Now() *inventory.Drives { return look("/") }

// look says it of the system below root.
func look(root string) *inventory.Drives {
	mounts := read(root, "proc/self/mountinfo")
	if mounts == "" {
		return nil // the kernel does not say it
	}
	d, mounted := &inventory.Drives{Disks: disks(root)}, map[string]bool{}
	var asks []string
	for _, l := range strings.Split(mounts, "\n") {
		where, fs, _ := strings.Cut(l, " - ") // "47 28 8:17 / /srv/rec rw,relatime shared:1", "ext4 /dev/sdb1 rw"
		w, f := strings.Fields(where), strings.Fields(fs)
		if len(w) < 5 || len(f) < 2 {
			continue
		}
		at, dev := plain(w[4]), plain(f[1])
		if f[0] == "autofs" {
			if !strings.HasPrefix(at, "/proc/") { // (that one is the kernel's own)
				asks = append(asks, at)
			}
			continue
		}
		if !mounted[at] && !inventory.MountsItself(at) && strings.HasPrefix(dev, "/dev/") && !isCD(f[0]) && own(root, dev) {
			list(d, inventory.DiskVolume{At: at})
		}
		mounted[at] = true
	}
	for _, at := range asks {
		if !mounted[at] && len(d.NotMounted) < most/5 {
			mounted[at], d.NotMounted = true, append(d.NotMounted, inventory.NotMounted{At: at, OnDemand: true})
		}
	}
	for _, l := range strings.Split(read(root, "etc/fstab"), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || strings.HasPrefix(f[0], "#") || !strings.HasPrefix(f[1], "/") || isCD(f[2]) {
			continue
		}
		n, opts := inventory.NotMounted{At: plain(f[1]), Dev: strings.ReplaceAll(plain(f[0]), `"`, "")}, ","
		if len(f) > 3 {
			opts += f[3] + ","
		}
		if !diskName(n.Dev) || mounted[n.At] || mounted[behind(root, n.At)] || strings.Contains(opts, ",_netdev,") || len(d.NotMounted) == 2*most/5 {
			continue
		}
		n.Gone, n.OnDemand = !there(root, n.Dev), strings.Contains(opts, ",noauto,")
		d.NotMounted = append(d.NotMounted, n)
	}
	return d
}

// isCD: the file system of a CD ("udf,iso9660" in a list).
func isCD(kind string) bool {
	return strings.Contains(kind, "iso9660") || strings.Contains(kind, "udf")
}

// diskNames: how a list names a disk of the machine itself, and where the system has the
// device of that name. A share of another machine, a folder and swap space go otherwise.
var diskNames = map[string]string{"UUID": "by-uuid", "LABEL": "by-label", "PARTUUID": "by-partuuid", "PARTLABEL": "by-partlabel", "ID": "by-id"}

func diskName(dev string) bool {
	kind, _, named := strings.Cut(dev, "=")
	return strings.HasPrefix(dev, "/dev/") || named && diskNames[kind] != ""
}

// there: does something here have this name? Yes where the system does not say it.
func there(root, dev string) bool {
	kind, id, _ := strings.Cut(dev, "=")
	if strings.HasPrefix(dev, "/dev/") {
		_, err := os.Stat(filepath.Join(root, dev))
		return !os.IsNotExist(err)
	}
	if _, err := os.Stat(filepath.Join(root, "dev/disk")); err != nil {
		return true
	}
	names, _ := os.ReadDir(filepath.Join(root, "dev/disk", diskNames[kind]))
	for _, n := range names {
		if strings.EqualFold(n.Name(), udevName(id)) {
			return true
		}
	}
	return false
}

// udevName: a name as /dev/disk has it, with \x20 for a blank.
func udevName(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80 || strings.IndexByte("#+-.:=@_", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, `\x%02x`, c)
		}
	}
	return b.String()
}

// disks counts the disks of the machine itself: what has a device behind it, and is no CD,
// no floppy and nothing that comes and goes.
func disks(root string) (n int) {
	dir := filepath.Join(root, "sys/block")
	names, _ := os.ReadDir(dir)
	for _, e := range names {
		b := filepath.Join(dir, e.Name())
		dev, err := filepath.EvalSymlinks(filepath.Join(b, "device"))
		if err != nil || strings.HasPrefix(e.Name(), "sr") || strings.HasPrefix(e.Name(), "fd") || notOwn.MatchString(dev) {
			continue
		}
		if s := strings.TrimSpace(read(b, "size")); s != "" && s != "0" && strings.TrimSpace(read(b, "removable")) != "1" {
			n++
		}
	}
	return n
}

// notOwn: the place of a disk on USB, or of one from an iSCSI storage.
var notOwn = regexp.MustCompile(`/usb[0-9]|/session[0-9]`)

// own: does this device lie on disks of the machine itself? Yes where the system does not
// say it.
func own(root, dev string) bool {
	if p, err := filepath.EvalSymlinks(filepath.Join(root, dev)); err == nil { // /dev/mapper/vg-rec is /dev/dm-3
		dev = p
	}
	ask := []string{filepath.Base(dev)}
	for i := 0; i < len(ask) && i < 256; i++ {
		b := filepath.Join(root, "sys/class/block", ask[i])
		if p, err := filepath.EvalSymlinks(b); err == nil && notOwn.MatchString(p) {
			return false
		}
		below, _ := os.ReadDir(filepath.Join(b, "slaves"))
		for _, e := range below {
			ask = append(ask, e.Name())
		}
	}
	return true
}

// behind: the place itself, where a part of its name is a link.
func behind(root, at string) string {
	p, err := filepath.EvalSymlinks(filepath.Join(root, at))
	if err != nil {
		return at
	}
	return "/" + strings.TrimPrefix(strings.TrimPrefix(p, filepath.Clean(root)), "/")
}

// plain: a name as the kernel and /etc/fstab write it, with \040 for a blank.
func plain(s string) string {
	s = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\134`, `\`).Replace(s)
	if len(s) > 1 {
		s = strings.TrimSuffix(s, "/")
	}
	return s
}

// read: a file of the system, a megabyte of it at most; "" where there is none.
func read(root, name string) string {
	f, err := os.Open(filepath.Join(root, name))
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 1<<20))
	return string(b)
}
