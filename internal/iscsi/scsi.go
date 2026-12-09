package iscsi

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"
)

// SCSI operation codes. These are the only ones this package sends; see
// checkCDB.
const (
	scsiTestUnitReady = 0x00
	scsiReadCap10     = 0x25
	scsiRead16        = 0x88
	scsiServiceIn16   = 0x9e // with service action 0x10: READ CAPACITY(16)
	scsiReportLUNs    = 0xa0

	saReadCap16 = 0x10
)

// SCSI status codes.
const (
	statusGood                = 0x00
	statusCheckCondition      = 0x02
	statusBusy                = 0x08
	statusReservationConflict = 0x18
	statusTaskSetFull         = 0x28
	statusTaskAborted         = 0x40
)

// Sense keys.
const (
	senseNotReady       = 0x2
	senseMediumError    = 0x3
	senseIllegalRequest = 0x5
	senseUnitAttention  = 0x6
)

// checkCDB is the allow-list that keeps this initiator read-only: a CDB
// whose operation is not listed here never reaches the wire.
func checkCDB(cdb []byte) error {
	if len(cdb) == 0 || len(cdb) > 16 {
		return fmt.Errorf("iscsi: refusing a CDB of %d bytes", len(cdb))
	}
	switch cdb[0] {
	case scsiTestUnitReady, scsiReadCap10, scsiRead16, scsiReportLUNs:
		return nil
	case scsiServiceIn16:
		if len(cdb) >= 2 && cdb[1]&0x1f == saReadCap16 {
			return nil
		}
	}
	return fmt.Errorf("iscsi: refusing to send SCSI operation 0x%02x: this initiator only reads", cdb[0])
}

func opName(cdb []byte) string {
	if len(cdb) == 0 {
		return "an empty command"
	}
	switch cdb[0] {
	case scsiTestUnitReady:
		return "TEST UNIT READY"
	case scsiReadCap10:
		return "READ CAPACITY(10)"
	case scsiRead16:
		return "READ(16)"
	case scsiServiceIn16:
		return "READ CAPACITY(16)"
	case scsiReportLUNs:
		return "REPORT LUNS"
	}
	return fmt.Sprintf("SCSI operation 0x%02x", cdb[0])
}

func cdbTestUnitReady() []byte { return make([]byte, 6) }

func cdbReadCap10() []byte {
	b := make([]byte, 10)
	b[0] = scsiReadCap10
	return b
}

func cdbReadCap16(alloc uint32) []byte {
	b := make([]byte, 16)
	b[0], b[1] = scsiServiceIn16, saReadCap16
	binary.BigEndian.PutUint32(b[10:], alloc)
	return b
}

func cdbReportLUNs(alloc uint32) []byte {
	b := make([]byte, 12)
	b[0] = scsiReportLUNs
	binary.BigEndian.PutUint32(b[6:], alloc)
	return b
}

func cdbRead16(lba uint64, blocks uint32) []byte {
	b := make([]byte, 16)
	b[0] = scsiRead16
	binary.BigEndian.PutUint64(b[2:], lba)
	binary.BigEndian.PutUint32(b[10:], blocks)
	return b
}

// SenseError is a command that ended with CHECK CONDITION.
type SenseError struct {
	Op       string // the SCSI command, e.g. "READ(16)"
	LUN      uint64
	HasSense bool // false when the target sent no sense data
	Key      byte
	ASC      byte
	ASCQ     byte
}

func (e *SenseError) Error() string {
	if !e.HasSense {
		return fmt.Sprintf("iscsi: %s on LUN %d failed with CHECK CONDITION and no sense data", e.Op, e.LUN)
	}
	return fmt.Sprintf("iscsi: %s on LUN %d failed: %s", e.Op, e.LUN, e.describe())
}

func (e *SenseError) describe() string {
	s := fmt.Sprintf("sense key %s (0x%x), ASC/ASCQ 0x%02x/0x%02x", senseKeyName(e.Key), e.Key, e.ASC, e.ASCQ)
	if t := ascText(e.ASC, e.ASCQ); t != "" {
		s += " (" + t + ")"
	}
	return s
}

