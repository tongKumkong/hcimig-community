// Package transfer moves disks from a source to a destination by comparing
// block hashes. There is no changed-block driver: the receiver tells the
// sender what it already has, the sender reads its disk, and only blocks that
// differ travel. The first pass, every later pass and a resumed pass after a
// broken connection are all the same operation.
package transfer

import (
	"bytes"
	"io"
	"sync/atomic"
	"time"
	"unsafe"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
)

// DefaultBlockSize is the unit of comparison and transfer.
const DefaultBlockSize = 1 << 20

// Keep-alive of a session (when both ends support it): a ping every
// PingEvery, and a connection that makes no progress for PingIdle is dead.
var (
	PingEvery = 15 * time.Second
	PingIdle  = 60 * time.Second
)

// Msg is every control message of a session. Op selects the meaning.
type Msg struct {
	Op    string `json:"op"`
	Error string `json:"error,omitempty"`

	// hello / hello_ok
	Version   int                `json:"version,omitempty"`
	Machine   *inventory.Machine `json:"machine,omitempty"`
	BlockSize int                `json:"block_size,omitempty"`
	Targets   []TargetInfo       `json:"targets,omitempty"`
	Pass      int                `json:"pass,omitempty"` // pass number for the receiver's trail (optional)
	// Ping (hello and hello_ok): this end sends and accepts keep-alive
	// frames; both must say so before either starts.
	Ping bool `json:"ping,omitempty"`
	// ResumeFinal (hello, with Final): this session repeats a final pass
	// whose connection broke. If the receiver already adapted the guest for
	// it, it answers hello_ok with AlreadyFinal (and OK/Log of that run)
	// instead of receiving the disks again: the adaptation never runs twice.
	ResumeFinal  bool `json:"resume_final,omitempty"`
	AlreadyFinal bool `json:"already_final,omitempty"`
	// FinalID (hello, with Final): the one final pass (cutover) this
	// session belongs to, made by the manager and kept for its retries. A
	// receiver answers AlreadyFinal only for the same id; an answer of
	// another final pass (an earlier cutover that did not finish) is never
	// handed out, and a session without an id never gets one.
	FinalID string `json:"final_id,omitempty"`

	// disk_begin / disk_ready / disk_end / disk_ack
	Disk   int        `json:"disk"`
	Size   int64      `json:"size,omitempty"`
	Rehash bool       `json:"rehash,omitempty"`
	Stats  *DiskStats `json:"stats,omitempty"`
	// Diffs (disk_begin, release 143): the receiver reads what a block held
	// before it writes it and keeps which 4 KiB pieces differed, and answers
	// for the blocks the sender names as missed by the record (disk_end's
	// Stats.MissedAt) in disk_ack's Stats.MissedDiffs. A compare-everything
	// copy asks it. An older receiver ignores the field and answers nothing.
	Diffs bool `json:"diffs,omitempty"`

	// finish / done
	Final   bool              `json:"final,omitempty"`
	Options map[string]string `json:"options,omitempty"`
	OK      bool              `json:"ok,omitempty"`
	Log     string            `json:"log,omitempty"`

	// Seal (hello_ok, done): see PassMemo.
	Seal string `json:"seal,omitempty"`
}

// LookOption: a finish of a pass that is not final carries this option set
// to "1" when the manager wants to know what the copied system is used for
// (inventory/roles.go). The receiver then looks at the disks after it has
// answered the pass (Receiver.Look) and says what it found in its status
// (Status.Guest). A receiver that does not know the option ignores it.
const LookOption = "look"

// TargetInfo tells the sender where each source disk lands.
type TargetInfo struct {
	Disk   int    `json:"disk"`
	Device string `json:"device"`
	Size   int64  `json:"size"`
}

