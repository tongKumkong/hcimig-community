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
	return fmt.Sprintf("%s %s (%s): the cutover is refused, the new VM would get zeros there. Nothing was switched. "+
		"Repair or replace the source's disk and cut over again, or choose to go on with zeros there",
		mibText(e.Bytes), unreadableText, strings.Join(e.Where, ", "))
}

func mibText(b int64) string {
	if b < 1<<20 {
		return fmt.Sprintf("%d KiB", b>>10)
	}
	return fmt.Sprintf("%.1f MiB", float64(b)/(1<<20))
}

// DiskAdvice: what a person can do when the new VM refused a copy because the
// source's disks do not fit its own. Trying again changes nothing: the disks
// have to be put right first (seen on the lab, 2026-12-05: a virtual disk file
// mounted in a running Windows added a disk to the source, and the agent tried
// twenty times over fifteen minutes). "" for another error, and for a refusal
// that says it itself (OtherSectors, NotOnUSB).
func DiskAdvice(err error) string {
	switch t := err.Error(); {
	case IsUSBAside(err):
	case strings.Contains(t, "disks but the destination only has"):
		return "The source's disks no longer fit its new VM: a disk was added (also a mounted virtual disk file) or grew. Take that disk away again, or remove this machine in the console and add it again, so that its new VM gets the same disks"
	case strings.Contains(t, "no destination disk is large enough"):
		return "A disk of the source is larger than what its new VM has for it: as a rule it was made larger since. Shut the new VM down, make its disk for it at least as large and start it again: it starts from the hcimig image, and the next copy compares everything"
	}
	return ""
}

// IsUSBAside: the refusal names the new machine's disks on USB (NotOnUSB). It lacks a
// disk because of those, not because the source's have changed.
func IsUSBAside(err error) bool { return err != nil && strings.Contains(err.Error(), notOnUSB) }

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

// GoesOn is an error of SendOptions.Watch that ends a try for a good reason: the copy goes on at
// once in another, and the step's record says GoesOn, not that it failed.
type GoesOn interface {
	error
	GoesOn() string
}

