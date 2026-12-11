package receiver

import (
	"os"
	"path/filepath"
	"testing"
)

// A look that recognises no system says when the disks hold encrypted
// volumes: what the machine runs could not be read, it is not absent (the
// lab, 2026-12-11: a domain controller under BitLocker was recorded as
// "nothing found").
func TestLookNamesEncryptedDisks(t *testing.T) {
	dir := t.TempDir()
	disk := func(name string, bitlocker bool) string {
		d := make([]byte, 3<<20)
		d[510], d[511] = 0x55, 0xaa
		e := d[446:]
		e[4] = 0x07
		e[9] = 0x08 // partition 1 at sector 2048
		if bitlocker {
			copy(d[2048*512:], []byte{0xeb, 0x58, 0x90, '-', 'F', 'V', 'E', '-', 'F', 'S', '-'})
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, d, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	sys, data := disk("sda", true), disk("sdb", false)
	if got := encryptedOn([]string{sys, data, filepath.Join(dir, "gone")}); got != sys+": BitLocker, partition 1" {
		t.Fatalf("encrypted disks: %q", got)
	}
	if got := encryptedOn([]string{data}); got != "" {
		t.Fatalf("plain disk: %q", got)
	}
	// The probe's own answer cannot say it: only this side does.
	g, err := ParseLook([]byte(`{"encrypted":"anything"}`))
	if err != nil || g.Encrypted != "" {
		t.Fatalf("taken from the probe: %+v %v", g, err)
	}
}
