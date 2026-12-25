package transfer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A VHD, VHDX, VMDK or QCOW2 file is not a raw disk: its container would be
// copied. It is refused with its format and the command that converts it.
func TestImageThatIsNotRaw(t *testing.T) {
	dir := t.TempDir()
	file := func(name, head, tail string) string {
		b := make([]byte, 1<<20)
		copy(b, head)
		copy(b[len(b)-512:], tail)
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	boot := "\xeb\x63\x90" // a boot sector's first bytes
	for _, c := range []struct{ name, head, tail, kind, qemu string }{
		{"new.vhdx", "vhdxfile", "", "VHDX", "vhdx"},
		{"dynamic.vhd", "conectix", "conectix", "VHD", "vpc"},
		{"fixed.vhd", boot, "conectix", "VHD", "vpc"},
		{"sparse.vmdk", "KDMV", "", "VMDK", "vmdk"},
		{"text.vmdk", "# Disk DescriptorFile\nversion=1", "", "VMDK", "vmdk"},
		{"old.qcow2", "QFI\xfb", "", "QCOW2", "qcow2"},
	} {
		p := file(c.name, c.head, c.tail)
		d, err := OpenImage(p, 0)
		if err == nil {
			d.Close()
			t.Errorf("%s was taken for a raw disk", c.name)
			continue
		}
		if s := err.Error(); !strings.Contains(s, " is a "+c.kind+" image") || !strings.Contains(s, `qemu-img convert -f `+c.qemu+` -O raw "`+p+`" "`+p+`.raw"`) {
			t.Errorf("%s: %s", c.name, s)
		}
	}
	d, err := OpenImage(file("disk-flat.vmdk", boot, ""), 0)
	if err != nil {
		t.Fatalf("a raw disk whatever its name: %v", err)
	}
	d.Close()
	small := filepath.Join(dir, "empty.raw")
	os.WriteFile(small, nil, 0o600)
	if d, err := OpenImage(small, 0); err != nil {
		t.Fatalf("an empty file: %v", err)
	} else {
		d.Close()
	}
}
