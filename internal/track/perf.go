package track

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// What a kernel before 3.10 writes into the buffer of its perf events
// (perf_linux.go), as the lines that trace_pipe has for the same trace events.

// perfEvent is how this kernel lays out the record of one trace event.
type perfEvent struct {
	name string // as trace_pipe has it, with its colon
	id   uint64
	size int // no record is shorter

	dev, sector, sectors, rwbs, cmd perfField
}

type perfField struct{ at, size int }

// parsePerfEvent reads events/block/<name>/format. The places differ between
// kernels, and on one kernel between the events:
//
//	name: block_rq_complete
//	ID: 602
//	format:
//		field:unsigned short common_type;	offset:0;	size:2;	signed:0;
//		field:dev_t dev;	offset:12;	size:4;	signed:0;
//		field:sector_t sector;	offset:16;	size:8;	signed:0;
//		field:unsigned int nr_sector;	offset:24;	size:4;	signed:0;
//		field:char rwbs[6];	offset:32;	size:6;	signed:1;
//		field:__data_loc char[] cmd;	offset:40;	size:4;	signed:1;
func parsePerfEvent(name, format string) (perfEvent, error) {
	e := perfEvent{name: name + ":"}
	var kind perfField
	fields := map[string]*perfField{"common_type": &kind, "dev": &e.dev, "sector": &e.sector, "nr_sector": &e.sectors, "rwbs": &e.rwbs, "cmd": &e.cmd}
	for _, l := range strings.Split(format, "\n") {
		l = strings.TrimSpace(l)
		if id, ok := strings.CutPrefix(l, "ID:"); ok {
			if n, err := strconv.ParseUint(strings.TrimSpace(id), 10, 16); err == nil {
				e.id = n
			}
		}
		said := strings.Split(l, ";")
		what := strings.Fields(strings.TrimPrefix(said[0], "field:"))
		if !strings.HasPrefix(l, "field:") || len(what) == 0 {
			continue
		}
		called, _, _ := strings.Cut(what[len(what)-1], "[")
		f := fields[called]
		if f == nil {
			continue
		}
		for _, s := range said[1:] {
			k, v, _ := strings.Cut(strings.TrimSpace(s), ":")
			n, err := strconv.Atoi(v)
			switch {
			case err != nil:
			case k == "offset":
				f.at = n
			case k == "size":
				f.size = n
			}
		}
		if n := f.at + f.size; n > e.size {
			e.size = n
		}
	}
	if e.id == 0 || kind != (perfField{0, 2}) || e.dev.size != 4 || e.sector.size != 8 && e.sector.size != 4 ||
		e.sectors.size != 4 || e.rwbs.size < 1 || e.cmd.size != 0 && e.cmd.size != 4 {
		return e, fmt.Errorf("its trace event %s has a form that hcimig does not know", name)
	}
	return e, nil
}

// line appends what a record says, "block_rq_complete: 8,0 W () 2048 + 8", and
// nothing for a read.
func (e *perfEvent) line(out, raw []byte) ([]byte, error) {
	le := binary.LittleEndian
	if len(raw) < e.size {
		return out, fmt.Errorf("a record of %s has %d bytes, and %d are needed", e.name, len(raw), e.size)
	}
	rwbs := cString(raw[e.rwbs.at : e.rwbs.at+e.rwbs.size])
	if isRead(string(rwbs)) {
		return out, nil
	}
	dev := le.Uint32(raw[e.dev.at:])
	out = append(append(out, e.name...), ' ')
	out = append(strconv.AppendUint(out, uint64(dev>>20), 10), ',')
	out = append(strconv.AppendUint(out, uint64(dev&(1<<20-1)), 10), ' ')
	out = append(append(out, rwbs...), ' ')
	if e.cmd.size != 0 { // where the text is, and how long
		loc := le.Uint32(raw[e.cmd.at:])
		at, end := int(loc&0xffff), int(loc&0xffff)+int(loc>>16)
		if end > len(raw) {
			return out, fmt.Errorf("a record of %s names a text beyond its end", e.name)
		}
		out = append(append(append(out, '('), cString(raw[at:end])...), ") "...)
	}
	sector := uint64(le.Uint32(raw[e.sector.at:]))
	if e.sector.size == 8 {
		sector = le.Uint64(raw[e.sector.at:])
	}
	out = append(strconv.AppendUint(out, sector, 10), " + "...)
	return append(strconv.AppendUint(out, uint64(le.Uint32(raw[e.sectors.at:])), 10), '\n'), nil
}

