package inventory

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
)

// Volumes that are encrypted on the disk are noticed when a machine's disks
// are listed, so that the person hears it before hours of copying and not at
// the cutover.
func TestProbeEncrypted(t *testing.T) {
	const ss = 512
	mbr := func(parts ...uint32) []byte { // start sectors; 0 = empty entry
		d := make([]byte, 64<<20)
		d[510], d[511] = 0x55, 0xaa
		for i, s := range parts {
			if s == 0 {
				continue
			}
			e := d[446+i*16:]
			e[4] = 0x07
			binary.LittleEndian.PutUint32(e[8:], s)
		}
		return d
	}
	bde := func(d []byte, sector uint32) {
		copy(d[int(sector)*ss:], []byte{0xeb, 0x58, 0x90, '-', 'F', 'V', 'E', '-', 'F', 'S', '-'})
	}
	ntfs := func(d []byte, sector uint32) {
		copy(d[int(sector)*ss:], []byte{0xeb, 0x52, 0x90, 'N', 'T', 'F', 'S', ' ', ' ', ' ', ' '})
	}
	luks := func(d []byte, sector uint32) { copy(d[int(sector)*ss:], []byte{'L', 'U', 'K', 'S', 0xba, 0xbe, 0, 2}) }

	plain := mbr(2048, 40000)
	ntfs(plain, 2048)
	ntfs(plain, 40000)
	if got := ProbeEncrypted(bytes.NewReader(plain), ss); got != "" {
		t.Fatalf("plain NTFS taken for encrypted: %v", got)
	}

	win := mbr(2048, 40000)
	ntfs(win, 2048)
	bde(win, 40000)
	if got := ProbeEncrypted(bytes.NewReader(win), ss); got != ("BitLocker, partition 2") {
		t.Fatalf("BitLocker on an MBR disk: %v", got)
	}

	lin := mbr(2048, 0, 60000)
	luks(lin, 60000)
	if got := ProbeEncrypted(bytes.NewReader(lin), ss); got != ("LUKS, partition 3") {
		t.Fatalf("LUKS on an MBR disk: %v", got)
	}

	// GPT: protective MBR, header in sector 1, entries from sector 2.
	gpt := make([]byte, 64<<20)
	gpt[510], gpt[511] = 0x55, 0xaa
	gpt[446+4] = 0xee
	h := gpt[ss:]
	copy(h, "EFI PART")
	binary.LittleEndian.PutUint64(h[72:], 2)
	binary.LittleEndian.PutUint32(h[80:], 128)
	binary.LittleEndian.PutUint32(h[84:], 128)
	ent := func(i int, start uint64) {
		e := gpt[2*ss+i*128:]
		e[0] = 1 // any type
		binary.LittleEndian.PutUint64(e[32:], start)
	}
	ent(0, 2048)
	ent(1, 40000)
	ent(3, 90000) // entry 3 empty
	bde(gpt, 90000)
	ntfs(gpt, 40000)
	if got := ProbeEncrypted(bytes.NewReader(gpt), ss); got != ("BitLocker, partition 4") {
		t.Fatalf("BitLocker on a GPT disk: %v", got)
	}

	whole := make([]byte, 8<<20)
	luks(whole, 0)
	if got := ProbeEncrypted(bytes.NewReader(whole), ss); got != ("LUKS, whole disk") {
		t.Fatalf("LUKS on a disk without partitions: %v", got)
	}

	if got := ProbeEncrypted(bytes.NewReader(make([]byte, 4<<20)), ss); got != "" {
		t.Fatalf("an empty disk: %v", got)
	}
	if got := ProbeEncrypted(bytes.NewReader(nil), ss); got != "" {
		t.Fatalf("an unreadable disk: %v", got)
	}
}

// fveVolume writes a BitLocker volume (Windows 7 and later) at byte off of
// d: its header, and one metadata copy 64 KiB in whose key protectors are
// prot (0 = the clear key of a suspended volume, 0x0100 TPM, 0x0800
// recovery password).
func fveVolume(d []byte, off int, prot ...uint16) {
	copy(d[off:], []byte{0xeb, 0x58, 0x90, '-', 'F', 'V', 'E', '-', 'F', 'S', '-'})
	copy(d[off+160:], bitLockerW7)
	binary.LittleEndian.PutUint64(d[off+176:], 64<<10)
	m := d[off+64<<10:]
	copy(m, "-FVE-FS-")
	binary.LittleEndian.PutUint16(m[10:], 2)
	p := 112
	// An entry before the keys (a description, type 7, value type 2).
	binary.LittleEndian.PutUint16(m[p:], 16)
	binary.LittleEndian.PutUint16(m[p+2:], 7)
	binary.LittleEndian.PutUint16(m[p+4:], 2)
	p += 16
	for _, pt := range prot {
		binary.LittleEndian.PutUint16(m[p:], 44)
		binary.LittleEndian.PutUint16(m[p+2:], 2)
		binary.LittleEndian.PutUint16(m[p+4:], 8)
		binary.LittleEndian.PutUint16(m[p+6:], 1)
		binary.LittleEndian.PutUint16(m[p+34:], pt)
		p += 44
	}
	binary.LittleEndian.PutUint32(m[64:], uint32(p-64))
	binary.LittleEndian.PutUint32(m[68:], 1)
	binary.LittleEndian.PutUint32(m[72:], 48)
	binary.LittleEndian.PutUint32(m[76:], uint32(p-64))
}

