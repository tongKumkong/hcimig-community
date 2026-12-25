package hive

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

// A hive of n bins of one page each. The first holds the root key; the rest of
// every bin is one free cell, filled with the byte given for it.
func newHive(seq1, seq2 uint32, fill ...byte) []byte {
	b := make([]byte, headLen+page*len(fill))
	copy(b, "regf")
	binary.LittleEndian.PutUint64(b[12:], 7777) // time of the last write
	put32(b, 20, 1)
	put32(b, 24, 5)
	put32(b, 32, 1)
	put32(b, 36, 32) // the root
	put32(b, 40, uint32(page*len(fill)))
	put32(b, 44, 1)
	for i, c := range fill {
		copy(b[headLen+i*page:], newBin(i, c))
	}
	put32(b, 4, seq1)
	put32(b, 8, seq2)
	put32(b, 508, checksum(b))
	return b
}

func newBin(i int, fill byte) []byte {
	b := bytes.Repeat([]byte{fill}, page)
	copy(b, "hbin")
	put32(b, 4, uint32(i*page))
	put32(b, 8, page)
	at := 32
	if i == 0 {
		size := int32(-88)
		put32(b, at, uint32(size))
		copy(b[at+4:], "nk")
		at += 88
	}
	put32(b, at, uint32(page-at))
	return b
}

func newLogHead(of []byte, kind, seq uint32) []byte {
	b := append([]byte(nil), of[:sector]...)
	put32(b, 28, kind)
	seal(b, seq)
	return b
}

// newEntry brings whole bins: number and fill byte in turn.
func newEntry(seq uint32, bins int, pages ...int) []byte {
	n := len(pages) / 2
	b := make([]byte, 40+8*n)
	copy(b, "HvLE")
	put32(b, 12, seq)
	put32(b, 16, uint32(bins*page))
	put32(b, 20, uint32(n))
	for i := 0; i < n; i++ {
		put32(b, 40+8*i, uint32(pages[2*i]*page))
		put32(b, 44+8*i, page)
		b = append(b, newBin(pages[2*i], byte(pages[2*i+1]))...)
	}
	return hashEntry(append(b, make([]byte, (sector-len(b)%sector)%sector)...))
}

func hashEntry(b []byte) []byte {
	put32(b, 4, uint32(len(b)))
	binary.LittleEndian.PutUint64(b[24:], marvin32(b[40:]))
	binary.LittleEndian.PutUint64(b[32:], marvin32(b[:32]))
	return b
}

func newLog(of []byte, seq uint32, list ...[]byte) []byte {
	return append(newLogHead(of, kindLogNew, seq), bytes.Join(list, nil)...)
}

// oldLog: the pages of the old kind of log are 512 bytes.
func oldLog(of []byte, seq uint32, bin int, fill byte) []byte {
	h, _ := readHead(of)
	b := append(newLogHead(of, kindLogOld, seq), "DIRT"...)
	bits := make([]byte, h.size/sector/8)
	bits[bin] = 0xff
	b = append(b, bits...)
	b = append(b, make([]byte, (sector-len(b)%sector)%sector)...)
	return append(b, newBin(bin, fill)...)
}

// want: a hive with these bins, clean, with this number.
func want(t *testing.T, got []byte, seq uint32, fill ...byte) {
	t.Helper()
	if !bytes.Equal(got, newHive(seq, seq, fill...)) {
		h, err := readHead(got)
		t.Fatalf("not the hive expected: %d bytes, header %+v (%v)", len(got), h, err)
	}
}

func TestMarvin32OfWindows(t *testing.T) {
	// The first 32 bytes of an entry a Windows 10 wrote, and its hash of them.
	b, _ := hex.DecodeString("48764c45005e00000000000002000000005000000100000031e40718666c8667")
	if got := marvin32(b); got != 0xcd44f3cfa7657f02 {
		t.Fatalf("%#x", got)
	}
}

func TestCleanHiveIsLeftAlone(t *testing.T) {
	b := newHive(4, 4, 'a', 'b')
	out, r, err := Recover(b, []Log{{"SYSTEM.LOG1", newLog(b, 4, newEntry(4, 2, 1, 'x'))}})
	if err != nil || r.State != Clean {
		t.Fatalf("%+v %v", r, err)
	}
	want(t, out, 4, 'a', 'b')
}