func parseSense(op string, lun uint64, b []byte) *SenseError {
	e := &SenseError{Op: op, LUN: lun}
	if len(b) < 2 {
		return e
	}
	switch b[0] & 0x7f {
	case 0x70, 0x71: // fixed format
		if len(b) < 3 {
			return e
		}
		e.HasSense, e.Key = true, b[2]&0x0f
		if len(b) > 12 {
			e.ASC = b[12]
		}
		if len(b) > 13 {
			e.ASCQ = b[13]
		}
	case 0x72, 0x73: // descriptor format
		if len(b) < 4 {
			return e
		}
		e.HasSense, e.Key, e.ASC, e.ASCQ = true, b[1]&0x0f, b[2], b[3]
	}
	return e
}

func describeSense(b []byte) string {
	e := parseSense("", 0, b)
	if !e.HasSense {
		return "no sense data"
	}
	return e.describe()
}

func senseKeyName(k byte) string {
	names := []string{"NO SENSE", "RECOVERED ERROR", "NOT READY", "MEDIUM ERROR", "HARDWARE ERROR",
		"ILLEGAL REQUEST", "UNIT ATTENTION", "DATA PROTECT", "BLANK CHECK", "VENDOR SPECIFIC",
		"COPY ABORTED", "ABORTED COMMAND", "RESERVED", "VOLUME OVERFLOW", "MISCOMPARE", "COMPLETED"}
	return names[k&0x0f]
}

