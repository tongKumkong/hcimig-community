package source

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// GPT partition type GUIDs as they are stored on disk (mixed endian).
var (
	gptESP      = [16]byte{0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11, 0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b}
	gptBIOSBoot = [16]byte{0x48, 0x61, 0x68, 0x21, 0x49, 0x64, 0x6f, 0x6e, 0x74, 0x4e, 0x65, 0x65, 0x64, 0x45, 0x46, 0x49}
	gptLinuxFS  = [16]byte{0xaf, 0x3d, 0xc6, 0x0f, 0x83, 0x84, 0x72, 0x47, 0x8e, 0x79, 0x3d, 0x69, 0xd8, 0x47, 0x7d, 0xe4}
	gptLinuxLVM = [16]byte{0x79, 0xd3, 0xd6, 0xe6, 0x07, 0xf4, 0xc2, 0x3c, 0xa6, 0xb6, 0xfb, 0x4c, 0x4d, 0x8a, 0xbb, 0x6b}
)

// gptImage writes a sparse 64 MiB raw disk image with a protective MBR and
// a GPT whose partitions have the given types, as an installer leaves it.
func gptImage(t *testing.T, types ...[16]byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "disk.raw")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(64 << 20); err != nil {
		t.Fatal(err)
	}
	mbr := make([]byte, 512)
	mbr[446+4] = 0xee
	binary.LittleEndian.PutUint32(mbr[446+8:], 1)
	binary.LittleEndian.PutUint32(mbr[446+12:], (64<<20)/512-1)
	mbr[510], mbr[511] = 0x55, 0xaa
	hdr := make([]byte, 512)
	copy(hdr, "EFI PART")
	binary.LittleEndian.PutUint64(hdr[72:], 2)   // partition entries start at LBA 2
	binary.LittleEndian.PutUint32(hdr[80:], 128) // 128 entries
	binary.LittleEndian.PutUint32(hdr[84:], 128) // of 128 bytes
	ents := make([]byte, 128*128)
	for i, ty := range types {
		copy(ents[i*128:], ty[:])
		binary.LittleEndian.PutUint64(ents[i*128+32:], uint64(2048+i*4096))
		binary.LittleEndian.PutUint64(ents[i*128+40:], uint64(2048+i*4096+4095))
	}
	for off, b := range map[int64][]byte{0: mbr, 512: hdr, 1024: ents} {
		if _, err := f.WriteAt(b, off); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func mbrImage(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "disk.raw")
	mbr := make([]byte, 512)
	mbr[446], mbr[446+4] = 0x80, 0x83 // /boot, active
	mbr[446+16+4] = 0x8e              // LVM
	mbr[510], mbr[511] = 0x55, 0xaa
	if err := os.WriteFile(p, mbr, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(p, 64<<20); err != nil {
		t.Fatal(err)
	}
	return p
}

// "hcimig agent --image FILE" reports the firmware the disk was installed
// for: a GPT disk with an EFI system partition is UEFI (and the new VM is
// created with UEFI firmware), an MBR disk or a GPT disk that boots through
// a BIOS boot partition is BIOS. The computer the agent runs on has no say.
func TestImageFirmwareFromDisk(t *testing.T) {
	for _, c := range []struct {
		name, img, table, firmware string
	}{
		{"Anaconda UEFI layout (ESP, /boot, LVM)", gptImage(t, gptESP, gptLinuxFS, gptLinuxLVM), "gpt", "uefi"},
		{"GPT for BIOS (BIOS boot partition)", gptImage(t, gptBIOSBoot, gptLinuxFS, gptLinuxLVM), "gpt", "bios"},
		{"GPT without boot partitions", gptImage(t, gptLinuxFS), "gpt", "bios"},
		{"Anaconda BIOS layout (MBR)", mbrImage(t), "mbr", "bios"},
	} {
		m, err := Inventory(Options{Images: []string{c.img}})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if m.Firmware != c.firmware || len(m.Disks) != 1 || m.Disks[0].Table != c.table {
			t.Errorf("%s: firmware %q, disks %+v; want %s on a %s disk", c.name, m.Firmware, m.Disks, c.firmware, c.table)
		}
		if m.Platform != "image" || len(m.NICs) != 0 {
			t.Errorf("%s: an image must not report this computer's platform or cards: %q %v", c.name, m.Platform, m.NICs)
		}
	}
}

// Several images sent from one computer were several sources of one name, that computer's.
func TestAnImageIsCalledLikeItsFile(t *testing.T) {
	for file, want := range map[string]string{
		"/exports/web01.raw": "web01", "/exports/web01-disk1.img": "web01-disk1", "/exports/db.old.raw": "db.old",
		"/exports/web01/disk0.raw": "web01", "/exports/web01/Disk 2.img": "web01", "/exports/web01/disk": "web01", "/exports/web01/.raw": "web01",
		"/disk0.raw": "disk0", "/dev/disk2": "disk2", "/dev/sdb": "sdb",
	} {
		if got := ImageName(filepath.FromSlash(file)); got != want {
			t.Errorf("%s is called %q, want %q", file, got, want)
		}
	}
}

// Two images sent from one computer are two sources, whatever the files are called; the
// same file sent again is the same one (the lab, 2026-12-25: the second image took the
// place of the first and was written over its new VM).
func TestEachImageIsItsOwnSource(t *testing.T) {
	id := func(files ...string) string {
		t.Helper()
		m, err := Inventory(Options{Images: files})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(m.MachineID, inventory.ImageID) {
			t.Fatalf("%v: identity %q", files, m.MachineID)
		}
		return m.MachineID
	}
	disk := func(dir string, signature byte, size int64) string {
		p := filepath.Join(dir, "disk0.raw")
		b := make([]byte, 512)
		b[440], b[510], b[511] = signature, 0x55, 0xaa
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(p, size); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b := t.TempDir(), t.TempDir()
	web, db := disk(a, 1, 8<<20), disk(b, 1, 8<<20)
	written := time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC)
	at := func(when time.Time) {
		t.Helper()
		if err := os.Chtimes(web, when, when); err != nil {
			t.Fatal(err)
		}
	}
	at(written)
	first := id(web)
	for what, other := range map[string]string{
		"the same name in another folder": id(db),
		"with a second disk":              id(web, db),
		"another disk under the same path": func() string {
			disk(a, 2, 8<<20)
			at(written)
			return id(web)
		}(),
		"another size under the same path": func() string {
			disk(a, 1, 9<<20)
			at(written)
			return id(web)
		}(),
		"a clone of the same template written over it": func() string {
			disk(a, 1, 8<<20)
			at(written.Add(time.Hour))
			return id(web)
		}(),
	} {
		if other == first {
			t.Errorf("%s: the same source", what)
		}
	}
	disk(a, 1, 8<<20)
	at(written)
	if again := id(web); again != first {
		t.Errorf("the same file sent again is another source: %q, %q", first, again)
	}
}