func TestLogsAreApplied(t *testing.T) {
	b := newHive(4, 3, 'a', 'b')
	torn := newEntry(5, 2, 1, 'x')
	torn[len(torn)-600] ^= 1
	stale := newEntry(2, 2, 0, 'x')
	for _, c := range []struct {
		name    string
		logs    []Log
		entries int
		from    string
		seq     uint32
		fill    string
	}{
		{"one log", []Log{{"L1", newLog(b, 3, newEntry(3, 2, 1, 'c'), newEntry(4, 2, 0, 'd', 1, 'e'))}}, 2, "L1", 5, "de"},
		{"the later log first", []Log{{"L1", newLog(b, 5, newEntry(5, 2, 1, 'f'))}, {"L2", newLog(b, 3, newEntry(3, 2, 1, 'c'), newEntry(4, 2, 0, 'd'))}}, 3, "L2 L1", 6, "df"},
		{"the other log is what the hive already holds", []Log{{"L1", newLog(b, 2, newEntry(2, 2, 0, 'x'))}, {"L2", newLog(b, 3, newEntry(3, 2, 1, 'c'))}}, 1, "L2", 4, "ac"},
		{"an entry that was being written", []Log{{"L1", newLog(b, 3, newEntry(3, 2, 1, 'c'), newEntry(4, 2, 0, 'd'), torn)}}, 2, "L1", 5, "dc"},
		{"old entries behind the last", []Log{{"L1", newLog(b, 3, newEntry(3, 2, 1, 'c'), stale)}}, 1, "L1", 4, "ac"},
		{"a gap", []Log{{"L1", newLog(b, 3, newEntry(3, 2, 1, 'c'), newEntry(5, 2, 0, 'x'))}}, 1, "L1", 4, "ac"},
		{"the file was written out since, its number stayed", []Log{{"L1", newLog(b, 8, newEntry(8, 2, 1, 'c'), newEntry(9, 2, 1, 'd'))}}, 2, "L1", 10, "ad"},
		{"... and Windows went over to the other log", []Log{{"L1", newLog(b, 9, newEntry(9, 2, 1, 'd'), newEntry(10, 2, 0, 'e'))}, {"L2", newLog(b, 8, newEntry(8, 2, 1, 'c'))}}, 3, "L2 L1", 11, "ed"},
		{"... and the other log is older than what is in between", []Log{{"L1", newLog(b, 3, newEntry(3, 2, 0, 'x'))}, {"L2", newLog(b, 8, newEntry(8, 2, 1, 'c'))}}, 1, "L2", 9, "ac"},
		{"the hive grew", []Log{{"L1", newLog(b, 3, newEntry(3, 3, 2, 'g', 1, 'c'))}}, 1, "L1", 4, "acg"},
		{"a log of before an upgrade beside it", []Log{{"L1", newLog(b, 3, newEntry(3, 2, 1, 'c'))}, {"L2", oldLog(b, 4, 0, 'x')}}, 1, "L1", 4, "ac"},
		{"an empty log beside it", []Log{{"L1", newLog(b, 3, newEntry(3, 2, 1, 'c'))}, {"L2", make([]byte, 4096)}}, 1, "L1", 4, "ac"},
		{"old kind, Vista and later", []Log{{"L1", oldLog(b, 4, 1, 'c')}}, 1, "L1", 4, "ac"},
		{"old kind, before Vista", []Log{{"L", oldLog(b, 3, 1, 'c')}}, 1, "L", 4, "ac"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, r, err := Recover(append([]byte(nil), b...), c.logs)
			if err != nil || r.State != Applied {
				t.Fatalf("%+v %v", r, err)
			}
			if r.Entries != c.entries || strings.Join(r.Logs, " ") != c.from {
				t.Errorf("%+v", r)
			}
			want(t, out, c.seq, []byte(c.fill)...)
		})
	}
}

// What is not understood is not applied: the hive stays as it is, says why, and
// carries a number no entry of its logs has.
func TestLogsThatCannotBeApplied(t *testing.T) {
	b := newHive(4, 3, 'a', 'b')
	badHead := newLog(b, 3, newEntry(3, 2, 1, 'x'))
	badHead[100] ^= 1
	other := newHive(4, 3, 'a', 'b')
	binary.LittleEndian.PutUint64(other[12:], 1)
	put32(other, 508, checksum(other))
	unknown := newLogHead(b, 9, 3)
	invalid := oldLog(b, 4, 1, 'x')
	copy(invalid[sector:], "INVL")
	short := oldLog(b, 4, 1, 'x')
	outside := newEntry(3, 2, 1, 'x')
	put32(outside, 40, 5*page)
	noKey := newEntry(3, 3, 1, 'x', 0, 'y', 0, 'z')
	put32(noKey, 40+3*8+2*page+32+4, 0)
	for _, c := range []struct {
		name string
		logs []Log
		why  string
		seq  uint32
	}{
		{"no log", nil, "no log", 5},
		{"a damaged header", []Log{{"L1", badHead}}, "L1: the checksum", 5},
		{"older than the hive", []Log{{"L1", newLog(b, 1, newEntry(1, 2, 1, 'x'), newEntry(2, 2, 1, 'x'))}}, "L1 is older than the file", 5},
		{"an unknown kind", []Log{{"L1", unknown}}, "unknown kind (9)", 5},
		{"old kind, of another write", []Log{{"L1", oldLog(other, 4, 1, 'x')}}, "belongs to it", 5},
		{"old kind, made invalid", []Log{{"L1", invalid}}, "not as expected", 5},
		{"old kind, cut", []Log{{"L1", short[:len(short)-sector]}}, "cut short", 5},
		{"a page outside the hive", []Log{{"L1", newLog(b, 3, hashEntry(outside))}}, "L1 holds no whole entry of its own", 5},
		{"what it brings is no hive", []Log{{"L1", newLog(b, 3, hashEntry(noKey))}}, "its root is not a key", 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, r, err := Recover(append([]byte(nil), b...), c.logs)
			if err != nil || r.State != Lost || !strings.Contains(r.Why, c.why) {
				t.Fatalf("%+v %v", r, err)
			}
			want(t, out, c.seq, 'a', 'b')
		})
	}
}

