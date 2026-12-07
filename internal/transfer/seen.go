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
// Half of each hash is kept (16 bytes: 16 MiB per TiB of source at 1 MiB
// blocks).
type Seen struct {
	mu    sync.Mutex
	bs    int
	disks map[int]*seenDisk
}

type seenDisk struct {
	size int64
	have []uint64
	h    [][seenLen]byte
}

const seenLen = 16

// NewSeen returns an empty memory for one pass.
func NewSeen() *Seen { return &Seen{disks: map[int]*seenDisk{}} }

// fit makes the memory match this attempt's block size: hashes of another
// block size say nothing.
func (s *Seen) fit(bs int) {
	s.mu.Lock()
	if s.bs != bs {
		s.bs, s.disks = bs, map[int]*seenDisk{}
	}
	s.mu.Unlock()
}

// get returns what was remembered for block b of a disk of that size.
func (s *Seen) get(disk int, size, b int64) (h [seenLen]byte, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.disks[disk]
	if d == nil || d.size != size || b < 0 || b >= int64(len(d.h)) || d.have[b/64]&(1<<uint(b%64)) == 0 {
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

// same reports whether a remembered hash is the beginning of h.
func sameSeen(a [seenLen]byte, h proto.Hash) bool {
	for i := 0; i < seenLen; i++ {
		if a[i] != h[i] {
			return false
		}
	}
	return true
}
