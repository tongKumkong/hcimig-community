package track

import (
	"encoding/binary"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The format files of block_rq_complete and block_bio_queue: of Red Hat 6
// (2.6.32-754), which names a length, of Debian 6 (2.6.32-5) and of a 32-bit kernel
// that knows no disks of more than 2 TiB.
const (
	rqFormatEL6 = `name: block_rq_complete
ID: 675
format:
	field:unsigned short common_type;	offset:0;	size:2;	signed:0;
	field:unsigned char common_flags;	offset:2;	size:1;	signed:0;
	field:unsigned char common_preempt_count;	offset:3;	size:1;	signed:0;
	field:int common_pid;	offset:4;	size:4;	signed:1;
	field:int common_lock_depth;	offset:8;	size:4;	signed:1;

	field:dev_t dev;	offset:12;	size:4;	signed:0;
	field:sector_t sector;	offset:16;	size:8;	signed:0;
	field:unsigned int nr_sector;	offset:24;	size:4;	signed:0;
	field:int errors;	offset:28;	size:4;	signed:1;
	field:char rwbs[RWBS_LEN];	offset:32;	size:8;	signed:0;
	field:__data_loc char[] cmd;	offset:40;	size:4;	signed:0;

print fmt: "%d,%d %s (%s) %llu + %u [%d]", ((unsigned int) ((REC->dev) >> 20)), ((unsigned int) ((REC->dev) & ((1U << 20) - 1))), REC->rwbs, __get_str(cmd), (unsigned long long)REC->sector, REC->nr_sector, REC->errors
`
	bioFormatEL6 = `name: block_bio_queue
ID: 668
format:
	field:unsigned short common_type;	offset:0;	size:2;	signed:0;
	field:int common_pid;	offset:4;	size:4;	signed:1;

	field:dev_t dev;	offset:12;	size:4;	signed:0;
	field:sector_t sector;	offset:16;	size:8;	signed:0;
	field:unsigned int nr_sector;	offset:24;	size:4;	signed:0;
	field:char rwbs[RWBS_LEN];	offset:28;	size:8;	signed:0;
	field:char comm[TASK_COMM_LEN];	offset:36;	size:16;	signed:0;

print fmt: "%d,%d %s %llu + %u [%s]", REC->rwbs
`
	bioFormatDebian6 = `name: block_bio_queue
ID: 87
format:
	field:unsigned short common_type;	offset:0;	size:2;

	field:dev_t dev;	offset:12;	size:4;
	field:sector_t sector;	offset:16;	size:8;
	field:unsigned int nr_sector;	offset:24;	size:4;
	field:char rwbs[6];	offset:28;	size:6;
	field:char comm[TASK_COMM_LEN];	offset:34;	size:16;
`
	bioFormat32 = `name: block_bio_queue
ID: 87
format:
	field:unsigned short common_type;	offset:0;	size:2;

	field:dev_t dev;	offset:12;	size:4;
	field:sector_t sector;	offset:16;	size:4;
	field:unsigned int nr_sector;	offset:20;	size:4;
	field:char rwbs[6];	offset:24;	size:6;
`
)

func TestPerfFormats(t *testing.T) {
	for _, c := range []struct {
		name, format string
		want         perfEvent
	}{
		{"block_rq_complete", rqFormatEL6, perfEvent{"block_rq_complete:", 675, 44, perfField{12, 4}, perfField{16, 8}, perfField{24, 4}, perfField{32, 8}, perfField{40, 4}}},
		{"block_bio_queue", bioFormatEL6, perfEvent{"block_bio_queue:", 668, 36, perfField{12, 4}, perfField{16, 8}, perfField{24, 4}, perfField{28, 8}, perfField{}}},
		{"block_bio_queue", bioFormatDebian6, perfEvent{"block_bio_queue:", 87, 34, perfField{12, 4}, perfField{16, 8}, perfField{24, 4}, perfField{28, 6}, perfField{}}},
		{"block_bio_queue", bioFormat32, perfEvent{"block_bio_queue:", 87, 30, perfField{12, 4}, perfField{16, 4}, perfField{20, 4}, perfField{24, 6}, perfField{}}},
	} {
		if got, err := parsePerfEvent(c.name, c.format); err != nil || got != c.want {
			t.Errorf("%s: %+v %v, want %+v", c.name, got, err, c.want)
		}
	}
	for _, bad := range []string{
		"",
		strings.Replace(rqFormatEL6, "ID: 675", "ID: 0", 1),
		strings.Replace(rqFormatEL6, "ID: 675", "ID: 70000", 1), // more than a record can say
		strings.Replace(rqFormatEL6, "nr_sector;", "bytes;", 1), // a field has gone
		strings.Replace(rqFormatEL6, "offset:12;	size:4;", "offset:12;	size:8;", 1),
		strings.Replace(rqFormatEL6, "common_type;	offset:0;", "common_type;	offset:2;", 1),
	} {
		if e, err := parsePerfEvent("block_rq_complete", bad); err == nil {
			t.Errorf("taken for a known form: %+v\n%s", e, bad)
		}
	}
}

// ring is the buffer of one CPU as the kernel fills it.
type ring struct {
	data []byte
	head uint64
}

func (r *ring) put(b []byte) {
	for _, c := range b {
		r.data[r.head%uint64(len(r.data))] = c
		r.head++
	}
}

func (r *ring) record(kind uint32, body []byte) {
	h := make([]byte, 8)
	binary.LittleEndian.PutUint32(h, kind)
	binary.LittleEndian.PutUint16(h[6:], uint16(8+len(body)))
	r.put(append(h, body...))
}

// event writes what the kernel does for one trace event: the length and the fields,
// up to a multiple of eight bytes.
func (r *ring) event(e perfEvent, major, minor uint32, rwbs, cmd string, sector uint64, sectors uint32) {
	le := binary.LittleEndian
	raw := make([]byte, e.size)
	le.PutUint16(raw, uint16(e.id))
	le.PutUint32(raw[e.dev.at:], major<<20|minor)
	if e.sector.size == 8 {
		le.PutUint64(raw[e.sector.at:], sector)
	} else {
		le.PutUint32(raw[e.sector.at:], uint32(sector))
	}
	le.PutUint32(raw[e.sectors.at:], sectors)
	copy(raw[e.rwbs.at:e.rwbs.at+e.rwbs.size], rwbs)
	if e.cmd.size != 0 {
		le.PutUint32(raw[e.cmd.at:], uint32(len(cmd)+1)<<16|uint32(len(raw)))
		raw = append(append(raw, cmd...), 0)
	}
	for (4+len(raw))%8 != 0 {
		raw = append(raw, 0)
	}
	b := make([]byte, 4, 4+len(raw))
	le.PutUint32(b, uint32(len(raw)))
	r.record(perfSample, append(b, raw...))
}

func (r *ring) lost(n uint64) {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint64(b[8:], n)
	r.record(perfLost, b)
}

func perfForTest(t *testing.T) (bio, rq perfEvent) {
	t.Helper()
	bio, err := parsePerfEvent("block_bio_queue", bioFormatEL6)
	if err != nil {
		t.Fatal(err)
	}
	if rq, err = parsePerfEvent("block_rq_complete", rqFormatEL6); err != nil {
		t.Fatal(err)
	}
	return bio, rq
}

func TestPerfLines(t *testing.T) {
	bio, rq := perfForTest(t)
	r := &ring{data: make([]byte, 4096)}
	r.event(bio, 8, 0, "W", "", 2048, 8)
	r.event(bio, 253, 1<<20-1, "WBS", "", 1<<33+1, 1<<31)
	r.event(bio, 8, 0, "RA", "", 0, 256) // a read
	r.event(rq, 8, 0, "RS", "", 4096, 8)
	r.event(rq, 8, 0, "W", "", 2048, 8)
	r.event(rq, 8, 16, "WS", "2a 00 00 00 08 00 00 00 08 00", 0, 0)
	r.event(rq, 8, 16, "R", "12 00 ..", 0, 0)
	r.event(rq, 8, 0, "FWFSM", "", 9, 1)
	r.lost(7)
	r.event(bio, 8, 0, "D", "", 512, 64)
	s := perfStream{events: []perfEvent{bio, rq}}
	out, next, err := s.take(nil, r.data, 0, r.head, 1<<20)
	want := `block_bio_queue: 8,0 W 2048 + 8
block_bio_queue: 253,1048575 WBS 8589934593 + 2147483648
block_rq_complete: 8,0 W () 2048 + 8
block_rq_complete: 8,16 WS (2a 00 00 00 08 00 00 00 08 00) 0 + 0
block_rq_complete: 8,0 FWFSM () 9 + 1
block_bio_queue: 8,0 D 512 + 64
`
	if err != nil || string(out) != want || next != r.head {
		t.Errorf("up to %d of %d, %v\n%s\nwant\n%s", next, r.head, err, out, want)
	}
	if s.records != 9 || s.lost != 7 {
		t.Errorf("%d events and %d lost, want 9 and 7", s.records, s.lost)
	}
	// The tracker reads them as it reads those of trace_pipe.
	var evs []event
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		ev, known, ok := parseEvent(l)
		if !known || !ok {
			t.Errorf("not read: %q", l)
		}
		if own, wrote := ownCommand(l, ev); own != strings.Contains(l, "2a 00") || wrote != own {
			t.Errorf("a program's own command: %v %v: %q", own, wrote, l)
		}
		evs = append(evs, ev)
	}
	if len(evs) != 6 || !reflect.DeepEqual(evs[1], event{kindBioQueue, 253, 1<<20 - 1, "WBS", 1<<33 + 1, 1 << 31}) || evs[3].kind != kindRqComplete || !isDiscard(evs[5].rwbs) {
		t.Errorf("read as %+v", evs)
	}

	small, err := parsePerfEvent("block_bio_queue", bioFormat32)
	if err != nil {
		t.Fatal(err)
	}
	r = &ring{data: make([]byte, 4096)}
	r.event(small, 3, 64, "W", "", 1<<32-1, 1)
	s = perfStream{events: []perfEvent{small}}
	if out, _, err := s.take(nil, r.data, 0, r.head, 1<<20); err != nil || string(out) != "block_bio_queue: 3,64 W 4294967295 + 1\n" {
		t.Errorf("a 32-bit kernel: %q %v", out, err)
	}
}