func TestDamagedHiveIsRefused(t *testing.T) {
	cut := newHive(4, 4, 'a', 'b')
	sum := newHive(4, 4, 'a', 'b')
	sum[100] ^= 1
	half := newHive(4, 3, 'a', 'b') // the page was being written, and no log
	copy(half[headLen+page:], make([]byte, page))
	for name, b := range map[string][]byte{"cut": cut[:len(cut)-1], "checksum": sum, "half written": half, "empty": nil, "a log": newLogHead(cut, kindLogNew, 4)} {
		if out, r, err := Recover(b, nil); err == nil || out != nil {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// The same half written page is what its log is there for.
	out, r, err := Recover(half, []Log{{"L1", oldLog(half, 4, 1, 'c')}})
	if err != nil || r.State != Applied {
		t.Fatalf("%+v %v", r, err)
	}
	want(t, out, 4, 'a', 'c')
}

// disk is a file on a volume with room for so many bytes more.
type disk struct {
	b      []byte
	room   int
	writes int
	fails  func(write int) bool
	half   int // -1: a write that fails changes nothing; else it stops halfway
}

func (d *disk) ReadAt(p []byte, at int64) (int, error) { return bytes.NewReader(d.b).ReadAt(p, at) }

func (d *disk) WriteAt(p []byte, at int64) (int, error) {
	d.writes++
	if d.fails != nil && d.fails(d.writes) {
		return copy(d.b[at:], p[:(d.half+1)*len(p)/2]), errors.New("I/O error")
	}
	if grow := int(at) + len(p) - len(d.b); grow > d.room {
		d.b = append(d.b, make([]byte, d.room)...)
		d.room = 0
		return copy(d.b[at:], p), errors.New("no space left on device")
	} else if grow > 0 {
		d.b, d.room = append(d.b, make([]byte, grow)...), d.room-grow
	}
	return copy(d.b[at:], p), nil
}

func (d *disk) Truncate(n int64) error {
	d.room += len(d.b) - int(n)
	d.b = d.b[:n]
	return nil
}

func (d *disk) Sync() error { return nil }

func TestPut(t *testing.T) {
	old := bytes.Repeat([]byte("old "), 50<<10) // a little over three pieces
	change := func(n int, at ...int) []byte {
		b := append(append([]byte(nil), old...), make([]byte, 300<<10)...)[:n]
		for _, i := range at {
			b[i] = 'X'
		}
		return b
	}
	run := func(d *disk, data []byte) error {
		d.b = append([]byte(nil), old...)
		return put(d, int64(len(old)), bytes.NewReader(data), int64(len(data)))
	}
	for name, c := range map[string]struct {
		data   []byte
		writes int
	}{
		"one byte":         {change(len(old), 70<<10), 1},
		"nothing":          {change(len(old)), 0},
		"longer":           {change(len(old)+100, 5, len(old)+7), 2},
		"longer by pieces": {change(len(old)+200<<10, 5), 5},
		"shorter":          {change(len(old)-100, 5), 2},
		"much shorter":     {change(10), 1},
	} {
		d := &disk{room: 300 << 10}
		if err := run(d, c.data); err != nil || !bytes.Equal(d.b, c.data) || d.writes != c.writes {
			t.Errorf("%s: %v, %d bytes, %d writes", name, err, len(d.b), d.writes)
		}
	}
	// No room to grow: nothing of the old content is touched.
	d := &disk{room: 99 << 10}
	if err := run(d, change(len(old)+100<<10, 5)); !errors.Is(err, ErrKept) || !bytes.Equal(d.b, old) || d.writes != 2 {
		t.Errorf("no room: %v, %d bytes, %d writes", err, len(d.b), d.writes)
	}
	// A write that fails halfway: the old content is written back.
	for _, n := range []int{len(old), len(old) - 100<<10, len(old) + 100} {
		d = &disk{room: 300 << 10, fails: func(w int) bool { return w == 2 }}
		if err := run(d, change(n, 5, 90<<10)); !errors.Is(err, ErrKept) || !bytes.Equal(d.b, old) {
			t.Errorf("failed write (%d): %v", n, err)
		}
	}
	// One that changed nothing needs nothing written back.
	d = &disk{fails: func(int) bool { return true }, half: -1}
	if err := run(d, change(len(old), 5)); !errors.Is(err, ErrKept) || !bytes.Equal(d.b, old) || d.writes != 1 {
		t.Errorf("a write that changed nothing: %v, %d writes", err, d.writes)
	}
	d = &disk{fails: func(int) bool { return true }}
	if err := run(d, change(len(old), 5)); err == nil || errors.Is(err, ErrKept) {
		t.Errorf("a file that is damaged is not called kept: %v", err)
	}
}
