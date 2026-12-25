//go:build linux

package receiver

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Each disk of the source goes to the new machine's disk in the same position,
// the system's own to the first, which is the one the machine starts from. The
// kernel looks at its SCSI, IDE, SATA and NVMe disks all at once and gives the
// names sda, sdb ... in the order in which they answer: another one at another
// start. Where a disk sits stays.
func TestDisksComeInTheOrderOfTheirPlaces(t *testing.T) {
	const pci = "devices/pci0000:00/"
	for _, c := range []struct {
		what  string
		disks [][2]string // where the device is, and the name it got at this start
		want  []string
	}{
		{"IDE disks of a VM", [][2]string{
			{pci + "0000:00:01.1/ata1/host0/target0:0:0/0:0:0:0/block", "sdb"},
			{pci + "0000:00:01.1/ata1/host0/target0:0:1/0:0:1:0/block", "sda"},
			{pci + "0000:00:01.1/ata2/host1/target1:0:1/1:0:1:0/block", "sdc"},
		}, []string{"/dev/sdb", "/dev/sda", "/dev/sdc"}},
		{"many ports", [][2]string{
			{pci + "0000:00:1f.2/ata9/host8/target8:0:0/8:0:0:0/block", "sdc"},
			{pci + "0000:00:1f.2/ata10/host9/target9:0:0/9:0:0:0/block", "sda"},
			{pci + "0000:00:1f.2/ata11/host10/target10:0:0/10:0:0:0/block", "sdb"},
		}, []string{"/dev/sdc", "/dev/sda", "/dev/sdb"}},
		{"two controllers whose drivers came in another order", [][2]string{
			{pci + "0000:00:02.0/0000:03:00.0/host12/target12:2:0/12:2:0:0/block", "sdb"},
			{pci + "0000:00:02.0/0000:03:00.0/host12/target12:2:1/12:2:1:0/block", "sdc"},
			{pci + "0000:00:1f.2/ata1/host0/target0:0:0/0:0:0:0/block", "sda"},
		}, []string{"/dev/sdb", "/dev/sdc", "/dev/sda"}},
		{"a USB disk on a controller before that of the machine's own", [][2]string{
			{pci + "0000:00:14.0/usb1/1-3/1-3:1.0/host6/target6:0:0/6:0:0:0/block", "sda"},
			{pci + "0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0/block", "sdb"},
		}, []string{"/dev/sdb", "/dev/sda"}},
		{"NVMe disks", [][2]string{
			{pci + "0000:00:1c.0/0000:02:00.0/nvme/nvme1", "nvme1n1"},
			{pci + "0000:00:1c.4/0000:05:00.0/nvme/nvme0", "nvme0n1"},
			{pci + "0000:00:1c.4/0000:05:00.0/nvme/nvme0", "nvme0n2"},
		}, []string{"/dev/nvme1n1", "/dev/nvme0n1", "/dev/nvme0n2"}},
		{"VirtIO disks, which are looked at one after the other", [][2]string{
			{pci + "0000:00:0b.0/virtio3/block", "vda"},
			{pci + "0000:00:0a.0/virtio4/block", "vdb"},
		}, []string{"/dev/vda", "/dev/vdb"}},
	} {
		sys := t.TempDir()
		if err := os.Mkdir(filepath.Join(sys, "block"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, d := range c.disks {
			dir := filepath.Join(sys, d[0], d[1])
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for f, v := range map[string]string{"size": "83886080", "removable": "0", "ro": "0"} {
				if err := os.WriteFile(filepath.Join(dir, f), []byte(v+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(filepath.Join("..", d[0], d[1]), filepath.Join(sys, "block", d[1])); err != nil {
				t.Fatal(err)
			}
		}
		got, err := listDisks(filepath.Join(sys, "block"))
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v %v, want %v", c.what, got, err, c.want)
		}
	}
}
