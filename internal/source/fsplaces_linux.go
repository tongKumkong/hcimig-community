package source

import (
	"encoding/binary"
	"os"
	"syscall"
	"unsafe"

	"hcimig/internal/track"
)

// mountedNow names the file systems that are mounted on these disks.
func mountedNow(disks []string) []track.Mounted { return mountedOn(readMap(disks)) }

func readMap(disks []string) *blockMap {
	m := &blockMap{sys: "/sys", disks: map[string]bool{}, table: dmTable}
	for _, d := range disks {
		m.disks[d] = true
	}
	return m
}

// dmTable is what "dmsetup table" says of a device. The kinds are asked for
// first: the table of an encrypted device can hold its key, and is not asked for.
func dmTable(major, minor uint32) ([]dmTarget, error) {
	l, err := dmAsk(major, minor, dmNoFlush)
	if err != nil {
		return nil, err
	}
	for _, t := range l {
		if t.kind != "linear" {
			return nil, nil
		}
	}
	return dmAsk(major, minor, dmNoFlush|dmWantTable)
}

func dmAsk(major, minor, flags uint32) ([]dmTarget, error) {
	f, err := os.OpenFile("/dev/mapper/control", os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	le := binary.LittleEndian
	for size := 16 << 10; ; size *= 4 {
		b := make([]byte, size)
		le.PutUint32(b[0:], 4) // the version of this call, 4.0.0
		le.PutUint32(b[12:], uint32(size))
		le.PutUint32(b[16:], dmHead)
		le.PutUint32(b[28:], flags)
		le.PutUint64(b[40:], uint64(encodeDev(major, minor)))
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), dmTableStatus, uintptr(unsafe.Pointer(&b[0]))); e != 0 {
			return nil, e
		}
		if le.Uint32(b[28:])&dmFull != 0 && size < 4<<20 {
			continue
		}
		return dmParse(b)
	}
}

// encodeDev is a device's number as the kernel hands it out in 32 bits.
func encodeDev(major, minor uint32) uint32 { return minor&0xff | major<<8 | (minor&^0xff)<<12 }
