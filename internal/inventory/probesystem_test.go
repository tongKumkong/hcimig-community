package inventory

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestProbeSystem(t *testing.T) {
	disk := func(parts ...func(b []byte, at int)) []byte {
		b := make([]byte, 4<<20)
		for i, p := range parts {
			at := (i + 1) << 20
			e := b[446+i*16:]
			e[4] = 0x83
			binary.LittleEndian.PutUint32(e[8:], uint32(at/512))
			p(b, at)
		}
		b[510], b[511] = 0x55, 0xaa
		return b
	}
	ntfs := func(b []byte, at int) { copy(b[at+3:], "NTFS    ") }
	ext := func(b []byte, at int) { binary.LittleEndian.PutUint16(b[at+1024+56:], 0xEF53) }
	xfs := func(b []byte, at int) { copy(b[at:], "XFSB") }
	lvm := func() []byte {
		b := make([]byte, 1<<20)
		copy(b[512:], "LABELONE")
		copy(b[536:], "LVM2 001")
		return b
	}
	for name, c := range map[string]struct {
		b    []byte
		want string
	}{
		"windows":               {disk(ntfs, ntfs), "windows"},
		"linux ext4":            {disk(ext), "linux"},
		"linux xfs":             {disk(xfs, ext), "linux"},
		"both: not said":        {disk(ntfs, ext), ""},
		"empty":                 {make([]byte, 1<<20), ""},
		"LVM on the whole disk": {lvm(), "linux"},
	} {
		if got := ProbeSystem(bytes.NewReader(c.b), 512); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
