package track

import (
	"strconv"
	"strings"
)

// kind is the block trace event a line of trace_pipe reports.
type kind int

const (
	kindNone       kind = iota
	kindBioQueue        // block_bio_queue: a bio is handed to a disk
	kindRqComplete      // block_rq_complete: (part of) a request is done
	kindRemap           // block_bio_remap: a device hands a bio on to the disk below it
)

// event is what a line of trace_pipe says about one piece of I/O.
type event struct {
	kind         kind
	major, minor uint32
	rwbs         string
	sector       uint64 // in 512-byte units, as the kernel prints it
	sectors      uint64
}

// eventNames are the events this package enables, as they appear in
// trace_pipe ("<task>-<pid> [cpu] <flags> <time>: <name>: <fields>"). A
// task name is at most 15 characters, too short to hold one of these with
// its colon, so the first place a name appears is the event's own.
var eventNames = []struct {
	name string
	kind kind
}{
	{"block_bio_queue:", kindBioQueue},
	{"block_rq_complete:", kindRqComplete},
	{"block_bio_remap:", kindRemap},
}

// parseEvent reads one line of trace_pipe. known is true when the line names
// one of our events; ok is true when its fields could be read. A known line
// that cannot be read is a sign that this kernel prints something this code
// does not understand: the caller treats it as a lost event.
//
// The fields after the event name differ between kernels; what all of them
// have is, in this order: "<major>,<minor>", the rwbs string, then somewhere
// "<sector> + <sectors>". Between the rwbs and the sector there may be a byte
// count (block_rq_issue), a command in parentheses that can itself contain
// spaces and hexadecimal bytes ("(2a 00 00 ...)" for SCSI pass-through on
// 3.10), and after the sector count an I/O priority ("none,0,0" in current
// mainline, not yet in 6.8), an error number "[0]" or a task name
// "[kworker/0:1H]". What was handed on names the disk it goes to first and then
// where it came from: "254,0 WS 416 + 8 <- (9,0) 800". So the line is
// split into words and the first "<number> + <number>" after the rwbs is
// taken; no other field of these events is a lone "+".
func parseEvent(line string) (ev event, known, ok bool) {
	at, rest := -1, ""
	for _, e := range eventNames {
		if i := strings.Index(line, e.name); i >= 0 && (i == 0 || line[i-1] == ' ') && (at < 0 || i < at) {
			at, ev.kind, rest = i, e.kind, line[i+len(e.name):]
		}
	}
	if at < 0 {
		return event{}, false, false
	}
	f := strings.Fields(rest)
	if len(f) < 5 {
		return ev, true, false
	}
	mm := strings.SplitN(f[0], ",", 2)
	if len(mm) != 2 {
		return ev, true, false
	}
	maj, err1 := strconv.ParseUint(mm[0], 10, 32)
	min, err2 := strconv.ParseUint(mm[1], 10, 32)
	if err1 != nil || err2 != nil {
		return ev, true, false
	}
	ev.major, ev.minor = uint32(maj), uint32(min)
	ev.rwbs = f[1]
	if !validRWBS(ev.rwbs) {
		return ev, true, false
	}
	for j := 3; j+1 < len(f); j++ {
		if f[j] != "+" {
			continue
		}
		s, err1 := strconv.ParseUint(f[j-1], 10, 64)
		n, err2 := strconv.ParseUint(f[j+1], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		ev.sector, ev.sectors = s, n
		return ev, true, true
	}
	return ev, true, false
}

// noPlace is what the kernel prints as the place of a request that has none.
const noPlace = 1<<64 - 1

// ownCommand: is this finished request a SCSI or NVMe command that a program sent
// to the disk by itself (SG_IO: sg3_utils, smartctl, a virtual machine that was
// given the disk), and can it have written there? Such a request has no place, it
// was never seen to begin, and the kernel's write counters leave it out. Until
// 4.10 the trace shows the command. Since then it shows only how much was moved,
// and a read looks like a write: what looks after disks reads a few KiB this way
// all the time, so only what moved 64 KiB at once is taken for data.
func ownCommand(line string, ev event) (own, wrote bool) {
	if ev.kind != kindRqComplete || ev.sector != noPlace && ev.sectors != 0 {
		return false, false
	}
	var cmd []byte
	shown := strings.Fields(line[strings.Index(line, "block_rq_complete:"):])[3:]
	for i := 0; i < len(shown) && strings.HasPrefix(shown[0], "("); i++ {
		b, err := strconv.ParseUint(strings.Trim(shown[i], "()"), 16, 8)
		if err != nil {
			break // "()", or "..)" for zeros up to its end
		}
		if cmd = append(cmd, byte(b)); strings.HasSuffix(shown[i], ")") {
			break
		}
	}
	if len(cmd) > 0 {
		return true, strings.Contains(ev.rwbs, "W") && !writesNothing(cmd)
	}
	return ev.sectors > 0, ev.sectors >= 128
}

// writesNothing: a SCSI command with data for the disk that leaves its blocks as
// they are: mode and log select, send diagnostic, write buffer, reservations,
// target port groups, security protocol; and the ATA commands in one that write a
// log (smartctl -x does) or the firmware.
func writesNothing(cmd []byte) bool {
	ata := 0
	switch cmd[0] {
	case 0x15, 0x55, 0x4c, 0x1d, 0x3b, 0x5f, 0x16, 0x56, 0xa4, 0xb5:
		return true
	case 0x85:
		ata = 14
	case 0xa1:
		ata = 9
	}
	if ata == 0 || len(cmd) <= ata {
		return false
	}
	switch cmd[ata] {
	case 0xb0, 0x3f, 0x57, 0x92, 0x93:
		return true
	}
	return false
}

// validRWBS: the kernel's rwbs string is a few capital letters
// (blk_fill_rwbs): W write, R read, D discard, E secure erase, F flush or
// FUA, N other (write-zeroes on newer kernels), A read-ahead, S sync, M meta.
func validRWBS(s string) bool {
	if s == "" || len(s) > 8 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}
	return true
}

// isRead: a pure read. Every rwbs of a read starts with R (a read never
// carries a pre-flush, which would put an F first). Everything else is
// treated as a write: W, D (discard), N (write-zeroes shows as N since 4.10),
// F... (a flush with data). A flush without data covers 0 sectors and marks
// nothing.
func isRead(rwbs string) bool { return strings.HasPrefix(rwbs, "R") }

// lostEvents reads a "CPU:3 [LOST 120 EVENTS]" line of trace_pipe: events
// were overwritten before they could be read. n is at least 1 for such a
// line.
func lostEvents(line string) (n uint64, ok bool) {
	i := strings.Index(line, "[LOST ")
	if i < 0 {
		return 0, false
	}
	rest := line[i+len("[LOST "):]
	if j := strings.IndexByte(rest, ' '); j > 0 {
		if v, err := strconv.ParseUint(rest[:j], 10, 64); err == nil && v > 0 {
			return v, true
		}
	}
	return 1, true
}