// stopWord: how a step that err ended is recorded when a stop or the
// manager's pause ended it, or a GoesOn; "" when none did (a failure).
func stopWord(o SendOptions, err error) string {
	var on GoesOn
	switch {
	case errors.As(err, &on):
		return on.GoesOn()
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

// ReceiverError is why the new VM ended a session, in its own words.
type ReceiverError struct{ Why string }

func (e *ReceiverError) Error() string { return "receiver: " + e.Why }

// IsAllocWrong reports whether err is (or carries the text of) an
// AllocWrongError: the error crosses a few layers that keep only its text.
func IsAllocWrong(err error) bool {
	return err != nil && strings.Contains(err.Error(), "list of unused disk areas is wrong")
}

type SendOptions struct {
	// Answered is called when the new VM itself has answered. The manager's relay takes the
	// connection, and its token, also while that is away.
	Answered func()
	// HelloWithin: how long the new VM may take to answer at all (0:
	// helloTimeout). Shorter while the source's writes wait for it.
	HelloWithin time.Duration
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
	BlockSize        int // 0 = DefaultBlockSize
	// Workers read, hash, compress and send; 0: by the number of CPUs, 4 to
	// 8, and more where the source's disk takes more reads at once
	// (ReadPace).
	Workers int
	// Yield: the machine whose disks are read is at work, and its own
	// programs come first (ReadPace; only for a SharedDisk).
	Yield bool
	// DisksAtOnce, when set, is asked all the time how many disks may be read at once
	// (the manager's word: other copies use the same storage and lines); nil: as many
	// as pay (side.go).
	DisksAtOnce func() int
	Compress    bool // deflate blocks that shrink
	// Line: how the copy shares the line to the new VM with what else goes over
	// it (proto.ShareLine).
	Line proto.Manner
	// LimitBytesPerSec caps the network rate (0 = unlimited) so a production
	// source is not starved while it is being copied.
	LimitBytesPerSec int64
	// Speed, when set, says what Yield, Line and LimitBytesPerSec say, and may say
	// something else while the pass runs: it is asked all the time (speed.go).
	Speed func() Speed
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
	// Settle, when set, is the source of a final pass that is read while it
	// runs: when every disk is sent, what was written meanwhile is read again
	// until the copy shows one moment (settle.go). RefuseMixed: a copy that
	// does not come to one ends in a MixedError; off, a person chose to go
	// on with it as it is, or whoever asked for the copy knows no such answer.
	Settle      Settler
	RefuseMixed bool
	// SettleOf: Moment.Of.
	SettleOf string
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
	// Free: how to find what is free on each disk, for a source whose disks do
	// not say it themselves; nil: it cannot be known.
	Free *FreeLook
	// Last is the memo of the last pass that ended well for this source
	// and this destination (SendResult.Memo), or nil. See PassMemo.
	Last *PassMemo
	// Records: SendResult.Records of the last pass that ended well for this
	// source, whatever became of its memo or of the new VM since.
	Records map[string]string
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
	// Off: the machine is off, and was before its disks were opened. Its users
	// wait for a final copy then (testsPerDisk).
	Off bool
	// AskTogether: several disks may be asked at the same time what was written to them
	// (ChangeTracker.ChangedSince).
	AskTogether bool
	// Audit: compare every block, but still ask the source what changed
	// since Last and count the differing blocks it did not report
	// (DiskStats.RecordMissed). The manager's compare before a cutover of a
	// source whose record is not proven.
	Audit bool
	// NoRecord: use no record of what changed at all, not even one this
	// process remembers (manager: mode "off", or the record was caught
	// wrong).
	NoRecord bool
	older    bool // for tests: a source from before Msg.Outside, Msg.Again, Msg.Asked, Msg.Parts and Msg.Open
}

// SendResult is the outcome of one pass.
type SendResult struct {
	// Sent: the source disks of this pass, by name and size, in the order
	// they went to the new VM's disks.
	Sent []DiskRef `json:"sent,omitempty"`
	// Left: disks of the source this pass did not read because the job
	// chose others (inventory.Machine.NotCopied).
	Left []DiskRef `json:"left,omitempty"`
	// Empty: the disks that this pass did not read because the new VM gets them new and
	// empty, as they were described to it (inventory.Machine.EmptyDisks).
	Empty       []inventory.Disk `json:"empty,omitempty"`
	Disks       []DiskStats      `json:"disks"`
	Targets     []TargetInfo     `json:"targets"`
	Duration    float64          `json:"duration_sec"`
	FinalizeOK  bool             `json:"finalize_ok"`
	FinalizeLog string           `json:"finalize_log,omitempty"`
	// AlreadyFinal: the new VM had finished this final pass for an earlier
	// order: nothing was copied or adapted now, and what it holds is of the
	// moment of that one. Not set when this pass made the copy itself and only
	// its answer was lost: its moment, and a pause that it keeps, still hold.
	AlreadyFinal bool `json:"already_final,omitempty"`
	// SourceUnchanged: the source was not read again, it had not changed
	// since the last pass (PassMemo); only the check blocks were read.
	SourceUnchanged bool `json:"source_unchanged,omitempty"`
	// Memo is to be handed to the next pass as SendOptions.Last. Nil when
	// this pass gives no basis for skipping the next one.
	Memo *PassMemo `json:"memo,omitempty"`
	// Records: what the source's disks keep of their platform's records of
	// writes (RecordJudge), by the record's name: for SendOptions.Records.
	Records map[string]string `json:"records,omitempty"`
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
	// Moment: which moment of a source that was read while it ran a final
	// pass shows (SendOptions.Settle).
	Moment *Moment `json:"moment,omitempty"`
	// Partial: with an error, what the disk the attempt ended in had done
	// by then (Disks holds only the disks it finished). The caller that
	// runs the attempts adds it to the pass's figures (WithEarlier).
	Partial []DiskStats `json:"-"`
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
	for _, d := range res.Partial {
		n += d.Resumed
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
	for _, d := range res.Partial {
		one(d)
	}
}

type sender struct {
	c       *proto.Conn
	o       SendOptions
	bs      int
	zh      *zeroHashes
	msgs    chan Msg              // what the receiver says, but for what is about one disk
	gone    chan struct{}         // closed when it says nothing any more
	rerr    atomic.Value          // errBox: the first error of the connection or a watch (fail, over)
	tripped atomic.Pointer[error] // what Watch said when it ended the pass
	disks   sideDisks             // the disks the receiver may speak of (side.go)
	hands   chan *hand            // for the blocks in work
	workers bool                  // their number was chosen: it stays
	tests   int                   // so many blocks of each disk test the source's record (testsPerDisk)
	tuning  int32                 // 1: tune or tuneLink tries something; atomic
	// unchanged: nothing changed since the last pass (PassMemo); the disks
	// are only checked in a few places.
	unchanged atomic.Bool
	// sentDone, wireDone: what the disks have sent, once all are through (settle.go).
	sentDone, wireDone int64
	// distrust: a report of what changed was caught being wrong in this
	// pass; every disk that has not ended yet is compared in full.
	distrust atomic.Bool
	// level is the compression effort in use (a flate level), set by tune.
	level int32
	// What tune saw at its last judgement (nanoseconds per stage, bytes sent).
	tuneRead, tuneWait, tunePack, tuneSend, tuneSent int64
	tuneTrial                                        bool    // the level in use is on trial
	tuneFrom                                         int     // the level (index) to go back to
	tuneBase                                         float64 // what tuneFrom achieved
	tuneHold                                         int     // judgements to sit out before the next trial
	tuneFails                                        int     // trials in a row that were taken back
	tuneNext                                         int     // from the light effort: 1 harder is next, -1 none is, 0 not known
	marks                                            bool    // the receiver takes proto.FlagOutside
	asks                                             bool    // ... and gives the hashes it is asked for (Msg.Asked)
	ahead                                            bool    // ... of a disk that is compared whole a piece at a time (Msg.Ahead)
	parts                                            bool    // ... and parts of blocks (Msg.Parts)
	again                                            bool    // ... and a disk again without saying what it holds (Msg.Again)
	began                                            time.Time
	link                                             *proto.LinkTuner
	linkTold                                         linkTold
	now                                              speedNow // how fast the copy goes (speed.go)
	// planTotal: the bytes this pass compares on all disks (Progress
	// TotalSize): whole disks, or only the written areas and the check
	// blocks when the source platform says what changed.
	_         [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	planTotal int64
	// reads: per disk, the bytes this pass will read of it, as far as that is
	// known before the first disk is begun (Progress.ReadLeft).
	reads []int64
}

// Compression effort: light at the start; harder (in two steps) while
// sending is the slow part. The harder levels make 10-20% fewer bytes at
// several times the processor time, which is a good trade only on a slow
// link. None at all where compressing is the brake itself: a processor here
// packs, and one in the new VM unpacks, a few hundred MB/s, and a network of
// 10 Gbit/s carries more than that.
var compressLevels = []int{flate.NoCompression, flate.BestSpeed, 6, flate.BestCompression}

// A judgement needs this much worker time spent on packing and sending and
// this much data sent; a trial is kept when it moves at least tuneGain times
// the data per second of that work; a trial that is taken back is followed
// by tuneHoldMin judgements at rest, twice as many after each further
// failure in a row, at most tuneHoldMax. No compression costs about twice
// the network, so it has to bring tuneRawGain; the light effort comes back
// in its place as soon as it is not worse.
//
// When sending is slow at the light effort, the brake is the link (compress
// harder) or a new VM that cannot unpack faster (do not compress), and the
// times look the same. Which is tried first is a guess: none from
// tuneRawFrom bytes a second on, which one slow processor still unpacks.
// What stays is measured, and after a trial that was taken back the other
// way is next.
const (
	tuneMinWork = int64(20 * time.Second)
	tuneMinSent = 32 << 20
	tuneGain    = 1.05
	tuneRawGain = 1.25
	tuneRawFrom = 64e6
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
	r, w, p, n, b := get(&sd.tRead)+get(&sd.tTurn), get(&sd.tWait), get(&sd.tPack), get(&sd.tSend), get(&sd.stats.SentBytes)
	dr, dw, dp, dn, db := r-s.tuneRead, w-s.tuneWait, p-s.tunePack, n-s.tuneSend, b-s.tuneSent
	aside := atomic.LoadInt32(&s.disks.trial) != 0
	if aside && s.tuneTrial { // it could not judge its own yet: another time
		s.tuneTrial, cur = false, compressLevels[s.tuneFrom]
		atomic.StoreInt32(&s.level, int32(cur))
	}
	if aside || dr < 0 || dw < 0 || dp < 0 || dn < 0 || db < 0 { // another disk is on trial, or a new one starts at zero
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
			sd.span.Event(trace.Debug, fmt.Sprintf("compression effort %d -> %d: %s (sending took %d%% of the time, hashing and compressing %d%%; %s MB per worker-second)",
				cur, to, msg, dn*100/total, dp*100/total, trace.Num(rate/1e6, 1)),
				map[string]interface{}{"from": cur, "to": to, "send_pct": dn * 100 / total, "pack_pct": dp * 100 / total, "mb_per_worker_s": trace.Round(rate/1e6, 2)})
		}
	}
	if s.tuneTrial {
		s.tuneTrial = false
		back, need := compressLevels[s.tuneFrom], tuneGain
		if cur == flate.NoCompression {
			need = tuneRawGain
		} else if back == flate.NoCompression {
			need = 1
		}
		if rate >= s.tuneBase*need {
			s.tuneFails, s.tuneHold, s.tuneNext = 0, 0, 0
			note(cur, "kept, it was "+trace.Num(s.tuneBase/1e6, 1)+" before")
			return cur
		}
		s.tuneFails++
		s.tuneHold = tuneHoldMin << uint(s.tuneFails-1)
		if s.tuneHold > tuneHoldMax || s.tuneFails > 8 {
			s.tuneHold = tuneHoldMax
		}
		if back == flate.BestSpeed {
			s.tuneNext = 1
			if cur != flate.NoCompression {
				s.tuneNext = -1
			}
		}
		atomic.StoreInt32(&s.level, int32(back))
		note(back, "taken back, it was "+trace.Num(s.tuneBase/1e6, 1)+" before")
		return back
	}
	if s.tuneHold > 0 {
		s.tuneHold--
		return cur
	}
	next := i
	through := float64(db) * float64(s.o.Workers) / (float64(total) / 1e9) // bytes a second, all workers
	switch {
	case dn*100 >= total*60 && cur == flate.BestSpeed && (s.tuneNext < 0 || s.tuneNext == 0 && through >= tuneRawFrom):
		next = i - 1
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

// packer makes the compressor for an effort; nil: the blocks go as they are.
func (s *sender) packer(to *bytes.Buffer, level int) *flate.Writer {
	if !s.o.Compress || level == flate.NoCompression {
		return nil
	}
	zw, _ := flate.NewWriter(to, level) // fails only for a level that does not exist
	return zw
}

// tuneLink looks after the connection (proto.LinkTuner), called where tune
// is. Only one of the two tries something at a time: a connection that gets
// faster would be taken for the merit of a compression effort on trial.
func (s *sender) tuneLink(sd *sendDisk) {
	if s.tuneTrial {
		return
	}
	said := s.link.Step(time.Duration(get(&sd.tSend) - get(&sd.tHeld))) // not what the copy held itself back
	if said != "" && sd.span != nil {
		sd.span.Event(trace.Debug, said, nil)
	}
	if said != "" || s.link.Trying() {
		s.tuneRead, s.tuneWait, s.tunePack, s.tuneSend, s.tuneSent = get(&sd.tRead), get(&sd.tWait), get(&sd.tPack), get(&sd.tSend), get(&sd.stats.SentBytes)
	}
}

type sendDisk struct {
	// live: no proof of the state read (a running source): a check block
	// may differ because the guest wrote it after the cut (PassMemo.Pending).
	live bool
	idx  int
	src  SourceDisk
	size int64
	bs   int64 // of a block
	n    int64 // blocks
	mu   sync.Mutex
	cond *sync.Cond
	// limit: what all disks of the pass may read together (Speed.Reads).
	limit *readLimit
	// dst: the hashes the receiver has told, of the blocks in told. asked: the
	// areas they were asked for of a receiver that tells no others (Msg.Want),
	// sorted; askedAll: every block is told. askedTo: all blocks before this one
	// were asked for, at askedAt, so many of them ahead of the copy (piece). owed:
	// so many that were asked for are not told yet. dstDone: per piece of dst, of
	// how many of its blocks nothing more is asked (letGo). Under mu.
	dst      hashList
	dstDone  []uint16
	told     bitset
	asked    []Extent
	askedAll bool
	askedTo  int64
	askedAt  time.Time
	ahead    int64
	owed     int64
	fail     error
	_        [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	stats    DiskStats
	_        [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	scan     int64
	testing  time.Duration // how long the check blocks took
	// plan: the bytes of this disk the pass compares (scan goes from 0 to
	// plan). Estimated before the pass, exact once the disk starts.
	plan int64
	// Nanoseconds the workers spent per stage (see Progress).
	tRead, tWait, tPack, tSend int64
	tTurn                      int64 // waiting for the turn to read (pace)
	tHeld                      int64 // of tSend, waiting for the turn to send (proto.ShareLine)
	readBytes                  int64 // bytes read from the source (with tRead: how fast it answers)
	allocChecked               int64 // blocks reported unused that were read to check the report
	// delta: the areas written since the last pass, as the source platform
	// reports them (ChangeTracker), valid when haveDelta. Only they and the
	// check blocks are read.
	delta     []Extent
	haveDelta bool
	// named: the blocks (sorted) that the source's record names as written
	// since the last good copy, valid when haveNamed: delta without what an
	// earlier try wrote. later: see judgeEarlier.
	named     []int64
	haveNamed bool
	// areas: what the record names, as it does. doubt: the blocks of delta
	// about which not only the record speaks. inParts: those of which only the
	// named places are copied (parts.go); changed while no worker has a block.
	areas          []Extent
	doubt, inParts bitset
	later          []int64
	missedWas      []int64 // blocks an earlier try found missed by the record, for a copy that counts them (Audit)
	// skip: on a pass over the whole disk, the areas that hold data (sorted);
	// the rest is not read but for the check reads, and of what is idle, whole
	// blocks that a file system has free, nothing. Set under mu; for the time
	// left (Progress.ReadLeft).
	skip, idle []Extent
	haveSkip   bool
	// probeSent: blocks that were compared to test the report and differed
	// (recordWrong). wasSent: every block sent in this pass; when the report
	// proves wrong and the whole disk is compared, none is counted twice. Under
	// mu.
	probeSent map[int64]bool
	wasSent   bitset
	// zeros: the blocks sent as zeros in this pass (under mu). zerosOut: the
	// source's record can leave out blocks that read as zeros (ZerosHinter).
	// undecided: it did, and the disk is compared whole to see whether it
	// missed anything else. missedData: it did (under mu).
	zeros                           bitset
	zerosOut, undecided, missedData bool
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
	liveAreas []Extent
	// noMap: ranges whose free places are not known (FreeUnknownHinter).
	noMap      []Extent
	ownersSaid bool // the files holding the blocks the record missed were asked for already
	span       *trace.Span
	badMu      sync.Mutex
	bad        []int64  // first unreadable offsets
	unread     []Extent // the blocks with an unreadable place (noteUnread) ...
	unreadMany bool     // ... which are too many, and no longer all there
	badChecks  int      // check blocks that could not be read
	outage     bool     // the source is being waited for (readagain.go)
	// open: the reads that have not come back (unanswered.go).
	open openReads
	// pace: how many reads run at once (readpace.go); nil: as many as there
	// are workers. Set under mu.
	pace *ReadPace
	// unreadWas: the blocks the last copy could not read (PassMemo.Unread),
	// sorted. A difference in one of them says nothing about the record.
	unreadWas []int64
	// earlier: what was written to the new VM since the last good copy, or
	// is not there any more (GoodCopy.Wrote). A block that differs there does
	// so because of the new VM: it says nothing about the source's record.
	earlier []Extent
	// checking: the check blocks are being compared. Set and cleared while
	// no worker has a block.
	checking bool
	// msgs: what the receiver says of this disk (take). judged: closed when its
	// record is not tested any more (judge). over: closed when its copy has
	// ended, err says how.
	msgs   chan Msg
	judged chan struct{}
	over   chan struct{}
	err    error
	// at: what it needs to be read (sideFree ...), and inWork: so many of its blocks
	// are; under mu. workers: that it has; most: so many disks were copied at once
	// while it was, at the most; both atomic.
	at, inWork    int
	workers, most int32
	// For sideRun: it was begun, after these (wrongBeside); so many trials with it
	// failed.
	begun  bool
	before []*sendDisk
	tried  int
	// running: span is there and has not ended (say).
	sayMu   sync.Mutex
	running bool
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
	chosen := o.Workers > 0
	if !chosen {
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
	s := &sender{c: c, o: o, bs: o.BlockSize, zh: newZeroHashes(o.BlockSize), msgs: make(chan Msg, 16), gone: make(chan struct{}), level: int32(flate.BestSpeed), workers: chosen, link: c.LinkTuner(),
		hands: make(chan *hand, o.Workers+paceSteps[len(paceSteps)-1].reads+paceSpare), disks: sideDisks{wake: make(chan struct{}, 1)}}
	s.takeSpeed()
	o = s.o
	defer s.followSpeed()()
	start := time.Now()
	s.began = start

	// The machine sent to the receiver lists exactly the disks of this
	// session, renumbered 0..n-1.
	mm := *m
	mm.Disks, mm.NotCopied = nil, nil
	for i, d := range disks {
		info := d.Info()
		info.Index = i
		if info.SectorSize > 512 {
			// The destination refuses such a disk of Windows (sameSectors).
			info.Windows = inventory.HoldsWindows(d, info.SectorSize)
		}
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
	hello := Msg{Op: "hello", Version: proto.Version, Machine: &mm, BlockSize: s.bs, Pass: o.Pass, Ping: true,
		Final: o.Final, ResumeFinal: o.Final && o.ResumeFinal, FinalID: o.FinalID, Outside: !o.older}
	if o.Last != nil {
		hello.LastSeal = o.Last.seal(len(disks))
	}
	if err := c.WriteJSON(hello); err != nil {
		return nil, osp.End(fmt.Errorf("sending hello: %v", err))
	}
	go s.readLoop()

	wait := helloTimeout
	if o.HelloWithin > 0 && o.HelloWithin < wait {
		wait = o.HelloWithin
	}
	ok, err := s.waitFor("hello_ok", wait)
	if err != nil {
		return nil, osp.End(fmt.Errorf("waiting for the destination to accept the disks: %v", err))
	}
	if o.Answered != nil {
		o.Answered()
	}
	if ok.Ping {
		c.StartKeepalive(PingEvery, PingIdle)
	}
	res := &SendResult{Targets: ok.Targets, Sent: DiskRefs(mm.Disks), Left: DiskRefs(m.NotCopied), Empty: m.EmptyDisks}
	if o.Seen != nil {
		o.Seen.fit(s.bs)
	}
	if ok.AlreadyFinal {
		// The guest was already adapted in an earlier try of this final pass
		// (its answer was lost with the connection): nothing is sent again.
		osp.Set("already_final", true)
		osp.EndMsg(nil, "the destination VM already finished this final pass and adapted the guest in an earlier try; nothing is copied or adapted again")
		res.FinalizeOK, res.FinalizeLog, res.AlreadyFinal, res.Moment = ok.OK, ok.Log, !o.SourceReleased, ok.Moment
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
	// The last good copy that the new VM's disks can be traced to: they are
	// as it left them (Seal), or but for the blocks written since (Good).
	if o.older {
		ok.Outside, ok.Again, ok.Asked, ok.Parts, ok.Open, ok.Ahead = false, false, false, false, 0, false
	}
	s.marks, s.again, s.asks, s.ahead = ok.Outside, ok.Again, ok.Asked, ok.Ahead
	s.parts = ok.Parts && ok.Asked // a hash told before a part of its block was sent says nothing
	seal, good := ok.Seal, ok.Good
	if seal == "" && good != nil && len(good.Wrote) == len(disks) && len(good.Outside) == len(disks) {
		seal = good.Seal
	} else {
		good = nil
	}
	// deltas[i] != nil: only these areas of disk i can differ from what the
	// destination holds (an empty list: nothing can).
	deltas := make([]*[]Extent, len(disks))
	if o.Last != nil {
		o.Last = o.Last.ForDisks(res.Sent)
	}
	other := o.Last.exchanged(res.Sent) // disks that are not the ones it read
	// whole: why every disk, or one disk, is compared in full where no other
	// line says so; said once, before reading (the lab, 2026-12-11: after a
	// copy that copied nothing the next one compared 48 GiB and no line told
	// why).
	unanswered := make([]string, len(disks)) // DiskStats.RecordUnanswered
	records, doubts := judgeRecords(&o, disks)
	if o.Seen != nil {
		o.Seen.mu.Lock()
		o.Seen.records = records
		o.Seen.mu.Unlock()
	}
	whole, wholeDisk := compareAllWhy(o, seal, s.bs, len(disks)), map[int]string{}
	if l := o.Last; l != nil && (!o.Rehash || o.Audit) && l.seal(len(disks)) != "" && seal == l.seal(len(disks)) && l.BlockSize == s.bs && len(l.Tokens) == len(disks) && len(l.Sizes) == len(disks) && l.leftOutStands(o.Free) {
		s.unchanged.Store(good == nil)
		same := true
		for i := range disks {
			if sizes[i] != l.Sizes[i] {
				same = false
			}
			if tokens[i] == "" || tokens[i] != l.Tokens[i] || sizes[i] != l.Sizes[i] || other[i] != "" {
				s.unchanged.Store(false)
			}
		}
		// A disk without a token of its own whose platform still answers
		// from the last pass's token (LateChangeTracker): that token is
		// asked from, and kept for the pass after this one.
		if same && len(l.Changes) == len(disks) {
			for i, d := range disks {
				if lt, is := d.(LateChangeTracker); is && other[i] == "" && changes[i] == "" && l.Changes[i] != "" && lt.AnswersWithoutToken() {
					changes[i] = l.Changes[i]
				}
			}
		}
		if s.unchanged.Load() {
			o.Trace.Event(trace.Info, "source.unchanged", "the source has not changed since the last pass and the destination still holds that pass: the disks are not read again, only checked in "+
				strconv.Itoa(unchangedCheck)+" places each", trace.F{"disks": len(disks)})
			o.Logf("the source has not changed since the last pass: not reading it again")
		} else if same {
			// Changed, but the platform may know where.
			var ask []int
			for i, d := range disks {
				if other[i] != "" {
					wholeDisk[i] = other[i]
					continue
				}
				if tokens[i] != "" && tokens[i] == l.Tokens[i] {
					deltas[i] = &[]Extent{}
					continue
				}
				switch _, ok := d.(ChangeTracker); {
				case !ok || changes[i] == "":
					wholeDisk[i] = "this copy reads the source without a record of what was written to it"
					continue
				case len(l.Changes) != len(disks) || l.Changes[i] == "":
					wholeDisk[i] = "the last copy left no point that the source's record of writes can be asked from (it was read without that record)"
					continue
				case doubts[i].Why != "":
					wholeDisk[i] = "the source's record of writes is not trusted (the line before)"
					continue
				}
				ask = append(ask, i)
			}
			said := askWritten(disks, ask, l.Changes, o.AskTogether)
			for _, i := range ask {
				ext, err := said[i].ext, said[i].err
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
				l := &sendDisk{size: sizes[i], bs: int64(s.bs), areas: ext}
				blocks := blocksOf(ext, l.bs, (l.size+l.bs-1)/l.bs)
				_, parts := s.split(l, blocks, nil, false)
				wb := int64(len(blocks))
				read, inParts := l.readFor(blocks, parts)
				how := fmt.Sprintf("%d whole block(s) of %s (%s), which are read and compared", wb, human(l.bs), human(read))
				if inParts > 0 {
					how = fmt.Sprintf("%d block(s) of %s, for which %s are read (%d of them whole, of the others only the written places)", wb, human(l.bs), human(read), wb-inParts)
				}
				o.Trace.Event(trace.Info, "source.changed-areas", fmt.Sprintf("disk %d: %s in %d area(s) written since the last pass, says the source platform; they lie in %s, plus check blocks elsewhere on the disk that test the report",
					i, human(sum), len(ext), how), trace.F{"disk": i, "written_bytes": sum, "areas": len(ext), "written_blocks": wb, "blocks_in_parts": inParts, "read_bytes": read, "asked_ms": said[i].took.Milliseconds()})
				o.Logf("disk %d: %s written since the last pass, in %d blocks; reading only %s for them", i, human(sum), wb, human(read))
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
	// What the record itself names, and with it what a copy that did not
	// end wrote.
	named := deltas
	deltas, inDoubt := s.withEarlier(named, good, sizes)
	unreadWas := s.withUnread(deltas, sizes)
	written := int64(0)
	for i, l := range deltas {
		if l != nil {
			written += overlapBytes(*l, 0, sizes[i])
		}
	}
	if written >= freeWorth {
		o.Free.Areas()
	}
	// Does the platform's record answer at all? Asked where this pass had no
	// answer from it (none was asked for, or it failed), so that a record
	// that cannot be read is known now and not in the final copy of a
	// cutover (a site, 2026-12-23: VMware answered FileFault at every copy,
	// and the cutover compared 114 GiB again right after a full compare).
	dead := make([]string, len(disks))
	for i, d := range disks {
		if why := doubts[i].Why; why != "" {
			if o.NoRecord {
				dead[i] = why // told by the manager, where copies go by the record at all
				continue
			}
			if s.unchanged.Load() || deltas[i] != nil {
				continue // the record was not needed: its doubt is told all the same (DiskStats.RecordDoubt)
			}
			more := ", and so it will be in every copy, the final one too, until that record is started anew"
			if tokens[i] != "" {
				unanswered[i], more = why, "" // the next copy goes by the disk's own state, as long as it stands still
			} else {
				dead[i] = why
			}
			o.Trace.Event(trace.Warn, "source.record-doubt", fmt.Sprintf("disk %d: the source platform's record of writes is not trusted: %s. The whole disk is compared%s", i, why, more),
				trace.F{"disk": i, "kind": doubts[i].Kind, "token": changes[i]})
			o.Logf("disk %d: the source's record of writes is not trusted (%s)", i, why)
			continue
		}
		p, is := d.(ChangeProber)
		if !is || changes[i] == "" || deltas[i] != nil || s.unchanged.Load() || o.NoRecord {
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
	if line, kept := goOn(o, s.bs, disks, tokens, changes, doubts); line != "" {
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
	// record of what was written since that pass's cut must name them. And
	// blocks that a copy which did not end sent although the record did not
	// name them (judgeEarlier).
	later, missedWas := make([][]int64, len(disks)), make([][]int64, len(disks))
	if l := o.Last; l != nil {
		for i, d := range disks {
			if deltas[i] == nil && !s.unchanged.Load() {
				continue // the whole disk is compared anyway
			}
			var says []Extent
			if named[i] != nil {
				says = *named[i]
			}
			if h, ok := d.(LiveAreaHinter); ok {
				// Not named, and nothing was missed there either.
				says = normExtents(append(append([]Extent(nil), says...), h.LiveAreas()...), sizes[i])
			}
			missed, wait := s.judgeEarlier(i, d, says, good)
			later[i] = wait
			if o.Audit {
				missedWas[i], missed = missed, nil // counted with what this copy finds
			}
			pending := 0
			if len(l.Pending) == len(disks) {
				pending = len(l.Pending[i])
				for _, off := range l.Pending[i] {
					if !overlaps(says, off, int64(s.bs)) {
						missed = addOffsets(missed, []int64{off})
					}
				}
			}
			if pending == 0 && len(missed) == 0 {
				continue
			}
			if len(missed) > 0 {
				s.unchanged.Store(false)
				s.distrust.Store(true)
				deltas[i] = nil
				ev := trace.F{"disk": i, "missed_at": missed}
				owners := ownersOf(disks[i], missed, int64(s.bs))
				if len(owners) > 0 {
					ev["owners"] = owners
				}
				o.Trace.Event(trace.Warn, "source.record-wrong", fmt.Sprintf("disk %d: %d check block(s) differed in the last copy, or in one that did not end, and the source's record does not name them as written since%s: the record missed a write; comparing everything", i, len(missed), ownersText(owners)), ev)
				o.Logf("disk %d: the record missed %d write(s) found earlier; comparing the whole disk", i, len(missed))
			} else {
				o.Trace.Event(trace.Info, "source.record-checked", fmt.Sprintf("disk %d: the %d check block(s) that differed in the last pass were written after its cut, as the record says: the record is right", i, pending),
					trace.F{"disk": i, "pending": pending})
			}
		}
		if s.distrust.Load() {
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
			case s.unchanged.Load():
				audits[i] = &[]Extent{}
			}
			deltas[i] = nil
		}
		if s.unchanged.Load() {
			o.Trace.Event(trace.Info, "source.record-audit", "compare-everything copy: every block is read and compared all the same, to test the source's word that nothing changed", nil)
		}
		s.unchanged.Store(false)
		o.Logf("compare-everything copy: every block is read and compared, and what the source's record did not report is counted")
	}

	s.tests = s.testsPerDisk(o.Last, deltas)
	var badAt []string // first unreadable offsets, "disk N at OFF"
	unread := make([][]Extent, len(disks))
	sds, plans := make([]*sendDisk, len(disks)), make([]int64, len(disks))
	for i, d := range disks {
		sd := &sendDisk{idx: i, src: d, size: d.Info().Size, bs: int64(s.bs), judged: make(chan struct{}), over: make(chan struct{}), limit: &s.now.reads}
		if lr, ok := d.(LiveReader); ok {
			sd.live = lr.ReadsLive()
		}
		if deltas[i] != nil {
			sd.delta, sd.haveDelta = *deltas[i], true
		}
		sd.later, sd.missedWas, sd.unreadWas = later[i], missedWas[i], unreadWas[i]
		if good != nil {
			sd.earlier = normExtents(good.Wrote[i], sd.size)
		}
		if sr, ok := d.(StrictReader); ok {
			sd.strict = sr.ReadErrorsFatal()
		}
		sd.cond = sync.NewCond(&sd.mu)
		sd.n = (sd.size + int64(s.bs) - 1) / int64(s.bs)
		sd.stats = DiskStats{Disk: i, Size: sd.size, Blocks: sd.n, RecordUnanswered: unanswered[i], RecordDead: dead[i], RecordDoubt: doubts[i].Kind}
		if named[i] != nil {
			sd.areas, sd.doubt = *named[i], inDoubt[i]
			for _, b := range sd.unreadWas {
				sd.doubt.set(b)
			}
			sd.named, sd.haveNamed = blocksOf(*named[i], int64(s.bs), sd.n), true
			if sd.haveDelta {
				for _, e := range *named[i] {
					sd.stats.Named += e.Length
				}
			}
		} else if s.unchanged.Load() {
			sd.haveNamed = true // nothing was written
		}
		if audits[i] != nil {
			sd.auditOn, sd.auditBlocks = true, blocksOf(*audits[i], int64(s.bs), sd.n)
			sd.stats.Audited, sd.stats.RecordAreas = true, len(*audits[i])
			if len(*audits[i]) == 0 {
				sd.stats.RecordAreas = -1
			}
		}
		sd.plan = s.estimatePlan(sd)
		s.planTotal += sd.plan
		sds[i], plans[i] = sd, sd.plan
	}
	s.planReads(disks, plans, deltas)
	s.disks.all, s.disks.toEnd = sds, int32(len(sds))
	over := make(chan *sendDisk, len(sds))
	run := s.newSideRun(ok.Open, func(sd *sendDisk, atOnce int) {
		sd.span = o.Trace.Step("disk.send", trace.F{"disk": sd.idx, "disk_name": sd.src.Info().Name, "size": sd.size, "block_size": s.bs,
			"blocks": sd.n, "workers": o.Workers, "compress": o.Compress, "rehash": o.Rehash, "disks_at_once": atOnce})
		sd.runs(true)
		go func() {
			sd.err = s.copyDisk(sd)
			sd.judge() // nobody waits for one that did not come that far
			close(sd.over)
			over <- sd
		}()
	})
	ended, stop := s.progress(sds, len(disks), 0)
	run.run(over, func(sd *sendDisk) {
		if ended(sd); sd.err != nil {
			return
		}
		st := sd.stats
		o.Logf("disk %d done: compared %s (%d of %d blocks): %d unchanged, %d sent (%s, %s on the wire), %d of them zero, %d read errors%s",
			sd.idx, human(get(&sd.scan)), st.Unchanged+st.SentBlocks+st.ZeroBlocks, st.Blocks, st.Unchanged, st.SentBlocks+st.ZeroBlocks, human(st.SentBytes), human(st.WireBytes), st.ZeroBlocks, st.ReadErrors, sd.freeNote())
	})
	stop()
	s.linkTold.over(s.c.LineShare(), s.o.Trace)
	var done int64
	for _, sd := range sds { // by number: the memo names disks by their place
		if !sd.begun {
			continue
		}
		if sd.err != nil {
			res.Partial = append(res.Partial, sd.stats)
			continue
		}
		done += get(&sd.scan)
		res.Disks = append(res.Disks, sd.stats)
		s.sentDone += get(&sd.stats.SentBytes)
		s.wireDone += get(&sd.stats.WireBytes)
		for _, off := range sd.bad {
			badAt = append(badAt, fmt.Sprintf("%s at %d", diskSaid(sd.idx, sd.src.Info().Name), off))
		}
		unread[sd.idx] = normExtents(sd.unread, sd.size)
	}
	if failed := run.failed; failed != nil {
		var told *ReceiverError
		if run.beside && errors.As(failed.err, &told) {
			// The new VM ended the copy. When one of its disks is the reason
			// it names that one; this one is only the first that heard of it.
			return res, failed.err
		}
		return res, fmt.Errorf("%s: %w", diskSaid(failed.idx, failed.src.Info().Name), failed.err)
	}

	s.hands = nil // the rounds that follow need the memory
	if o.Final && o.Settle != nil {
		s.reads = nil // every disk was read: only what was written meanwhile follows
		more, err := s.settle(disks, res, &done)
		if err != nil {
			return res, err
		}
		badAt = append(badAt, more...)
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
	if err := c.WriteJSON(Msg{Op: "finish", Final: o.Final, Options: o.FinalizeOptions, Moment: res.Moment}); err != nil {
		return res, err
	}
	if o.Final {
		c.Await(AdaptIdle)
	}
	fin, err := s.wait("done")
	if err != nil {
		return res, err
	}
	c.WriteJSON(Msg{Op: "bye"}) // this copy is over (passover.go)
	res.FinalizeOK, res.FinalizeLog = fin.OK, fin.Log
	res.Duration = time.Since(start).Seconds()
	res.SourceUnchanged = s.unchanged.Load()
	for _, d := range res.Disks {
		if d.RecordMissed > 0 {
			s.distrust.Store(true) // also found by a compare-everything copy
		}
	}
	res.ReportWrong = s.distrust.Load()
	res.Records = records
	if fin.Seal != "" && !o.Final && !res.ReportWrong {
		// What the next pass may rely on. Unreadable source ranges went over
		// as zeros: they are named, to be read again.
		areas := 0
		for _, u := range unread {
			areas += len(u)
		}
		if areas <= unreadMost {
			res.Memo = &PassMemo{Seal: fin.Seal, BlockSize: s.bs, Tokens: tokens, Sizes: sizes, Changes: changes, LeftOut: leftOutSum(o.Free.seen())}
			if areas > 0 {
				res.Memo.Seal, res.Memo.SealUnread, res.Memo.Unread = "", fin.Seal, unread
			}
			res.Memo.Disks, res.Memo.Test = res.Sent, s.testOf(sds)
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

// copyDisk is sendDisk, and what the record says of it.
func (s *sender) copyDisk(sd *sendDisk) error {
	begun := time.Now()
	err := s.sendDisk(sd)
	if err == nil {
		s.setPlan(sd, get(&sd.scan)) // what was really compared
		sd.stats.UnusedRead = get(&sd.allocChecked)
		if re, ok := sd.src.(ReadEnder); ok {
			re.EndRead()
		}
	}
	sd.say()
	sd.runs(false)
	why := stopWord(s.o, err)
	if why == "" && err == errAside {
		why = err.Error()
	}
	sd.finishSpan(time.Since(begun), err, why)
	return err
}

// finishSpan records the outcome of one disk with its statistics.
func (sd *sendDisk) finishSpan(d time.Duration, err error, stopped string) {
	st := sd.stats
	f := map[string]interface{}{"disks_at_once": int(atomic.LoadInt32(&sd.most)), "compared": get(&sd.scan), "unchanged_blocks": get(&st.Unchanged), "sent_blocks": get(&st.SentBlocks),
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
	if p := sd.paceStats(); p.Most > 0 {
		// How the source's disk was read (ReadPace).
		f["reads_at_once"], f["reads_at_once_most"], f["read_kb"] = p.AtOnce, p.Most, p.Bytes>>10
		if p.Yielded > 0 {
			f["gave_way_s"] = int64(p.Yielded.Seconds())
		}
		if p.HeldUp > 0 {
			// The machine's writes came so many times faster without the copy, at
			// the most; what it kept of the disk's time for that, at the end.
			f["writes_held_up"], f["disk_share_pct"] = float64(int64(p.HeldUp*10))/10, int64(p.Share*100)
		}
	}
	if st.RecvIdleMS+st.WriteQueueMS+st.WriteMS > 0 {
		// The destination's own account of the time (see DiskStats).
		f["dest_idle_ms"], f["dest_queue_ms"], f["dest_write_ms"] = st.RecvIdleMS, st.WriteQueueMS, st.WriteMS
	}
	if secs := d.Seconds(); secs > 0 {
		f["compare_mb_per_s"] = trace.Round(float64(get(&sd.scan))/secs/1e6, 2)
		f["wire_mb_per_s"] = trace.Round(float64(get(&st.WireBytes))/secs/1e6, 2)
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
		how := ""
		if st.WrittenRead > 0 {
			sd.span.Set("written_read_bytes", st.WrittenRead)
			how = fmt.Sprintf(", of some only the written places (%s in all)", human(st.WrittenRead))
		}
		sd.span.EndMsg(nil, fmt.Sprintf("disk %d: read %s in %s: the %d block(s) written since the last pass%s and %d check block(s); %s changed (%s on the wire). The other %d block(s) were not read again",
			sd.idx, human(get(&sd.scan)), d.Round(time.Second), get(&st.Written), how, get(&st.Sampled), human(get(&st.SentBytes)), human(get(&st.WireBytes)), nr))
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
	defer close(s.gone)
	defer close(s.msgs)
	for {
		typ, p, err := s.c.ReadFrame(nil)
		if err != nil {
			s.fail(err)
			return
		}
		switch typ {
		case proto.FrameHashes:
			disk, startBlock, hashes, err := proto.ParseHashes(p)
			sd := s.taken(int(disk))
			if err != nil || sd == nil {
				s.fail(errors.New("unexpected hashes frame"))
				return
			}
			if !sd.tell(int64(startBlock), hashes) {
				s.fail(errors.New("hashes out of order"))
				return
			}
		case proto.FrameJSON:
			var m Msg
			if err := jsonUnmarshal(p, &m); err != nil {
				s.fail(err)
				return
			}
			if m.Op == "error" {
				s.fail(&ReceiverError{m.Error})
				return
			}
			if m.Op != "disk_ready" && m.Op != "disk_ack" {
				s.msgs <- m
			} else if sd := s.taken(m.Disk); sd != nil {
				sd.msgs <- m
			} else {
				s.fail(fmt.Errorf("the receiver speaks of disk %d, which was not begun", m.Disk))
				return
			}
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
	s.rerr.CompareAndSwap(nil, errBox{err})
	s.disks.mu.Lock()
	defer s.disks.mu.Unlock()
	for _, sd := range s.disks.begun {
		sd.setFail(err)
	}
}

// goneWhy: why the receiver says nothing any more.
func (s *sender) goneWhy() error {
	if e := s.over(); e != nil {
		return e
	}
	return errors.New("connection closed")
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
			return Msg{}, s.goneWhy()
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
		return Msg{}, s.goneWhy()
	}
	if m.Op != op {
		return m, fmt.Errorf("expected %q from the receiver, got %q", op, m.Op)
	}
	return m, nil
}

func (s *sender) sendDisk(sd *sendDisk) error {
	sd.dst = newHashList(sd.n)
	s.take(sd)
	// The watch may have tripped between two disks, when there was no disk
	// for fail to end: this one is not begun. (Looked at after it was taken:
	// a later trip finds this disk.)
	if err := s.tripped.Load(); err != nil {
		return *err
	}
	if err := sd.failed(); err != nil {
		return err // a disk beside it
	}
	if s.unchanged.Load() && !sd.haveDelta {
		sd.delta, sd.haveDelta = nil, true // nothing can differ
	}
	full := !sd.haveDelta || s.distrust.Load()
	begin := func(want *[]Extent) error {
		// A compare-everything copy asks the receiver which pieces of the blocks
		// it repairs differed (Msg.Diffs; an older receiver ignores it).
		if err := s.c.WriteJSON(Msg{Op: "disk_begin", Disk: sd.idx, Size: sd.size, Rehash: s.o.Rehash, Diffs: sd.auditOn, Want: want, Ahead: full && s.disks.pieces}); err != nil {
			return err
		}
		_, err := s.answer(sd, "disk_ready")
		return err
	}
	if full {
		s.waits(sd) // the record of another disk was proven wrong before this one began
		if s.distrust.Load() {
			s.o.Seen.giveBack(sd.idx)
		}
		if !s.o.Seen.tookOver(sd.idx) {
			sd.judge() // nothing is taken on the source's word
		}
		// The receiver tells what it holds while the source is asked about its
		// disk.
		want := s.piece(sd, 0, time.Now())
		if want == nil {
			want = s.ask(sd, nil)
		}
		if err := begin(want); err != nil {
			return err
		}
	}
	var alloc []Extent
	haveAlloc := false
	s.disks.asks.Lock()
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
	if full || s.o.Free.seen() != nil {
		s.learnFree(sd)
	}
	if h, ok := sd.src.(LiveAreaHinter); ok {
		if l := h.LiveAreas(); len(l) > 0 {
			sd.liveAreas = normExtents(l, sd.size)
		}
	}
	if h, ok := sd.src.(FreeUnknownHinter); ok {
		if l := h.FreeUnknownAreas(); len(l) > 0 {
			sd.noMap = normExtents(l, sd.size)
		}
	}
	if h, ok := sd.src.(ZerosHinter); ok {
		sd.zerosOut = h.LeavesOutZeros()
	}
	s.disks.asks.Unlock()
	// What is compared where source and destination agree on what can differ:
	// the areas the source platform reports as written since the last pass
	// (none at all for a source that did not change), and check blocks outside
	// them, spread over the whole disk, that test the report. The receiver is
	// asked for the hashes of these blocks only: those of the whole disk, 16
	// MiB for each TiB, would all have to arrive before the last check block
	// can be compared and the first written one sent. Of a block of which only
	// a little was written, only that is read and sent (parts.go).
	var written, checks, whole []int64
	if !full {
		written = blocksOf(sd.delta, int64(s.bs), sd.n)
		fixed := spread(sd.n, s.tests)
		all := append(append([]int64(nil), fixed...), sampleBlocks(sd.n, s.tests-unchangedCheck, written, fixed, time.Now().UnixNano()+int64(sd.idx))...)
		// A check block in free space tests nothing, nor does one in a range read as
		// it lies on a running machine: moved to used space. Off both at once, or one
		// moved off the second lands in the first.
		all = checksOffFree(all, normExtents(append(sd.free[:len(sd.free):len(sd.free)], sd.liveAreas...), sd.size), int64(s.bs), sd.n)
		for _, b := range all {
			if !hasBlock(written, b) {
				checks = append(checks, b)
			}
		}
		s.o.Seen.readAgain(sd.idx, checks)
		whole, sd.inParts = s.split(sd, written, alloc, haveAlloc)
		want := s.ask(sd, append(append([]int64{}, checks...), whole...))
		// The receiver tells blocks that lie between those as well when they
		// are many. What it says of one before a part of it was sent is not
		// what it holds after that: such a block is compared whole.
		sd.inParts.each(func(b int64) {
			if overlaps(sd.asked, b*sd.bs, 1) {
				sd.inParts.clear(b)
				whole = append(whole, b)
			}
		})
		sort.Slice(whole, func(i, j int) bool { return whole[i] < whole[j] })
		if err := begin(want); err != nil {
			return err
		}
	}

	defer s.startPace(sd)()
	jobs := make(chan checkJob, s.o.Workers*2)
	var wg sync.WaitGroup
	started := 0
	// put hands a block to the workers, and has more of them where the disk
	// takes more reads at once than there are.
	var put func(j checkJob)
	start := func() {
		started++
		atomic.StoreInt32(&sd.workers, int32(started))
		s.countHands()
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if sd.goesOn() == nil {
					h := s.hand()
					differs, err := false, error(nil)
					if sd.inParts.has(j.b) && !j.probe {
						err = s.sendParts(sd, j.b, h.buf, h.zw, &h.zbuf)
					} else {
						differs, err = s.block(sd, j.b, h.buf, h.zw, &h.zbuf, alloc, haveAlloc)
					}
					s.handBack(h)
					sd.blockDone()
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
						sd.mu.Lock()
						if sd.probeSent == nil {
							sd.probeSent = map[int64]bool{}
						}
						sd.probeSent[j.b] = true
						sd.mu.Unlock()
					} else if j.last {
						sd.letGo(j.b)
					}
				}
				if j.done != nil {
					j.done.Done()
				}
			}
		}()
	}
	for started < s.o.Workers {
		start()
	}
	put = func(j checkJob) {
		for n := sd.pace.Workers(); !s.workers && started < n; {
			start()
		}
		jobs <- j
	}
	if full && !haveAlloc {
		// The source did not say which areas hold data because the pass
		// knew what changed; it reads the whole disk after all.
		if h, ok := sd.src.(FullAllocHinter); ok {
			alloc, haveAlloc = h.AllocatedForFull()
			sort.Slice(alloc, func(i, j int) bool { return alloc[i].Offset < alloc[j].Offset })
		}
	}
	if said := haveAlloc && !s.o.AuditAlloc; full && (said || len(sd.free) > 0) {
		sd.readsOnly(alloc, said, int64(s.bs))
	}
	if !full {
		// First the check blocks, then the written areas.
		var batch sync.WaitGroup
		run := func(blocks []int64, probe bool) {
			for _, b := range blocks {
				if sd.failed() != nil {
					break
				}
				batch.Add(1)
				put(checkJob{b, &batch, probe, false})
			}
			batch.Wait()
		}
		test := func(blocks []int64) {
			sd.checking = true
			run(blocks, true)
			sd.checking = false
		}
		read, inParts := sd.readFor(written, sd.inParts)
		tested := sd.toTest(written, rand.New(rand.NewSource(time.Now().UnixNano())))
		s.setPlan(sd, read+s.blocksBytes(sd, int64(len(checks)+len(tested))))
		// What is read next, in that order: these blocks whole, then the
		// written ones.
		announce := func(blocks []int64, written ...int64) {
			pf, ok := sd.src.(Prefetcher)
			if !ok {
				return
			}
			var l []Extent
			for i, b := range append(blocks[:len(blocks):len(blocks)], written...) {
				if i >= len(blocks) && sd.inParts.has(b) {
					l = append(l, readsFor(partsOf(sd.areas, b, sd.bs, sd.size))...)
				} else if s.willRead(sd, b, alloc, haveAlloc) {
					l = append(l, Extent{b * sd.bs, sd.lenOf(b)})
				}
			}
			pf.Prefetch(l)
		}
		announce(checks, written...)
		began := time.Now()
		test(checks)
		sd.testing = time.Since(began)
		s.testLent(sd)
		atomic.StoreInt64(&sd.stats.Sampled, int64(len(checks)))
		full = s.recordWrong(sd, written, "check block(s) outside the reported areas", "of the checked blocks outside them differ")
		if !full {
			run(written, false)
		}
		if tested = sd.readable(tested); !full && sd.failed() == nil && len(tested) > 0 {
			if err := s.c.WriteJSON(Msg{Op: "hashes", Disk: sd.idx, Want: s.ask(sd, tested)}); err != nil {
				sd.setFail(err)
			}
			announce(tested)
			test(tested)
			full = s.recordWrong(sd, whole, "block(s) copied in parts", "of the blocks of which only these areas were copied differ elsewhere too")
		}
		if !sd.undecided {
			sd.judge()
		}
		if !full && sd.failed() == nil && s.wrongBeside(sd) {
			s.compareWhole(sd)
			full = true
		}
		if !full && sd.failed() == nil {
			atomic.StoreInt64(&sd.stats.Written, int64(len(written)))
			atomic.StoreInt64(&sd.stats.NotRead, sd.n-int64(len(checks)+len(written)))
			if inParts > 0 {
				for _, b := range tested {
					n, _ := sd.readFor([]int64{b}, sd.inParts)
					read += sd.lenOf(b) - n // the rest of it too
				}
				atomic.StoreInt64(&sd.stats.WrittenRead, read)
			}
		}
	}
	if full {
		if pf, ok := sd.src.(Prefetcher); ok {
			// No single blocks (any more): a check block proved the record
			// wrong, or a try of this pass before this one had one.
			pf.Prefetch(nil)
		}
		s.o.Seen.readAgain(sd.idx, checkBlocks(sd.n))
		once := !s.o.Seen.tookOver(sd.idx) // else recordWrong below may have all of it read again
		for again := true; again; {
			if sk, ok := sd.src.(AheadSkipper); ok {
				sk.SkipAhead(s.o.Seen.areas(sd.idx, sd.size))
			}
			var all sync.WaitGroup
			for b := int64(0); b < sd.n && sd.failed() == nil; b++ {
				if err := s.askAhead(sd, b); err != nil {
					sd.setFail(err)
					break
				}
				all.Add(1)
				put(checkJob{b, &all, false, once})
			}
			all.Wait()
			s.testLent(sd)
			if again = s.recordWrong(sd, nil, "check block(s)", "check block(s) hold something else than that one had read there"); !sd.undecided {
				sd.judge()
			}
			if !again && sd.failed() == nil && s.o.Seen.tookOver(sd.idx) && s.wrongBeside(sd) {
				s.compareWhole(sd)
				again = true
			}
		}
	}
	close(jobs)
	wg.Wait()
	s.ends(sd)
	if err := sd.failed(); err != nil {
		return err
	}
	s.countEarlier(sd)
	s.judgeMisses(sd)
	s.judgeZeros(sd)
	rest := s.endsLast(sd) && s.o.Final && s.o.Settle != nil
	if err := sd.failed(); err != nil {
		return err // another disk's end
	}
	st := sd.stats
	if err := s.c.WriteJSON(Msg{Op: "disk_end", Disk: sd.idx, Stats: &st, Rest: rest}); err != nil {
		return err
	}
	ack, err := s.answer(sd, "disk_ack")
	if err != nil {
		return err
	}
	sd.mu.Lock()
	sd.dst, sd.told, sd.dstDone = nil, nil, nil // others follow
	sd.mu.Unlock()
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

// recordWrong judges the blocks that were just compared to test the source's
// report and differ (sd.probeSent): true when they prove it wrong, and this
// disk and all later ones are compared in full. named: the blocks in which a
// difference that is found then says nothing about the report. which and how:
// the tested blocks in words.
func (s *sender) recordWrong(sd *sendDisk, named []int64, which, how string) bool {
	sd.mu.Lock()
	differ := sd.probeSent
	sd.probeSent = nil
	sd.mu.Unlock()
	if sd.failed() != nil || len(differ) == 0 {
		return false
	}
	s.learnFree(sd)
	var at []int64 // the blocks that prove the report wrong, by offset
	for b := range differ {
		if !sd.touchesFree(b, sd.bs) {
			at = append(at, b*sd.bs)
		}
	}
	if len(at) == 0 {
		return false
	}
	sort.Slice(at, func(i, j int) bool { return at[i] < at[j] })
	if sd.live && !s.o.Final {
		// A running source: the guest may have written these blocks
		// after the cut (the record names them next time). They were
		// sent; the next pass decides (PassMemo.Pending).
		sd.stats.CheckPending = addOffsets(sd.stats.CheckPending, at)
		ev := map[string]interface{}{"disk": sd.idx, "pending_check_blocks": len(at)}
		owners := ownersOf(sd.src, at, int64(s.bs))
		if len(owners) > 0 {
			ev["owners"] = owners
		}
		sd.span.Event(trace.Info, fmt.Sprintf("%d %s differ on the running source%s: sent; the next pass says whether they were written after this pass's cut", len(at), which, ownersText(owners)), ev)
		return false
	}
	if sd.live {
		// No copy comes after a final one that could decide it: the
		// record is asked now. What it names as written since this
		// pass's cut proves nothing.
		if at = s.notWrittenSince(sd.idx, sd.src, at); len(at) == 0 {
			return false
		}
	}
	sd.undecided = sd.zerosOut && sd.haveDelta && !s.unchanged.Load() && !s.o.Seen.tookOver(sd.idx) && sd.zerosAt(at) == len(at)
	// The report was wrong. Nothing is lost (the blocks that
	// differed were sent), but nothing is taken on trust any
	// more: this disk and all later ones are compared in full.
	// Undecided, only this one is, and the later ones wait for it.
	if !sd.undecided {
		s.unchanged.Store(false)
		s.distrust.Store(true)
	}
	what := "the source was reported unchanged since the last pass"
	if len(sd.delta) > 0 {
		what = "the source platform reported which areas were written since the last pass"
	} else if !sd.haveDelta {
		what = "by the source's word nothing else was written since the copy that this one goes on from"
	}
	ev := map[string]interface{}{"disk": sd.idx, "differing_checked_blocks": len(at)}
	owners := ownersOf(sd.src, at, int64(s.bs))
	if len(owners) > 0 {
		ev["owners"] = owners
	}
	level, zeros := trace.Warn, ""
	if sd.undecided {
		level, zeros = trace.Info, " and read as zeros on the source"
	}
	sd.ownersSaid = true
	sd.span.Event(level, fmt.Sprintf("%s, but %d %s%s%s: comparing everything", what, len(at), how, zeros, ownersText(owners)), ev)
	s.o.Logf("disk %d: %s, but %d %s; comparing the whole disk", sd.idx, what, len(at), how)
	tested, areas := get(&sd.stats.Sampled), len(sd.delta)
	s.compareWhole(sd)
	sd.stats.Sampled, sd.stats.Audited, sd.stats.RecordAreas, sd.stats.RecordMissed = tested, true, areas, int64(len(at))
	sd.stats.MissedZeros, sd.missedData = int64(sd.zerosAt(at)), !sd.undecided
	if areas == 0 {
		sd.stats.RecordAreas = -1
	}
	sd.stats.MissedAt = firstOf(at)
	// The full comparison that follows counts every other block the
	// record missed (the checked ones are not sent again).
	sd.auditOn, sd.auditBlocks = true, named
	return true
}

// testLent: blocks were taken over from a copy that did not end, on the source's
// word that nothing was written to them since (goOn). A check block in which
// that one had read something else speaks against that word, like one that
// differs from what the new VM holds.
func (s *sender) testLent(sd *sendDisk) {
	l := s.o.Seen.changed(sd.idx)
	if len(l) > 0 {
		s.learnFree(sd)
	}
	for _, b := range l {
		if sd.touchesFree(b, sd.bs) || sd.touchesLive(b, sd.bs) || overlaps(sd.noMap, b*sd.bs, sd.bs) {
			continue // may read otherwise without a write
		}
		sd.mu.Lock()
		if sd.probeSent == nil {
			sd.probeSent = map[int64]bool{}
		}
		sd.probeSent[b] = true
		sd.mu.Unlock()
	}
}

// compareWhole: sd was copied by its record until now, which is not relied on
// any more: all of it is compared. What was sent stays counted, it is not sent
// again.
func (s *sender) compareWhole(sd *sendDisk) {
	s.waits(sd) // it is read like any other that is compared whole
	s.learnFree(sd)
	if s.distrust.Load() {
		s.o.Seen.giveBack(sd.idx)
	}
	st := &sd.stats // the progress reads the others meanwhile
	for _, n := range []*int64{&st.Unchanged, &st.Unallocated, &st.FSFree, &st.FSFiles, &st.Named, &st.Resumed, &st.Sampled,
		&st.RecordMissed, &st.MissedZeros, &st.AllocWrong, &sd.scan, &sd.freeBytes, &sd.filesBytes} {
		atomic.StoreInt64(n, 0)
	}
	st.CheckPending, st.RecordUnanswered, st.RecordDead, st.RecordDoubt = nil, "", "", ""
	s.setPlan(sd, sd.size) // compared again, all of it
	sd.haveDelta, sd.delta, sd.inParts = false, nil, nil
	if err := s.askRest(sd); err != nil {
		sd.setFail(err)
	}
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
	last  bool // the only look at this block in this copy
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
func checkBlocks(n int64) []int64 { return spread(n, unchangedCheck) }

// spread picks k of them, or as many as there usually are.
func spread(n int64, k int) []int64 {
	if k > unchangedCheck {
		k = unchangedCheck
	}
	if n <= int64(k) {
		out := make([]int64, n)
		for i := range out {
			out[i] = int64(i)
		}
		return out
	}
	out := make([]int64, 0, k)
	for i := int64(0); i < int64(k); i++ {
		out = append(out, i*(n-1)/int64(k-1))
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

// notWrittenSince: of these check blocks of disk i (offsets), which differ on
// a source that runs, the ones its record does not name as written since this
// pass's cut. All of them where it cannot say.
func (s *sender) notWrittenSince(i int, src SourceDisk, blocks []int64) (left []int64) {
	d, ok := src.(DuringTracker)
	if !ok {
		return blocks
	}
	ext, err := d.WrittenSinceCut()
	if err != nil {
		s.o.Trace.Event(trace.Warn, "source.record-checked", fmt.Sprintf("disk %d: %d check block(s) differ, and the record could not say what was written since this copy began (%v)", i, len(blocks), err),
			trace.F{"disk": i, "error": err.Error()})
		return blocks
	}
	ext = normExtents(ext, src.Info().Size)
	for _, off := range blocks {
		if !overlaps(ext, off, int64(s.bs)) {
			left = append(left, off)
		}
	}
	if n := len(blocks) - len(left); n > 0 {
		s.o.Trace.Event(trace.Info, "source.record-checked", fmt.Sprintf("disk %d: %d check block(s) differ because programs wrote there since this copy began, as the record says: sent, and nothing against the record", i, n),
			trace.F{"disk": i, "written_during": n, "missed": len(left)})
	}
	return left
}

// missedAtMost: how many offsets of blocks the record missed are kept.
const missedAtMost = 16

// missed counts a block that differed although the record did not report
// it.
func (sd *sendDisk) missed(b, bs int64) {
	add(&sd.stats.RecordMissed, 1)
	sd.mu.Lock()
	if sd.zeros.has(b) {
		sd.stats.MissedZeros++
	} else {
		sd.missedData = true
	}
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
	sd.pace.Release() // nobody waits for a turn any more
	sd.mu.Unlock()
}

// dstHash blocks until the receiver has reported the hash of block b.
func (sd *sendDisk) dstHash(b int64) (proto.Hash, error) {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	for !sd.told.has(b) && sd.fail == nil {
		if !sd.askedAll && !overlaps(sd.asked, b*sd.bs, 1) {
			return proto.Hash{}, fmt.Errorf("block %d of disk %d is to be compared, and the new VM was not asked what it holds there", b, sd.idx)
		}
		sd.cond.Wait()
	}
	if sd.fail != nil {
		return proto.Hash{}, sd.fail
	}
	return *sd.dst.at(b), nil
}

// letGo: this copy does not look at block b again. What the receiver told of a
// whole piece of the disk goes when that is true of all its blocks: it tells them
// as it gets on, so of a disk that is read whole only a small part is ever held.
func (sd *sendDisk) letGo(b int64) {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	if sd.dstDone == nil {
		sd.dstDone = make([]uint16, len(sd.dst))
	}
	p, n := b/hashPiece, int64(hashPiece)
	if left := sd.n - p*hashPiece; left < n {
		n = left
	}
	if sd.dstDone[p]++; int64(sd.dstDone[p]) == n {
		sd.dst[p] = nil
	}
}

// tell takes what the receiver says it holds in the blocks from start on;
// false: this is no answer to anything.
func (sd *sendDisk) tell(start int64, hashes []byte) bool {
	n := int64(len(hashes) / proto.HashSize)
	sd.mu.Lock()
	defer sd.mu.Unlock()
	if start < 0 || start > sd.n || n > sd.n-start || sd.dst == nil {
		return false
	}
	for i := int64(0); i < n; i++ {
		if !sd.told.set(start + i) {
			return false
		}
		copy(sd.dst.at(start + i)[:], hashes[i*proto.HashSize:])
	}
	sd.owed -= n
	sd.cond.Broadcast()
	return true
}

// ask notes the blocks whose hashes the receiver is asked for next (sorted;
// nil: all) and gives them as areas for the message (Msg.Want), at most
// sinceMost of them, also when that takes in some that are not needed: none
// that was asked for before. nil for a receiver that tells every block.
func (s *sender) ask(sd *sendDisk, blocks []int64) *[]Extent {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	if blocks == nil || !s.asks || sd.askedAll {
		if !sd.askedAll {
			sd.askedAll, sd.owed = true, sd.n
		}
		return nil
	}
	var set bitset
	for _, b := range blocks {
		set.set(b)
	}
	want := append([]Extent{}, without(set.areas(sd.bs, sinceMost), sd.asked)...) // never nil: that asks for all
	sd.asked = normExtents(append(append([]Extent(nil), sd.asked...), want...), sd.n*sd.bs)
	sd.owed += blocksIn(want, sd.bs)
	return &want
}

// So much of a disk the new VM is asked for ahead of the copy at the least, in bytes and
// in blocks (it tells 64 at a time). It is asked for twice as much when half of that was
// compared within aheadTime, and else for half as much. (Variables for the tests.)
var (
	aheadBytes, aheadBlocks int64 = 256 << 20, 256
	aheadTime                     = time.Second
)

const aheadMost = 1 << 20 // blocks: their hashes take 16 MiB

// piece notes that block b is compared next, and gives the areas whose hashes are asked
// for now. nil: enough was asked for, or every block at once.
//
// The new VM reads what its disk holds as fast as it can, however far the copy has got.
// Of a disk that may have to wait (sideRun) it is asked for a piece at a time. Else it
// would go on reading through the whole of that disk, beside the one that is compared
// meanwhile, which got half of what it could. Where nothing has to be read on either side
// (free space, what an earlier try delivered) the copy would wait for each answer: there
// the pieces grow.
func (s *sender) piece(sd *sendDisk, b int64, now time.Time) *[]Extent {
	if !s.disks.pieces {
		return nil
	}
	sd.mu.Lock()
	defer sd.mu.Unlock()
	if sd.askedAll || sd.askedTo-b > sd.ahead/2 {
		return nil
	}
	if now.Sub(sd.askedAt) >= aheadTime {
		sd.ahead /= 2
	} else if sd.ahead < aheadMost {
		sd.ahead *= 2
	}
	for _, least := range []int64{aheadBytes / sd.bs, aheadBlocks} {
		if sd.ahead < least {
			sd.ahead = least
		}
	}
	if sd.askedAt = now; sd.askedTo < b+sd.ahead {
		sd.askedTo = b + sd.ahead
	}
	if sd.askedTo >= sd.n {
		sd.askedTo, sd.askedAll = sd.n, true
	}
	want := without([]Extent{{0, sd.askedTo * sd.bs}}, sd.asked)
	if len(want) == 0 {
		return nil
	}
	sd.asked = normExtents(append(sd.asked[:len(sd.asked):len(sd.asked)], want...), sd.n*sd.bs)
	sd.owed += blocksIn(want, sd.bs)
	return &want
}

// askAhead asks for the next piece when block b comes near the end of the last one.
func (s *sender) askAhead(sd *sendDisk, b int64) error {
	want := s.piece(sd, b, time.Now())
	if want == nil {
		return nil
	}
	return s.c.WriteJSON(Msg{Op: "hashes", Disk: sd.idx, Want: want, Ahead: true})
}

// blocksIn: how many blocks these areas are, all of them whole blocks.
func blocksIn(l []Extent, bs int64) (n int64) {
	for _, e := range l {
		n += e.Length / bs
	}
	return n
}

// askRest asks for the hashes of every block that was not asked for yet.
func (s *sender) askRest(sd *sendDisk) error {
	if s.disks.pieces {
		return nil // as the copy gets on (askAhead)
	}
	sd.mu.Lock()
	all := sd.askedAll
	want := without([]Extent{{0, sd.n * sd.bs}}, sd.asked)
	if sd.asked = nil; !all {
		sd.askedAll, sd.owed = true, sd.owed+blocksIn(want, sd.bs)
	}
	sd.mu.Unlock()
	if all || len(want) == 0 {
		return nil
	}
	return s.c.WriteJSON(Msg{Op: "hashes", Disk: sd.idx, Want: &want})
}

// without: the parts of a that are not in b, both sorted and merged.
func without(a, b []Extent) (out []Extent) {
	i := 0
	for _, e := range a {
		off, end := e.Offset, e.Offset+e.Length
		for i < len(b) && b[i].Offset+b[i].Length <= off {
			i++
		}
		for k := i; k < len(b) && b[k].Offset < end; k++ {
			if b[k].Offset > off {
				out = append(out, Extent{off, b[k].Offset - off})
			}
			off = b[k].Offset + b[k].Length
		}
		if off < end {
			out = append(out, Extent{off, end - off})
		}
	}
	return out
}

// sentHash records that block b was sent with hash h: the destination
// holds that once the frame is written (the receiver applies frames of one
// block in arrival order).
func (sd *sendDisk) sentHash(b int64, h proto.Hash) {
	sd.mu.Lock()
	*sd.dst.at(b) = h
	sd.mu.Unlock()
}

// countSent counts block b as sent, once in a pass.
func (sd *sendDisk) countSent(b int64, zero bool) {
	sd.mu.Lock()
	first := sd.wasSent.set(b)
	if zero {
		sd.zeros.set(b)
	} else {
		sd.zeros.clear(b)
	}
	sd.mu.Unlock()
	switch {
	case !first:
	case zero:
		add(&sd.stats.ZeroBlocks, 1)
	default:
		add(&sd.stats.SentBlocks, 1)
	}
}

func (sd *sendDisk) sentBefore(b int64) bool {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	return sd.wasSent.has(b)
}

// readPlace fills p from off, a place in block b. bad: what of it cannot be
// read, with zeros in p; counted and said, but for a check block.
func (s *sender) readPlace(sd *sendDisk, b int64, p []byte, off int64) (bad []int64, err error) {
	bad, err = sd.readTurns(p, off)
	if len(bad) > 0 {
		// The place, or the whole source (readagain.go)?
		t0 := time.Now()
		bad, err = s.readAgain(sd, p, off, bad)
		add(&sd.tRead, int64(time.Since(t0)))
	}
	add(&sd.readBytes, int64(len(p)))
	if err != nil {
		return nil, err
	}
	if len(bad) == 0 {
		atomic.StoreInt64(&sd.lastGood, off+1)
	} else if !sd.checking {
		at := b * int64(s.bs)
		add(&sd.stats.ReadErrors, int64(len(bad)))
		sd.badMu.Lock()
		sd.noteUnread(at, sd.lenOf(b))
		note := len(sd.bad) < 5
		if note {
			sd.bad = append(sd.bad, bad[0])
		}
		sd.badMu.Unlock()
		if note {
			sd.span.Event(trace.Warn, fmt.Sprintf("unreadable source range in block at offset %d (first bad 4 KiB at %d); it is sent as zeros", at, bad[0]),
				map[string]interface{}{"disk": sd.idx, "block_offset": at, "bad_offset": bad[0], "bad_pieces": len(bad)})
		}
	}
	if len(sd.free) > 0 {
		// Partly in free space: the free bytes count as zeros
		// (FreeSpaceHinter), on this side and, once sent, on the other.
		zeroFree(p, sd.free, off)
	}
	return bad, nil
}

// willRead: block reads block b from the source, as far as can be told
// before the destination's hashes are here. Only such blocks are announced
// to a source that fetches ahead (Prefetcher): one that nobody comes for
// keeps its place in memory, and a few of them stop the fetching. The rare
// others (a check of the list of unused areas; a block that was on its way
// when the connection broke) are read when their turn comes.
func (s *sender) willRead(sd *sendDisk, b int64, alloc []Extent, haveAlloc bool) bool {
	off, ln := b*int64(s.bs), int64(s.bs)
	if off+ln > sd.size {
		ln = sd.size - off
	}
	if s.o.Seen != nil {
		if _, ok := s.o.Seen.get(sd.idx, sd.size, b); ok {
			return false
		}
	}
	return !(len(sd.free) > 0 && coveredBy(sd.free, off, ln)) && !(haveAlloc && !s.o.AuditAlloc && !overlaps(alloc, off, ln))
}

// block reads, compares and, when it differs from the destination's, sends
// block b. differs reports whether it was sent and that says something about
// the source's record: a block with an unreadable place differs by the zeros,
// and one that may hold freed space differs without a write (freeUnknown).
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
			bad, rerr := sd.readTurns(p, off)
			add(&sd.readBytes, int64(len(p)))
			if rerr != nil {
				return false, rerr
			}
			add(&sd.allocChecked, 1)
			if len(bad) == 0 && !IsZero(p) {
				return false, &AllocWrongError{Disk: sd.idx, Offset: off}
			}
			wasRead = len(bad) == 0
		}
	} else {
		bad, rerr := s.readPlace(sd, b, p, off)
		if rerr != nil {
			return false, rerr
		}
		if clean = len(bad) == 0; !clean && sd.checking {
			// It tests nothing, and nothing is missing: by the record it was
			// not written since the last copy, which could read it. The new VM
			// keeps what that one brought, and gets no zeros over it.
			add(&sd.scan, ln)
			sd.badMu.Lock()
			sd.badChecks++
			note := sd.badChecks <= 5
			sd.badMu.Unlock()
			if note {
				sd.span.Event(trace.Info, fmt.Sprintf("the check block at offset %d can no longer be read (first bad 4 KiB at %d): the new VM keeps what an earlier copy brought there", off, bad[0]),
					map[string]interface{}{"disk": sd.idx, "block_offset": off, "bad_offset": bad[0], "bad_pieces": len(bad)})
			}
			return false, nil
		}
		if zero = IsZero(p); !zero {
			sd.pace.Holds(off)
		}
		if unused && len(bad) == 0 && !zero {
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
		if !sd.sentBefore(b) {
			add(&sd.stats.Unchanged, 1)
			if s.o.Seen.hadParts(sd.idx, b) {
				add(&sd.stats.Resumed, 1)
			}
		}
		return false, nil
	}
	// One frame per block and pass: what the destination will hold is now
	// this block (a later look at the same block in this pass compares
	// with it, and sends again only when the source changed meanwhile).
	sd.sentHash(b, h)
	hdr := proto.DataHeader{Disk: uint16(sd.idx), Offset: uint64(off), RawLen: uint32(ln), Hash: h}
	clean = clean && !sd.freeUnknown(p, zero, off)
	if clean && sd.haveNamed && !hasBlock(sd.named, b) && !hasBlock(sd.unreadWas, b) && !overlaps(sd.earlier, off, ln) && !sd.touchesFree(b, int64(s.bs)) && !sd.touchesLive(b, int64(s.bs)) {
		// Evidence against the record, should this copy not end: kept on
		// both sides (since.go).
		s.o.Seen.noteOutside(sd.idx, off)
		if s.marks {
			hdr.Flags = proto.FlagOutside
		}
	}
	sd.countSent(b, zero)
	return clean, s.put(sd, &hdr, p, zero, zw, zbuf)
}

// put sends one frame, compressed where that pays.
func (s *sender) put(sd *sendDisk, hdr *proto.DataHeader, p []byte, zero bool, zw *flate.Writer, zbuf *bytes.Buffer) error {
	if zero {
		hdr.Flags |= proto.FlagZero
		return s.c.WriteData(hdr, nil)
	}
	payload := p
	t3 := time.Now()
	if zw != nil {
		zbuf.Reset()
		zw.Reset(zbuf)
		if _, err := zw.Write(p); err == nil && zw.Close() == nil && zbuf.Len() < len(p)-len(p)/16 {
			payload = zbuf.Bytes()
			hdr.Flags |= proto.FlagDeflate
		}
	}
	t4 := time.Now()
	add(&sd.tPack, int64(t4.Sub(t3)))
	add(&sd.stats.SentBytes, int64(len(p)))
	add(&sd.stats.WireBytes, int64(len(payload)))
	turn := s.c.LineShare().Turn
	err := s.c.WriteData(hdr, payload)
	took := time.Since(t4)
	add(&sd.tSend, int64(took))
	// One worker writes at a time, so what a write waited meanwhile this one did too.
	if held := s.c.LineShare().Turn - turn; held < took {
		took = held
	}
	add(&sd.tHeld, int64(took))
	return err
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
	return fmt.Sprintf("the source could not be read at %s: %v (nothing was replaced by zeros, and what was copied is kept)", human(e.Offset), e.Err)
}
func (e *SourceReadError) Unwrap() error { return e.Err }

// readsOnly: a pass over the whole disk reads these areas (all of it when the source did
// not say), but none of the whole blocks that a file system has free. For readLeft.
func (sd *sendDisk) readsOnly(alloc []Extent, said bool, bs int64) {
	if !said {
		alloc = []Extent{{Length: sd.size}}
	}
	idle := blocksInside(sd.free, bs, sd.size)
	sd.mu.Lock()
	sd.skip, sd.idle, sd.haveSkip = SubtractExtents(normExtents(alloc, sd.size), idle), idle, true
	sd.mu.Unlock()
}

// readLeft: the bytes of disk sd a whole-disk pass still reads from offset
// from on: what holds data, and the share of the rest that is read to check
// the source's word. ok is false when the pass skips nothing.
func (s *sender) readLeft(sd *sendDisk, from int64) (int64, bool) {
	sd.mu.Lock()
	ext, idle, have := sd.skip, sd.idle, sd.haveSkip
	sd.mu.Unlock()
	if !have || from >= sd.size {
		return 0, false
	}
	data := overlapBytes(ext, from, sd.size-from)
	every := int64(allocCheckEvery)
	if s.o.Rehash || s.o.Audit {
		every = allocCheckVerify
	}
	rest := sd.size - from - data - overlapBytes(idle, from, sd.size-from)
	if rest < 0 {
		rest = 0
	}
	return data + rest/every, true
}

// planReads: what each disk after the first will be read of, for the time
// left. A disk that is compared in full is asked now which of its areas hold
// data, and not only at its own turn: with the full size of the disks to come
// the time left of a machine with several thin disks was up to six times too
// long. The sources keep that answer, so nothing is asked twice; what is
// passed over is still decided when the disk's turn comes. A disk of a running
// system says how much of it is free (DiskInfo.Free), and where only at its turn.
func (s *sender) planReads(disks []SourceDisk, plans []int64, deltas []*[]Extent) {
	s.reads = append([]int64(nil), plans...)
	for i, d := range disks {
		if i == 0 || deltas[i] != nil || s.unchanged.Load() || s.o.AuditAlloc {
			continue
		}
		sd := &sendDisk{idx: i, size: d.Info().Size}
		var alloc []Extent
		said := false
		if h, ok := d.(AllocHinter); ok {
			alloc, said = h.Allocated()
		}
		if h, ok := d.(FullAllocHinter); ok && !said {
			alloc, said = h.AllocatedForFull()
		}
		s.learnFree(sd)
		if said || len(sd.free) > 0 {
			sd.readsOnly(alloc, said, int64(s.bs))
			s.reads[i], _ = s.readLeft(sd, 0)
		} else if free := d.Info().Free; free > 0 && free <= sd.size {
			s.reads[i] = sd.size - free
		}
	}
}

// leftOn: what is still read of a disk that was begun. less: of some of it the source
// is not asked.
func (s *sender) leftOn(sd *sendDisk) (left int64, less bool) {
	sc := get(&sd.scan)
	if left, less = s.readLeft(sd, sc); !less {
		left = get(&sd.plan) - sc // read as planned
	}
	return left, less
}

// leftOf: what the pass still has to read of these disks (Progress.ReadLeft), 0: as much
// as it has to compare; and of the one with the most.
func (s *sender) leftOf(disks []*sendDisk) (left, longest int64) {
	less := false
	for _, sd := range disks {
		var n int64
		is := false
		switch at, begun := sd.state(); {
		case begun && at == sideEnds:
		case begun:
			n, is = s.leftOn(sd)
		case sd.idx < len(s.reads):
			n = s.reads[sd.idx]
			is = n < get(&sd.plan)
		}
		if left, less = left+n, less || is; n > longest {
			longest = n
		}
	}
	if !less {
		left = 0
	}
	return left, longest
}

func overlaps(ext []Extent, off, ln int64) bool {
	i := sort.Search(len(ext), func(i int) bool { return ext[i].Offset+ext[i].Length > off })
	return i < len(ext) && ext[i].Offset < off+ln
}

// estimatePlan: the bytes sd will be compared over in this pass, before it
// starts.
func (s *sender) estimatePlan(sd *sendDisk) int64 {
	if !s.byRecord(sd) {
		return sd.size
	}
	written := blocksOf(sd.delta, sd.bs, sd.n)
	_, parts := s.split(sd, written, nil, false)
	n, _ := sd.readFor(written, parts)
	if n += s.blocksBytes(sd, int64(s.tests)); n > sd.size {
		return sd.size
	}
	return n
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

// progress reports on these disks, of so many in this pass, after done bytes were
// compared: every other second, at the end of each (ended), and at the end of all.
func (s *sender) progress(group []*sendDisk, disks int, done int64) (ended func(sd *sendDisk), stop func()) {
	if s.o.Progress == nil && s.o.Trace == nil {
		return func(*sendDisk) {}, func() {}
	}
	over, said := make(chan *sendDisk), make(chan struct{})
	named := group[0]                            // the first that is read
	last, before := together(nil), together(nil) // all that was counted: up to the last report, and before this one was named
	report := func(first *sendDisk) {            // the first that is copied is the one named, or this one
		all := together(group)
		if atomic.LoadInt32(&s.disks.trial) == 0 {
			s.tuneLink(all)
		}
		effort := s.tune(all)
		tuning := int32(0)
		if s.tuneTrial || s.link.Trying() {
			tuning = 1
		}
		atomic.StoreInt32(&s.tuning, tuning)
		if !s.o.Compress {
			effort = 0
		}
		atOnce, through := 0, group[0].idx
		for i := len(group) - 1; i >= 0; i-- {
			sd := group[i]
			select {
			case <-sd.over:
				through++
				continue
			default:
			}
			at, _ := sd.state()
			if at == sideWaits || !sd.say() {
				continue
			}
			if first = sd; at != sideEnds {
				atOnce++
			}
		}
		if atOnce == 0 {
			atOnce = 1
		}
		if s.o.Progress == nil {
			s.linkTold.use(s.c.LineShare(), 0, 0, time.Now(), s.o.Trace)
			return
		}
		if first != named {
			named, before = first, last
		}
		last = all
		left, longest := s.leftOf(group)
		if len(group) < 2 {
			longest = 0
		}
		s.o.Progress(Progress{Disk: named.idx, Disks: disks, DiskSize: named.size, Scanned: get(&named.scan), ReadLeft: left,
			AtOnce: atOnce, Through: through, Longest: longest,
			SentBytes: s.sentDone + all.stats.SentBytes, WireBytes: s.wireDone + all.stats.WireBytes,
			TotalSize: get(&s.planTotal), TotalDone: done + all.scan, Phase: "syncing", ReadErrors: all.stats.ReadErrors,
			ReadMS: (all.tRead - before.tRead) / 1e6, TurnMS: (all.tTurn - before.tTurn) / 1e6, WaitMS: (all.tWait - before.tWait) / 1e6,
			PackMS: (all.tPack - before.tPack) / 1e6, SendMS: (all.tSend - before.tSend) / 1e6, ReadBytes: all.readBytes - before.readBytes,
			Link: s.linkTold.use(s.c.LineShare(), (all.tHeld-before.tHeld)/1e6, s.now.reads.heldFor(time.Now()), time.Now(), s.o.Trace), Mode: s.o.Mode, Secure: s.c.Security(), Effort: effort})
	}
	go func() {
		defer close(said)
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				report(named)
			case sd := <-over:
				if sd == nil {
					report(named)
					return
				}
				report(sd)
				said <- struct{}{}
			}
		}
	}()
	return func(sd *sendDisk) { over <- sd; <-said }, func() { over <- nil; <-said }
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
	case l.seal(disks) == "" || seal != l.seal(disks):
		return "the new VM's disks are not sealed as the last good copy left them (a copy since then wrote to them, or they were changed): what the source recorded as written since then would not be enough"
	case l.BlockSize != bs:
		return fmt.Sprintf("the last copy used blocks of %s, this one %s", human(int64(l.BlockSize)), human(int64(bs)))
	case len(l.Tokens) != disks || len(l.Sizes) != disks:
		return fmt.Sprintf("the last copy read %d disk(s), this one reads %d", len(l.Sizes), disks)
	case !l.leftOutStands(o.Free):
		return "the last copy did not read what was free on the disks of this machine, which was off, and by now something else is free on them, or it cannot be told (the machine runs)"
	}
	return ""
}