// DiskStats summarizes one disk of one pass.
type DiskStats struct {
	// The 64-bit counters come first, together: some are changed with
	// sync/atomic, which a 32-bit program can do only on an 8-byte boundary
	// (align32).
	Size        int64 `json:"size"`
	Blocks      int64 `json:"blocks"`
	Unchanged   int64 `json:"unchanged"`   // blocks identical on both sides
	SentBlocks  int64 `json:"sent_blocks"` // blocks with data
	ZeroBlocks  int64 `json:"zero_blocks"` // blocks sent as "all zero"
	SentBytes   int64 `json:"sent_bytes"`  // raw bytes of sent blocks
	WireBytes   int64 `json:"wire_bytes"`  // bytes after compression
	ReadErrors  int64 `json:"read_errors"` // unreadable source ranges (zero-filled)
	Unallocated int64 `json:"unallocated"` // blocks the source says are unused (zeros on its word, but for UnusedRead)
	// UnusedRead: of those, read and checked all the same (a sample: one
	// in 64, one in 8 in a copy that compares everything).
	UnusedRead int64 `json:"unused_read"`
	// FSFree: blocks that lie wholly in space the file system on the source
	// calls free (FreeSpaceHinter): not read, compared as zeros, and zeroed on
	// the destination where it holds anything else. Not a part of
	// Unallocated: no sample is read and nothing is distrusted (their content
	// does not matter, it is not said to be zeros).
	FSFree int64 `json:"fs_free,omitempty"`
	// FSFiles: blocks not read for the same reason that hold bytes of files
	// whose content does not matter, such as a page file or a hibernation
	// file (FreeFileHinter); the rest of such a block is free space. Not a
	// part of FSFree: FSFree+FSFiles are all the blocks not read for the
	// file system's sake.
	FSFiles int64 `json:"fs_files,omitempty"`
	NotRead int64 `json:"not_read"` // blocks not read again: the source has not changed since the last pass
	// Written: blocks the source platform reported as written since the last
	// pass (ChangeTracker); only those and the check blocks were read. Set
	// together with NotRead; 0 with NotRead > 0 means "nothing written".
	Written int64 `json:"written,omitempty"`
	// Named: the bytes the source platform named as written (the sum of its
	// areas); Written counts the whole blocks that hold them, which were
	// read. Two figures of one thing: said together, never one for the
	// other (the lab, release 144: "45.4 MiB ... written" from the reader
	// and "340.0 MiB were written" in the pass's line).
	Named int64 `json:"named,omitempty"`
	// Resumed: blocks an earlier attempt of this pass had read and
	// delivered before its connection broke; not read again (Seen).
	Resumed int64 `json:"resumed,omitempty"`
	// Sampled: blocks outside what the source's record reported that were
	// compared to test it (fixed check blocks and SendOptions.Sample).
	Sampled int64 `json:"sampled,omitempty"`
	// RecordMissed: blocks that differed although the source's record did
	// not report them as written (or said nothing changed): the record is
	// wrong. They were sent, so the copy is complete.
	RecordMissed int64 `json:"record_missed,omitempty"`
	// WrittenDuring: blocks of a running source that differed outside the
	// old record but were written while this copy ran, as the record says
	// when asked again after the disk was read (DuringTracker). Sent; not a
	// fault of the record.
	WrittenDuring int64 `json:"written_during,omitempty"`
	// AllocWrong: blocks the source platform's list called unused that held
	// data, counted once the list had been caught (SendOptions.AuditAlloc).
	AllocWrong   int64 `json:"alloc_wrong,omitempty"`
	WriteErrors  int64 `json:"write_errors"`  // filled in by the receiver
	WrittenBytes int64 `json:"written_bytes"` // filled in by the receiver
	// Filled in by the receiver: where its time went while this disk was
	// open, in milliseconds. RecvIdleMS: waiting for the sender (nothing
	// arrived: the sender was reading, comparing, or the network is the slow
	// side). WriteQueueMS: a received block had to wait for a free writer
	// (the destination's disk is the slow side). WriteMS: unpacking and
	// writing, added up over the writers, and the final flush to disk.
	RecvIdleMS   int64 `json:"recv_idle_ms,omitempty"`
	WriteQueueMS int64 `json:"write_queue_ms,omitempty"`
	WriteMS      int64 `json:"write_ms,omitempty"`

	Disk int `json:"disk"`
	// Audited: every block was compared while the record was asked
	// (SendOptions.Audit).
	Audited bool `json:"audited,omitempty"`
	// MissedAt: the byte offsets of the first of the blocks of RecordMissed
	// (at most 16).
	MissedAt []int64 `json:"missed_at,omitempty"`
	// MissedDiffs (filled in by a receiver from release 143 when the
	// sender asked it to, DiskBegin.Diffs): for each block of MissedAt
	// whose old content it read before the repair overwrote it, which 4 KiB
	// pieces of it differed. An older receiver leaves it out.
	MissedDiffs []BlockDiff `json:"missed_diffs,omitempty"`
	// MissedWhere: the same in words, with the owner of each differing
	// piece as the source names it (PlaceOwnerNamer): for the record
	// (source.record-missed). Set by the sender.
	MissedWhere []string `json:"missed_where,omitempty"`
	// CheckPending: check blocks that differed outside the record on a
	// running source, decided at the next pass (PassMemo.Pending).
	CheckPending []int64 `json:"check_pending,omitempty"`
	// RecordAreas: how many areas the record reported (-1: it said nothing
	// changed).
	RecordAreas int `json:"record_areas,omitempty"`
	// RecordUnanswered: the source platform was asked what was written
	// since the last pass and could not say (its words): the whole disk was
	// compared. RecordDead: it cannot say so from this pass's own point
	// either (ChangeProber), so the next pass will meet the same.
	RecordUnanswered string `json:"record_unanswered,omitempty"`
	RecordDead       string `json:"record_dead,omitempty"`
}

