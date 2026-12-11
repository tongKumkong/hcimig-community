package inventory

import (
	"bytes"
	"encoding/binary"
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
