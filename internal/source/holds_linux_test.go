package source

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"

	"hcimig/internal/inventory"
)

func saidNeeds(l []inventory.Need) string {
	var s []string
	for _, n := range l {
		s = append(s, strings.TrimSpace(n.Why+" "+n.On+" "+n.Dev+" "+n.Who))
	}
	sort.Strings(s)
	return strings.Join(s, "\n")
}

// What a Linux needs of its other file systems is in its settings. A folder for
// recordings is not among it, though programs write there.
func TestWhatALinuxNeedsOfItsDisks(t *testing.T) {
	root := t.TempDir()
	put := func(name, text string) {
		p := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	disks := "UUID=r / xfs defaults 0 0\nUUID=1 /srv/rec ext4 defaults 0 2\n"
	put("etc/passwd", "root:x:0:0:root:/root:/bin/bash\nrec:x:990:990::/srv/rec:/usr/sbin/nologin\n")
	put("etc/systemd/system/recorder.service", "[Service]\nWorkingDirectory=/srv/rec\nExecStart=/usr/bin/recorder --to /srv/rec\n")
	put("etc/fstab", disks+"/srv/rec/cam1 /cams/1 none bind 0 0\n//nas/x /mnt/x cifs ro 0 0\nserver:/v /mnt/v nfs ro 0 0\n#/srv/rec/old none swap sw 0 0\n")
	if got := saidNeeds(DiskNeeds(root)); got != "system / UUID=r" {
		t.Errorf("a disk for recordings: %s", got)
	}
	for _, c := range []struct{ name, file, text, want string }{
		{"a swap file", "etc/fstab", disks + "/srv/rec/swap\\040file none swap sw 0 0\n", "paging /srv/rec UUID=1"},
		{"the image of a disk", "etc/fstab", disks + "/srv/rec/a.img /mnt/a ext4 loop 0 0\n", "system /srv/rec UUID=1"},
		{"a part of the system", "etc/fstab", disks + "/dev/sdc1 /usr/local xfs defaults 0 0\nLABEL=h /home xfs defaults 0 0\n", "homes /home LABEL=h\nsystem /usr/local /dev/sdc1"},
		{"a part of the system that is bound to its place", "etc/fstab", disks + "/srv/rec/opt /opt none bind 0 0\n", "system /opt UUID=1"},
		{"a mount unit", "etc/systemd/system/opt-app.mount", "[Mount]\nWhat=/dev/disk/by-uuid/3\nWhere=/opt/app\nType=xfs\n", "system /opt/app /dev/disk/by-uuid/3"},
		{"a login's home", "etc/passwd", "ann:x:1000:1000::/srv/rec/ann:/bin/bash\n", "homes /srv/rec UUID=1"},
		{"MySQL's data", "etc/my.cnf", "[mysqld]\ndatadir = \"/srv/rec/mysql\"\n", "data /srv/rec UUID=1 MySQL"},
		{"PostgreSQL's data", "etc/postgresql/16/main/postgresql.conf", "data_directory = '/srv/rec/pg'\n", "data /srv/rec UUID=1 PostgreSQL"},
		{"containers", "etc/docker/daemon.json", `{"data-root": "/srv/rec/docker"}`, "programs /srv/rec UUID=1 containers"},
		{"Oracle", "etc/oratab", "ORCL:/srv/rec/oracle/19c:Y\n", "programs /srv/rec UUID=1 Oracle ORCL"},
	} {
		was, had := os.ReadFile(filepath.Join(root, c.file))
		put(c.file, c.text)
		var got []string
		for _, l := range strings.Split(saidNeeds(DiskNeeds(root)), "\n") {
			if l != "system / UUID=r" { // the first disk is needed anyway
				got = append(got, l)
			}
		}
		if s := strings.Join(got, "\n"); s != c.want {
			t.Errorf("%s: %q, not %q", c.name, s, c.want)
		}
		if os.Remove(filepath.Join(root, c.file)); had == nil {
			put(c.file, string(was))
		}
	}
	// A service that is started at every start of the machine, from this disk.
	put("etc/systemd/system/store.service", "[Service]\nExecStart=-/srv/rec/bin/store -v\n[Install]\nWantedBy=multi-user.target\n")
	if got := saidNeeds(DiskNeeds(root)); strings.Contains(got, "store") {
		t.Errorf("a service that is not started: %s", got)
	}
	os.MkdirAll(filepath.Join(root, "etc/systemd/system/multi-user.target.wants"), 0o755)
	os.Symlink("/etc/systemd/system/store.service", filepath.Join(root, "etc/systemd/system/multi-user.target.wants/store.service"))
	if got := saidNeeds(DiskNeeds(root)); !strings.Contains(got, "programs /srv/rec UUID=1 store.service") {
		t.Errorf("a service that starts from the disk: %s", got)
	}
}

// In a system that runs, what a program or a database has open says it too.
func TestWhatRunsFromADisk(t *testing.T) {
	dir := t.TempDir()
	var st syscall.Stat_t
	if err := syscall.Stat(dir, &st); err != nil {
		t.Fatal(err)
	}
	dev := uint64(st.Dev)
	num := fmt.Sprintf("%d:%d", dev>>8&0xfff|dev>>32&^0xfff, dev&0xff|dev>>12&^0xff)
	proc := filepath.Join(dir, "proc")
	program := func(pid, name string, fds ...string) {
		p := filepath.Join(proc, pid)
		os.MkdirAll(filepath.Join(p, "fd"), 0o755)
		os.WriteFile(filepath.Join(p, "comm"), []byte(name+"\n"), 0o644)
		for i, f := range fds {
			os.WriteFile(filepath.Join(dir, f), nil, 0o644)
			os.Symlink(filepath.Join(dir, f), filepath.Join(p, "fd", fmt.Sprint(i)))
		}
	}
	mounts := []fsAt{{dev: "/dev/sda1", at: "/", num: "0:0"}, {dev: "/dev/sdb1", at: "/srv/rec", num: num}, {dev: "/dev/sdb1", at: "/mnt", num: num}}
	program("10", "recorder", "cam1.ts")
	program("11", "postgres", "server.log")
	if got := saidNeeds(runningNeeds(proc, mounts)); got != "" {
		t.Errorf("a recorder writes there, and a database its log: %s", got)
	}
	program("12", "postgres", "base.1")
	if got := saidNeeds(runningNeeds(proc, mounts)); got != "data /srv/rec /dev/sdb1 postgres" {
		t.Errorf("a database: %s", got)
	}
	os.WriteFile(filepath.Join(dir, "tool"), nil, 0o755)
	os.Symlink(filepath.Join(dir, "tool"), filepath.Join(proc, "10", "exe"))
	if got := saidNeeds(runningNeeds(proc, mounts)); got != "data /srv/rec /dev/sdb1 postgres\nprograms /srv/rec /dev/sdb1 recorder" {
		t.Errorf("a program that runs from it: %s", got)
	}
}