// A BitLocker volume whose protection is suspended keeps its key in the
// clear (the lab, 2026-12-11: such a copy started on HCI without asking for
// a key): it is told apart from one that is locked.
func TestProbeEncryptedSuspended(t *testing.T) {
	const ss = 512
	disk := func(prot ...uint16) []byte {
		d := make([]byte, 64<<20)
		d[510], d[511] = 0x55, 0xaa
		e := d[446+16:]
		e[4] = 0x07
		binary.LittleEndian.PutUint32(e[8:], 40000)
		fveVolume(d, 40000*ss, prot...)
		return d
	}
	if got := ProbeEncrypted(bytes.NewReader(disk(0x0100, 0x0800)), ss); got != "BitLocker, partition 2" {
		t.Fatalf("TPM and recovery password: %q", got)
	}
	if got := ProbeEncrypted(bytes.NewReader(disk(0x0100, 0x0800, 0)), ss); got != "BitLocker suspended, partition 2" {
		t.Fatalf("suspended (a clear key beside the others): %q", got)
	}
	// The metadata cannot be read as such: taken for locked.
	d := disk(0)
	copy(d[40000*ss+64<<10:], "-XXX-XX-")
	if got := ProbeEncrypted(bytes.NewReader(d), ss); got != "BitLocker, partition 2" {
		t.Fatalf("unreadable metadata: %q", got)
	}
	// Windows Vista's header (no identifier at 160): not judged.
	d = disk(0)
	copy(d[40000*ss+160:], make([]byte, 16))
	if got := ProbeEncrypted(bytes.NewReader(d), ss); got != "BitLocker, partition 2" {
		t.Fatalf("a header without the Windows 7 identifier: %q", got)
	}
}

// A BitLocker volume that the running Windows does not have open is told
// apart: the agent there copies it encrypted, every other one decrypted.
func TestBitLockerVolumeThatIsLocked(t *testing.T) {
	vs := []EncVolume{{Kind: "BitLocker", Part: 2, Start: 1 << 20}, {Kind: "BitLocker", Part: 3, Start: 9 << 20}, {Kind: BitLockerSuspended, Part: 4, Start: 20 << 20}, {Kind: "LUKS", Part: 5, Start: 30 << 20}}
	got := EncryptedText(NotOpen(vs, func(start int64) bool { return start == 1<<20 || start == 20<<20 }))
	if want := "BitLocker, partition 2; BitLocker locked, partition 3; BitLocker suspended, partition 4; LUKS, partition 5"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := EncryptedText(NotOpen([]EncVolume{{Kind: "BitLocker"}}, func(int64) bool { return false })); got != "BitLocker locked, whole disk" {
		t.Fatalf("a disk that is one volume: %q", got)
	}
}

// Who keeps the key of a LUKS volume: its header names it in the clear. A TPM
// does not travel; a passphrase and a Tang server on the network do.
func TestLUKSKeyInTheTPM(t *testing.T) {
	clevis := func(pin string) string {
		return `{"type":"clevis","keyslots":["1"],"jwe":{"protected":"` + base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"dir","clevis":{"pin":"`+pin+`"},"enc":"A256GCM"}`)) + `"}}`
	}
	volume := func(version uint16, size uint64, tokens string) []byte {
		b := make([]byte, 5<<20)
		copy(b, "LUKS\xba\xbe")
		binary.BigEndian.PutUint16(b[6:], version)
		binary.BigEndian.PutUint64(b[8:], size)
		copy(b[4096:], `{"keyslots":{"0":{"type":"luks2"}},"tokens":{`+tokens+`},"segments":{}}`)
		return b
	}
	long := `"0":{"type":"other","note":"` + strings.Repeat("x", 200<<10) + `"},"1":{"type":"ubuntu-fde"}` // longer than one read
	for name, c := range map[string]struct {
		vol  []byte
		want string
	}{
		"systemd-cryptenroll": {volume(2, 16384, `"0":{"type":"systemd-recovery"},"1":{"type":"systemd-tpm2","keyslots":["1"]}`), LUKSTPM},
		"Ubuntu's own":        {volume(2, 2<<20, `"0":{"type":"ubuntu-fde-recovery"},"1":{"type":"ubuntu-fde"}`), LUKSTPM},
		"clevis with a TPM":   {volume(2, 16384, `"0":`+clevis("tpm2")), LUKSTPM},
		"clevis with Tang":    {volume(2, 16384, `"0":`+clevis("tang")), "LUKS"},
		"a long header":       {volume(2, 4<<20, long), LUKSTPM},
		"a passphrase":        {volume(2, 16384, ""), "LUKS"},
		"a security key":      {volume(2, 16384, `"0":{"type":"systemd-fido2"}`), "LUKS"},
		"version 1":           {volume(1, 16384, `"0":{"type":"systemd-tpm2"}`), "LUKS"},
		"no size":             {volume(2, 0, `"0":{"type":"systemd-tpm2"}`), "LUKS"},
		"cut off":             {volume(2, 16384, `"0":{"type":"systemd-tpm2"}`)[:4100], "LUKS"},
	} {
		if got := ProbeEncrypted(bytes.NewReader(c.vol), 512); got != c.want+", whole disk" {
			t.Errorf("%s: %q", name, got)
		}
	}
}