// The buffer goes round, and a record can begin at its end and go on at its
// beginning. The kernel's place in it only grows, on a 32-bit kernel until that has
// no more bits. And what is there is given in pieces.
func TestPerfBufferGoesRound(t *testing.T) {
	bio, rq := perfForTest(t)
	for _, start := range []uint64{0, 1<<32 - 4096*3} {
		for _, bits32 := range []bool{false, true} {
			r := &ring{data: make([]byte, 4096), head: start}
			s := perfStream{events: []perfEvent{bio, rq}}
			tail := start
			n, got := uint64(0), uint64(0)
			for round := 0; round < 500; round++ {
				for i := 0; i < 1+round%25; i++ {
					n++
					if n%3 == 0 {
						r.event(rq, 8, 0, "W", strings.Repeat("00 ", int(n%7)), n, 1)
					} else {
						r.event(bio, 8, 0, "W", "", n, 1)
					}
				}
				head := r.head
				if bits32 {
					head = uint64(uint32(head))
				}
				for uint32(tail) != uint32(head) {
					was := tail
					out, next, err := s.take(nil, r.data, tail, head, 100)
					if err != nil {
						t.Fatalf("round %d from %d to %d: %v", round, tail, head, err)
					}
					if tail = next; tail == was || len(out) > 200 {
						t.Fatalf("a piece of %d bytes, from %d to %d", len(out), was, tail)
					}
					for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
						got++
						if ev, _, ok := parseEvent(l); !ok || ev.sector != got {
							t.Fatalf("round %d: %q, want sector %d", round, l, got)
						}
					}
				}
			}
			if got != n || s.records != n || tail != r.head {
				t.Errorf("%d events read of %d, up to %d of %d", got, n, tail, r.head)
			}
		}
	}
}