// Progress is reported periodically by both ends.
type Progress struct {
	Disk       int    `json:"disk"`
	Disks      int    `json:"disks"`
	DiskSize   int64  `json:"disk_size"`
	Scanned    int64  `json:"scanned"`    // bytes compared so far on this disk
	SentBytes  int64  `json:"sent_bytes"` // raw bytes sent, all disks so far (as TotalDone)
	WireBytes  int64  `json:"wire_bytes"`
	TotalSize  int64  `json:"total_size"` // all disks
	TotalDone  int64  `json:"total_done"` // bytes compared, all disks
	Phase      string `json:"phase"`      // hashing | syncing | finalizing | done
	ReadErrors int64  `json:"read_errors"`
	// Where the sending side's time went on this disk so far, in
	// milliseconds added up over its workers: reading the source, waiting
	// for the destination to say what it already has, hashing and
	// compressing, and writing to the connection (which also waits when
	// the network or the destination's disk is the slow side). The largest
	// one is what limits the copy.
	ReadMS int64 `json:"read_ms,omitempty"`
	// ReadBytes: what was actually read from the source on this disk so
	// far (areas that are skipped are compared without a read). With
	// ReadMS it says how fast the source answers; the manager uses the two
	// to find how many copies a platform host takes at once.
	ReadBytes int64 `json:"read_bytes,omitempty"`
	// ReadLeft: on a pass that reads whole disks but skips the areas the
	// source platform says were never written, the bytes it still has to
	// read (0: not such a pass). The time left follows from it and the
	// read speed, not from the disk size (a site, 2026-12-09: "2 h 31 min
	// left" for a first copy that took 10 minutes).
	ReadLeft int64 `json:"read_left,omitempty"`
	WaitMS   int64 `json:"wait_ms,omitempty"`
	PackMS   int64 `json:"pack_ms,omitempty"`
	SendMS   int64 `json:"send_ms,omitempty"`
	// Mode: "direct" (straight to the new VM) or "relay" (through the
	// manager). Secure: how the connection is protected ("TLS 1.3").
	Mode   string `json:"mode,omitempty"`
	Secure string `json:"secure,omitempty"`
	// Effort: the compression effort in use (1 light, 6 or 9 while sending
	// is the slow part; 0 when blocks are not compressed).
	Effort int `json:"effort,omitempty"`
}

