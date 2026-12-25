package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The disk of a Server 2003 from a Smart Array controller, as a file: the
// command writes the numbers of the new VM's BIOS, and has nothing to do the
// second time.
func TestBootsectorCommand(t *testing.T) {
	disk := filepath.Join(t.TempDir(), "disk")
	f, err := os.Create(disk)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(10 << 30); err != nil { // takes no room
		t.Skip(err)
	}
	mbr, boot := make([]byte, 512), make([]byte, 1024)
	copy(mbr[446:], []byte{0x80, 1, 1, 0, 7, 254, 0xE0, 0xFF, 32, 0, 0, 0})
	binary.LittleEndian.PutUint32(mbr[458:], 20<<20-4096)
	copy(boot[3:], "NTFS    ")
	copy(boot[0x0B:], []byte{0, 2})
	copy(boot[0x18:], []byte{32, 0, 255, 0, 32})
	copy(boot[512:], "\x05\x00N\x00T\x00L\x00D\x00R\x00")
	for _, b := range [][]byte{mbr, boot} {
		b[510], b[511] = 0x55, 0xAA
	}
	f.WriteAt(mbr, 0)
	f.WriteAt(boot, 32*512)
	f.Close()

	line, code := bootsectorRun([]string{disk})
	if code != 0 || !strings.HasPrefix(line, "set 63 sectors per track and 255 heads (boot sector 32 said 32 and 255; ") {
		t.Fatalf("%q, status %d", line, code)
	}
	got := make([]byte, 4)
	if f, err = os.Open(disk); err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.ReadAt(got, 32*512+0x18); string(got) != "\x3F\x00\xFF\x00" {
		t.Errorf("the boot sector says % x", got)
	}
	if line, code = bootsectorRun([]string{disk}); code != 0 || !strings.HasPrefix(line, "fits") {
		t.Errorf("the second time: %q, status %d", line, code)
	}
	if line, code = bootsectorRun([]string{disk + "-gone"}); code != 1 || line == "" {
		t.Errorf("a disk that is not there: %q, status %d", line, code)
	}
	if _, code = bootsectorRun(nil); code != 2 {
		t.Errorf("without a disk: status %d", code)
	}
}