// What does not look like the kernel's records ends the trace: nobody knows then
// what is missing.
func TestPerfBufferThatIsNone(t *testing.T) {
	bio, rq := perfForTest(t)
	le := binary.LittleEndian
	for name, spoil := range map[string]func(r *ring, b []byte){
		"a record of no length":       func(r *ring, b []byte) { le.PutUint16(b[6:], 0) },
		"a record that is too long":   func(r *ring, b []byte) { le.PutUint16(b[6:], 4096) },
		"an odd length":               func(r *ring, b []byte) { le.PutUint16(b[6:], le.Uint16(b[6:])-4) },
		"another kind":                func(r *ring, b []byte) { le.PutUint32(b, 5) }, // it was held back
		"another event":               func(r *ring, b []byte) { le.PutUint16(b[12:], 1) },
		"fields beyond the record":    func(r *ring, b []byte) { le.PutUint32(b[8:], 4000) },
		"no fields":                   func(r *ring, b []byte) { le.PutUint32(b[8:], 0) },
		"too few fields":              func(r *ring, b []byte) { le.PutUint32(b[8:], 20) },
		"written over":                func(r *ring, b []byte) { r.head += 8192 },
		"a count of lost ones, short": func(r *ring, b []byte) { le.PutUint32(b, perfLost); le.PutUint16(b[6:], 16) },
	} {
		r := &ring{data: make([]byte, 4096)}
		r.event(bio, 8, 0, "W", "", 1, 1)
		r.event(bio, 8, 0, "W", "", 2, 1)
		spoil(r, r.data)
		s := perfStream{events: []perfEvent{bio, rq}}
		if out, next, err := s.take(nil, r.data, 0, r.head, 1<<20); err == nil {
			t.Errorf("%s: read as %q up to %d", name, out, next)
		}
	}
	r := &ring{data: make([]byte, 4096)}
	r.event(rq, 8, 0, "W", "", 1, 1)
	le.PutUint32(r.data[12+40:], 100<<16|44)
	s := perfStream{events: []perfEvent{bio, rq}}
	if out, _, err := s.take(nil, r.data, 0, r.head, 1<<20); err == nil {
		t.Errorf("a text beyond the record: %q", out)
	}
}