// Limit names the stage that took most of the sending side's time, or ""
// when there is too little to judge: "read" (the source), "wait" (the
// destination reading its own disk), "pack" (hashing and compressing: the
// sending machine's CPU) or "send" (the network or the destination writing).
func (p Progress) Limit() string {
	total := p.ReadMS + p.WaitMS + p.PackMS + p.SendMS
	if total < 5000 {
		return ""
	}
	best, name := int64(0), ""
	for _, x := range []struct {
		n string
		v int64
	}{{"read", p.ReadMS}, {"wait", p.WaitMS}, {"pack", p.PackMS}, {"send", p.SendMS}} {
		if x.v > best {
			best, name = x.v, x.n
		}
	}
	if best*100 < total*40 {
		return "" // nothing stands out
	}
	return name
}

// Extent is a byte range of a disk.
type Extent struct {
	Offset int64
	Length int64
}

// SourceDisk is one disk the sender reads. ReadAt must be safe for
// concurrent use and must accept buffers from AlignedBuf.
type SourceDisk interface {
	Info() inventory.Disk
	ReadAt(p []byte, off int64) (int, error)
}

// AllocHinter is optionally implemented by a SourceDisk that knows which
// ranges hold data (for example VMware changed-block tracking). Everything
// outside the returned extents is treated as zeros without being read.
// A nil slice with ok=false means "no information, read everything".
type AllocHinter interface {
	Allocated() (extents []Extent, ok bool)
}

// FullAllocHinter is optionally implemented by a SourceDisk whose Allocated
// gives no answer for a pass that knows what changed (it would cost a call
// nobody needs). When such a pass reads the whole disk after all (a
// compare-everything copy before a cutover), the sender asks here, so the
// never-written areas are still not read. Same promise as AllocHinter.
type FullAllocHinter interface {
	AllocatedForFull() (extents []Extent, ok bool)
}

// FreeSpaceHinter is optionally implemented by a SourceDisk that knows which
// ranges the file system on it does not use (the free clusters of an NTFS
// volume, read from the same shadow copy as the data). It is a different
// promise from AllocHinter's: the content there is not zeros but irrelevant,
// so it is never sampled and a block that is not zero there proves nothing.
//
// What the sender makes of it (the same in every kind of pass: a first
// copy, a pass that reads only what was written, a compare-everything copy,
// the cutover):
//
//   - A block wholly inside the ranges is not read. It counts as a block of
//     zeros: when the destination holds anything else there, zeros are sent
//     (one small frame), so the new VM's free space ends up clean and a later
//     compare finds it equal (DiskStats.FSFree).
//   - A block partly inside them is read whole, and the bytes inside the
//     ranges are set to zero before it is hashed and sent. Its hash covers
//     the used bytes and zeros in place of the free ones, so data that VSS
//     does not keep stable in free clusters cannot make it look changed.
//   - A block that touches the ranges and differs from the destination is
//     sent, but it is not taken as evidence against a record of what was
//     written (a check block, RecordMissed): space freed since the last pass
//     (a deleted file) still holds the old data on the destination, which
//     was written nowhere. The check blocks of a pass that relies on a record
//     are moved off such blocks where possible (checksOffFree).
//
// FreeAreas returns sorted byte ranges of the disk; nil means none.
type FreeSpaceHinter interface {
	FreeAreas() []Extent
}

// FreeFileHinter is optionally implemented by a FreeSpaceHinter whose
// FreeAreas also hold files whose content does not matter and is not kept
// stable by the snapshot (a Windows page file or hibernation file read
// through a VSS shadow copy). FreeFileAreas names the part of FreeAreas
// that is such files, sorted; it changes nothing in how the areas are
// treated (they are FreeAreas, with every rule above) and is used only to
// tell the two apart in what is reported (DiskStats.FSFiles).
type FreeFileHinter interface {
	FreeFileAreas() []Extent
}

// BlockDiff says which 4 KiB pieces of one block differed between what the
// destination held and what the sender wrote there (DiskStats.MissedDiffs).
type BlockDiff struct {
	Offset int64 `json:"offset"` // the block's byte offset on the disk
	Pieces int   `json:"pieces"` // 4 KiB pieces that differed
	// At: the byte offsets on the disk of the first diffPiecesKept of them.
	At []int64 `json:"at,omitempty"`
	// WasZero: every differing piece held zeros on the destination before
	// (the new VM had nothing there; a piece the source never had in use
	// at an earlier copy, or one read as free).
	WasZero bool `json:"was_zero,omitempty"`
}

