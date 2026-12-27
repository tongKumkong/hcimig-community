//go:build linux

package receiver

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/transfer"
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
		}, []string{"/dev/sdb"}},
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
		got, _, err := listDisks(madeBlock(t, c.disks), nil)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v %v, want %v", c.what, got, err, c.want)
		}
	}
}

// madeBlock: a /sys/block with these disks (where the device is, and its name).
func madeBlock(t *testing.T, disks [][2]string) string {
	t.Helper()
	sys := t.TempDir()
	if err := os.Mkdir(filepath.Join(sys, "block"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range disks {
		dir := filepath.Join(sys, d[0], d[1])
		if err := os.MkdirAll(filepath.Join(dir, "device"), 0o755); err != nil {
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
	return filepath.Join(sys, "block")
}

const (
	ownPlace = "devices/pci0000:00/0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0/block"
	usbPlace = "devices/pci0000:00/0000:00:14.0/usb2/2-1/2-1:1.0/host6/target6:0:0/6:0:0:0/block"
	usbOther = "devices/pci0000:00/0000:00:14.0/usb1/1-3/1-3:1.0/host7/target7:0:0/7:0:0:0/block"
)

// A disk in a USB case does not call itself removable. On a new machine with
// the owner's backup still plugged in it was one more destination: the second
// disk of the source was written over the backup.
func TestADiskOnUSBIsWrittenToOnlyWhenAPersonChoseIt(t *testing.T) {
	block := madeBlock(t, [][2]string{{usbPlace, "sda"}, {ownPlace, "sdb"}, {usbOther, "sdc"}})
	at, err := filepath.EvalSymlinks(filepath.Join(block, "sda"))
	if err != nil {
		t.Fatal(err)
	}
	a, c := transfer.DiskRef{Name: "sda", Size: 40 << 30}, transfer.DiskRef{Name: "sdc", Size: 40 << 30}
	for _, k := range []struct {
		what   string
		chosen []string
		want   []string
		left   []transfer.DiskRef
	}{
		{"nobody chose one", nil, []string{"/dev/sdb"}, []transfer.DiskRef{a, c}},
		{"an empty line of the list is no choice", []string{""}, []string{"/dev/sdb"}, []transfer.DiskRef{a, c}},
		{"one by its name, after the machine's own", []string{"sdc"}, []string{"/dev/sdb", "/dev/sdc"}, []transfer.DiskRef{a}},
		{"one by its place", []string{at}, []string{"/dev/sdb", "/dev/sda"}, []transfer.DiskRef{c}},
		{"another disk was in that place when it was chosen", []string{strings.Replace(at, "host6", "host5", 1)}, []string{"/dev/sdb"}, []transfer.DiskRef{a, c}},
	} {
		got, left, err := listDisks(block, k.chosen)
		if err != nil || !reflect.DeepEqual(got, k.want) || !reflect.DeepEqual(left, k.left) {
			t.Errorf("%s: written to %v, left %v, %v; want %v, left %v", k.what, got, left, err, k.want, k.left)
		}
	}
}

// The adaptation looks for the copied system on every disk that the machine
// shows. A backup of a whole machine on USB holds one too. The stick that this
// system was started from, and the machine's own disks, stay.
func TestDisksOnUSBAreOutOfReachForTheAdaptation(t *testing.T) {
	block := madeBlock(t, [][2]string{{usbPlace, "sda"}, {ownPlace, "sdb"}, {usbOther, "sdc"}, {strings.Replace(ownPlace, "ata1", "ata2", 1), "sdd"}, {strings.Replace(usbOther, "1-3", "1-4", 2), "sde"}})
	dev := t.TempDir()
	if err := os.WriteFile(filepath.Join(dev, "sde"), append(make([]byte, 32768), fmt.Sprintf("\x01CD001%34sHCIMIG%30s", "", "")...), 0o644); err != nil {
		t.Fatal(err)
	}
	var gone []string
	look := func() {
		at, _ := filepath.Glob(filepath.Join(block, "*/device/delete"))
		for _, p := range at {
			gone = append(gone, filepath.Base(filepath.Dir(filepath.Dir(p))))
		}
	}
	if err := hideUSB(block, dev, nil, []transfer.TargetInfo{{Device: "/dev/sdb"}, {Device: "/dev/sdc"}}); err != nil {
		t.Fatal(err)
	}
	if look(); fmt.Sprint(gone) != "[sda]" {
		t.Errorf("taken away: %v; want only sda, the disk on USB that is no destination", gone)
	}
	if err := os.RemoveAll(filepath.Join(block, "sdc", "device")); err != nil {
		t.Fatal(err)
	}
	if err := hideUSB(block, dev, nil, []transfer.TargetInfo{{Device: "/dev/sdb"}}); err == nil || !strings.Contains(err.Error(), "sdc on USB") || !strings.Contains(err.Error(), "unplug it") {
		t.Errorf("a disk on USB that stays in reach: %v; want a refusal that names it", err)
	}
}
