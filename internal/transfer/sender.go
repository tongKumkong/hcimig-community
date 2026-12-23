package transfer

import (
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// SendOptions controls one pass of the sender.
// How the list of unused areas is checked (see block).
const (
	allocCheckFirst = 16
	allocCheckEvery = 64
	// allocCheckVerify: a copy that compares everything (verify, audit)
	// reads one in this many of the blocks the platform calls unused.
	allocCheckVerify = 8
)

// AllocWrongError: the source platform reported an area of a disk as never
// written, and reading it found data. Nothing wrong was kept: the pass ends
// before it is finalized, and the next one must read everything.
type AllocWrongError struct {
	Disk   int
	Offset int64
}

func (e *AllocWrongError) Error() string {
	return fmt.Sprintf("the source platform's list of unused disk areas is wrong: the area at offset %d of disk %d is reported unused but holds data. "+
		"The list is not used any more for this machine; run the copy again: it reads the whole disk", e.Offset, e.Disk)
}

// UnreadableError: a final pass found source ranges it could not read.
// They would reach the new VM as zeros, so the cutover is refused unless
// the operator chose to go on (SendOptions.AcceptUnreadable).
type UnreadableError struct {
	Bytes int64    // unreadable bytes (4 KiB pieces)
	Where []string // "disk 0 at 123456", the first few
}

// unreadableText starts the error's text (it crosses layers as text).
const unreadableText = "of the source could not be read"

func (e *UnreadableError) Error() string {
	return fmt.Sprintf("%s %s (%s): the cutover is refused, the new VM would get zeros there. Nothing was switched and the source was not touched. "+
		"Repair or replace the source's disk and cut over again, or choose to go on with zeros there (an operator's decision, recorded)",
		mibText(e.Bytes), unreadableText, strings.Join(e.Where, ", "))
}

func mibText(b int64) string {
	if b < 1<<20 {
		return fmt.Sprintf("%d KiB", b>>10)
	}
	return fmt.Sprintf("%.1f MiB", float64(b)/(1<<20))
}

// IsDiskPlanRefused reports whether the receiver refused the pass because
// the source's disks do not fit the new VM's (more disks than it has, or
// one larger than any of them). Trying again changes nothing: the set of
// disks has to be put right first (seen on the lab, 2026-12-05: a virtual
// disk file mounted in a running Windows added a disk to the source, and
// the agent tried twenty times over fifteen minutes).
func IsDiskPlanRefused(err error) bool {
	if err == nil {
		return false
	}
	t := err.Error()
	return strings.Contains(t, "disks but the destination only has") || strings.Contains(t, "no destination disk is large enough")
}

// StoppedStep is how a step ends that a person's stop of the copy ended.
const StoppedStep = "the copy was stopped by the operator"

// PausedStep is how a step ends that the manager's pause of the copy ended
// (to keep its pace, or to give way to a cutover): it goes on later. Not a
// failure (the lab, release 144: the new VM recorded "disk.write FAILED
// after 20m24s" for a planned pause).
const PausedStep = "the copy was paused by the manager; it goes on later"

// PersonPausedStep is how a step ends that a person's pause of the copy
// ended: it goes on when it is resumed. An older receiver takes it as a
// stop (StoppedStep), as it said before.
const PersonPausedStep = "the copy was paused by the operator; it goes on when it is resumed"

// stopOp: the sender ends the session on purpose (Msg.Error: StoppedStep
// or PausedStep), so the receiver ends its steps that way instead of as a
// broken connection. A receiver older than it answers "unexpected message"
// and records a failure, as before.
const stopOp = "stop"

// stopWord: how a step that err ended is recorded when a stop or the
// manager's pause ended it; "" when neither did (a failure).
func stopWord(o SendOptions, err error) string {
	switch {
	case err == nil || o.Stopped == nil || !o.Stopped():
		return ""
	case o.Paused != nil && o.Paused():
		return PausedStep
	case o.PersonPaused != nil && o.PersonPaused():
		return PersonPausedStep
	}
	return StoppedStep
}

// SayStop tells the receiver on c, before c is closed, that the session
// ends because the copy was stopped (paused: by the manager, to go on
// later). It waits for no answer; the caller closes c.
func SayStop(c *proto.Conn, paused bool) error {
	why := StoppedStep
	if paused {
		why = PausedStep
	}
	return SayStopAs(c, why)
}

// SayStopAs is SayStop with the step's word (StoppedStep, PausedStep or
// PersonPausedStep).
func SayStopAs(c *proto.Conn, why string) error {
	return c.WriteJSON(Msg{Op: stopOp, Error: why})
}

// IsUnreadable reports whether err is (or carries the text of) an
// UnreadableError.
func IsUnreadable(err error) bool {
	return err != nil && strings.Contains(err.Error(), unreadableText+" (")
}

// ReleasedError: an attempt of a final pass came after the source was
// released (SendOptions.SourceReleased) and the receiver does not hold the
// pass's answer. Nothing was sent; the final pass has to be run again from
// its start, which opens the source again.
type ReleasedError struct{}

const releasedText = "the new VM does not hold the result of this final copy, and the source was already released after its data was stored"

func (ReleasedError) Error() string {
	return releasedText + ": the final copy has to be run again"
}

// IsReleased reports whether err is (or carries the text of) a
// ReleasedError.
func IsReleased(err error) bool {
	return err != nil && strings.Contains(err.Error(), releasedText)
}

// IsAllocWrong reports whether err is (or carries the text of) an
// AllocWrongError: the error crosses a few layers that keep only its text.
func IsAllocWrong(err error) bool {
	return err != nil && strings.Contains(err.Error(), "list of unused disk areas is wrong")
}

type SendOptions struct {
	// AuditAlloc: the source platform's list of unused areas was caught
	// being wrong, so it decides nothing any more: every block is read.
	// Blocks the list calls unused that hold data are counted
	// (DiskStats.AllocWrong), to say how wrong the list was.
	AuditAlloc bool
	// Mode says how the connection reaches the destination ("direct" or
	// "relay"); it is only reported back with the progress.
	Mode string
	// FixedCompression keeps the light compression effort instead of
	// tuning it to what is slow (tests that compare exact byte counts).
	FixedCompression bool
	BlockSize        int  // 0 = DefaultBlockSize
	Workers          int  // 0 = number of CPUs, at most 8
	Compress         bool // deflate blocks that shrink
	// LimitBytesPerSec caps the network rate (0 = unlimited) so a production
	// source is not starved while it is being copied.
	LimitBytesPerSec int64
	// Rehash makes the receiver re-read its disks instead of trusting the
	// hashes it remembers. Use it to verify, or after the destination disks
	// were touched by something else.
	Rehash bool
	// Final marks the cutover pass: the receiver fixes the guest for the new
	// hardware when the data is complete.
	Final           bool
	FinalizeOptions map[string]string
	Progress        func(Progress)
	Logf            func(format string, args ...interface{})
	// Trace receives the steps of the pass (disk.open, disk.send) with
	// their statistics. Optional.
	Trace *trace.Logger
	// Stopped reports that a person stopped this copy (optional): a step
	// that ends because of it is recorded as stopped, not as failed. The
	// record of a stop then has no error lines that are not errors.
	Stopped func() bool
	// Paused (optional), with Stopped: the stop is the manager's pause (it
	// goes on later), recorded as paused.
	Paused func() bool
	// PersonPaused (optional), with Stopped: the stop is a person's pause
	// (it goes on when it is resumed), recorded as paused by the operator.
	PersonPaused func() bool
	// Pass is told to the receiver so its events carry the same number.
	Pass int
	// ResumeFinal: this final pass repeats one whose connection broke (see
	// Msg.ResumeFinal).
	ResumeFinal bool
	// AcceptUnreadable: a final pass goes on although source ranges could
	// not be read (they are zeros on the new VM). Off: UnreadableError.
	AcceptUnreadable bool
	// FinalID names the final pass (Msg.FinalID); the same for every attempt.
	FinalID string
	// Held, when set, is asked in a final pass after every disk is stored
	// and before the receiver is told to adapt the guest: an error when
	// the source was not held for the whole read (its freeze ran out). The
	// pass then ends with that error and nothing is adapted.
	Held func() error
	// Watch, when set, is asked about once a second in any pass for as
	// long as the pass reads the source: an error ends the pass at once
	// with that error (the reader gives its snapshot up: the datastore it
	// grows on is running out of space). It must answer without waiting.
	Watch func() error
	// Stored, when set, is called once in a final pass when the receiver
	// has confirmed every disk as written and synced (and no unreadable
	// range stops the pass), before it is asked to adapt the guest. From
	// then on this pass reads nothing more of the source: the caller may
	// release it (thaw its file systems, remove its snapshot) while the
	// adaptation runs, instead of holding it for minutes.
	Stored func()
	// SourceReleased: an attempt after Stored was called. The source can
	// no longer be read, so the attempt only fetches the answer of this
	// final pass (AlreadyFinal); a receiver that does not hold it gets
	// nothing sent and the attempt ends with a ReleasedError.
	SourceReleased bool
	// Seen, when set, is this pass's memory of what it has read (see Seen):
	// the same value is given to every attempt of one pass, so that an
	// attempt after a lost connection does not read again what an earlier
	// attempt delivered.
	Seen *Seen
	// Before: what an earlier pass of this job that did not end well had
	// compared (Unfinish), or nil. Where the source provably still holds
	// what it read then, this pass does not read it again (see
	// Unfinished); taken over by the first attempt, into Seen.
	Before *Unfinished
	// Earlier: what the manager says of the job's last pass when it ended
	// unfinished (when, and paused, stopped or broke off), or nil. Its
	// words are in this pass's first lines (goOn).
	Earlier *EarlierPass
	// Last is the memo of the last pass that ended well for this source
	// and this destination (SendResult.Memo), or nil. See PassMemo.
	Last *PassMemo
	// Expect: the disks the earlier good passes of this migration read
	// (SendResult.Sent of the first one, kept by the manager), or nil. A
	// pass with another set is refused before anything is sent
	// (CheckDiskSet). ExpectNames: the names must be the same too.
	Expect      []DiskRef
	ExpectNames bool
	// Sample: when the source's record of what changed (or its word that
	// nothing changed) is used, this many more blocks per disk, at random
	// positions chosen afresh for each pass and outside what the record
	// reported, are compared besides the fixed check blocks. A record that
	// is not proven on real systems is checked this way (manager: mode
	// "checked").
	Sample int
	// Audit: compare every block, but still ask the source what changed
	// since Last and count the differing blocks it did not report
	// (DiskStats.RecordMissed). The manager's compare before a cutover of a
	// source whose record is not proven.
	Audit bool
	// NoRecord: use no record of what changed at all, not even one this
	// process remembers (manager: mode "off", or the record was caught
	// wrong).
	NoRecord bool
}

// SendResult is the outcome of one pass.
type SendResult struct {
	// Sent: the source disks of this pass, by name and size, in the order
	// they went to the new VM's disks.
	Sent []DiskRef `json:"sent,omitempty"`
	// Left: disks of the source this pass did not read because the job
	// chose others (inventory.Machine.NotCopied).
	Left        []DiskRef    `json:"left,omitempty"`
	Disks       []DiskStats  `json:"disks"`
	Targets     []TargetInfo `json:"targets"`
	Duration    float64      `json:"duration_sec"`
	FinalizeOK  bool         `json:"finalize_ok"`
	FinalizeLog string       `json:"finalize_log,omitempty"`
	// SourceUnchanged: the source was not read again, it had not changed
	// since the last pass (PassMemo); only the check blocks were read.
	SourceUnchanged bool `json:"source_unchanged,omitempty"`
	// Memo is to be handed to the next pass as SendOptions.Last. Nil when
	// this pass gives no basis for skipping the next one.
	Memo *PassMemo `json:"memo,omitempty"`
	// ReportWrong: the source said its disks had not changed, or named the
	// areas that had, and a check block proved it wrong. This pass compared
	// everything and is complete; but such a source is not to be believed
	// again: later passes of this job should be given no memo.
	ReportWrong bool `json:"report_wrong,omitempty"`
	// AllocWrong: the source platform's list of unused disk areas was caught
	// being wrong during this pass, which then read everything (set by the
	// caller that ran the attempts). The list must not be used again for
	// this machine.
	AllocWrong bool `json:"alloc_wrong,omitempty"`
	// TrackingReset: this pass was asked to have the source platform start
	// its record of writes anew before it read the disks: "done", or why it
	// was not (set by the caller). "": not asked, or an older reader.
	TrackingReset string `json:"tracking_reset,omitempty"`
	// Partial: with an error, what the disk the attempt ended in had done
	// by then (Disks holds only the disks it finished). The caller that
	// runs the attempts adds it to the pass's figures (WithEarlier).
	Partial *DiskStats `json:"-"`
}

// WithEarlier returns the figures of a pass's last attempt with what the
// attempts before it sent (earlier: per disk, summed over them). Without
// it a pass that lost its connection reports only what went through after
// the last reconnect (lab, 2026-12-07: a first copy of 16 GiB over a line
// cut twice was reported as "6.4 GiB changed").
//
// The last attempt counted the blocks the earlier ones delivered as
// identical (Resumed); as many of those as the earlier attempts sent are
// counted as sent instead, with their share of the bytes. A block that was
// on its way when a connection broke was sent twice: it is in the bytes on
// the wire twice (that traffic was real) and in the changed bytes once.
func WithEarlier(disks []DiskStats, earlier map[int]DiskStats) []DiskStats {
	if len(earlier) == 0 {
		return disks
	}
	out := append([]DiskStats(nil), disks...)
	for i := range out {
		d := &out[i]
		e, ok := earlier[d.Disk]
		if !ok {
			continue
		}
		d.WireBytes += e.WireBytes
		moved := e.SentBlocks
		if moved > d.Resumed {
			moved = d.Resumed
		}
		if moved > d.Unchanged {
			moved = d.Unchanged
		}
		if moved <= 0 {
			continue
		}
		d.Unchanged -= moved
		d.SentBlocks += moved
		d.SentBytes += int64(float64(e.SentBytes) * float64(moved) / float64(e.SentBlocks))
	}
	return out
}

// Delivered returns how many blocks an attempt found already on the new
// VM as an earlier attempt of the same pass had read them (Resumed, over
// the disks it finished and the one it ended in): what the attempts before
// it are known to have brought across. The source reads ahead of what it
// has sent, so what was read says nothing about that.
func Delivered(res *SendResult) int64 {
	if res == nil {
		return 0
	}
	var n int64
	for _, d := range res.Disks {
		n += d.Resumed
	}
	if res.Partial != nil {
		n += res.Partial.Resumed
	}
	return n
}

// AddEarlier adds what an attempt that ended with an error had sent (the
// disks it finished and the one it ended in) to earlier.
func AddEarlier(earlier map[int]DiskStats, res *SendResult) {
	if res == nil {
		return
	}
	one := func(d DiskStats) {
		e := earlier[d.Disk]
		e.Disk = d.Disk
		e.SentBlocks += d.SentBlocks
		e.SentBytes += d.SentBytes
		e.WireBytes += d.WireBytes
		earlier[d.Disk] = e
	}
	for _, d := range res.Disks {
		one(d)
	}
	if res.Partial != nil {
		one(*res.Partial)
	}
}

type sender struct {
	c       *proto.Conn
	o       SendOptions
	bs      int
	zh      *zeroHashes
	msgs    chan Msg
	rerr    atomic.Value          // error from the reader goroutine
	tripped atomic.Pointer[error] // what Watch said when it ended the pass
	cur     atomic.Value          // *sendDisk currently receiving hashes
	limit   *limiter
	// unchanged: nothing changed since the last pass (PassMemo); the disks
	// are only checked in a few places. Used by the goroutine of Send only.
	unchanged bool
	// sentDone, wireDone: what the disks already finished sent. Written by
	// the goroutine of Send between two disks, when no reporter runs.
	sentDone, wireDone int64
	// distrust: a report of what changed was caught being wrong in this
	// pass; every later disk is compared in full.
	distrust bool
	// level is the compression effort in use (a flate level), set by tune.
	level int32
	// What tune saw at its last judgement (nanoseconds per stage, bytes sent).
	tuneRead, tuneWait, tunePack, tuneSend, tuneSent int64
	tuneTrial                                        bool    // the level in use is on trial
	tuneFrom                                         int     // the level (index) to go back to
	tuneBase                                         float64 // what tuneFrom achieved
	tuneHold                                         int     // judgements to sit out before the next trial
	tuneFails                                        int     // trials in a row that were taken back
	// planTotal: the bytes this pass compares on all disks (Progress
	// TotalSize): whole disks, or only the written areas and the check
	// blocks when the source platform says what changed.
	_         [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	planTotal int64
}

// Compression effort: light while anything but sending is the slow part,
// harder (in two steps) while sending is. The harder levels make 10-20%
// fewer bytes at several times the processor time, which is a good trade
// only on a slow link.
var compressLevels = []int{flate.BestSpeed, 6, flate.BestCompression}

// A judgement needs this much worker time spent on packing and sending and
// this much data sent; a trial is kept when it moves at least tuneGain times
// the data per second of that work; a trial that is taken back is followed
// by tuneHoldMin judgements at rest, twice as many after each further
// failure in a row, at most tuneHoldMax.
const (
	tuneMinWork = int64(20 * time.Second)
	tuneMinSent = 32 << 20
	tuneGain    = 1.05
	tuneHoldMin = 6
	tuneHoldMax = 96
)

// tune moves the compression effort. Where the workers' time went says
// which way is worth a try: up when most of it went into sending (the
// network or the destination is the slow side), down when most of it went
// into hashing and compressing (this machine's processor is). A step is a
// trial: it stays only if more data then gets through per second of that
// work, otherwise it is taken back and left alone for a while. (The first
// version followed the time shares alone and swung between two levels every
// few seconds on the lab: at the higher one the processor was the slow
// side, at the lower one sending was.) Called every few seconds while a
// disk is sent. Returns the level now in use.
func (s *sender) tune(sd *sendDisk) int {
	cur := int(atomic.LoadInt32(&s.level))
	if !s.o.Compress || s.o.FixedCompression {
		return cur
	}
	r, w, p, n, b := get(&sd.tRead), get(&sd.tWait), get(&sd.tPack), get(&sd.tSend), get(&sd.stats.SentBytes)
	dr, dw, dp, dn, db := r-s.tuneRead, w-s.tuneWait, p-s.tunePack, n-s.tuneSend, b-s.tuneSent
	if dr < 0 || dw < 0 || dp < 0 || dn < 0 || db < 0 { // a new disk: its counters start at zero
		s.tuneRead, s.tuneWait, s.tunePack, s.tuneSend, s.tuneSent = r, w, p, n, b
		return cur
	}
	if dp+dn < tuneMinWork || db < tuneMinSent {
		return cur // too little happened to judge; the measurement goes on
	}
	s.tuneRead, s.tuneWait, s.tunePack, s.tuneSend, s.tuneSent = r, w, p, n, b
	total := dr + dw + dp + dn
	rate := float64(db) / (float64(dp+dn) / 1e9) // bytes per worker-second of packing and sending
	i := 0
	for k, l := range compressLevels {
		if l == cur {
			i = k
		}
	}
	note := func(to int, msg string) {
		if sd.span != nil {
			sd.span.Event(trace.Debug, fmt.Sprintf("compression effort %d -> %d: %s (sending took %d%% of the time, hashing and compressing %d%%; %.1f MB per worker-second)",
				cur, to, msg, dn*100/total, dp*100/total, rate/1e6),
				map[string]interface{}{"from": cur, "to": to, "send_pct": dn * 100 / total, "pack_pct": dp * 100 / total, "mb_per_worker_s": float64(int64(rate/1e4)) / 100})
		}
	}
	if s.tuneTrial {
		s.tuneTrial = false
		if rate >= s.tuneBase*tuneGain {
			s.tuneFails, s.tuneHold = 0, 0
			note(cur, fmt.Sprintf("kept, it was %.1f before", s.tuneBase/1e6))
			return cur
		}
		s.tuneFails++
		s.tuneHold = tuneHoldMin << uint(s.tuneFails-1)
		if s.tuneHold > tuneHoldMax || s.tuneFails > 8 {
			s.tuneHold = tuneHoldMax
		}
		back := compressLevels[s.tuneFrom]
		atomic.StoreInt32(&s.level, int32(back))
		note(back, fmt.Sprintf("taken back, it was %.1f before", s.tuneBase/1e6))
		return back
	}
	if s.tuneHold > 0 {
		s.tuneHold--
		return cur
	}
	next := i
	switch {
	case dn*100 >= total*60 && i < len(compressLevels)-1:
		next = i + 1
	case dp*100 >= total*50 && i > 0:
		next = i - 1
	default:
		return cur
	}
	s.tuneTrial, s.tuneFrom, s.tuneBase = true, i, rate
	atomic.StoreInt32(&s.level, int32(compressLevels[next]))
	note(compressLevels[next], "on trial")
	return compressLevels[next]
}

type sendDisk struct {
	// live: no proof of the state read (a running source): a check block
	// may differ because the guest wrote it after the cut (PassMemo.Pending).
	live  bool
	idx   int
	src   SourceDisk
	size  int64
	n     int64 // blocks
	mu    sync.Mutex
	cond  *sync.Cond
	dst   []proto.Hash
	avail int64 // hashes received so far
	fail  error
	_     [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	stats DiskStats
	_     [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	scan  int64
	// plan: the bytes of this disk the pass compares (scan goes from 0 to
	// plan). Estimated before the pass, exact once the disk starts.
	plan int64
	// Nanoseconds the workers spent per stage (see Progress).
	tRead, tWait, tPack, tSend int64
	readBytes                  int64 // bytes read from the source (with tRead: how fast it answers)
	allocChecked               int64 // blocks reported unused that were read to check the report
	// delta: the areas written since the last pass, as the source platform
	// reports them (ChangeTracker), valid when haveDelta. Only they and the
	// check blocks are read.
	delta     []Extent
	haveDelta bool
	// skip: on a pass over the whole disk, the areas that hold data (sorted);
	// the rest is not read but for the check reads. Set under mu; for the
	// time left (Progress.ReadLeft).
	skip      []Extent
	haveSkip  bool
	probeDiff int64 // check blocks outside delta that differed: the report is wrong
	// probeSent: check blocks sent while the report was being tested. When
	// the report proves wrong and the whole disk is compared, they are not
	// sent a second time (sentHash keeps what the destination now holds)
	// and not counted twice. Under mu; at most unchangedCheck entries.
	probeSent map[int64]bool
	// auditOn: every block is compared and auditBlocks (sorted) are the
	// blocks the record reported; a differing block outside them is one the
	// record missed (DiskStats.RecordMissed).
	auditOn     bool
	auditBlocks []int64
	// missCand: differing blocks outside auditBlocks on a live disk that
	// can be asked again (DuringTracker); decided when the disk is read
	// (judgeMisses). Under mu.
	missCand []int64
	strict   bool // a failed read stops the pass (StrictReader)
	// lastGood: offset+1 of a block that was read in full during this
	// pass (0: none yet); atomic. Asked again when a read fails, to tell a
	// bad place on the disk from a disk that is gone (sourceGone).
	_        [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	lastGood int64
	// free: the ranges the source's file systems call free
	// (FreeSpaceHinter), sorted and merged; nil when it says nothing.
	free      []Extent
	_         [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	freeBytes int64           // free-space bytes of the blocks not read for it (stats.FSFree, FSFiles)
	// files: the part of free that is files whose content does not matter
	// (FreeFileHinter), for the figures only; filesBytes: their bytes in
	// the blocks not read (stats.FSFiles).
	files      []Extent
	_          [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	filesBytes int64
	// live: ranges read as they lie on a running machine (LiveAreaHinter):
	// a block touching them is never evidence against the record.
	liveAreas  []Extent
	ownersSaid bool // the files holding the blocks the record missed were asked for already
	span       *trace.Span
	badMu      sync.Mutex
	bad        []int64 // first unreadable offsets
}

// Send runs one pass over an authenticated connection to a receiver.
func Send(c *proto.Conn, m *inventory.Machine, disks []SourceDisk, o SendOptions) (*SendResult, error) {
	if o.NoRecord {
		o.Last = nil
	}
	if o.BlockSize == 0 {
		o.BlockSize = DefaultBlockSize
	}
	if !validBlockSize(o.BlockSize) {
		return nil, fmt.Errorf("block size %d is not a power of two between 64 KiB and 8 MiB", o.BlockSize)
	}
	if o.Workers <= 0 {
		// Reading a source is mostly waiting for I/O, so a small machine
		// still gets several readers.
		o.Workers = runtime.NumCPU()
		if o.Workers < 4 {
			o.Workers = 4
		}
		if o.Workers > 8 {
			o.Workers = 8
		}
	}
	if o.Logf == nil {
		o.Logf = func(string, ...interface{}) {}
	}
	if len(disks) == 0 {
		return nil, errors.New("no source disks selected")
	}
	s := &sender{c: c, o: o, bs: o.BlockSize, zh: newZeroHashes(o.BlockSize), msgs: make(chan Msg, 16), level: int32(flate.BestSpeed)}
	if o.LimitBytesPerSec > 0 {
		s.limit = &limiter{rate: o.LimitBytesPerSec}
	}
	start := time.Now()

	// The machine sent to the receiver lists exactly the disks of this
	// session, renumbered 0..n-1.
	mm := *m
	mm.Disks, mm.NotCopied = nil, nil
	for i, d := range disks {
		info := d.Info()
		info.Index = i
		mm.Disks = append(mm.Disks, info)
	}
	var names []string
	for _, d := range mm.Disks {
		names = append(names, fmt.Sprintf("%s=%s", d.Name, human(d.Size)))
	}
	if err := CheckDiskSet(o.Expect, mm.Disks, o.ExpectNames); err != nil {
		o.Trace.Failed("source.disk-set", "the copy was not started", err, trace.F{"disks": names, "earlier": len(o.Expect)})
		return nil, Final(err) // trying again on this snapshot gives the same answer (final.go)
	}
	var left []string
	for _, d := range m.NotCopied {
		left = append(left, fmt.Sprintf("%s=%s", d.Name, human(d.Size)))
	}
	osp := o.Trace.Step("disk.open", trace.F{"disks": names, "not_copied": left, "block_size": s.bs, "workers": o.Workers, "compress": o.Compress,
		"limit_bytes_per_s": o.LimitBytesPerSec, "rehash": o.Rehash, "final": o.Final, "peer": c.RemoteAddr().String()})
	if err := c.WriteJSON(Msg{Op: "hello", Version: proto.Version, Machine: &mm, BlockSize: s.bs, Pass: o.Pass, Ping: true,
		Final: o.Final, ResumeFinal: o.Final && o.ResumeFinal, FinalID: o.FinalID}); err != nil {
		return nil, osp.End(fmt.Errorf("sending hello: %v", err))
	}
	go s.readLoop()

	ok, err := s.waitFor("hello_ok", helloTimeout)
	if err != nil {
		return nil, osp.End(fmt.Errorf("waiting for the destination to accept the disks: %v", err))
	}
	if ok.Ping {
		c.StartKeepalive(PingEvery, PingIdle)
	}
	res := &SendResult{Targets: ok.Targets, Sent: DiskRefs(mm.Disks), Left: DiskRefs(m.NotCopied)}
	if o.Seen != nil {
		o.Seen.fit(s.bs)
	}
	if ok.AlreadyFinal {
		// The guest was already adapted in an earlier try of this final pass
		// (its answer was lost with the connection): nothing is sent again.
		osp.Set("already_final", true)
		osp.EndMsg(nil, "the destination VM already finished this final pass and adapted the guest in an earlier try; nothing is copied or adapted again")
		res.FinalizeOK, res.FinalizeLog = ok.OK, ok.Log
		res.Duration = time.Since(start).Seconds()
		c.WriteJSON(Msg{Op: "bye"})
		return res, nil
	}
	if o.SourceReleased {
		osp.End(ReleasedError{})
		c.WriteJSON(Msg{Op: "bye"})
		return res, ReleasedError{}
	}
	var maps []string
	for _, t := range ok.Targets {
		o.Logf("disk %d (%s, %s) -> %s (%s)", t.Disk, mm.Disks[t.Disk].Name, human(mm.Disks[t.Disk].Size), t.Device, human(t.Size))
		maps = append(maps, fmt.Sprintf("%d:%s->%s(%s)", t.Disk, mm.Disks[t.Disk].Name, t.Device, human(t.Size)))
	}
	osp.Set("targets", maps)
	osp.End(nil)
	// A final copy whose source was released by its own time limit ends at
	// that moment, not when it has read everything (the lab, 2026-12-05: it
	// read on for another minute of a system that was writing again).
	if o.Watch != nil && !o.SourceReleased {
		quit := make(chan struct{})
		defer close(quit)
		go func() {
			t := time.NewTicker(time.Second)
			defer t.Stop()
			for {
				select {
				case <-quit:
					return
				case <-t.C:
					if err := o.Watch(); err != nil {
						s.tripped.Store(&err)
						s.fail(err)
						return
					}
				}
			}
		}()
	}
	var heldLost atomic.Bool
	if o.Final && o.Held != nil {
		quit := make(chan struct{})
		defer close(quit)
		go func() {
			t := time.NewTicker(time.Second)
			defer t.Stop()
			for {
				select {
				case <-quit:
					return
				case <-t.C:
					if err := o.Held(); err != nil {
						if heldLost.CompareAndSwap(false, true) {
							o.Trace.Event(trace.Error, "source.freeze", err.Error(), nil)
						}
						s.fail(err)
						return
					}
				}
			}
		}()
	}

	// Has anything changed since the last pass? Only when the source can
	// prove it has not AND the destination still holds that pass untouched.
	tokens := make([]string, len(disks))
	sizes := make([]int64, len(disks))
	for i, d := range disks {
		sizes[i] = d.Info().Size
		if st, ok := d.(Stater); ok {
			tokens[i] = st.StateToken()
		}
	}
	changes := make([]string, len(disks))
	for i, d := range disks {
		if ct, ok := d.(ChangeTracker); ok {
			changes[i] = ct.ChangeToken()
		}
	}
	// deltas[i] != nil: only these areas of disk i can differ from what the
	// destination holds (an empty list: nothing can).
	deltas := make([]*[]Extent, len(disks))
	// whole: why every disk, or one disk, is compared in full where no other
	// line says so; said once, before reading (the lab, 2026-12-11: after a
	// copy that copied nothing the next one compared 48 GiB and no line told
	// why).
	unanswered := make([]string, len(disks)) // DiskStats.RecordUnanswered
	whole, wholeDisk := compareAllWhy(o, ok.Seal, s.bs, len(disks)), map[int]string{}
	if l := o.Last; l != nil && (!o.Rehash || o.Audit) && l.Seal != "" && ok.Seal == l.Seal && l.BlockSize == s.bs && len(l.Tokens) == len(disks) && len(l.Sizes) == len(disks) {
		s.unchanged = true
		same := true
		for i := range disks {
			if sizes[i] != l.Sizes[i] {
				same = false
			}
			if tokens[i] == "" || tokens[i] != l.Tokens[i] || sizes[i] != l.Sizes[i] {
				s.unchanged = false
			}
		}
		// A disk without a token of its own whose platform still answers
		// from the last pass's token (LateChangeTracker): that token is
		// asked from, and kept for the pass after this one.
		if same && len(l.Changes) == len(disks) {
			for i, d := range disks {
				if lt, is := d.(LateChangeTracker); is && changes[i] == "" && l.Changes[i] != "" && lt.AnswersWithoutToken() {
					changes[i] = l.Changes[i]
				}
			}
		}
		if s.unchanged {
			o.Trace.Event(trace.Info, "source.unchanged", "the source has not changed since the last pass and the destination still holds that pass: the disks are not read again, only checked in "+
				strconv.Itoa(unchangedCheck)+" places each", trace.F{"disks": len(disks)})
			o.Logf("the source has not changed since the last pass: not reading it again")
		} else if same {
			// Changed, but the platform may know where.
			for i, d := range disks {
				if tokens[i] != "" && tokens[i] == l.Tokens[i] {
					deltas[i] = &[]Extent{}
					continue
				}
				ct, ok := d.(ChangeTracker)
				switch {
				case !ok || changes[i] == "":
					wholeDisk[i] = "this copy reads the source without a record of what was written to it"
					continue
				case len(l.Changes) != len(disks) || l.Changes[i] == "":
					wholeDisk[i] = "the last copy left no point that the source's record of writes can be asked from (it was read without that record)"
					continue
				}
				t0 := time.Now()
				ext, err := ct.ChangedSince(l.Changes[i])
				if err != nil {
					unanswered[i] = err.Error()
					o.Trace.Event(trace.Warn, "source.changed-areas", fmt.Sprintf("disk %d: the source platform could not say what was written since the last pass (%v): the whole disk is compared", i, err),
						trace.F{"disk": i, "error": err.Error()})
					o.Logf("disk %d: written areas since the last pass not known (%v): comparing the whole disk", i, err)
					continue
				}
				ext = normExtents(ext, sizes[i])
				var sum int64
				for _, e := range ext {
					sum += e.Length
				}
				deltas[i] = &ext
				wb := int64(len(blocksOf(ext, int64(s.bs), (sizes[i]+int64(s.bs)-1)/int64(s.bs))))
				o.Trace.Event(trace.Info, "source.changed-areas", fmt.Sprintf("disk %d: %s in %d area(s) written since the last pass, says the source platform; they lie in %d whole block(s) of %s (%s), which are read and compared, plus check blocks elsewhere on the disk that test the report",
					i, human(sum), len(ext), wb, human(int64(s.bs)), human(wb*int64(s.bs))), trace.F{"disk": i, "written_bytes": sum, "areas": len(ext), "written_blocks": wb, "asked_ms": time.Since(t0).Milliseconds()})
				o.Logf("disk %d: %s written since the last pass, in %d whole blocks (%s); reading only those", i, human(sum), wb, human(wb*int64(s.bs)))
			}
		} else {
			// Said, not silent (the lab, 2026-12-06: a renumbered machine
			// had every disk compared in full and no line told why).
			var diff []string
			for i := range disks {
				if sizes[i] != l.Sizes[i] {
					diff = append(diff, fmt.Sprintf("disk %d was %s and is %s", i, human(l.Sizes[i]), human(sizes[i])))
				}
			}
			o.Trace.Event(trace.Warn, "source.changed-areas", "the disks of this pass are not the disks of the last pass, one for one ("+strings.Join(diff, "; ")+"): what the source recorded as written since then cannot be laid on them, so every disk is compared in full",
				trace.F{"disks": len(disks), "differ": len(diff)})
			o.Logf("the disks differ from the last pass's (%s): comparing every disk in full", strings.Join(diff, "; "))
		}
	}
	// Does the platform's record answer at all? Asked where this pass had no
	// answer from it (none was asked for, or it failed), so that a record
	// that cannot be read is known now and not in the final copy of a
	// cutover (a site, 2026-12-23: VMware answered FileFault at every copy,
	// and the cutover compared 114 GiB again right after a full compare).
	dead := make([]string, len(disks))
	for i, d := range disks {
		p, is := d.(ChangeProber)
		if !is || changes[i] == "" || deltas[i] != nil || s.unchanged || o.NoRecord {
			continue
		}
		if err := p.ProbeChanges(); err != nil {
			dead[i] = err.Error()
			o.Trace.Event(trace.Warn, "source.record-dead", fmt.Sprintf("disk %d: the source platform cannot read its own record of writes, not even from this copy's starting point (%v): the next copy, and the final copy of a cutover, will compare the whole disk too until that record is started anew", i, err),
				trace.F{"disk": i, "error": err.Error(), "token": changes[i]})
			o.Logf("disk %d: the source's record of writes does not answer at all (%v)", i, err)
		} else {
			o.Trace.Event(trace.Debug, "source.record-probe", fmt.Sprintf("disk %d: the source's record of writes was asked from this copy's starting point and nothing speaks against it", i), trace.F{"disk": i, "token": changes[i]})
		}
	}
	// A pass that stopped before it ended: what it compared, where that
	// still stands (Unfinished).
	resumed := false
	if line, kept := goOn(o, s.bs, disks, tokens, changes); line != "" {
		resumed = kept > 0
		o.Trace.Event(trace.Info, "source.go-on", line, trace.F{"kept_bytes": kept})
		o.Logf("%s", line)
	}
	if len(wholeDisk) == len(disks) && whole == "" {
		same := ""
		for _, w := range wholeDisk {
			if same == "" || same == w {
				same = w
			} else {
				same = "-"
			}
		}
		if same != "-" {
			whole, wholeDisk = same, nil
		}
	}
	if whole != "" && resumed {
		whole += "; the part " + earlierCopy(o.Earlier) + " compared is not read again where it still stands (the line before)"
	}
	if whole != "" {
		o.Trace.Event(trace.Info, "source.changed-areas", "every disk is compared in full this time: "+whole, trace.F{"disks": len(disks)})
		o.Logf("comparing every disk in full: %s", whole)
	} else if len(wholeDisk) > 0 {
		var l []string
		for i := range disks {
			if w, ok := wholeDisk[i]; ok {
				l = append(l, fmt.Sprintf("disk %d: %s", i, w))
			}
		}
		o.Trace.Event(trace.Info, "source.changed-areas", "compared in full this time: "+strings.Join(l, "; "), trace.F{"disks": len(wholeDisk)})
		o.Logf("compared in full: %s", strings.Join(l, "; "))
	}
	// Check blocks that differed in the last pass on a running source: the
	// record of what was written since that pass's cut must name them.
	if l := o.Last; l != nil && len(l.Pending) == len(disks) {
		for i := range disks {
			if len(l.Pending[i]) == 0 || deltas[i] == nil && !s.unchanged {
				continue // nothing pending, or the whole disk is compared anyway
			}
			var named []Extent
			if deltas[i] != nil {
				named = *deltas[i]
			}
			var missed []int64
			for _, off := range l.Pending[i] {
				if !overlaps(named, off, int64(s.bs)) {
					missed = append(missed, off)
				}
			}
			if len(missed) > 0 {
				s.unchanged, s.distrust = false, true
				deltas[i] = nil
				ev := trace.F{"disk": i, "missed_at": missed}
				owners := ownersOf(disks[i], missed, int64(s.bs))
				if len(owners) > 0 {
					ev["owners"] = owners
				}
				o.Trace.Event(trace.Warn, "source.record-wrong", fmt.Sprintf("disk %d: %d check block(s) differed in the last pass and the source's record does not name them as written since%s: the record missed a write; comparing everything", i, len(missed), ownersText(owners)), ev)
				o.Logf("disk %d: the record missed %d write(s) found in the last pass; comparing the whole disk", i, len(missed))
			} else {
				o.Trace.Event(trace.Info, "source.record-checked", fmt.Sprintf("disk %d: the %d check block(s) that differed in the last pass were written after its cut, as the record says: the record is right", i, len(l.Pending[i])),
					trace.F{"disk": i, "pending": len(l.Pending[i])})
			}
		}
		if s.distrust {
			for i := range deltas {
				deltas[i] = nil
			}
		}
	}
	// An audit compares everything, and keeps what the record said only to
	// count what it missed.
	audits := make([]*[]Extent, len(disks))
	if o.Audit {
		for i := range disks {
			switch {
			case deltas[i] != nil:
				audits[i] = deltas[i]
			case s.unchanged:
				audits[i] = &[]Extent{}
			}
			deltas[i] = nil
		}
		if s.unchanged {
			o.Trace.Event(trace.Info, "source.record-audit", "compare-everything copy: every block is read and compared all the same, to test the source's word that nothing changed", nil)
		}
		s.unchanged = false
		o.Logf("compare-everything copy: every block is read and compared, and what the source's record did not report is counted")
	}

	var done int64
	var badAt []string // first unreadable offsets, "disk N at OFF"
	plans := make([]int64, len(disks))
	for i, d := range disks {
		plans[i] = s.estimatePlan(d.Info().Size, deltas[i])
		s.planTotal += plans[i]
	}
	for i, d := range disks {
		sd := &sendDisk{idx: i, src: d, size: d.Info().Size, plan: plans[i]}
		if lr, ok := d.(LiveReader); ok {
			sd.live = lr.ReadsLive()
		}
		if deltas[i] != nil {
			sd.delta, sd.haveDelta = *deltas[i], true
		}
		if sr, ok := d.(StrictReader); ok {
			sd.strict = sr.ReadErrorsFatal()
		}
		sd.cond = sync.NewCond(&sd.mu)
		sd.n = (sd.size + int64(s.bs) - 1) / int64(s.bs)
		sd.stats = DiskStats{Disk: i, Size: sd.size, Blocks: sd.n, RecordUnanswered: unanswered[i], RecordDead: dead[i]}
		for _, e := range sd.delta {
			sd.stats.Named += e.Length
		}
		if audits[i] != nil {
			sd.auditOn, sd.auditBlocks = true, blocksOf(*audits[i], int64(s.bs), sd.n)
			sd.stats.Audited, sd.stats.RecordAreas = true, len(*audits[i])
			if len(*audits[i]) == 0 {
				sd.stats.RecordAreas = -1
			}
		}
		sd.span = o.Trace.Step("disk.send", trace.F{"disk": i, "disk_name": d.Info().Name, "size": sd.size, "block_size": s.bs,
			"blocks": sd.n, "workers": o.Workers, "compress": o.Compress, "rehash": o.Rehash})
		dstart := time.Now()
		stop := s.progress(sd, len(disks), done)
		err := s.sendDisk(sd)
		if err == nil {
			s.setPlan(sd, get(&sd.scan)) // what was really compared
		}
		stop()
		sd.finishSpan(time.Since(dstart), err, stopWord(o, err))
		if err != nil {
			st := sd.stats
			res.Partial = &st
			return res, fmt.Errorf("disk %d (%s): %w", i, d.Info().Name, err)
		}
		done += get(&sd.scan)
		sd.stats.UnusedRead = get(&sd.allocChecked)
		res.Disks = append(res.Disks, sd.stats)
		s.sentDone += get(&sd.stats.SentBytes)
		s.wireDone += get(&sd.stats.WireBytes)
		sd.badMu.Lock()
		for _, off := range sd.bad {
			badAt = append(badAt, fmt.Sprintf("disk %d at %d", i, off))
		}
		sd.badMu.Unlock()
		st := sd.stats
		cmp := st.Unchanged + st.SentBlocks + st.ZeroBlocks
		o.Logf("disk %d done: compared %s (%d of %d blocks): %d unchanged, %d sent (%s, %s on the wire), %d of them zero, %d read errors%s",
			i, human(get(&sd.scan)), cmp, st.Blocks, st.Unchanged, st.SentBlocks+st.ZeroBlocks, human(st.SentBytes), human(st.WireBytes), st.ZeroBlocks, st.ReadErrors, sd.freeNote())
	}

	if o.Progress != nil {
		ph := "done"
		if o.Final {
			ph = "finalizing"
		}
		// The closing line carries the totals of the pass (it used to say
		// "sent 0 B" after gigabytes had gone over).
		p := Progress{Disk: len(disks) - 1, Disks: len(disks), TotalSize: done, TotalDone: done, Phase: ph}
		for _, st := range res.Disks {
			p.SentBytes += st.SentBytes
			p.WireBytes += st.WireBytes
			p.ReadErrors += st.ReadErrors
		}
		o.Progress(p)
	}
	if o.Final && !o.AcceptUnreadable {
		// Unreadable source ranges went over as zeros: the cutover is not
		// made on them unless the operator chose so.
		ue := &UnreadableError{}
		for _, st := range res.Disks {
			ue.Bytes += st.ReadErrors * 4096
		}
		ue.Where = badAt
		if len(ue.Where) > 5 {
			ue.Where = ue.Where[:5]
		}
		if ue.Bytes > 0 {
			o.Trace.Event(trace.Error, "source.unreadable", ue.Error(), trace.F{"bytes": ue.Bytes, "where": ue.Where})
			return res, ue
		}
	}
	if o.Final && o.Held != nil && !o.SourceReleased {
		if err := o.Held(); err != nil {
			if heldLost.CompareAndSwap(false, true) {
				o.Trace.Event(trace.Error, "source.freeze", err.Error(), nil)
			}
			return res, err
		}
	}
	if o.Final && o.Stored != nil {
		// Every disk was acknowledged after its sync (disk_ack): the data is
		// on the new VM's disks whatever happens to the adaptation.
		o.Stored()
	}
	if err := c.WriteJSON(Msg{Op: "finish", Final: o.Final, Options: o.FinalizeOptions}); err != nil {
		return res, err
	}
	fin, err := s.wait("done")
	if err != nil {
		return res, err
	}
	res.FinalizeOK, res.FinalizeLog = fin.OK, fin.Log
	res.Duration = time.Since(start).Seconds()
	res.SourceUnchanged = s.unchanged
	for _, d := range res.Disks {
		if d.RecordMissed > 0 {
			s.distrust = true // also found by a compare-everything copy
		}
	}
	res.ReportWrong = s.distrust
	if fin.Seal != "" && !o.Final && !s.distrust {
		// What the next pass may rely on. Not after unreadable source
		// ranges: those went over as zeros and must be read again.
		clean := true
		for _, st := range res.Disks {
			if st.ReadErrors > 0 {
				clean = false
			}
		}
		if clean {
			res.Memo = &PassMemo{Seal: fin.Seal, BlockSize: s.bs, Tokens: tokens, Sizes: sizes, Changes: changes}
			for _, st := range res.Disks {
				if len(st.CheckPending) > 0 {
					res.Memo.Pending = make([][]int64, len(res.Disks))
					break
				}
			}
			if res.Memo.Pending != nil {
				for i, st := range res.Disks {
					res.Memo.Pending[i] = st.CheckPending
				}
			}
		}
	}
	return res, nil
}

// finishSpan records the outcome of one disk with its statistics.
func (sd *sendDisk) finishSpan(d time.Duration, err error, stopped string) {
	st := sd.stats
	f := map[string]interface{}{"compared": get(&sd.scan), "unchanged_blocks": get(&st.Unchanged), "sent_blocks": get(&st.SentBlocks),
		"sent_bytes": get(&st.SentBytes), "wire_bytes": get(&st.WireBytes), "zero_blocks": get(&st.ZeroBlocks),
		"unallocated_blocks": get(&st.Unallocated), "unallocated_checked": get(&sd.allocChecked), "read_errors": get(&st.ReadErrors), "write_errors": st.WriteErrors,
		"written_bytes": st.WrittenBytes}
	if st.FSFree > 0 || st.FSFiles > 0 {
		// Blocks wholly in file-system free space: not read (FreeSpaceHinter).
		f["fs_free_blocks"] = st.FSFree
		f["fs_free_bytes"] = get(&sd.freeBytes)
	}
	if st.FSFiles > 0 {
		// Of them, blocks with page or hibernation file bytes (FreeFileHinter).
		f["fs_files_blocks"] = st.FSFiles
		f["fs_files_bytes"] = get(&sd.filesBytes)
	}
	if st.RecvIdleMS+st.WriteQueueMS+st.WriteMS > 0 {
		// The destination's own account of the time (see DiskStats).
		f["dest_idle_ms"], f["dest_queue_ms"], f["dest_write_ms"] = st.RecvIdleMS, st.WriteQueueMS, st.WriteMS
	}
	if secs := d.Seconds(); secs > 0 {
		f["compare_mb_per_s"] = float64(int64(float64(get(&sd.scan))/secs/1e4)) / 100
		f["wire_mb_per_s"] = float64(int64(float64(get(&st.WireBytes))/secs/1e4)) / 100
	}
	sd.badMu.Lock()
	if len(sd.bad) > 0 {
		f["first_read_error_offsets"] = append([]int64(nil), sd.bad...)
	}
	sd.badMu.Unlock()
	for k, v := range f {
		sd.span.Set(k, v)
	}
	if err != nil {
		if stopped != "" {
			sd.span.Set("stopped_near_offset", get(&sd.scan))
			sd.span.Skip(stopped)
			return
		}
		sd.span.Set("failed_near_offset", get(&sd.scan))
		sd.span.End(err)
		return
	}
	if nr := get(&st.NotRead); nr > 0 && sd.haveDelta && len(sd.delta) > 0 {
		sd.span.Set("not_read_blocks", nr)
		sd.span.Set("written_blocks", get(&st.Written))
		sd.span.EndMsg(nil, fmt.Sprintf("disk %d: compared %s in %s: the %d block(s) written since the last pass and %d check block(s); %s changed (%s on the wire). The other %d block(s) were not read again",
			sd.idx, human(get(&sd.scan)), d.Round(time.Second), get(&st.Written), get(&st.Sampled), human(get(&st.SentBytes)), human(get(&st.WireBytes)), nr))
		return
	}
	if nr := get(&st.NotRead); nr > 0 {
		sd.span.Set("not_read_blocks", nr)
		sd.span.EndMsg(nil, fmt.Sprintf("disk %d: not changed since the last pass; checked in %d places in %s, not read again", sd.idx, get(&st.Unchanged), d.Round(time.Second)))
		return
	}
	sd.span.EndMsg(nil, fmt.Sprintf("disk %d sent in %s: %s compared, %s changed (%s on the wire), %d read errors%s", sd.idx,
		d.Round(time.Second), human(get(&sd.scan)), human(get(&st.SentBytes)), human(get(&st.WireBytes)), get(&st.ReadErrors), sd.freeNote()))
}

func (s *sender) readLoop() {
	defer close(s.msgs)
	for {
		typ, p, err := s.c.ReadFrame(nil)
		if err != nil {
			s.fail(err)
			return
		}
		switch typ {
		case proto.FrameHashes:
			_, startBlock, hashes, err := proto.ParseHashes(p)
			sd, _ := s.cur.Load().(*sendDisk)
			if err != nil || sd == nil {
				s.fail(errors.New("unexpected hashes frame"))
				return
			}
			n := int64(len(hashes) / proto.HashSize)
			sd.mu.Lock()
			if int64(startBlock) != sd.avail || sd.avail+n > sd.n {
				sd.mu.Unlock()
				s.fail(errors.New("hashes out of order"))
				return
			}
			for i := int64(0); i < n; i++ {
				copy(sd.dst[sd.avail+i][:], hashes[i*proto.HashSize:])
			}
			sd.avail += n
			sd.cond.Broadcast()
			sd.mu.Unlock()
		case proto.FrameJSON:
			var m Msg
			if err := jsonUnmarshal(p, &m); err != nil {
				s.fail(err)
				return
			}
			if m.Op == "error" {
				s.fail(fmt.Errorf("receiver: %s", m.Error))
				return
			}
			s.msgs <- m
		default:
			s.fail(fmt.Errorf("unexpected frame type %q", typ))
			return
		}
	}
}

func (s *sender) fail(err error) {
	if err == io.EOF {
		err = errors.New("connection closed by the receiver")
	}
	if s.rerr.Load() == nil {
		s.rerr.Store(err)
	}
	if sd, _ := s.cur.Load().(*sendDisk); sd != nil {
		sd.mu.Lock()
		if sd.fail == nil {
			sd.fail = err
		}
		sd.cond.Broadcast()
		sd.mu.Unlock()
	}
}

// helloTimeout bounds the wait for the destination's first answer. It has
// nothing to compute before it answers, so silence means it is not serving
// this connection, and waiting longer would hang the pass with no error.
var helloTimeout = 60 * time.Second

// waitFor is wait with a limit.
func (s *sender) waitFor(op string, d time.Duration) (Msg, error) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case m, ok := <-s.msgs:
		if !ok {
			if e, _ := s.rerr.Load().(error); e != nil {
				return Msg{}, e
			}
			return Msg{}, errors.New("connection closed")
		}
		if m.Op != op {
			return m, fmt.Errorf("expected %q from the receiver, got %q", op, m.Op)
		}
		return m, nil
	case <-t.C:
		return Msg{}, fmt.Errorf("connection timed out: the destination VM did not answer within %s", d)
	}
}

func (s *sender) wait(op string) (Msg, error) {
	m, ok := <-s.msgs
	if !ok {
		if e, _ := s.rerr.Load().(error); e != nil {
			return Msg{}, e
		}
		return Msg{}, errors.New("connection closed")
	}
	if m.Op != op {
		return m, fmt.Errorf("expected %q from the receiver, got %q", op, m.Op)
	}
	return m, nil
}

func (s *sender) sendDisk(sd *sendDisk) error {
	sd.dst = make([]proto.Hash, sd.n)
	s.cur.Store(sd)
	// The watch may have tripped between two disks, when there was no disk
	// for fail to end: this one is not begun. (Looked at after the store:
	// a later trip finds this disk.)
	if err := s.tripped.Load(); err != nil {
		return *err
	}
	// A compare-everything copy asks the receiver which pieces of the blocks
	// it repairs differed (Msg.Diffs; an older receiver ignores it).
	if err := s.c.WriteJSON(Msg{Op: "disk_begin", Disk: sd.idx, Size: sd.size, Rehash: s.o.Rehash, Diffs: sd.auditOn}); err != nil {
		return err
	}
	if _, err := s.wait("disk_ready"); err != nil {
		return err
	}

	var alloc []Extent
	haveAlloc := false
	if h, ok := sd.src.(AllocHinter); ok {
		alloc, haveAlloc = h.Allocated()
		sort.Slice(alloc, func(i, j int) bool { return alloc[i].Offset < alloc[j].Offset })
	}
	if h, ok := sd.src.(FreeSpaceHinter); ok {
		if f := h.FreeAreas(); len(f) > 0 {
			sd.free = normExtents(f, sd.size)
			if fh, ok := sd.src.(FreeFileHinter); ok {
				if ff := fh.FreeFileAreas(); len(ff) > 0 {
					sd.files = normExtents(ff, sd.size)
				}
			}
		}
	}
	if h, ok := sd.src.(LiveAreaHinter); ok {
		if l := h.LiveAreas(); len(l) > 0 {
			sd.liveAreas = normExtents(l, sd.size)
		}
	}

	jobs := make(chan checkJob, s.o.Workers*2)
	var wg sync.WaitGroup
	for w := 0; w < s.o.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := AlignedBuf(s.bs)
			var zbuf bytes.Buffer
			var zw *flate.Writer
			lvl := int(atomic.LoadInt32(&s.level))
			if s.o.Compress {
				zw, _ = flate.NewWriter(&zbuf, lvl)
			}
			for j := range jobs {
				if sd.failed() == nil {
					// The effort is tuned while the copy runs (tune).
					if l := int(atomic.LoadInt32(&s.level)); zw != nil && l != lvl {
						if nz, err := flate.NewWriter(&zbuf, l); err == nil {
							zw, lvl = nz, l
						}
					}
					differs, err := s.block(sd, j.b, buf, zw, &zbuf, alloc, haveAlloc)
					if differs && (sd.touchesFree(j.b, int64(s.bs)) || sd.touchesLive(j.b, int64(s.bs))) {
						// Sent, but no evidence against the record: space freed
						// since the last pass keeps the old data on the
						// destination without being written (FreeSpaceHinter);
						// a range read as it lies on a running machine holds
						// nothing still (LiveAreaHinter).
						differs = false
					}
					if err == nil && differs && !j.probe && sd.auditOn && !hasBlock(sd.auditBlocks, j.b) {
						if _, ok := sd.src.(DuringTracker); ok && sd.live {
							sd.mu.Lock()
							sd.missCand = append(sd.missCand, j.b)
							sd.mu.Unlock()
						} else {
							sd.missed(j.b, int64(s.bs))
						}
					}
					if err != nil {
						sd.setFail(err)
					} else if differs && j.probe {
						add(&sd.probeDiff, 1)
						sd.mu.Lock()
						if sd.probeSent == nil {
							sd.probeSent = map[int64]bool{}
						}
						sd.probeSent[j.b] = true
						sd.mu.Unlock()
					}
				}
				if j.done != nil {
					j.done.Done()
				}
			}
		}()
	}
	if s.unchanged && !sd.haveDelta {
		sd.delta, sd.haveDelta = nil, true // nothing can differ
	}
	full := !sd.haveDelta || s.distrust
	if full && !haveAlloc {
		// The source did not say which areas hold data because the pass
		// knew what changed; it reads the whole disk after all.
		if h, ok := sd.src.(FullAllocHinter); ok {
			alloc, haveAlloc = h.AllocatedForFull()
			sort.Slice(alloc, func(i, j int) bool { return alloc[i].Offset < alloc[j].Offset })
		}
	}
	if full && haveAlloc && !s.o.AuditAlloc {
		sd.mu.Lock()
		sd.skip, sd.haveSkip = alloc, true
		sd.mu.Unlock()
	}
	if !full {
		// Source and destination agree on what can differ: the areas the
		// source platform reports as written since the last pass (none at
		// all for a source that did not change). First the check blocks
		// outside those areas, spread over the whole disk: they test the
		// report. Then the written areas.
		written := blocksOf(sd.delta, int64(s.bs), sd.n)
		var batch sync.WaitGroup
		probes := int64(0)
		fixed := checkBlocks(sd.n)
		checks := append(append([]int64(nil), fixed...), sampleBlocks(sd.n, s.o.Sample, written, fixed, time.Now().UnixNano()+int64(sd.idx))...)
		// A check block in free space tests nothing: moved to used space.
		checks = checksOffFree(checks, sd.free, int64(s.bs), sd.n)
		// Nor does one in a range read as it lies on a running machine.
		checks = checksOffFree(checks, sd.liveAreas, int64(s.bs), sd.n)
		nprobe := int64(0)
		for _, b := range checks {
			if !hasBlock(written, b) {
				nprobe++
			}
		}
		s.setPlan(sd, s.blocksBytes(sd, nprobe+int64(len(written))))
		if pf, ok := sd.src.(Prefetcher); ok {
			// In the order they are read: the check blocks, then the
			// written areas.
			var offs []int64
			for _, b := range checks {
				if !hasBlock(written, b) {
					offs = append(offs, b*int64(s.bs))
				}
			}
			for _, b := range written {
				offs = append(offs, b*int64(s.bs))
			}
			pf.Prefetch(offs, int64(s.bs))
		}
		for _, b := range checks {
			if sd.failed() != nil {
				break
			}
			if hasBlock(written, b) {
				continue
			}
			probes++
			batch.Add(1)
			jobs <- checkJob{b, &batch, true}
		}
		batch.Wait()
		atomic.StoreInt64(&sd.stats.Sampled, probes)
		diff := get(&sd.probeDiff)
		if sd.failed() == nil && diff > 0 && sd.live && !s.o.Final {
			// A running source: the guest may have written these blocks
			// after the cut (the record names them next time). They were
			// sent; the next pass decides (PassMemo.Pending).
			sd.mu.Lock()
			for b := range sd.probeSent {
				sd.stats.CheckPending = append(sd.stats.CheckPending, b*int64(s.bs))
			}
			sd.mu.Unlock()
			sort.Slice(sd.stats.CheckPending, func(i, j int) bool { return sd.stats.CheckPending[i] < sd.stats.CheckPending[j] })
			ev := map[string]interface{}{"disk": sd.idx, "pending_check_blocks": diff}
			owners := ownersOf(sd.src, sd.stats.CheckPending, int64(s.bs))
			if len(owners) > 0 {
				ev["owners"] = owners
			}
			sd.span.Event(trace.Info, fmt.Sprintf("%d check block(s) outside the reported areas differ on the running source%s: sent; the next pass says whether they were written after this pass's cut", diff, ownersText(owners)), ev)
			diff = 0
		}
		if sd.failed() == nil && diff > 0 {
			// The report was wrong. Nothing is lost (the blocks that
			// differed were sent), but nothing is taken on trust any
			// more: this disk and all later ones are compared in full.
			s.unchanged, s.distrust, full = false, true, true
			what := "the source was reported unchanged since the last pass"
			if len(written) > 0 {
				what = "the source platform reported which areas were written since the last pass"
			}
			ev := map[string]interface{}{"disk": sd.idx, "differing_checked_blocks": diff}
			var at []int64
			sd.mu.Lock()
			for b := range sd.probeSent {
				at = append(at, b*int64(s.bs))
			}
			sd.mu.Unlock()
			owners := ownersOf(sd.src, at, int64(s.bs))
			if len(owners) > 0 {
				ev["owners"] = owners
			}
			sd.ownersSaid = true
			sd.span.Event(trace.Warn, fmt.Sprintf("%s, but %d of the checked blocks outside them differ%s: comparing everything", what, diff, ownersText(owners)), ev)
			s.o.Logf("disk %d: %s, but %d checked blocks differ; comparing the whole disk", sd.idx, what, diff)
			keep := sd.stats
			// What was sent while testing stays counted: it is not sent again.
			sd.stats = DiskStats{Disk: keep.Disk, Size: keep.Size, Blocks: keep.Blocks, ReadErrors: keep.ReadErrors,
				SentBlocks: keep.SentBlocks, SentBytes: keep.SentBytes, WireBytes: keep.WireBytes, ZeroBlocks: keep.ZeroBlocks,
				Sampled: keep.Sampled, Audited: true, RecordAreas: len(sd.delta), RecordMissed: diff}
			if len(sd.delta) == 0 {
				sd.stats.RecordAreas = -1
			}
			sd.mu.Lock()
			for b := range sd.probeSent {
				if len(sd.stats.MissedAt) < missedAtMost {
					sd.stats.MissedAt = append(sd.stats.MissedAt, b*int64(s.bs))
				}
			}
			sd.mu.Unlock()
			sort.Slice(sd.stats.MissedAt, func(i, j int) bool { return sd.stats.MissedAt[i] < sd.stats.MissedAt[j] })
			// The full comparison that follows counts every other block the
			// record missed (the checked ones are not sent again).
			sd.auditOn, sd.auditBlocks = true, written
			atomic.StoreInt64(&sd.scan, 0)
			atomic.StoreInt64(&sd.freeBytes, 0)
			atomic.StoreInt64(&sd.filesBytes, 0)
			s.setPlan(sd, sd.size) // compared again, all of it
			sd.haveDelta, sd.delta = false, nil
		} else if sd.failed() == nil {
			for _, b := range written {
				if sd.failed() != nil {
					break
				}
				batch.Add(1)
				jobs <- checkJob{b, &batch, false}
			}
			batch.Wait()
			if sd.failed() == nil {
				atomic.StoreInt64(&sd.stats.Written, int64(len(written)))
				atomic.StoreInt64(&sd.stats.NotRead, sd.n-probes-int64(len(written)))
			}
		}
	}
	if full {
		for b := int64(0); b < sd.n && sd.failed() == nil; b++ {
			jobs <- checkJob{b, nil, false}
		}
	}
	close(jobs)
	wg.Wait()
	if err := sd.failed(); err != nil {
		return err
	}
	s.judgeMisses(sd)
	st := sd.stats
	if err := s.c.WriteJSON(Msg{Op: "disk_end", Disk: sd.idx, Stats: &st}); err != nil {
		return err
	}
	ack, err := s.wait("disk_ack")
	if err != nil {
		return err
	}
	if ack.Stats != nil {
		sd.stats.WriteErrors = ack.Stats.WriteErrors
		sd.stats.WrittenBytes = ack.Stats.WrittenBytes
		sd.stats.RecvIdleMS, sd.stats.WriteQueueMS, sd.stats.WriteMS = ack.Stats.RecvIdleMS, ack.Stats.WriteQueueMS, ack.Stats.WriteMS
		sd.stats.MissedDiffs = ack.Stats.MissedDiffs
		if ack.Stats.WriteErrors > 0 {
			return fmt.Errorf("the receiver reported %d write errors: %s", ack.Stats.WriteErrors, ack.Error)
		}
	}
	if sd.stats.RecordMissed > 0 && !sd.ownersSaid {
		s.sayMissed(sd)
	}
	return nil
}

// sayMissed: where the blocks a compare-everything copy found missed by the
// record lie, for the diagnosis. With the receiver's word on which 4 KiB
// pieces of them differed (MissedDiffs, a receiver from release 143) and a
// source that names what holds a place (PlaceOwnerNamer), exactly those
// pieces and their owners; else the files of each block as before
// (ClusterOwnerNamer: some of the clusters of a block), or the offsets.
func (s *sender) sayMissed(sd *sendDisk) {
	if where := missedWhere(sd.src, sd.stats.MissedDiffs); len(where) > 0 {
		sd.stats.MissedWhere = where
		sd.span.Event(trace.Warn, fmt.Sprintf("disk %d: %d block(s) differed outside what the source's record reported; where exactly: %s", sd.idx, sd.stats.RecordMissed, strings.Join(where, "; ")),
			map[string]interface{}{"disk": sd.idx, "record_missed": sd.stats.RecordMissed, "where": where, "diffs": sd.stats.MissedDiffs, "at_bytes": sd.stats.MissedAt})
		return
	}
	if owners := ownersOf(sd.src, sd.stats.MissedAt, int64(s.bs)); len(owners) > 0 {
		sd.span.Event(trace.Warn, fmt.Sprintf("disk %d: %d block(s) differed outside what the source's record reported%s", sd.idx, sd.stats.RecordMissed, ownersText(owners)),
			map[string]interface{}{"disk": sd.idx, "record_missed": sd.stats.RecordMissed, "owners": owners, "at_bytes": sd.stats.MissedAt})
		return
	}
	// No names (a source that cannot say, or free space): where on the
	// disk the first of them lie, for whoever looks into it.
	sd.span.Event(trace.Debug, fmt.Sprintf("disk %d: %d block(s) differed outside what the source's record reported; the first lie at byte(s) %v of the disk", sd.idx, sd.stats.RecordMissed, sd.stats.MissedAt),
		map[string]interface{}{"disk": sd.idx, "record_missed": sd.stats.RecordMissed, "at_bytes": sd.stats.MissedAt})
}

// placesAsked bounds the pieces whose owners are asked for.
const placesAsked = 64

// missedWhere puts the receiver's differing pieces into words, one entry
// per block: "byte B: N of its 4 KiB pieces differed (the new VM held
// zeros there | held other data): at X (owner), ...". Owners come from
// PlaceOwnerNamer when the source has it, for at most placesAsked pieces.
func missedWhere(src SourceDisk, diffs []BlockDiff) []string {
	if len(diffs) == 0 {
		return nil
	}
	var at []int64
	for _, d := range diffs {
		at = append(at, d.At...)
	}
	if len(at) > placesAsked {
		at = at[:placesAsked]
	}
	owner := map[int64]string{}
	if n, ok := src.(PlaceOwnerNamer); ok && len(at) > 0 {
		names := n.PlaceOwners(at)
		for i, off := range at {
			if i < len(names) && names[i] != "" {
				owner[off] = clipName(names[i])
			}
		}
	}
	var out []string
	for _, d := range diffs {
		held := "the new VM held other data there"
		if d.WasZero {
			held = "the new VM held zeros there"
		}
		var each []string
		for _, off := range d.At {
			w := fmt.Sprintf("%d", off)
			if o := owner[off]; o != "" {
				w += " (" + o + ")"
			}
			each = append(each, w)
		}
		more := ""
		if d.Pieces > len(d.At) {
			more = fmt.Sprintf(" and %d more", d.Pieces-len(d.At))
		}
		out = append(out, fmt.Sprintf("byte %d: %d of its 4 KiB pieces differed (%s): at %s%s", d.Offset, d.Pieces, held, strings.Join(each, ", "), more))
	}
	return out
}

// clipName keeps a name for the record as ownerList does (its end, at most
// ownerNameLen bytes, no control characters).
func clipName(s string) string {
	if l := ownerList([]string{s}); len(l) == 1 {
		return l[0]
	}
	return ""
}

// checkJob is one block for a worker; done is set for blocks that are
// waited for as a group. probe: a check block that is expected to be equal
// on both sides (it lies outside the areas reported as written).
type checkJob struct {
	b     int64
	done  *sync.WaitGroup
	probe bool
}

// normExtents sorts extents, clips them to the disk and merges neighbours.
func normExtents(ext []Extent, size int64) []Extent {
	out := make([]Extent, 0, len(ext))
	for _, e := range ext {
		if e.Offset < 0 {
			e.Length += e.Offset
			e.Offset = 0
		}
		if e.Offset+e.Length > size {
			e.Length = size - e.Offset
		}
		if e.Length > 0 {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Offset < out[j].Offset })
	n := 0
	for _, e := range out {
		if n > 0 && out[n-1].Offset+out[n-1].Length >= e.Offset {
			if end := e.Offset + e.Length; end > out[n-1].Offset+out[n-1].Length {
				out[n-1].Length = end - out[n-1].Offset
			}
			continue
		}
		out[n] = e
		n++
	}
	return out[:n]
}

// blocksOf lists, in order, the blocks that sorted, merged extents touch.
func blocksOf(ext []Extent, bs, n int64) []int64 {
	var out []int64
	next := int64(0)
	for _, e := range ext {
		first, last := e.Offset/bs, (e.Offset+e.Length-1)/bs
		if first < next {
			first = next
		}
		for b := first; b <= last && b < n; b++ {
			out = append(out, b)
		}
		if last+1 > next {
			next = last + 1
		}
	}
	return out
}

// checkBlocks picks the blocks of a disk of n blocks that are compared
// although nothing is said to have changed: the first and the last (boot
// sector, partition tables and their backups) and the rest spread evenly.
func checkBlocks(n int64) []int64 {
	if n <= unchangedCheck {
		out := make([]int64, n)
		for i := range out {
			out[i] = int64(i)
		}
		return out
	}
	out := make([]int64, 0, unchangedCheck)
	for i := int64(0); i < unchangedCheck; i++ {
		out = append(out, i*(n-1)/(unchangedCheck-1))
	}
	return out
}

// hasBlock: b is in the sorted list.
func hasBlock(sorted []int64, b int64) bool {
	i := sort.Search(len(sorted), func(i int) bool { return sorted[i] >= b })
	return i < len(sorted) && sorted[i] == b
}

// judgeMisses decides the differing blocks of a live disk that the old
// record did not name (missCand): the record is asked again, now that every
// block was read, what the guest wrote since this pass's cut. A block it
// names was written while the copy ran: it differs for that reason, and
// the record cannot be blamed. Only a block in neither answer is a miss.
// When the second answer cannot be had, every candidate is a miss (as
// before): a real miss is never called a late write for want of an answer.
func (s *sender) judgeMisses(sd *sendDisk) {
	sd.mu.Lock()
	cand := sd.missCand
	sd.missCand = nil
	sd.mu.Unlock()
	if len(cand) == 0 {
		return
	}
	bs := int64(s.bs)
	ext, err := sd.src.(DuringTracker).WrittenSinceCut()
	if err != nil {
		sd.span.Event(trace.Warn, fmt.Sprintf("%d block(s) differ outside what the source's record reported, and the record could not say what was written while this copy ran (%v): all counted as missed by the record", len(cand), err),
			map[string]interface{}{"disk": sd.idx, "candidates": len(cand), "error": err.Error()})
		for _, b := range cand {
			sd.missed(b, bs)
		}
		return
	}
	during := blocksOf(normExtents(ext, sd.size), bs, sd.n)
	var late int64
	for _, b := range cand {
		if hasBlock(during, b) {
			late++
		} else {
			sd.missed(b, bs)
		}
	}
	sd.stats.WrittenDuring = late
	if late > 0 {
		sd.span.Event(trace.Info, fmt.Sprintf("%d block(s) differed outside what the source's record reported for the time before this copy, and the record names them as written while this copy ran: sent; not missed by the record", late),
			map[string]interface{}{"disk": sd.idx, "written_during": late, "missed": int64(len(cand)) - late})
	}
}

// missedAtMost: how many offsets of blocks the record missed are kept.
const missedAtMost = 16

// missed counts a block that differed although the record did not report
// it.
func (sd *sendDisk) missed(b, bs int64) {
	add(&sd.stats.RecordMissed, 1)
	sd.mu.Lock()
	if len(sd.stats.MissedAt) < missedAtMost {
		sd.stats.MissedAt = append(sd.stats.MissedAt, b*bs)
	}
	sd.mu.Unlock()
}

// sampleBlocks picks k blocks of n at random (fresh for every call),
// leaving out skip (sorted) and the fixed check blocks.
func sampleBlocks(n int64, k int, skip []int64, fixed []int64, seed int64) []int64 {
	if k <= 0 || n <= 0 {
		return nil
	}
	r := rand.New(rand.NewSource(seed))
	fx := map[int64]bool{}
	for _, b := range fixed {
		fx[b] = true
	}
	free := n - int64(len(skip)) - int64(len(fx))
	if free <= 0 {
		return nil
	}
	if int64(k) > free {
		k = int(free)
	}
	seen := map[int64]bool{}
	out := make([]int64, 0, k)
	for tries := 0; len(out) < k && tries < k*20; tries++ {
		b := r.Int63n(n)
		if seen[b] || fx[b] || hasBlock(skip, b) {
			continue
		}
		seen[b] = true
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (sd *sendDisk) failed() error {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	return sd.fail
}

func (sd *sendDisk) setFail(err error) {
	sd.mu.Lock()
	if sd.fail == nil {
		sd.fail = err
	}
	sd.cond.Broadcast()
	sd.mu.Unlock()
}

// dstHash blocks until the receiver has reported the hash of block b.
func (sd *sendDisk) dstHash(b int64) (proto.Hash, error) {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	for sd.avail <= b && sd.fail == nil {
		sd.cond.Wait()
	}
	if sd.fail != nil {
		return proto.Hash{}, sd.fail
	}
	return sd.dst[b], nil
}

// sentHash records that block b was sent with hash h: the destination
// holds that once the frame is written (the receiver applies frames of one
// block in arrival order).
func (sd *sendDisk) sentHash(b int64, h proto.Hash) {
	sd.mu.Lock()
	sd.dst[b] = h
	sd.mu.Unlock()
}

func (sd *sendDisk) wasProbeSent(b int64) bool {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	return sd.probeSent[b]
}

// block reads, compares and, when it differs from the destination's, sends
// block b. differs reports whether it was sent.
func (s *sender) block(sd *sendDisk, b int64, buf []byte, zw *flate.Writer, zbuf *bytes.Buffer, alloc []Extent, haveAlloc bool) (differs bool, err error) {
	off := b * int64(s.bs)
	ln := int64(s.bs)
	if off+ln > sd.size {
		ln = sd.size - off
	}
	p := buf[:ln]
	if seen := s.o.Seen; seen != nil {
		if was, ok := seen.get(sd.idx, sd.size, b); ok {
			// An earlier attempt of this pass read this block. If the
			// destination holds exactly that, it was delivered: not read again.
			t0 := time.Now()
			dh, err := sd.dstHash(b)
			add(&sd.tWait, int64(time.Since(t0)))
			if err != nil {
				return false, err
			}
			if sameSeen(was, dh) {
				add(&sd.scan, ln)
				add(&sd.stats.Unchanged, 1)
				add(&sd.stats.Resumed, 1)
				return false, nil
			}
		}
	}
	clean := true   // read without an unreadable range
	wasRead := true // false: taken as zeros on the platform's word alone
	zero := false
	unused := haveAlloc && !overlaps(alloc, off, ln)
	if len(sd.free) > 0 && coveredBy(sd.free, off, ln) {
		// Free in the file system, at the same point in time as the data:
		// what it holds does not matter. Not read; compared as zeros, so the
		// destination gets zeros where it holds anything else. Not a
		// platform's word to sample (FreeSpaceHinter).
		zero, wasRead = true, false
		sd.notReadFS(off, ln)
	} else if unused && !s.o.AuditAlloc {
		zero = true
		wasRead = false
		// The source platform says nothing was ever written here, so the
		// block is not read. That list is trusted only as far as it is
		// checked: the first few such blocks of each disk and then every
		// 64th are read anyway. One of them holding data means the list is
		// wrong, and a wrong list would silently lose data: the pass stops.
		every := int64(allocCheckEvery)
		if s.o.Rehash || s.o.Audit {
			every = allocCheckVerify
		}
		if n := atomic.AddInt64(&sd.stats.Unallocated, 1); n <= allocCheckFirst || n%every == 0 {
			t0 := time.Now()
			bad, _, rerr := readFull(sd.src, p, off, sd.strict)
			add(&sd.tRead, int64(time.Since(t0)))
			add(&sd.readBytes, int64(len(p)))
			if rerr != nil {
				return false, rerr
			}
			add(&sd.allocChecked, 1)
			if bad == 0 && !IsZero(p) {
				return false, &AllocWrongError{Disk: sd.idx, Offset: off}
			}
			wasRead = bad == 0
		}
	} else {
		t0 := time.Now()
		bad, first, rerr := readFull(sd.src, p, off, sd.strict)
		add(&sd.tRead, int64(time.Since(t0)))
		add(&sd.readBytes, int64(len(p)))
		if rerr != nil {
			return false, rerr
		}
		if bad == 0 {
			atomic.StoreInt64(&sd.lastGood, off+1)
		}
		if bad > 0 {
			// Zeros stand in for a place the disk cannot give back, never
			// for a disk that is gone: a snapshot, shadow copy or
			// checkpoint removed under the pass (the process was told to
			// stop), a device pulled. Then every read fails, and a pass
			// that went on would overwrite the new VM's disk with zeros
			// (seen on the lab, 2026-12-07: 2.2 GiB in 15 seconds).
			if sd.sourceGone(off) {
				return false, &SourceGoneError{Disk: sd.idx, Offset: off}
			}
			clean = false
			add(&sd.stats.ReadErrors, bad)
			sd.badMu.Lock()
			note := len(sd.bad) < 5
			if note {
				sd.bad = append(sd.bad, first)
			}
			sd.badMu.Unlock()
			if note {
				sd.span.Event(trace.Warn, fmt.Sprintf("unreadable source range in block at offset %d (first bad 4 KiB at %d); it is sent as zeros", off, first),
					map[string]interface{}{"disk": sd.idx, "block_offset": off, "bad_offset": first, "bad_pieces": bad})
			}
		}
		if len(sd.free) > 0 {
			// A block partly in free space: the free bytes count as zeros
			// (FreeSpaceHinter), on this side and, once sent, on the other.
			zeroFree(p, sd.free, off)
		}
		zero = IsZero(p)
		if unused && bad == 0 && !zero {
			// AuditAlloc: read and copied like any block, and counted.
			if n := atomic.AddInt64(&sd.stats.AllocWrong, 1); n <= 5 {
				sd.span.Event(trace.Warn, fmt.Sprintf("the source platform's list calls the area at offset %d unused, and it holds data (it is copied)", off),
					map[string]interface{}{"disk": sd.idx, "block_offset": off})
			}
		}
	}
	var h proto.Hash
	t1 := time.Now()
	if zero {
		h = s.zh.of(int(ln))
	} else {
		h = proto.HashBlock(p)
	}
	t2 := time.Now()
	add(&sd.tPack, int64(t2.Sub(t1)))
	// Only what was really read is remembered: a block taken as zeros on the
	// platform's word must be read by a later attempt that no longer takes
	// that word (AuditAlloc), or a wrong word would stay on the destination.
	if seen := s.o.Seen; seen != nil && clean && wasRead {
		seen.put(sd.idx, sd.size, sd.n, b, h)
	}
	dh, err := sd.dstHash(b)
	add(&sd.tWait, int64(time.Since(t2)))
	if err != nil {
		return false, err
	}
	add(&sd.scan, ln)
	if dh == h {
		if !sd.wasProbeSent(b) {
			add(&sd.stats.Unchanged, 1)
		}
		return false, nil
	}
	// One frame per block and pass: what the destination will hold is now
	// this block (a later look at the same block in this pass compares
	// with it, and sends again only when the source changed meanwhile).
	sd.sentHash(b, h)
	hdr := proto.DataHeader{Disk: uint16(sd.idx), Offset: uint64(off), RawLen: uint32(ln), Hash: h}
	if zero {
		hdr.Flags = proto.FlagZero
		add(&sd.stats.ZeroBlocks, 1)
		return true, s.c.WriteData(&hdr, nil)
	}
	payload := p
	t3 := time.Now()
	if zw != nil {
		zbuf.Reset()
		zw.Reset(zbuf)
		if _, err := zw.Write(p); err == nil && zw.Close() == nil && zbuf.Len() < len(p)-len(p)/16 {
			payload = zbuf.Bytes()
			hdr.Flags = proto.FlagDeflate
		}
	}
	t4 := time.Now()
	add(&sd.tPack, int64(t4.Sub(t3)))
	if s.limit != nil {
		s.limit.wait(int64(len(payload)))
	}
	add(&sd.stats.SentBlocks, 1)
	add(&sd.stats.SentBytes, ln)
	add(&sd.stats.WireBytes, int64(len(payload)))
	err = s.c.WriteData(&hdr, payload)
	add(&sd.tSend, int64(time.Since(t4)))
	return true, err
}

// SourceReadError: a source that is read over a network (StrictReader)
// could not deliver a block. Nothing is replaced by zeros; the pass stops.
// The caller tells a place that fails again and again (the source's side)
// from a link that came back.
type SourceReadError struct {
	Offset int64
	Err    error
}

func (e *SourceReadError) Error() string {
	return fmt.Sprintf("reading the source at offset %d failed: %v (nothing was replaced by zeros; run the pass again, what was delivered is kept)", e.Offset, e.Err)
}
func (e *SourceReadError) Unwrap() error { return e.Err }

// SourceGoneError: the source disk stopped answering in the middle of a
// pass: not one bad place, the disk itself (a place read moments ago can no
// longer be read either). Nothing of it is sent as zeros.
type SourceGoneError struct {
	Disk   int
	Offset int64
}

const sourceGoneText = "the source disk stopped answering during the copy"

func (e *SourceGoneError) Error() string {
	return fmt.Sprintf("%s (disk %d, at offset %d: places that were read moments before can no longer be read). A snapshot, shadow copy or checkpoint that was removed while the copy ran, or a device that is gone. Nothing was replaced by zeros; run the copy again, what was delivered is kept", sourceGoneText, e.Disk, e.Offset)
}

// IsSourceGone reports whether err is (or carries the text of) a
// SourceGoneError.
func IsSourceGone(err error) bool {
	return err != nil && strings.Contains(err.Error(), sourceGoneText)
}

// sourceGone: after a read at off failed, does the disk still answer? It
// asks for 4 KiB at the block last read in full, and at the start, the
// middle and the last block of the disk: one answer and the disk is there
// (off is a bad place, zeros stand in for it). None: the disk is gone.
func (sd *sendDisk) sourceGone(off int64) bool {
	const piece = 4096
	spots := make([]int64, 0, 4)
	if g := atomic.LoadInt64(&sd.lastGood); g > 0 {
		spots = append(spots, g-1)
	}
	for _, o := range []int64{0, sd.size / 2 / piece * piece, (sd.size - 1) / piece * piece} {
		if o >= 0 && o < sd.size {
			spots = append(spots, o)
		}
	}
	buf := make([]byte, piece)
	for _, o := range spots {
		want := int64(piece)
		if sd.size-o < want {
			want = sd.size - o
		}
		if n, _ := sd.src.ReadAt(buf[:want], o); int64(n) == want {
			return false
		}
	}
	return len(spots) > 0
}

// readFull fills p from the disk. A failing range is retried in small pieces
// so that one bad sector costs 4 KiB of zeros, not the whole block. It
// returns the number of unreadable pieces. With strict (a source read over
// a network, StrictReader) nothing is replaced by zeros: the error comes
// back and the pass stops.
func readFull(d SourceDisk, p []byte, off int64, strict bool) (bad, first int64, err error) {
	n, err := d.ReadAt(p, off)
	if n == len(p) {
		return 0, 0, nil
	}
	if err == nil || err == io.EOF {
		// Short read without an error: the rest is past the end.
		for i := n; i < len(p); i++ {
			p[i] = 0
		}
		return 0, 0, nil
	}
	if strict {
		return 0, 0, &SourceReadError{Offset: off, Err: err}
	}
	const piece = 4096
	for o := 0; o < len(p); o += piece {
		e := o + piece
		if e > len(p) {
			e = len(p)
		}
		if m, err := d.ReadAt(p[o:e], off+int64(o)); m != e-o {
			for i := o + m; i < e; i++ {
				p[i] = 0
			}
			if err != nil && err != io.EOF {
				if bad == 0 {
					first = off + int64(o)
				}
				bad++
			}
		}
	}
	return bad, first, nil
}

// readLeft: the bytes of disk sd a whole-disk pass still reads from offset
// from on: what holds data, and the share of the rest that is read to check
// the source's word. ok is false when the pass skips nothing.
func (s *sender) readLeft(sd *sendDisk, from int64) (int64, bool) {
	sd.mu.Lock()
	ext, have := sd.skip, sd.haveSkip
	sd.mu.Unlock()
	if !have || from >= sd.size {
		return 0, false
	}
	var data int64
	for i := sort.Search(len(ext), func(i int) bool { return ext[i].Offset+ext[i].Length > from }); i < len(ext); i++ {
		a, b := ext[i].Offset, ext[i].Offset+ext[i].Length
		if a < from {
			a = from
		}
		if b > sd.size {
			b = sd.size
		}
		if b > a {
			data += b - a
		}
	}
	every := int64(allocCheckEvery)
	if s.o.Rehash || s.o.Audit {
		every = allocCheckVerify
	}
	rest := sd.size - from - data
	if rest < 0 {
		rest = 0
	}
	return data + rest/every, true
}

func overlaps(ext []Extent, off, ln int64) bool {
	i := sort.Search(len(ext), func(i int) bool { return ext[i].Offset+ext[i].Length > off })
	return i < len(ext) && ext[i].Offset < off+ln
}

// estimatePlan: the bytes a disk of size will be compared over in this
// pass, before it starts (delta: what may have changed, nil: everything).
func (s *sender) estimatePlan(size int64, delta *[]Extent) int64 {
	if delta == nil && s.unchanged {
		delta = &[]Extent{} // nothing can differ: only the check blocks
	}
	if delta == nil || s.distrust || s.o.Audit {
		return size
	}
	bs := int64(s.bs)
	n := (size + bs - 1) / bs
	b := int64(len(blocksOf(*delta, bs, n))+len(checkBlocks(n))) + int64(s.o.Sample)
	if b*bs > size {
		return size
	}
	return b * bs
}

// blocksBytes: the bytes of k blocks of sd, at most its size.
func (s *sender) blocksBytes(sd *sendDisk, k int64) int64 {
	if b := k * int64(s.bs); b < sd.size {
		return b
	}
	return sd.size
}

// setPlan changes the bytes disk sd is compared over, and the pass total.
func (s *sender) setPlan(sd *sendDisk, plan int64) {
	old := atomic.SwapInt64(&sd.plan, plan)
	atomic.AddInt64(&s.planTotal, plan-old)
}

func (s *sender) progress(sd *sendDisk, disks int, done int64) (stop func()) {
	if s.o.Progress == nil && s.o.Trace == nil {
		return func() {}
	}
	quit := make(chan struct{})
	finished := make(chan struct{})
	report := func() {
		effort := s.tune(sd)
		if !s.o.Compress {
			effort = 0
		}
		sc := get(&sd.scan)
		sd.span.Progress(fmt.Sprintf("disk %d: %s of %s compared, %s sent", sd.idx, human(sc), human(get(&sd.plan)), human(get(&sd.stats.SentBytes))),
			map[string]interface{}{"disk": sd.idx, "done": sc, "total": get(&sd.plan), "disk_size": sd.size, "sent_bytes": get(&sd.stats.SentBytes),
				"wire_bytes": get(&sd.stats.WireBytes), "read_errors": get(&sd.stats.ReadErrors),
				// Where the workers' time went (ms, added up over the workers).
				"read_ms": get(&sd.tRead) / 1e6, "wait_dest_ms": get(&sd.tWait) / 1e6, "pack_ms": get(&sd.tPack) / 1e6, "send_ms": get(&sd.tSend) / 1e6}, false)
		if s.o.Progress == nil {
			return
		}
		var left int64
		if rl, ok := s.readLeft(sd, sc); ok {
			// The disks after this one: all of them, as far as is known.
			if later := get(&s.planTotal) - done - get(&sd.plan); later > 0 {
				rl += later
			}
			left = rl
		}
		s.o.Progress(Progress{Disk: sd.idx, Disks: disks, DiskSize: sd.size, Scanned: sc, ReadLeft: left,
			SentBytes: s.sentDone + get(&sd.stats.SentBytes), WireBytes: s.wireDone + get(&sd.stats.WireBytes),
			TotalSize: get(&s.planTotal), TotalDone: done + sc, Phase: "syncing", ReadErrors: get(&sd.stats.ReadErrors),
			ReadMS: get(&sd.tRead) / 1e6, WaitMS: get(&sd.tWait) / 1e6, PackMS: get(&sd.tPack) / 1e6, SendMS: get(&sd.tSend) / 1e6,
			ReadBytes: get(&sd.readBytes),
			Mode:      s.o.Mode, Secure: s.c.Security(), Effort: effort})
	}
	go func() {
		defer close(finished)
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				report()
			case <-quit:
				report()
				return
			}
		}
	}()
	return func() { close(quit); <-finished }
}

// limiter is a simple byte-rate limiter shared by the workers.
type limiter struct {
	mu   sync.Mutex
	rate int64
	next time.Time
}

func (l *limiter) wait(n int64) {
	l.mu.Lock()
	now := time.Now()
	if l.next.Before(now) {
		l.next = now
	}
	l.next = l.next.Add(time.Duration(float64(n) / float64(l.rate) * float64(time.Second)))
	d := l.next.Sub(now)
	l.mu.Unlock()
	if d > 5*time.Millisecond {
		time.Sleep(d)
	}
}

func human(n int64) string {
	const u = "KMGTP"
	f := float64(n)
	if f < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	i := -1
	for f >= 1024 && i < len(u)-1 {
		f /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %ciB", f, u[i])
}

// Human formats a byte count.
func Human(n int64) string { return human(n) }

// compareAllWhy says why no earlier copy can narrow this one, for every
// disk at once; "" when one can (or when another line says why: an audit,
// disks of other sizes).
func compareAllWhy(o SendOptions, seal string, bs, disks int) string {
	l := o.Last
	switch {
	case o.Audit:
		return "" // said as a compare-everything copy
	case l == nil:
		return "no earlier good copy onto this new VM is on record (the first copy, or the record of the last good one was not given to this one)"
	case o.Rehash:
		return "the new VM's disks are read again instead of trusting what the last copy left (a verify was asked for, or something else may have touched them)"
	case l.Seal == "" || seal != l.Seal:
		return "the new VM's disks are not sealed as the last good copy left them (a copy since then wrote to them, or they were changed): what the source recorded as written since then would not be enough"
	case l.BlockSize != bs:
		return fmt.Sprintf("the last copy used blocks of %s, this one %s", human(int64(l.BlockSize)), human(int64(bs)))
	case len(l.Tokens) != disks || len(l.Sizes) != disks:
		return fmt.Sprintf("the last copy read %d disk(s), this one reads %d", len(l.Sizes), disks)
	}
	return ""
}
