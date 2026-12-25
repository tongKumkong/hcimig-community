package source

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// A migration names its disks as they were called when it was set up. Linux
// names SCSI and NVMe disks anew at every start: by the name alone a copy after
// a restart read the disk that was left out into the place of the chosen one,
// and said that all went well.
func TestDisksAreFollowedWhenARestartRenamesThem(t *testing.T) {
	type disk struct{ name, under, id string }
	on := func(host, target int) string {
		return fmt.Sprintf("pci0000:00/0000:00:10.0/host%d/target%d:0:%d/%d:0:%d:0/block", host, host, target, host, target)
	}
	fc := func(port string) string {
		return "pci0000:00/0000:00:12.0/host1/rport-1:0-" + port + "/target1:0:" + port + "/1:0:" + port + ":0/block"
	}
	virtio := func(place, n string) string { return "pci0000:00/0000:00:" + place + "/virtio" + n + "/block" }
	const nvme = "pci0000:00/0000:00:1c.0/0000:03:00.0/nvme/nvme0"
	for _, c := range []struct {
		what        string
		then, since []disk
		o           Options
		want        string // "refused: " and the words that say why
	}{
		{"one is left out, and they have no ids",
			[]disk{{"sda", on(2, 0), ""}, {"sdb", on(2, 1), ""}, {"sdc", on(2, 2), ""}},
			[]disk{{"sda", on(0, 0), ""}, {"sdc", on(0, 1), ""}, {"sdb", on(0, 2), ""}},
			Options{Disks: []string{"sda", "/dev/sdb"}}, "sda sdc"},
		{"one was left out when the agent was installed",
			[]disk{{"sda", on(2, 0), ""}, {"sdb", on(2, 1), ""}, {"sdc", on(2, 2), ""}},
			[]disk{{"sda", on(2, 0), ""}, {"sdc", on(2, 1), ""}, {"sdb", on(2, 2), ""}},
			Options{Exclude: []string{"sdc"}}, "sda sdc"},
		{"all are copied: the order stays",
			[]disk{{"sda", fc("0"), "naa.1"}, {"sdb", fc("1"), "naa.2"}, {"sdc", fc("2"), "naa.3"}},
			[]disk{{"sdc", fc("0"), "naa.2"}, {"sda", fc("1"), "naa.3"}, {"sdb", fc("2"), "naa.1"}},
			Options{}, "sdb sdc sda"},
		{"NVMe",
			[]disk{{"nvme0n1", nvme, "eui.1"}, {"nvme1n1", nvme, "eui.2"}},
			[]disk{{"nvme1n1", nvme, "eui.1"}, {"nvme0n1", nvme, "eui.2"}},
			Options{Disks: []string{"nvme0n1"}}, "nvme1n1"},
		{"VirtIO, and one was added before another",
			[]disk{{"vda", virtio("0a.0", "3"), ""}, {"vdb", virtio("0c.0", "4"), ""}},
			[]disk{{"vda", virtio("0a.0", "3"), ""}, {"vdb", virtio("0b.0", "4"), ""}, {"vdc", virtio("0c.0", "5"), ""}},
			Options{Disks: []string{"vda", "vdb"}}, "vda vdc"},
		{"VirtIO with serial numbers: the places were counted anew after a disk was taken away",
			[]disk{{"vda", virtio("0a.0", "3"), "s1"}, {"vdb", virtio("0b.0", "4"), "s2"}, {"vdc", virtio("0c.0", "5"), "s3"}, {"vdd", virtio("0d.0", "6"), "s4"}},
			[]disk{{"vda", virtio("0a.0", "3"), "s1"}, {"vdb", virtio("0b.0", "4"), "s3"}, {"vdc", virtio("0c.0", "5"), "s4"}},
			Options{Disks: []string{"vda", "vdc"}}, "vda vdb"},
		{"VirtIO, all with one serial number: by their places",
			[]disk{{"vda", virtio("0a.0", "3"), "s"}, {"vdb", virtio("0b.0", "4"), "s"}, {"vdc", virtio("0c.0", "5"), "s"}},
			[]disk{{"vda", virtio("0a.0", "3"), "s"}, {"vdc", virtio("0b.0", "4"), "s"}, {"vdb", virtio("0c.0", "5"), "s"}},
			Options{Disks: []string{"vda", "vdb"}}, "vda vdc"},
		{"with a disk that has its name for good",
			[]disk{{"xvda", "vbd-51712/block", ""}, {"sda", on(2, 0), ""}, {"sdb", on(2, 1), ""}},
			[]disk{{"xvda", "vbd-51712/block", ""}, {"sdb", on(2, 0), ""}, {"sda", on(2, 1), ""}},
			Options{Disks: []string{"sda", "xvda"}}, "sdb xvda"},
		{"the names stayed",
			[]disk{{"sda", on(2, 0), ""}, {"sdb", on(2, 1), ""}, {"sdc", on(2, 2), ""}},
			[]disk{{"sda", on(1, 0), ""}, {"sdb", on(1, 1), ""}, {"sdc", on(1, 2), ""}},
			Options{Disks: []string{"sda", "sdc"}}, "sda sdc"},
		{"one of them is gone, and the one left out has its name",
			[]disk{{"sda", on(2, 0), ""}, {"sdb", on(2, 1), ""}, {"sdc", on(2, 2), ""}},
			[]disk{{"sda", on(2, 0), ""}, {"sdb", on(2, 2), ""}},
			Options{Disks: []string{"sda", "sdb"}}, "refused: sdb is now the name of the disk that was sdc"},
		{"one of them is gone and a new one has its name: by name, and what is held to the earlier set judges it",
			[]disk{{"sda", on(2, 0), ""}, {"sdb", on(2, 1), ""}, {"sdc", on(2, 2), ""}},
			[]disk{{"sda", on(2, 0), ""}, {"sdb", on(2, 3), ""}, {"sdc", on(2, 2), ""}},
			Options{Disks: []string{"sda", "sdb"}}, "sda sdb"},
		{"nothing is known of one, and the one left out has the name of another",
			[]disk{{"sda", fc("0"), ""}, {"sdb", on(2, 1), ""}, {"sdc", on(2, 2), ""}},
			[]disk{{"sda", fc("0"), ""}, {"sdc", on(2, 1), ""}, {"sdb", on(2, 2), ""}},
			Options{Disks: []string{"sda", "sdb"}}, "refused: sdb is now the name of the disk that was sdc"},
		{"nothing is known to stay: by name",
			[]disk{{"sda", fc("0"), ""}, {"sdb", fc("1"), ""}},
			[]disk{{"sdb", fc("0"), ""}, {"sda", fc("1"), ""}},
			Options{Disks: []string{"sdb"}}, "sdb"},
	} {
		m := madeSys{t, t.TempDir()}
		start := func(disks []disk, o Options) (all, chosen []inventory.Disk, err error) {
			if err := os.RemoveAll(filepath.Join(m.dir, "sys")); err != nil {
				t.Fatal(err)
			}
			for _, d := range disks {
				var files []string
				if strings.HasPrefix(d.name, "nvme") {
					files = []string{"wwid=" + d.id}
				} else if strings.HasPrefix(d.name, "vd") {
					files = []string{"serial=" + d.id}
				} else if d.id != "" {
					files = []string{"device/wwid=" + d.id}
				}
				m.add(d.name, d.under, true, files...)
			}
			all, err = listDisks(filepath.Join(m.dir, "sys/block"), filepath.Join(m.dir, "dev"), filepath.Join(m.dir, "mountinfo"), &o)
			return all, selectDisks(all, o), err
		}
		all, chosen, err := start(c.then, c.o)
		if err != nil {
			t.Fatal(err)
		}
		c.o.Places, c.o.LeftPlaces = map[string]string{}, map[string]string{}
		for _, d := range chosen {
			c.o.Places[d.Name] = d.Place
		}
		for _, d := range selectDisks(all, Options{}) {
			if _, ours := c.o.Places[d.Name]; !ours && d.Place != "" && len(c.o.Exclude) == 0 {
				c.o.LeftPlaces[d.Name] = d.Place
			}
		}
		_, chosen, err = start(c.since, c.o)
		if why := strings.TrimPrefix(c.want, "refused: "); why != c.want {
			if err == nil || !strings.Contains(err.Error(), why) {
				t.Errorf("%s: %v, want it refused: %s", c.what, err, why)
			}
			continue
		}
		var got []string
		for _, d := range chosen {
			got = append(got, d.Name)
		}
		if s := strings.Join(got, " "); err != nil || s != c.want {
			t.Errorf("%s: %s is read (%v), want %s", c.what, s, err, c.want)
		}
	}
}
