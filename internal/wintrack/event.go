package wintrack

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
)

// The layouts in this file come from Microsoft's documentation (the MOF
// classes of the kernel's "MSNT_SystemTrace" events: DiskIo,
// DiskIo_TypeGroup1, EventTrace and RT_LostEvent) and from the description
// that Windows holds of Microsoft-Windows-Kernel-Disk. The self-test at start
// (see selftest.go) is what checks them on each machine: if the events do not
// say what this file thinks, the test write is not found and tracking is
// off for the run. How long a read or write took is believed only as long as it
// fits the tracker's own reads (Tracker.timed).

// GUID is a Windows GUID in its memory layout (the first three fields
// little-endian), as it appears in an EVENT_RECORD.
type GUID [16]byte

// ParseGUID reads "3d6fa8d4-fe05-11d0-9dda-00c04fd7ba7c".
func ParseGUID(s string) (GUID, error) {
	var g GUID
	s = strings.Trim(s, "{}")
	p := strings.Split(s, "-")
	if len(p) != 5 || len(p[0]) != 8 || len(p[1]) != 4 || len(p[2]) != 4 || len(p[3]) != 4 || len(p[4]) != 12 {
		return g, errors.New("not a GUID: " + s)
	}
	b, err := hex.DecodeString(strings.Join(p, ""))
	if err != nil {
		return g, errors.New("not a GUID: " + s)
	}
	binary.LittleEndian.PutUint32(g[0:], binary.BigEndian.Uint32(b[0:]))
	binary.LittleEndian.PutUint16(g[4:], binary.BigEndian.Uint16(b[4:]))
	binary.LittleEndian.PutUint16(g[6:], binary.BigEndian.Uint16(b[6:]))
	copy(g[8:], b[8:])
	return g, nil
}

func mustGUID(s string) GUID {
	g, err := ParseGUID(s)
	if err != nil {
		panic(err)
	}
	return g
}

var (
	// DiskIoGUID is the provider of the kernel's disk I/O events
	// (EVENT_TRACE_FLAG_DISK_IO).
	DiskIoGUID = mustGUID("3d6fa8d4-fe05-11d0-9dda-00c04fd7ba7c")
	// KernelDiskGUID is Microsoft-Windows-Kernel-Disk (Windows 7 and later):
	// the same disk events, for a session that is not one of the kernel's own.
	KernelDiskGUID = mustGUID("c7bde69a-e1e0-4177-b6ef-283ad1525271")
	// EventTraceGUID is the provider of the session's own events, among
	// them the real-time "lost" events.
	EventTraceGUID = mustGUID("68fdd900-4a3e-11d1-84f4-0000f80464e3")
	// SystemTraceControlGUID names the "NT Kernel Logger" session.
	SystemTraceControlGUID = mustGUID("9e814aad-3204-11d2-9a82-006008a86939")
)

// Event types (the opcode of the EVENT_RECORD; Microsoft-Windows-Kernel-Disk
// has the same numbers as its events' ids).
const (
	opDiskRead  = 10 // DiskIo_TypeGroup1, logged when a read completes
	opDiskWrite = 11 // DiskIo_TypeGroup1, logged when a write completes
	// RT_LostEvent of EventTrace: events, a buffer or the log file of a
	// real-time session were lost.
	opRTLostEvent  = 32
	opRTLostBuffer = 33
	opRTLostFile   = 34
)

// Record is what the tracker needs of one EVENT_RECORD. Data is only valid
// during the call that hands it over.
type Record struct {
	Provider GUID
	ID       uint16 // EventDescriptor.Id; 0 in the kernel's own events
	Opcode   uint8
	Version  uint8
	Time     int64 // EventHeader.TimeStamp: raw QueryPerformanceCounter ticks
	Data     []byte
}

// Event is one completed write to a disk, or one completed read of it.
type Event struct {
	Disk   uint32 // the N of \\.\PhysicalDriveN
	Offset uint64 // bytes from the start of the disk
	Length uint64
	Time   int64 // when it had ended
	Took   int64 // from when Windows' partition manager took it over, in the same ticks; 0 = not said
}

type recKind int

const (
	recOther recKind = iota // not ours, or nothing written
	recWrite                // a write: Event is set
	recRead                 // a read: Event is set
	recLost                 // the session lost events
	recBad                  // one of our events in a form this code cannot read
)

// diskIoMin is what this code reads of a DiskIo_TypeGroup1 payload:
//
//	uint32 DiskNumber    0
//	uint32 IrpFlags      4
//	uint32 TransferSize  8
//	uint32 Reserved     12
//	sint64 ByteOffset   16
//	pointer FileObject  24 (4 or 8 bytes)
//	pointer Irp
//	uint64 HighResResponseTime
//	uint32 IssuingThreadId (version 3)
//
// Versions 2 and 3 are documented with the same first 24 bytes; earlier
// versions (Windows 2000, XP) are not, and are not read. The write event of
// Microsoft-Windows-Kernel-Disk begins with them too, from its version 0 on.
const diskIoMin = 24

// diskIoTook: where HighResResponseTime is in a payload of n bytes, behind two pointers
// of 8 bytes, or of 4 on a 32-bit Windows (0: it has none).
func diskIoTook(n int) int {
	switch {
	case n >= 48:
		return 40
	case n >= 40:
		return 32
	}
	return 0
}

// decode classifies a record and, for a write or a read, returns it.
func decode(r Record) (Event, recKind) {
	switch r.Provider {
	case DiskIoGUID, KernelDiskGUID:
		kernel := r.Provider == DiskIoGUID
		what := r.ID
		if kernel {
			what = uint16(r.Opcode)
		}
		is, bad := recWrite, recBad
		switch what {
		case opDiskWrite:
		case opDiskRead:
			is, bad = recRead, recOther // nothing that was written is missed with it
		default:
			return Event{}, recOther
		}
		if kernel && r.Version < 2 || len(r.Data) < diskIoMin {
			return Event{}, bad
		}
		d := r.Data
		size := binary.LittleEndian.Uint32(d[8:])
		off := int64(binary.LittleEndian.Uint64(d[16:]))
		if off < 0 {
			return Event{}, bad
		}
		if size == 0 {
			return Event{}, recOther
		}
		ev := Event{Disk: binary.LittleEndian.Uint32(d[0:]), Offset: uint64(off), Length: uint64(size), Time: r.Time}
		if at := diskIoTook(len(d)); at > 0 {
			ev.Took = int64(binary.LittleEndian.Uint64(d[at:]))
		}
		return ev, is
	case EventTraceGUID:
		switch r.Opcode {
		case opRTLostEvent, opRTLostBuffer, opRTLostFile:
			return Event{}, recLost
		}
	}
	return Event{}, recOther
}

// DiskIoWritePayload builds the payload of a DiskIo write event as the
// documentation describes it (64-bit pointers). For tests and fakes.
func DiskIoWritePayload(disk uint32, offset uint64, size uint32) []byte {
	b := make([]byte, 24+8+8+8+4)
	binary.LittleEndian.PutUint32(b[0:], disk)
	binary.LittleEndian.PutUint32(b[8:], size)
	binary.LittleEndian.PutUint64(b[16:], offset)
	return b
}