// The kernel says that events found no room only with the next one that does.
// Until then its counters tell, and the marks wait.
func TestPerfCount(t *testing.T) {
	at := time.Unix(1e9, 0)
	var c perfCount
	var s perfStream
	for i, l := range []struct {
		read, said, counted uint64
		after               time.Duration
		known               bool
		lost                uint64
	}{
		{10, 0, 10, time.Second, true, 0},
		{12, 0, 13, time.Second, false, 0},      // one is just being written
		{13, 0, 14, time.Millisecond, false, 0}, // that was it, and here is another
		{14, 0, 14, time.Second, true, 0},       // which took its time
		{20, 0, 25, time.Second, false, 0},      // five are missing
		{20, 0, 25, perfMissing / 2, false, 0},  // for how long?
		{20, 0, 25, perfMissing / 2, true, 5},   // they are lost
		{20, 0, 0, time.Second, true, 5},        // not counted in this round
		{22, 5, 27, time.Second, true, 5},       // now the kernel says so: the same five
		{22, 9, 0, time.Millisecond, true, 9},   // four more
		{22, 9, 32, time.Second, false, 9},      // a CPU stands still
		{22, 9, 32, perfMissing, true, 10},      // that is taken for a loss
		{23, 9, 32, time.Second, true, 11},      // and was none: a change all the same
		{1000, 9, 1009, 24 * time.Hour, true, 11},
	} {
		at = at.Add(l.after)
		s.records, s.lost = l.read, l.said
		if known := c.compare(&s, l.counted, at); known != l.known || c.lost != l.lost {
			t.Errorf("%d: %+v: known %v, lost %d", i, l, known, c.lost)
		}
	}
}

func TestCPUList(t *testing.T) {
	for s, want := range map[string]int{"0": 1, "0-3": 4, "0-3,6": 5, "0,2,4-5": 4} {
		if l, err := cpuList(s); err != nil || len(l) != want {
			t.Errorf("%q: %v %v", s, l, err)
		}
	}
	for _, s := range []string{"", "x", "3-1", "0-", "-1", "0-99999999"} {
		if l, err := cpuList(s); err == nil {
			t.Errorf("%q: %v", s, l)
		}
	}
}
