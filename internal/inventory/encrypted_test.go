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
