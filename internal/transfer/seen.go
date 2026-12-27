package transfer

import (
	"sync"

	"hcimig/internal/proto"
)

// Seen remembers, for the length of one pass, the hash of every source
// block the pass has read. It exists for the pass that loses its connection
// half way: the sender connects again and starts the comparison from the
// first block, and without a memory it reads the whole source again only to
// find that the destination already has what was delivered (seen on the
// lab after a power loss: a 60 GiB source read again at the speed of its
// platform; on a 2 TB disk that is hours). With it, a block whose
// remembered hash equals the hash the destination holds now is not read
// again; a block that was on its way when the connection broke differs and
// is read and sent again as before.
//
// That is only right while the disks are the same opened disks: the caller
// makes one Seen per pass and gives it to every attempt of that pass. The
// content a pass delivers is then what its one reading saw, exactly as in a
// pass without an interruption; what the source writes later is the next
// pass's business either way.
//
// Half of each hash is kept (8 bytes: 8 MiB per TiB of source at 1 MiB
// blocks): two different contents of one place have the same half once in
// 18 million million million.
type Seen struct {
	mu    sync.Mutex
	bs    int
	disks map[int]*seenDisk
	// outside: per disk, the offsets of the blocks this pass sent although
	// the source's record did not name them (noteOutside).
	outside map[int]map[int64]bool
	// records: what this pass keeps of the source's records of writes
	// (judgeRecords), for a pass that goes on from it.
	records map[string]string
	// parts: per disk, the blocks this pass sent in parts (parts.go). A later
	// try compares them whole and finds them delivered.
	parts map[int]*bitset
	// lent: the disks of which blocks were taken over from a copy before this
	// one on the source's word that they are still the same (goOn), with what
	// that one had read in the blocks that test this word (readAgain).
	lent map[int]map[int64][seenLen]byte
}

type seenDisk struct {
	size int64
	have []uint64
	h    [][seenLen]byte
}

const seenLen = proto.HashSize / 2

func (d *seenDisk) has(b int64) bool {
	return b >= 0 && b < int64(len(d.h)) && d.have[b/64]&(1<<uint(b%64)) != 0
}

// NewSeen returns an empty memory for one pass.
func NewSeen() *Seen { return &Seen{disks: map[int]*seenDisk{}} }

// fit makes the memory match this attempt's block size: hashes of another
// block size say nothing.
func (s *Seen) fit(bs int) {
	s.mu.Lock()
	if s.bs != bs {
		s.bs, s.disks, s.outside, s.parts, s.lent = bs, map[int]*seenDisk{}, nil, nil, nil
	}
	s.mu.Unlock()
}

// get returns what was remembered for block b of a disk of that size.
func (s *Seen) get(disk int, size, b int64) (h [seenLen]byte, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.disks[disk]
	if d == nil || d.size != size || !d.has(b) {
		return h, false
	}
	return d.h[b], true
}

// put remembers the hash of block b of a disk of that size with n blocks.
func (s *Seen) put(disk int, size, n, b int64, hash proto.Hash) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.disks[disk]
	if d == nil || d.size != size || int64(len(d.h)) != n {
		d = &seenDisk{size: size, have: make([]uint64, (n+63)/64), h: make([][seenLen]byte, n)}
		s.disks[disk] = d
	}
	if b < 0 || b >= n {
		return
	}
	copy(d.h[b][:], hash[:seenLen])
	d.have[b/64] |= 1 << uint(b%64)
}

func (s *Seen) noteParts(disk int, b int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.parts == nil {
		s.parts = map[int]*bitset{}
	}
	if s.parts[disk] == nil {
		s.parts[disk] = &bitset{}
	}
	s.parts[disk].set(b)
	s.mu.Unlock()
}

func (s *Seen) hadParts(disk int, b int64) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.parts[disk] != nil && s.parts[disk].has(b)
}

// same reports whether a remembered hash is the beginning of h.
func sameSeen(a [seenLen]byte, h proto.Hash) bool {
	for i := 0; i < seenLen; i++ {
		if a[i] != h[i] {
			return false
		}
	}
	return true
}