func ascText(asc, ascq byte) string {
	switch asc {
	case 0x04:
		return "logical unit not ready"
	case 0x11:
		return "unrecovered read error"
	case 0x20:
		return "invalid command operation code"
	case 0x21:
		return "logical block address out of range"
	case 0x24:
		return "invalid field in CDB"
	case 0x25:
		return "logical unit not supported"
	case 0x29:
		return "power on, reset or bus device reset occurred"
	case 0x2a:
		return "parameters changed"
	case 0x3a:
		return "medium not present"
	case 0x3f:
		if ascq == 0x0e {
			return "reported LUNs data has changed"
		}
		return "target operating conditions have changed"
	}
	return ""
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// command runs one SCSI command and interprets its status. It returns how
// many bytes of buf hold data. Unless short is true, fewer bytes than asked
// is an error. UNIT ATTENTION, BUSY, TASK SET FULL and "becoming ready" are
// retried a few times.
func (s *Session) command(ctx context.Context, lun uint64, cdb []byte, buf []byte, short bool) (int, error) {
	op := opName(cdb)
	ua, busy, notReady := 5, 20, 20
	for {
		t, err := s.exec(ctx, lun, cdb, buf)
		if err != nil {
			return 0, err
		}
		if t.response != 0 {
			return 0, fmt.Errorf("iscsi: the target could not run %s on LUN %d (iSCSI response 0x%02x). Try again; if it keeps failing, check the storage cluster's health", op, lun, t.response)
		}
		switch t.status {
		case statusGood:
			n := len(buf)
			if t.flags&flagUnder != 0 {
				if uint64(t.residual) >= uint64(n) {
					n = 0
				} else {
					n -= int(t.residual)
				}
			}
			if t.got < n {
				return 0, fmt.Errorf("iscsi: the target reported %s on LUN %d as successful but sent only %d of %d bytes", op, lun, t.got, n)
			}
			if n < len(buf) && !short {
				return 0, fmt.Errorf("iscsi: the target returned only %d of %d bytes for %s on LUN %d", n, len(buf), op, lun)
			}
			return n, nil
		case statusCheckCondition:
			se := parseSense(op, lun, t.sense)
			if se.HasSense && se.Key == senseUnitAttention && ua > 0 {
				ua--
				s.cfg.Logf("iscsi: LUN %d reported %s; retrying %s", lun, se.describe(), op)
				continue
			}
			if se.HasSense && se.Key == senseNotReady && se.ASC == 0x04 && (se.ASCQ == 0x01 || se.ASCQ == 0x0a) && notReady > 0 {
				notReady--
				if err := sleepCtx(ctx, 500*time.Millisecond); err != nil {
					return 0, err
				}
				continue
			}
			return 0, se
		case statusBusy, statusTaskSetFull, statusTaskAborted:
			if busy > 0 {
				busy--
				d := time.Duration(20-busy) * 50 * time.Millisecond
				if d > time.Second {
					d = time.Second
				}
				if err := sleepCtx(ctx, d); err != nil {
					return 0, err
				}
				continue
			}
			return 0, fmt.Errorf("iscsi: the target kept answering %s on LUN %d with status 0x%02x (busy); try again later", op, lun, t.status)
		case statusReservationConflict:
			return 0, fmt.Errorf("iscsi: LUN %d is reserved by another initiator (RESERVATION CONFLICT), so the target refuses %s. Release the reservation or wait until the other host lets go", lun, op)
		default:
			return 0, fmt.Errorf("iscsi: %s on LUN %d ended with unexpected SCSI status 0x%02x", op, lun, t.status)
		}
	}
}

// LUNs lists the logical units of the target (REPORT LUNS), sorted.
func (s *Session) LUNs(ctx context.Context) ([]uint64, error) {
	alloc := uint32(4096)
	for round := 0; round < 3; round++ {
		buf := make([]byte, alloc)
		n, err := s.command(ctx, 0, cdbReportLUNs(alloc), buf, true)
		if err != nil {
			return nil, err
		}
		if n < 8 {
			return nil, fmt.Errorf("iscsi: the REPORT LUNS answer from %s is only %d bytes", s.target, n)
		}
		listLen := be32(buf)
		if uint64(listLen)+8 > uint64(alloc) && round < 2 && listLen < 1<<24 {
			alloc = listLen + 8
			continue
		}
		avail := uint32(n - 8)
		if listLen > avail {
			listLen = avail
		}
		var out []uint64
		for i := uint32(0); i+8 <= listLen; i += 8 {
			out = append(out, decodeLUN(buf[8+i:]))
		}
		sort.Slice(out, func(a, b int) bool { return out[a] < out[b] })
		return out, nil
	}
	return nil, errors.New("iscsi: the REPORT LUNS answer kept growing")
}

// Disk is one LUN opened for reading. It is safe for concurrent use.
type Disk struct {
	s    *Session
	lun  uint64
	size int64
	bs   int
}

// Open checks that the LUN is ready and reads its capacity.
func (s *Session) Open(ctx context.Context, lun uint64) (*Disk, error) {
	if _, err := s.command(ctx, lun, cdbTestUnitReady(), nil, true); err != nil {
		return nil, fmt.Errorf("iscsi: LUN %d of %s is not ready: %w", lun, s.target, err)
	}
	bs, blocks, err := s.readCapacity(ctx, lun)
	if err != nil {
		return nil, err
	}
	if bs < 512 || bs > 1<<20 || bs%512 != 0 {
		return nil, fmt.Errorf("iscsi: LUN %d reports a block size of %d bytes, which this initiator does not support", lun, bs)
	}
	if blocks > uint64(math.MaxInt64/int64(bs)) {
		return nil, fmt.Errorf("iscsi: LUN %d reports %d blocks, too many to address", lun, blocks)
	}
	return &Disk{s: s, lun: lun, size: int64(blocks) * int64(bs), bs: bs}, nil
}

func (s *Session) readCapacity(ctx context.Context, lun uint64) (int, uint64, error) {
	buf := make([]byte, 32)
	n, err := s.command(ctx, lun, cdbReadCap16(32), buf, true)
	if err == nil && n >= 12 {
		last := be64(buf)
		if last == math.MaxUint64 {
			return 0, 0, fmt.Errorf("iscsi: LUN %d reports an impossible capacity", lun)
		}
		return int(be32(buf[8:])), last + 1, nil
	}
	var se *SenseError
	if err != nil && !(errors.As(err, &se) && se.HasSense && se.Key == senseIllegalRequest) {
		return 0, 0, err
	}
	s.cfg.Logf("iscsi: LUN %d does not answer READ CAPACITY(16); using READ CAPACITY(10)", lun)
	buf = buf[:8]
	if n, err = s.command(ctx, lun, cdbReadCap10(), buf, true); err != nil {
		return 0, 0, err
	}
	if n < 8 {
		return 0, 0, fmt.Errorf("iscsi: the READ CAPACITY(10) answer for LUN %d is only %d bytes", lun, n)
	}
	last := be32(buf)
	if last == 0xffffffff {
		return 0, 0, fmt.Errorf("iscsi: LUN %d is larger than READ CAPACITY(10) can report, and the target does not support READ CAPACITY(16)", lun)
	}
	return int(be32(buf[4:])), uint64(last) + 1, nil
}