// diffPiece is the unit of a BlockDiff; diffPiecesKept how many offsets one
// keeps.
const (
	diffPiece      = 4096
	diffPiecesKept = 16
)

// blockDiff compares a block as the destination held it (old) with what is
// written there now (cur; nil: zeros), piece by piece.
func blockDiff(off int64, old, cur []byte) BlockDiff {
	d := BlockDiff{Offset: off, WasZero: true}
	n := len(old)
	if cur != nil && len(cur) < n {
		n = len(cur)
	}
	for p := 0; p < n; p += diffPiece {
		e := p + diffPiece
		if e > n {
			e = n
		}
		var same bool
		if cur == nil {
			same = allZero(old[p:e])
		} else {
			same = bytes.Equal(old[p:e], cur[p:e])
		}
		if same {
			continue
		}
		d.Pieces++
		if len(d.At) < diffPiecesKept {
			d.At = append(d.At, off+int64(p))
		}
		if d.WasZero && !allZero(old[p:e]) {
			d.WasZero = false
		}
	}
	if d.Pieces == 0 {
		d.WasZero = false
	}
	return d
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// PlaceOwnerNamer is optionally implemented by a SourceDisk that can say
// what holds each of the given byte places of the disk, one by one (on
// Windows: the cluster and the file stream of the NTFS shadow copy this
// pass reads). The sender asks it for the 4 KiB pieces a receiver found
// different in a block the record missed (MissedDiffs). One answer per
// place, "" when nothing is known. Like ClusterOwnerNamer it is a
// diagnosis: quick, never failing.
type PlaceOwnerNamer interface {
	PlaceOwners(offs []int64) []string
}

// LiveAreaHinter is optionally implemented by a SourceDisk of a running
// machine that reads some ranges as they lie on the disk while the rest
// comes from a snapshot (a Windows source: a FAT32 volume, the EFI system
// partition and the space outside every volume, beside volumes read from
// shadow copies). The record of written areas covers them like any other
// range and they are read as it says; but nothing holds them still, so a
// write after the pass's cut can be in what is read, and a disk may hand
// back other data there without a write (zeros after a trim). So a block
// that touches them and differs from the destination is sent, but it is
// never evidence against the record (as for FreeSpaceHinter), and check
// blocks are moved off them. LiveAreas returns sorted byte ranges of the
// disk; nil means none.
type LiveAreaHinter interface {
	LiveAreas() []Extent
}

// ClusterOwnerNamer is optionally implemented by a SourceDisk that can say
// which files hold given places of the disk in the state this pass reads
// (on Windows: asked of the NTFS shadow copy). The sender asks it when
// blocks differ although the source's record of written areas does not
// name them, so that the trail says where they lie: that is how a file
// whose content the snapshot does not keep stable is found on a system the
// tests never ran. offs are byte offsets of blocks of blockSize bytes, at
// most ownerLookups of them. The answer is the distinct names found, in
// any order; nil when nothing is known. It must not fail and must stay
// quick: it is a diagnosis, not a part of the copy.
type ClusterOwnerNamer interface {
	ClusterOwners(offs []int64, blockSize int64) []string
}

// Stater is optionally implemented by a SourceDisk that can name the state
// of its content: two passes that saw the same non-empty token read the
// same bytes (for example a powered-off VM whose disk file was not written
// in between). "" means "no such proof". See PassMemo.
type Stater interface {
	StateToken() string
}

// ChangeTracker is optionally implemented by a SourceDisk whose platform
// records which areas of the disk are written (VMware changed-block
// tracking). It is what keeps a later pass, and with it the cutover, short
// whatever the size of the disk: only the areas written since the last pass
// are read. See PassMemo.
type ChangeTracker interface {
	// ChangeToken names the state of the disk that this pass reads, for a
	// later pass to ask what was written since. "" means "not tracked".
	ChangeToken() string
	// ChangedSince returns the areas written between the state named by
	// token (an earlier pass's ChangeToken) and the state this pass reads.
	// An error means "not known": everything is compared.
	ChangedSince(token string) ([]Extent, error)
}

// ChangeAsker is optionally implemented by a ChangeTracker whose
// ChangedSince also lays out the pass's reading for its answer (VMware: the
// areas named become what the pass reads ahead). AskChangedSince only asks:
// for a question that is not "what does this pass read" (goOn).
type ChangeAsker interface {
	AskChangedSince(token string) ([]Extent, error)
}

// ChangeProber is optionally implemented by a ChangeTracker that can test
// its platform's record right now: ProbeChanges asks what was written since
// this pass's own token (the answer is "nothing"). An error means that the
// platform cannot read its record, so a later pass asking from this token
// will not be answered either; nil: it answered, or the test says nothing.
type ChangeProber interface {
	ProbeChanges() error
}

// LateChangeTracker is optionally implemented by a ChangeTracker whose
// platform can say what was written since an earlier pass's token although
// the state this pass reads has no token of its own. VMware: a powered-off
// VM is read without a snapshot, and only a snapshot carries a change id;
// the question "what was written since id X" is still answered for the
// disk as it stands. Without this the final copy of a cutover that shuts
// the source down first compared the whole disk (the lab, release 143:
// 60 GiB in 16 min 41 s with the source off).
//
// The pass then keeps the earlier token as its own: what was written since
// that older point covers what is written after this pass too, so a later
// pass asks from it and reads a little more, never less.
type LateChangeTracker interface {
	ChangeTracker
	// AnswersWithoutToken: ChangedSince answers although ChangeToken is "".
	AnswersWithoutToken() bool
}

// CacheDropper is optionally implemented by a TargetDisk whose reads may
// be served from a cache that another writer bypassed: the receiver writes
// the whole-disk device, the guest adaptation writes through partition
// devices and file systems. The receiver drops it after an adaptation and
// before it reads the disk again to hash it.
type CacheDropper interface {
	DropCache() error
}

// LiveReader is optionally implemented by a SourceDisk read while the
// machine runs (no snapshot of all of it): a check block may then differ
// because the guest wrote it after the pass's cut. Such a difference is
// decided at the next pass (PassMemo.Pending), not taken as a wrong record.
type LiveReader interface {
	ReadsLive() bool
}

// DuringTracker is optionally implemented by a live disk (LiveReader) whose
// record can say, after the disk was read, what the guest wrote since this
// pass's cut (ChangeToken). A compare-everything copy asks it once a disk
// is read: a differing block the old record did not name but this answer
// does was written while the copy ran, not missed by the record
// (DiskStats.WrittenDuring). An error: not known, the block counts as
// missed (round 11, L).
type DuringTracker interface {
	WrittenSinceCut() ([]Extent, error)
}

// Prefetcher is optionally implemented by a SourceDisk read over a network
// where one request is slow but several at once are not: it is told which
// blocks the copy reads next, in that order, so that it can fetch several
// at once (the check blocks of a pass that reads only what was written).
type Prefetcher interface {
	Prefetch(offsets []int64, n int64)
}

// StrictReader is optionally implemented by a SourceDisk that is read over a
// network (a hypervisor's API). A read that fails there is a broken
// connection or a busy server, not a damaged sector: the pass stops and is
// run again (what was delivered is kept), instead of zeros going to the
// destination in place of the data.
type StrictReader interface {
	ReadErrorsFatal() bool
}

// PassMemo is what the sender keeps of a pass that ended well, so that the
// next pass does not read a source again that cannot have changed (a
// cutover after the copy of a powered-off machine read all of it a second
// time and sent nothing). The next pass skips reading only when BOTH sides
// agree that nothing happened in between:
//
//   - the source: every disk gives the same non-empty state token as at the
//     start of the remembered pass (Stater), and
//   - the destination: it presents the seal it handed out when that pass
//     ended. The receiver drops its seal as soon as it writes a block or
//     adapts the guest, and loses it when it restarts.
//
// Even then the proof is checked: a few hundred blocks of each disk are
// read and compared anyway (unchangedCheck); one difference and the whole
// pass is compared as before.
//
// A source that did change, but whose platform recorded where
// (ChangeTracker), is treated the same way under the same two conditions:
// the areas written since the remembered pass are read and compared, the
// check blocks outside them are read to test the platform's answer, and
// nothing else is read.
//
// The memo is plain data: the manager keeps it with the job, so that a
// restart of the reading process (or of the manager) does not cost a full
// comparison at the next pass.
type PassMemo struct {
	Seal      string   `json:"seal"`
	BlockSize int      `json:"block_size"`
	Tokens    []string `json:"tokens"`
	Sizes     []int64  `json:"sizes"`
	// Changes: each disk's ChangeToken at that pass ("" = not tracked).
	Changes []string `json:"changes,omitempty"`
	// Pending: per disk, the offsets of check blocks that differed in that
	// pass although the record did not name them, on a source read while it
	// ran (no proof of its state): a write after the pass's cut, or a record
	// that missed one. They were sent. The next pass decides: its record
	// (what was written since that cut) must name them, else the record is
	// wrong and that pass compares everything before trusting it again.
	Pending [][]int64 `json:"pending,omitempty"`
}

// unchangedCheck is the number of blocks of each disk that are read and
// compared although source and destination both say nothing changed.
const unchangedCheck = 256

// TargetDisk is one disk the receiver writes.
type TargetDisk interface {
	Name() string
	Size() int64
	ReadAt(p []byte, off int64) (int, error)
	WriteAt(p []byte, off int64) (int, error)
	// Zero makes the range read back as zeros.
	Zero(off, n int64) error
	Sync() error
}

// AlignedBuf returns a buffer whose address is a multiple of 4096, as
// required for direct I/O on raw disks.
func AlignedBuf(n int) []byte {
	const align = 4096
	b := make([]byte, n+align)
	off := 0
	if r := int(uintptr(unsafe.Pointer(&b[0])) & (align - 1)); r != 0 {
		off = align - r
	}
	return b[off : off+n : off+n]
}

var zeroBlock = make([]byte, 8<<20)

// IsZero reports whether p contains only zero bytes.
// HoldsData looks at the start and the end of a disk, where partition
// tables, file systems, volume managers and RAID sets keep their marks, and
// says whether anything is written there. A new, empty virtual disk reads as
// zeros; a disk that was ever used does not. An unreadable disk counts as
// holding data: the question is asked before a disk is overwritten.
func HoldsData(d io.ReaderAt, size int64) bool {
	const head, tail = 2 << 20, 1 << 20
	look := func(off, n int64) bool {
		if n <= 0 {
			return false
		}
		buf := AlignedBuf(int(n))
		if _, err := d.ReadAt(buf, off); err != nil && err != io.EOF {
			return true
		}
		return !IsZero(buf)
	}
	h := int64(head)
	if h > size {
		h = size &^ 4095
	}
	if look(0, h) {
		return true
	}
	if size >= head+tail {
		return look((size-tail)&^4095, tail)
	}
	return false
}

func IsZero(p []byte) bool {
	for len(p) > 0 {
		n := len(p)
		if n > len(zeroBlock) {
			n = len(zeroBlock)
		}
		if !bytes.Equal(p[:n], zeroBlock[:n]) {
			return false
		}
		p = p[n:]
	}
	return true
}

// zeroHashes caches the hash of an all-zero block of a given length.
type zeroHashes struct {
	full    proto.Hash
	fullLen int
}

func newZeroHashes(blockSize int) *zeroHashes {
	return &zeroHashes{full: proto.HashBlock(make([]byte, blockSize)), fullLen: blockSize}
}

func (z *zeroHashes) of(n int) proto.Hash {
	if n == z.fullLen {
		return z.full
	}
	return proto.HashBlock(make([]byte, n))
}

func validBlockSize(bs int) bool {
	return bs >= 64<<10 && bs <= 8<<20 && bs&(bs-1) == 0
}

func add(p *int64, n int64) { atomic.AddInt64(p, n) }
func get(p *int64) int64    { return atomic.LoadInt64(p) }
