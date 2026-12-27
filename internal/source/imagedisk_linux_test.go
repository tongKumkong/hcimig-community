package source

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// The disk of a VM is on its host often no file (Proxmox VE and KVM keep it on LVM or ZFS).
// Sent with --image it has its real size; the system says 0 for the path (education-7).
func TestADiskOfAVMThatIsNoFile(t *testing.T) {
	img := filepath.Join(t.TempDir(), "disk.img")
	b := make([]byte, 8<<20)
	copy(b[440:], "\x11\x22\x33\x44\x00\x00\x80\x20\x21\x00\x83")
	b[454], b[459] = 8, 0x30 // one partition from sector 2048
	b[510], b[511] = 0x55, 0xAA
	copy(b[len(b)-9:], "the end..")
	if err := os.WriteFile(img, b, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("losetup", "-f", "--show", img).CombinedOutput()
	if err != nil { // BusyBox knows no --show
		if out, err = exec.Command("sh", "-c", `d=$(losetup -f) && losetup "$d" "$1" && echo "$d"`, "sh", img).CombinedOutput(); err != nil {
			t.Skipf("no loop devices here: %v %s", err, out)
		}
	}
	dev := strings.TrimSpace(string(out))
	defer exec.Command("losetup", "-d", dev).Run()

	m, err := Inventory(Options{Images: []string{dev}})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Disks) != 1 || m.Disks[0].Size != int64(len(b)) || m.Disks[0].Table != "mbr" {
		t.Fatalf("the disk: %+v", m.Disks)
	}
	d, err := transfer.OpenImage(dev, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	end := make([]byte, 9)
	if _, err := d.ReadAt(end, d.Size()-9); err != nil || string(end) != "the end.." {
		t.Errorf("its end: %q %v", end, err)
	}

	// A write to it is no other machine: the next run finds its set-up again.
	id := m.MachineID
	w, err := os.OpenFile(dev, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	w.WriteAt([]byte("written"), 5<<20)
	w.Close()
	if m, err = Inventory(Options{Images: []string{dev}}); err != nil || m.MachineID != id {
		t.Errorf("after a write: %v, %q is not %q", err, m.MachineID, id)
	}

	for _, p := range []string{"/dev/null", t.TempDir()} {
		if d, err := transfer.OpenImage(p, 0); err == nil || !strings.Contains(err.Error(), "neither an image file nor a disk") {
			t.Errorf("%s: %v %v", p, d, err)
		}
	}
}