func cString(b []byte) []byte {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		return b[:i]
	}
	return b
}

// perfStream takes the records out of the buffer of one CPU.
type perfStream struct {
	events  []perfEvent
	records uint64 // read, one for each event
	lost    uint64 // events that found no room, as far as the kernel has said so
	whole   []byte // a record that goes on at the buffer's beginning
}

const (
	perfLost   = 2 // PERF_RECORD_LOST
	perfSample = 9 // PERF_RECORD_SAMPLE
)

// take turns the records in data from tail on into lines, up to head or until
// there are about most bytes of them, and returns how far it came. data is the
// buffer, a power of two long; tail and head only grow, on a 32-bit kernel in 32
// bits.
func (s *perfStream) take(out, data []byte, tail, head uint64, most int) (_ []byte, next uint64, err error) {
	le := binary.LittleEndian
	size := uint64(len(data))
	left := uint64(uint32(head) - uint32(tail))
	if left > size {
		return out, tail, errors.New("the kernel has written over what was not read")
	}
	for left > 0 && len(out) < most {
		at := tail & (size - 1)
		if at%8 != 0 || left < 8 {
			return out, tail, errors.New("the kernel's buffer does not hold records")
		}
		kind, n := le.Uint32(data[at:]), uint64(le.Uint16(data[at+6:]))
		if n < 16 || n > left {
			return out, tail, fmt.Errorf("the kernel's buffer holds a record of %d bytes, and %d were written", n, left)
		}
		r := data[at:]
		if at+n > size {
			s.whole = append(append(s.whole[:0], r...), data[:at+n-size]...)
			r = s.whole
		}
		r = r[8:n]
		switch kind {
		case perfSample:
			long := uint64(le.Uint32(r))
			if long < 2 || 4+long > uint64(len(r)) {
				return out, tail, errors.New("the kernel's buffer holds an event without its fields")
			}
			raw := r[4 : 4+long]
			var e *perfEvent
			for i := range s.events {
				if s.events[i].id == uint64(le.Uint16(raw)) {
					e = &s.events[i]
				}
			}
			if e == nil {
				return out, tail, fmt.Errorf("the kernel's buffer holds an event with the number %d, which nobody asked for", le.Uint16(raw))
			}
			if out, err = e.line(out, raw); err != nil {
				return out, tail, err
			}
			s.records++
		case perfLost:
			if len(r) < 16 {
				return out, tail, errors.New("the kernel's buffer holds a count of lost events without the number")
			}
			s.lost += le.Uint64(r[8:])
		default:
			return out, tail, fmt.Errorf("the kernel's buffer holds a record of the kind %d, which nobody asked for", kind)
		}
		tail, left = tail+n, left-n
	}
	return out, tail, nil
}

// perfCount compares the events that the kernel counted on a CPU with those that were
// read from its buffer. The kernel tells of events that found no room only with the
// next one that does. So what it had counted, and the buffer, read to its end, still
// does not have after perfMissing, is lost.
type perfCount struct {
	want    uint64 // counted, when the buffer had less; 0: nothing is missing
	since   time.Time
	missing bool
	now     uint64 // events that are lost, as far as is known
	lost    uint64 // grows with every change of that: only its changes matter (lostNow)
}

// perfMissing: a CPU of a virtual machine can stand still while it writes a record.
const perfMissing = 100 * time.Millisecond

// compare: the buffer was read to its end. counted: what the kernel had counted
// before that; 0: it was not asked. known: nothing is missing, or what is counts as
// lost.
func (c *perfCount) compare(s *perfStream, counted uint64, at time.Time) (known bool) {
	had, lost := s.records+s.lost, s.lost
	if had >= c.want {
		c.want, c.missing = 0, false
		if counted > had {
			c.want, c.since = counted, at
		}
	} else if at.Sub(c.since) >= perfMissing {
		c.missing = true
	}
	if c.missing {
		lost += c.want - had
	}
	if lost > c.now {
		c.lost += lost - c.now
	} else {
		c.lost += c.now - lost
	}
	c.now = lost
	return c.want == 0 || c.missing
}
