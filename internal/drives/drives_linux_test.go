package drives

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// system makes the files of a Linux below a folder: its disks, each with what it hangs on,
// and links from other names to them.
func system(t *testing.T, files, links map[string]string) string {
	root := t.TempDir()
	put := func(name string) string {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for n, text := range files {
		if err := os.WriteFile(put(n), []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for n, to := range links {
		rel, err := filepath.Rel(filepath.Dir(filepath.Join(root, n)), filepath.Join(root, to))
		if err == nil {
			err = os.Symlink(rel, put(n))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// disksIn: sysfs has each disk below its device, and lists it in two more places.
func disksIn(files, links map[string]string, disks map[string]string) {
	for n, dev := range disks {
		at := "sys/devices/" + dev + "/block/" + n
		files[at+"/size"], files[at+"/removable"] = "209715200\n", "0\n"
		links[at+"/device"], links["sys/block/"+n], links["sys/class/block/"+n] = "sys/devices/"+dev, at, at
	}
}

func TestWhichDrivesALinuxHas(t *testing.T) {
	files := map[string]string{
		"proc/self/mountinfo": `22 1 253:1 / / rw,relatime shared:1 - ext4 /dev/vda1 rw
23 22 0:21 / /proc rw - proc proc rw
24 22 253:2 / /boot rw,relatime shared:2 - xfs /dev/vda2 rw
25 22 254:0 / /srv/rec rw,relatime shared:3 - xfs /dev/mapper/vg-rec rw
26 22 254:0 /old /srv/old rw,relatime shared:3 - xfs /dev/mapper/vg-rec rw
27 22 8:1 / /mnt/stick rw - vfat /dev/sdx1 rw
28 22 8:17 / /san rw - ext4 /dev/sdy rw
36 22 254:1 / /san/lv rw - xfs /dev/mapper/vg-san rw
29 22 11:0 / /mnt/cd ro - iso9660 /dev/sr0 ro
30 22 0:40 / /srv/share rw - nfs4 192.0.2.9:/share rw
31 22 0:41 / /srv/later rw - autofs systemd-1 rw
37 22 0:45 / /srv/asked rw - autofs systemd-1 rw
38 37 254:0 / /srv/asked rw - xfs /dev/mapper/vg-rec rw
35 23 0:42 / /proc/sys/fs/binfmt_misc rw - autofs systemd-1 rw
32 22 253:1 /var/lib/docker/x /var/lib/docker/overlay2/x rw - ext4 /dev/vda1 rw
33 22 0:44 /@home /srv/my\040data rw - btrfs /dev/vdc rw
`,
		"etc/fstab": `# a comment
UUID=1111-AAAA / ext4 defaults 0 1
/dev/vda2 /boot xfs defaults 0 2
UUID=5555 none swap sw 0 0
/dev/mapper/vg-rec /srv/rec/ xfs defaults 0 2
/dev/mapper/vg-log	/srv/log	xfs	defaults,nofail 0 2
UUID="2222-bbbb" /srv/up ext4 nofail 0 2
LABEL=my\040store /srv/label ext4 nofail 0 2
LABEL=lost /srv/lost ext4 nofail 0 2
/dev/vdc /backup ext4 noauto,user 0 0
/dev/vdc /srv/later ext4 x-systemd.automount,nofail 0 0
/dev/sdy1 /san/two ext4 _netdev 0 0
/dev/sr0 /mnt/cd2 udf,iso9660 user 0 0
192.0.2.9:/x /srv/x nfs nofail 0 0
/srv/rec/images /srv/images none bind 0 0
/dev/vda1 /old-name/data ext4 defaults 0 0
`,
		"dev/vda1": "", "dev/vda2": "", "dev/vdc": "", "dev/dm-0": "", "dev/dm-1": "", "dev/sdx1": "", "dev/sdy": "", "dev/sr0": "", "srv/my data/x": "",
	}
	links := map[string]string{
		"dev/mapper/vg-rec": "dev/dm-0", "sys/devices/virtual/block/dm-0/slaves/vdb": "sys/devices/pci/virtio2/block/vdb", "sys/class/block/dm-0": "sys/devices/virtual/block/dm-0", "sys/block/dm-0": "sys/devices/virtual/block/dm-0",
		"dev/mapper/vg-san": "dev/dm-1", "sys/devices/virtual/block/dm-1/slaves/sdy": "sys/class/block/sdy", "sys/class/block/dm-1": "sys/devices/virtual/block/dm-1", "sys/block/dm-1": "sys/devices/virtual/block/dm-1",
		"dev/disk/by-uuid/1111-aaaa": "dev/vda1", "dev/disk/by-uuid/2222-BBBB": "dev/vdc", `dev/disk/by-label/my\x20store`: "dev/vdc", "old-name": "srv", "srv/data": "srv/my data",
	}
	files["proc/self/mountinfo"] += "34 22 253:9 / /srv/my\\040data rw - ext4 /dev/vda1 rw\n"
	disksIn(files, links, map[string]string{"vda": "pci/virtio1", "vdb": "pci/virtio2", "vdc": "pci/virtio3", "sdx": "pci/usb1/1-1/host6/6:0:0:0", "sdy": "platform/host5/session1/target5:0:0/5:0:0:0", "sr0": "pci/ata1/1:0:0:0", "fd0": "platform/floppy.0", "sdc": "pci/card0"})
	files["sys/devices/pci/card0/block/sdc/removable"] = "1\n"
	files["sys/devices/pci/virtio9/block/vdz/size"], links["sys/block/vdz"], links["sys/devices/pci/virtio9/block/vdz/device"] = "0\n", "sys/devices/pci/virtio9/block/vdz", "sys/devices/pci/virtio9"
	files["sys/block/loop0/size"] = "8\n"
	links["sys/class/block/sdx1"] = "sys/devices/pci/usb1/1-1/host6/6:0:0:0/block/sdx/size"
	d := look(system(t, files, links))
	if d == nil || d.Disks != 3 || len(d.Offline)+len(d.Locked)+d.More != 0 {
		t.Fatalf("%+v", d)
	}
	var here []string
	for _, v := range d.Here {
		here = append(here, v.At)
	}
	if got, want := strings.Join(here, ", "), "/, /boot, /srv/rec, /srv/old, /srv/asked, /srv/my data"; got != want {
		t.Errorf("mounted from its own disks: %s, want %s", got, want)
	}
	if want := []inventory.NotMounted{{At: "/srv/later", OnDemand: true}, {At: "/srv/log", Dev: "/dev/mapper/vg-log", Gone: true}, {At: "/srv/up", Dev: "UUID=2222-bbbb"}, {At: "/srv/label", Dev: "LABEL=my store"},
		{At: "/srv/lost", Dev: "LABEL=lost", Gone: true}, {At: "/backup", Dev: "/dev/vdc", OnDemand: true}}; !reflect.DeepEqual(d.NotMounted, want) {
		t.Errorf("not mounted: %+v", d.NotMounted)
	}
}

// Where the system does not say which names its disks have, none is called missing; and one
// that does not say what it has mounted is not asked further.
func TestALinuxThatSaysLittle(t *testing.T) {
	const tab = "UUID=1 /srv/a ext4 nofail 0 0\n"
	d := look(system(t, map[string]string{"proc/self/mountinfo": "22 1 8:1 / / rw - ext4 /dev/root rw\n", "etc/fstab": tab}, nil))
	if d == nil || len(d.Here) != 1 || len(d.NotMounted) != 1 || d.NotMounted[0].Gone {
		t.Errorf("%+v", d)
	}
	if d := look(system(t, map[string]string{"etc/fstab": tab}, nil)); d != nil {
		t.Errorf("without its mounts: %+v", d)
	}
}

// This very system: what its own tools say of its disks and mounts.
func TestTheDrivesOfThisLinux(t *testing.T) {
	d := Now()
	b, _ := json.Marshal(d)
	t.Logf("%s", b)
	disks, err := exec.Command("lsblk", "-dnro", "TYPE,RM,TRAN,NAME").Output()
	mounts, err2 := exec.Command("findmnt", "-rnvo", "TARGET,SOURCE", "-t", "ext4,ext3,xfs,vfat,btrfs").Output()
	if d == nil || err != nil || err2 != nil || len(disks) == 0 { // (in a container)
		t.Skipf("its tools do not say it: %v, %v", err, err2)
	}
	n := 0
	for _, l := range strings.Split(string(disks), "\n") {
		if strings.HasPrefix(l, "disk 0 ") && !strings.Contains(l, " usb ") && !strings.Contains(l, " iscsi ") && !strings.Contains(l, " zram") {
			n++
		}
	}
	if d.Disks != n {
		t.Errorf("%d disks, and lsblk has %d:\n%s", d.Disks, n, disks)
	}
	want, got := map[string]bool{}, map[string]bool{}
	for _, l := range strings.Split(string(mounts), "\n") {
		if f := strings.Fields(l); len(f) == 2 && strings.HasPrefix(f[1], "/dev/") && !inventory.MountsItself(f[0]) {
			want[f[0]] = true
		}
	}
	for _, v := range d.Here {
		got[strings.ReplaceAll(v.At, " ", `\x20`)] = true
	}
	if d.More == 0 && !reflect.DeepEqual(got, want) {
		t.Errorf("mounted: %v, and findmnt has %v", sorted(got), sorted(want))
	}
}

func sorted(m map[string]bool) (l []string) {
	for k := range m {
		l = append(l, k)
	}
	sort.Strings(l)
	return l
}
