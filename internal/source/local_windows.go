//go:build windows

package source

// Windows source: physical drives are read raw. For consistency each NTFS/ReFS
// volume gets a VSS shadow copy (created through WMI, which every Windows
// since 7 / 2008 R2 ships) and the part of the disk that belongs to that
// volume is read from the shadow instead of the live disk. Partition tables,
// boot sectors and non-NTFS partitions come from the disk itself. No driver,
// no installer, no reboot.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/statedir"
	"hcimig/internal/transfer"
	"hcimig/internal/wintrack"
)

var (
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procFindFirstVolumeW      = kernel32.NewProc("FindFirstVolumeW")
	procFindNextVolumeW       = kernel32.NewProc("FindNextVolumeW")
	procFindVolumeClose       = kernel32.NewProc("FindVolumeClose")
	procGetDriveTypeW         = kernel32.NewProc("GetDriveTypeW")
	procGetVolumeInformationW = kernel32.NewProc("GetVolumeInformationW")
	procGlobalMemoryStatusEx  = kernel32.NewProc("GlobalMemoryStatusEx")
	procInstalledMemory       = kernel32.NewProc("GetPhysicallyInstalledSystemMemory")
	procGetFirmwareType       = kernel32.NewProc("GetFirmwareType")
	procGetVolumePathNamesW   = kernel32.NewProc("GetVolumePathNamesForVolumeNameW")
	procTbsiGetDeviceInfo     = syscall.NewLazyDLL("tbs.dll").NewProc("Tbsi_GetDeviceInfo")
)

const (
	ioctlDiskGetLengthInfo    = 0x0007405C
	ioctlDiskGetDriveGeometry = 0x000700A0 // _EX
	ioctlStorageQueryProperty = 0x002D1400
	ioctlVolumeGetDiskExtents = 0x00560000
	// IOCTL_VOLUME_PHYSICAL_TO_LOGICAL: where in a volume a byte of a
	// disk lies (Windows XP / Server 2003 and later).
	ioctlVolumePhysicalToLogical = 0x00560024
	fsctlAllowExtendedDasdIO     = 0x00090083
	fsctlGetNtfsVolumeData       = 0x00090064
	// FSCTL_GET_NTFS_FILE_RECORD: CTL_CODE(FILE_DEVICE_FILE_SYSTEM, 26,
	// METHOD_BUFFERED, FILE_ANY_ACCESS).
	fsctlGetNtfsFileRecord    = 0x00090068
	fsctlGetVolumeBitmap      = 0x0009006F
	fsctlGetRetrievalPointers = 0x00090073 // CTL_CODE(FILE_DEVICE_FILE_SYSTEM, 28, METHOD_NEITHER, FILE_ANY_ACCESS)
	// FSCTL_LOOKUP_STREAM_FROM_CLUSTER: CTL_CODE(FILE_DEVICE_FILE_SYSTEM,
	// 127, METHOD_BUFFERED, FILE_ANY_ACCESS), Windows 7 / 2008 R2 and
	// later. Until release 74 this was a wrong number (0x903F3), and the
	// first time the question was asked on a real Windows it answered
	// "Incorrect function" (the lab, 2026-12-06).
	fsctlLookupStreamFromClus = 0x000901FC
	fileReadAttributes        = 0x0080
	fileAttributeCompressed   = 0x0800
	fileFlagBackupSemantics   = 0x02000000
	fileFlagOpenReparsePoint  = 0x00200000
	fileAttributeSystem       = 0x0004
	fileAttributeDirectory    = 0x0010
	fileAttributeReparsePoint = 0x0400
	driveFixed                = 3
	mediaRemovable            = 11
	busTypeUSB                = 7
	busTypeFileBackedVirtual  = 15
	shareAll                  = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE
	readHandles               = 4
)

func openHandle(path string, access uint32) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	return syscall.CreateFile(p, access, shareAll, nil, syscall.OPEN_EXISTING, 0, 0)
}

func ioctl(h syscall.Handle, code uint32, in, out []byte) (uint32, error) {
	var n uint32
	var ip, op *byte
	if len(in) > 0 {
		ip = &in[0]
	}
	if len(out) > 0 {
		op = &out[0]
	}
	err := syscall.DeviceIoControl(h, code, ip, uint32(len(in)), op, uint32(len(out)), &n, nil)
	return n, err
}

func le32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}
func le64(b []byte) int64 {
	return int64(uint64(le32(b)) | uint64(le32(b[4:]))<<32)
}

func deviceLength(h syscall.Handle) (int64, error) {
	out := make([]byte, 8)
	if _, err := ioctl(h, ioctlDiskGetLengthInfo, nil, out); err != nil {
		return 0, err
	}
	return le64(out), nil
}

// handlePool lets several workers read the same device at once.
type handlePool struct {
	ch chan syscall.Handle
	hs []syscall.Handle
}

func newHandlePool(path string, n int) (*handlePool, error) {
	p := &handlePool{ch: make(chan syscall.Handle, n)}
	for i := 0; i < n; i++ {
		h, err := openHandle(path, syscall.GENERIC_READ)
		if err != nil {
			p.close()
			return nil, err
		}
		p.hs = append(p.hs, h)
		p.ch <- h
	}
	return p, nil
}

func (p *handlePool) close() {
	for _, h := range p.hs {
		syscall.CloseHandle(h)
	}
	p.hs = nil
}

// readAt reads at an absolute offset. Offset and length must be multiples of
// the sector size, as raw device I/O requires.
func (p *handlePool) readAt(b []byte, off int64) (int, error) {
	h := <-p.ch
	defer func() { p.ch <- h }()
	total := 0
	for total < len(b) {
		var done uint32
		o := syscall.Overlapped{Offset: uint32(off), OffsetHigh: uint32(off >> 32)}
		err := syscall.ReadFile(h, b[total:], &done, &o)
		total += int(done)
		off += int64(done)
		if err != nil {
			if err == syscall.ERROR_HANDLE_EOF {
				return total, io.EOF
			}
			return total, err
		}
		if done == 0 {
			return total, io.EOF
		}
	}
	return total, nil
}

type overlay struct {
	start, length int64 // range of the disk served from the shadow copy
	// run: where in the shadow copy the range lies. The zero value: byte
	// for byte from the shadow copy's start (a volume that is one piece).
	run  pieceRun
	pool *handlePool
	what string
	// free: the disk's byte ranges that are not read: the clusters this
	// volume's file system calls free, from the shadow copy's own bitmap
	// (fsfree.go), and those of its page and hibernation files (fsfiles.go);
	// nil: read it all. files: the latter alone; freeOnly: the former alone.
	free, files, freeOnly []transfer.Extent
	cs                    int64 // bytes per cluster; 0: not known (no owner lookups)
	// unstable: the catalogue of the volume's shadow copies (fsfiles.go,
	// splitStores): read like any file, never held still. The stores of
	// the shadow copies themselves are among files. And, on a volume made
	// of pieces on several disks, its boot status files (bootLogNames).
	unstable []transfer.Extent
}

// diskRaw is what a disk is read from where no shadow copy lies over it:
// the physical drive, or for a volume's plain disk the table made for it
// and the volume itself (plainRaw).
type diskRaw interface {
	readAt(b []byte, off int64) (int, error)
	close()
}

type winDisk struct {
	info inventory.Disk
	raw  diskRaw
	// plain: not a disk of this machine but one of its dynamic volumes
	// read as a plain disk (winplain.go). It has no PhysicalDrive number:
	// num is a number of its own above every real one.
	plain bool
	// pieces: for a plain disk whose volume's layout is known, the pieces
	// of disk the volume is made of. Their drives' records of writes make
	// this disk's record (winplain.go); none: compared in full.
	pieces   []plainPiece
	overlays []overlay // sorted by start, not overlapping
	num      uint32    // the N of PhysicalDriveN
	tracker  *wintrack.Tracker
	change   string // the cut of this pass; "" = not tracked
	free     []transfer.Extent
	files    []transfer.Extent
	unstable []transfer.Extent // the shadow copy catalogues of its volumes (overlay.unstable)
	// live: what is read as it lies on the disk while Windows runs and is
	// read by the record (diskEdges): never evidence against the record
	// (transfer.LiveAreaHinter).
	live []transfer.Extent
	logf func(string, ...interface{})
	// layout: its partitions at this pass (partlayout.go); layoutKnown
	// false: the table could not be read, and no change is looked for.
	layout      []partSlot
	layoutKnown bool
}

// layoutHists: the partition layout of each pass of this process, by
// PhysicalDrive number (layoutHist), as freeHists.
var layoutHists struct {
	sync.Mutex
	m map[uint32]*layoutHist
}

func layoutHistOf(num uint32) *layoutHist {
	layoutHists.Lock()
	defer layoutHists.Unlock()
	if layoutHists.m == nil {
		layoutHists.m = map[uint32]*layoutHist{}
	}
	h := layoutHists.m[num]
	if h == nil {
		h = &layoutHist{}
		layoutHists.m[num] = h
	}
	return h
}

// freeHists: what earlier passes of this process left unread on each disk
// (freeHist), by PhysicalDrive number. It lives as long as the tracker.
var freeHists struct {
	sync.Mutex
	m map[uint32]*freeHist
}

func freeHistOf(num uint32) *freeHist {
	freeHists.Lock()
	defer freeHists.Unlock()
	if freeHists.m == nil {
		freeHists.m = map[uint32]*freeHist{}
	}
	h := freeHists.m[num]
	if h == nil {
		h = &freeHist{}
		freeHists.m[num] = h
	}
	return h
}

// FreeAreas: the free clusters of the NTFS volumes read from shadow copies,
// as the shadow copies' bitmaps say, and the clusters of their page and
// hibernation files (transfer.FreeSpaceHinter, fsfree.go, fsfiles.go).
func (d *winDisk) FreeAreas() []transfer.Extent { return d.free }

// FreeFileAreas: the page and hibernation files' part of FreeAreas
// (transfer.FreeFileHinter).
func (d *winDisk) FreeFileAreas() []transfer.Extent { return d.files }

// LiveAreas: the space outside every volume and the volumes read without a
// shadow copy, read by the record (transfer.LiveAreaHinter, diskEdges).
func (d *winDisk) LiveAreas() []transfer.Extent { return d.live }

// ClusterOwners names the files that hold the given blocks, asked of the
// shadow copies this pass reads (FSCTL_LOOKUP_STREAM_FROM_CLUSTER, one
// cluster per block; transfer.ClusterOwnerNamer). Blocks outside the
// shadow-copied NTFS volumes, a Windows older than 7 / 2008 R2, and any
// error give no name.
func (d *winDisk) ClusterOwners(offs []int64, bs int64) []string {
	var names []string
	said := false // one note about a cluster no file was named for: enough for the diagnosis
	var shadowed []transfer.Extent
	for _, ov := range d.overlays {
		shadowed = append(shadowed, transfer.Extent{Offset: ov.start, Length: ov.length})
	}
	shadowed = mergeExtents(shadowed)
	for _, off := range offs {
		// A part outside every volume read from a shadow copy: no file
		// to name, but where it is (partlayout.go).
		if n := outsideNote(off, bs, shadowed); n != "" {
			names = append(names, n)
		}
		i := sort.Search(len(d.overlays), func(i int) bool { return d.overlays[i].start+d.overlays[i].length > off })
		for ; i < len(d.overlays) && d.overlays[i].start < off+bs; i++ {
			ov := d.overlays[i]
			// A block is many clusters and may hold several files: until
			// release 142 eight clusters spread over it were asked about,
			// and the lab's one missed block of a static area was named
			// by four program files that never changed (2026-12-11). Now
			// up to 255 (what one call takes; a 1 MiB block of 4 KiB
			// clusters is 256), in one call: the cost of the call is
			// Windows' walk of the file table, the same for one cluster
			// as for 255.
			lcns := ownerClusters(off, bs, ov.start, ov.length, ov.cs, ov.freeOnly, 255)
			if len(lcns) == 0 {
				continue
			}
			if ov.run != (pieceRun{}) {
				// A piece of a volume of several: the cluster of the volume
				// that this place of the piece is.
				for k := range lcns {
					lcns[k] = ov.run.logical(lcns[k]*ov.cs) / ov.cs
				}
			}
			lcn := lcns[0]
			got, err := lookupClusters(ov.pool, lcns)
			names = append(names, got...)
			if len(got) == 0 && !said {
				said = true
				if err != nil {
					names = append(names, fmt.Sprintf("(cluster %d of %s: Windows did not say which file: %v)", lcn, ov.what, err))
				} else {
					names = append(names, fmt.Sprintf("(cluster %d of %s: in use, and no file holds it)", lcn, ov.what))
				}
			}
			break
		}
	}
	return metaFirst(names)
}

// lookupClusters asks a shadow copy which streams hold the given clusters
// (at most 255 of them), each named once in the order found.
func lookupClusters(p *handlePool, lcns []int64) ([]string, error) {
	hits, err := lookupClusterHits(p, lcns)
	var names []string
	seen := map[string]bool{}
	for _, h := range hits {
		if k := strings.ToLower(h.Name); !seen[k] {
			seen[k] = true
			names = append(names, h.Name)
		}
	}
	return names, err
}

// lookupClusterHits: every entry of the answer, with its cluster. The answer
// is asked again with the buffer it says it needs (up to 16 MiB) until every
// entry is in it: until release 143 a 4096-byte buffer was asked again only
// when no entry came back, and the 103 entries of the first file of the
// lab's missed block filled it (one file named of nine).
func lookupClusterHits(p *handlePool, lcns []int64) ([]streamHit, error) {
	if len(lcns) == 0 {
		return nil, nil
	}
	if len(lcns) > 255 {
		lcns = lcns[:255]
	}
	h := <-p.ch
	defer func() { p.ch <- h }()
	in := make([]byte, 8+8*len(lcns)) // LOOKUP_STREAM_FROM_CLUSTER_INPUT: Flags, NumberOfClusters, Cluster[n]
	in[4] = byte(len(lcns))
	for k, lcn := range lcns {
		for i := 0; i < 8; i++ {
			in[8+8*k+i] = byte(lcn >> (8 * uint(i)))
		}
	}
	size := 64 << 10
	var last []streamHit
	for try := 0; try < 4; try++ {
		out := make([]byte, size)
		got, err := ioctl(h, fsctlLookupStreamFromClus, in, out)
		if err != nil && err != syscall.ERROR_MORE_DATA {
			return last, err
		}
		if got == 0 || int(got) > len(out) {
			got = uint32(len(out))
		}
		hits, need, complete, perr := parseStreamHits(out[:got])
		if perr != nil {
			return last, perr
		}
		last = hits
		if (complete && err == nil) || need <= size || need > 16<<20 {
			return hits, nil
		}
		size = need
	}
	return last, nil
}

// PlaceOwners names what holds each given byte place of the disk on the
// shadow copy this pass reads (transfer.PlaceOwnerNamer): "cluster N of C:
// <stream>", "cluster N of C: free in the shadow copy", or where a place
// lies outside every volume read from a shadow copy. All the clusters of one
// volume are asked in one call.
func (d *winDisk) PlaceOwners(offs []int64) []string {
	out := make([]string, len(offs))
	type ask struct {
		idx []int
		lcn []int64
	}
	byOv := map[int]*ask{}
	for i, off := range offs {
		k := sort.Search(len(d.overlays), func(k int) bool { return d.overlays[k].start+d.overlays[k].length > off })
		if k == len(d.overlays) || d.overlays[k].start > off {
			out[i] = "outside every volume read from a shadow copy"
			continue
		}
		ov := d.overlays[k]
		if ov.cs <= 0 {
			out[i] = ov.what + ": the cluster size is not known"
			continue
		}
		if coveredExt(ov.freeOnly, off, 1) {
			out[i] = fmt.Sprintf("%s: free in the shadow copy's bitmap", ov.what)
			continue
		}
		lcn := (off - ov.start) / ov.cs
		if ov.run != (pieceRun{}) {
			lcn = ov.run.logical(off-ov.start) / ov.cs
		}
		a := byOv[k]
		if a == nil {
			a = &ask{}
			byOv[k] = a
		}
		a.idx = append(a.idx, i)
		a.lcn = append(a.lcn, lcn)
	}
	for k, a := range byOv {
		ov := d.overlays[k]
		hits, err := lookupClusterHits(ov.pool, a.lcn)
		names := ownerByCluster(a.lcn, hits)
		for j, i := range a.idx {
			switch {
			case names[j] != "":
				out[i] = fmt.Sprintf("cluster 0x%x of %s %s", a.lcn[j], ov.what, names[j])
			case err != nil:
				out[i] = fmt.Sprintf("cluster 0x%x of %s: Windows did not say which file (%v)", a.lcn[j], ov.what, err)
			default:
				out[i] = fmt.Sprintf("cluster 0x%x of %s: in use, and no file named for it", a.lcn[j], ov.what)
			}
		}
	}
	return out
}

// coveredExt: [off, off+n) lies inside the sorted, merged extents.
func coveredExt(ext []transfer.Extent, off, n int64) bool {
	i := sort.Search(len(ext), func(i int) bool { return ext[i].Offset+ext[i].Length > off })
	return i < len(ext) && ext[i].Offset <= off && ext[i].Offset+ext[i].Length >= off+n
}

func (d *winDisk) Info() inventory.Disk { return d.info }

// ChangeToken names the cut this pass reads from (see openLocal).
// ReadsLive: outside the shadow-copied volumes (partition tables, gaps,
// volumes without a shadow) the disk is read while Windows runs
// (transfer.LiveReader).
func (d *winDisk) ReadsLive() bool { return true }

func (d *winDisk) ChangeToken() string { return d.change }

// ChangedSince returns what was written between an earlier pass's cut and
// this pass's shadow copies.
func (d *winDisk) ChangedSince(token string) ([]transfer.Extent, error) {
	if d.tracker == nil {
		return nil, errors.New("writes to this disk are not tracked in this run of the agent")
	}
	ext, err := d.since(token)
	if err != nil {
		return nil, err
	}
	// And what was free space (or a page file) then and is in use now: the
	// new VM holds zeros there, written or not (freeHist).
	used, ok := freeHistOf(d.num).usedSince(token, d.change, d.free)
	if !ok {
		return nil, errors.New("what the pass before left unread on this disk is not known in this run of the agent")
	}
	if len(used) > 0 {
		var sum int64
		for _, e := range used {
			sum += e.Length
		}
		if d.logf != nil {
			d.logf("%s: %s in %d area(s) were free space, a page file, shadow copy storage or files the applications' writers rewrite in the shadow copy at the pass before: read and compared as well, written or not", d.info.Name, transfer.Human(sum), len(used))
		}
		ext = mergeExtents(append(append([]transfer.Extent(nil), ext...), used...))
	}
	// And, when the partitions changed since that pass, every place that
	// is not the same volume at the same place in both (partlayout.go).
	if !d.plain && d.layoutKnown {
		if old, ok := layoutHistOf(d.num).at(token); ok {
			if areas, changes := layoutChange(old, d.layout, d.info.Size); len(areas) > 0 {
				if d.logf != nil {
					d.logf("%s", layoutLine(d.info.Name, changes, areas))
				}
				ext = mergeExtents(append(append([]transfer.Extent(nil), ext...), areas...))
			}
		}
	}
	// And the shadow copy storage as this pass sees it: read every time.
	if len(d.unstable) > 0 {
		ext = mergeExtents(append(append([]transfer.Extent(nil), ext...), d.unstable...))
	}
	if d.logf != nil {
		if l := liveAreasReadLine(d.info.Name, d.live, ext); l != "" {
			d.logf("%s", l)
		}
	}
	return ext, nil
}

// WrittenSinceCut: what was written since this pass's cut, up to now (a
// new cut; the next pass still asks from this pass's cut, which covers it).
func (d *winDisk) WrittenSinceCut() ([]transfer.Extent, error) {
	if d.tracker == nil || d.change == "" {
		return nil, errors.New("writes to this disk are not tracked in this run of the agent")
	}
	if d.plain {
		if _, errs := d.tracker.CutDisks(d.drives()); firstErr(errs) != nil {
			return nil, firstErr(errs)
		}
		return d.since(d.change)
	}
	if _, err := d.tracker.Cut(d.num); err != nil {
		return nil, err
	}
	return d.tracker.Since(d.num, d.change)
}

// drives: the physical drives whose record of writes is this disk's: its
// own, or for a volume read as a plain disk those of its pieces (each once).
func (d *winDisk) drives() []uint32 {
	if !d.plain {
		return []uint32{d.num}
	}
	var nums []uint32
	seen := map[int]bool{}
	for _, p := range d.pieces {
		if !seen[p.Disk] {
			seen[p.Disk] = true
			nums = append(nums, uint32(p.Disk))
		}
	}
	return nums
}

// since: what was written on this disk from a pass's cut to the most
// recent one. For a volume read as a plain disk: what was written inside
// each of its pieces, as byte ranges of the plain disk (plainWritten).
func (d *winDisk) since(token string) ([]transfer.Extent, error) {
	if !d.plain {
		return d.tracker.Since(d.num, token)
	}
	pr, ok := d.raw.(*plainRaw)
	if !ok || len(d.pieces) == 0 {
		return nil, errors.New("writes to this volume are not tracked in this run of the agent")
	}
	toks, err := plainTokenParts(token, d.pieces)
	if err != nil {
		return nil, err
	}
	var out []transfer.Extent
	for i, p := range d.pieces {
		ext, err := d.tracker.Since(uint32(p.Disk), toks[i])
		if err != nil {
			return nil, err
		}
		out = append(out, plainWritten(p, ext, pr.volLen)...)
	}
	return mergeExtents(out), nil
}

func firstErr(errs []error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

var (
	_ transfer.ChangeTracker     = (*winDisk)(nil)
	_ transfer.DuringTracker     = (*winDisk)(nil)
	_ transfer.FreeSpaceHinter   = (*winDisk)(nil)
	_ transfer.FreeFileHinter    = (*winDisk)(nil)
	_ transfer.ClusterOwnerNamer = (*winDisk)(nil)
	_ transfer.LiveAreaHinter    = (*winDisk)(nil)
	_ transfer.PlaceOwnerNamer   = (*winDisk)(nil)
)

func (d *winDisk) ReadAt(p []byte, off int64) (int, error) {
	total := 0
	for total < len(p) {
		pos := off + int64(total)
		rest := int64(len(p) - total)
		var src diskRaw = d.raw
		srcOff := pos
		// Find the overlay containing pos, or the next one after it.
		i := sort.Search(len(d.overlays), func(i int) bool { return d.overlays[i].start+d.overlays[i].length > pos })
		if i < len(d.overlays) {
			o := d.overlays[i]
			if pos >= o.start {
				src, srcOff = o.pool, o.run.logical(pos-o.start)
				if end := o.start + o.length - pos; rest > end {
					rest = end
				}
				// A piece of a striped volume: one stripe at a time.
				if sp := o.run.span(pos - o.start); rest > sp {
					rest = sp
				}
			} else if gap := o.start - pos; rest > gap {
				rest = gap
			}
		}
		seg := p[total : total+int(rest)]
		if src != d.raw {
			// A read of a shadow copy at clusters that were free when it
			// was made reports success and leaves the buffer as it was
			// (seen on Windows Server 2022 with two different ways of
			// reading, the lab, 2026-12-06): the caller's buffer, which is
			// used again and again, would keep the data of the block read
			// before. Cleared first, such a place reads as zeros, the same
			// at every copy. A copy does not read free space of a volume
			// whose file system it understands, but it does where it does
			// not (and for the part of a block that is in use beside it).
			for i := range seg {
				seg[i] = 0
			}
		}
		n, err := src.readAt(seg, srcOff)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func (d *winDisk) close() error {
	d.raw.close()
	return nil
}

// ---------------------------------------------------------------------------
// Inventory

func regString(key, name string) string {
	kp, _ := syscall.UTF16PtrFromString(key)
	np, _ := syscall.UTF16PtrFromString(name)
	var h syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, kp, 0, syscall.KEY_READ|0x0100 /* KEY_WOW64_64KEY */, &h) != nil {
		return ""
	}
	defer syscall.RegCloseKey(h)
	buf := make([]uint16, 512)
	n := uint32(len(buf) * 2)
	var typ uint32
	if syscall.RegQueryValueEx(h, np, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &n) != nil || (typ != syscall.REG_SZ && typ != syscall.REG_EXPAND_SZ) {
		return ""
	}
	return syscall.UTF16ToString(buf[:n/2])
}

// regDword reads a REG_DWORD value of HKEY_LOCAL_MACHINE.
func regDword(key, name string) (uint32, bool) {
	kp, _ := syscall.UTF16PtrFromString(key)
	np, _ := syscall.UTF16PtrFromString(name)
	var h syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, kp, 0, syscall.KEY_READ|0x0100 /* KEY_WOW64_64KEY */, &h) != nil {
		return 0, false
	}
	defer syscall.RegCloseKey(h)
	var v, typ uint32
	n := uint32(4)
	if syscall.RegQueryValueEx(h, np, nil, &typ, (*byte)(unsafe.Pointer(&v)), &n) != nil || typ != syscall.REG_DWORD || n != 4 {
		return 0, false
	}
	return v, true
}

// regMultiString reads a REG_MULTI_SZ value of HKEY_LOCAL_MACHINE (nil
// when it cannot).
func regMultiString(key, name string) []string {
	kp, _ := syscall.UTF16PtrFromString(key)
	np, _ := syscall.UTF16PtrFromString(name)
	var h syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, kp, 0, syscall.KEY_READ|0x0100 /* KEY_WOW64_64KEY */, &h) != nil {
		return nil
	}
	defer syscall.RegCloseKey(h)
	buf := make([]uint16, 4096)
	n := uint32(len(buf) * 2)
	var typ uint32
	if syscall.RegQueryValueEx(h, np, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &n) != nil || typ != 7 /* REG_MULTI_SZ */ {
		return nil
	}
	var out []string
	u := buf[:n/2]
	for len(u) > 0 {
		i := 0
		for i < len(u) && u[i] != 0 {
			i++
		}
		if i > 0 {
			out = append(out, syscall.UTF16ToString(u[:i]))
		}
		if i == len(u) {
			break
		}
		u = u[i+1:]
	}
	return out
}

// pageFileValues: what the registry says of the page files in use and
// configured (pageFilesOn).
func pageFileValues() []string {
	const mm = `SYSTEM\CurrentControlSet\Control\Session Manager\Memory Management`
	return append(regMultiString(mm, "ExistingPageFiles"), regMultiString(mm, "PagingFiles")...)
}

// shadowFile is one file on a shadow copy (retrievalPointers).
type shadowFile struct{ h syscall.Handle }

// pointersChunk: the bytes asked for per call (4095 runs).
const pointersChunk = 64 << 10

func (f shadowFile) Pointers(vcn int64) ([]byte, bool, error) {
	in := make([]byte, 8) // STARTING_VCN_INPUT_BUFFER
	for i := 0; i < 8; i++ {
		in[i] = byte(vcn >> (8 * uint(i)))
	}
	out := make([]byte, pointersChunk)
	got, err := ioctl(f.h, fsctlGetRetrievalPointers, in, out)
	switch err {
	case nil:
		return out[:got], false, nil
	case syscall.ERROR_MORE_DATA:
		if got < 16 {
			got = uint32(len(out))
		}
		return out[:got], true, nil
	case syscall.ERROR_HANDLE_EOF:
		return nil, false, errNoClusters
	}
	return nil, false, fmt.Errorf("its clusters cannot be listed: %v", err)
}

var (
	advapi32                  = syscall.NewLazyDLL("advapi32.dll")
	procLookupPrivilegeValueW = advapi32.NewProc("LookupPrivilegeValueW")
	procAdjustTokenPrivileges = advapi32.NewProc("AdjustTokenPrivileges")
	backupPriv                struct {
		sync.Once
		err error
	}
)

// backupPrivilege enables SeBackupPrivilege in this process's own token
// (once): with it, a file opened for backup (openShadowFile) is opened
// whatever its access list says. Nothing on the machine is changed, and
// the privilege ends with the process. An account that does not hold the
// privilege gets an error.
func backupPrivilege() error {
	backupPriv.Do(func() {
		const tokenAdjustPrivileges, tokenQuery, sePrivilegeEnabled, errNotAllAssigned = 0x20, 0x8, 0x2, 1300
		proc, err := syscall.GetCurrentProcess()
		if err != nil {
			backupPriv.err = err
			return
		}
		var tok syscall.Token
		if err := syscall.OpenProcessToken(proc, tokenAdjustPrivileges|tokenQuery, &tok); err != nil {
			backupPriv.err = err
			return
		}
		defer tok.Close()
		// TOKEN_PRIVILEGES with one entry: count, LUID (8 bytes), attributes.
		var tp [16]byte
		tp[0] = 1
		name, _ := syscall.UTF16PtrFromString("SeBackupPrivilege")
		if r, _, e := procLookupPrivilegeValueW.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&tp[4]))); r == 0 {
			backupPriv.err = e
			return
		}
		tp[12] = sePrivilegeEnabled
		r, _, e := procAdjustTokenPrivileges.Call(uintptr(tok), 0, uintptr(unsafe.Pointer(&tp[0])), 0, 0, 0)
		if r == 0 {
			backupPriv.err = e
		} else if en, ok := e.(syscall.Errno); ok && en == errNotAllAssigned {
			backupPriv.err = errors.New("this account does not hold it")
		}
	})
	return backupPriv.err
}

// shadowStorageNames lists the shadow copy storage files of the volume a
// shadow copy shows (dev), as paths from the volume's root.
func shadowStorageNames(dev string) []string {
	p, err := syscall.UTF16PtrFromString(strings.TrimRight(dev, `\`) + shadowStorageDir + `\*` + shadowStorageSuffix)
	if err != nil {
		return nil
	}
	var fd syscall.Win32finddata
	h, err := syscall.FindFirstFile(p, &fd)
	if err != nil {
		return nil
	}
	defer syscall.FindClose(h)
	var out []string
	for {
		name := syscall.UTF16ToString(fd.FileName[:])
		if fd.FileAttributes&fileAttributeDirectory == 0 && isShadowStorage(name) {
			out = append(out, shadowStorageDir+`\`+name)
		}
		if len(out) >= 4096 || syscall.FindNextFile(h, &fd) != nil {
			break
		}
	}
	return out
}

// openShadowAny opens a file on a shadow copy device only to list its
// clusters, as openShadowFile does but for any plain file (a database, the
// NTFS metadata: writerareas.go). A folder or a link is refused: its name
// is not the file meant. A compressed file's clusters are still where it
// lies, which is all that is wanted here.
func openShadowAny(dev, rel string) (retrievalPointers, func(), error) {
	p, err := syscall.UTF16PtrFromString(strings.TrimRight(dev, `\`) + rel)
	if err != nil {
		return nil, nil, err
	}
	h, err := syscall.CreateFile(p, fileReadAttributes, shareAll, nil, syscall.OPEN_EXISTING, fileFlagBackupSemantics|fileFlagOpenReparsePoint, 0)
	if err != nil {
		if err == syscall.ERROR_FILE_NOT_FOUND || err == syscall.ERROR_PATH_NOT_FOUND {
			return nil, nil, errFileMissing
		}
		return nil, nil, fmt.Errorf("it cannot be opened on the shadow copy: %v", err)
	}
	var fi syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &fi); err != nil {
		syscall.CloseHandle(h)
		return nil, nil, fmt.Errorf("its attributes cannot be read on the shadow copy: %v", err)
	}
	if fi.FileAttributes&(fileAttributeDirectory|fileAttributeReparsePoint) != 0 {
		syscall.CloseHandle(h)
		return nil, nil, errors.New("it is a folder or a link")
	}
	return shadowFile{h: h}, func() { syscall.CloseHandle(h) }, nil
}

// shadowRecords hands out the file records of the NTFS volume of a shadow
// copy (recordSource, ntfsrec.go): FSCTL_GET_NTFS_FILE_RECORD on the
// device, which needs no handle of the file itself (Windows XP / 2003 and
// later), and reads its clusters for an attribute list kept outside its
// record.
type shadowRecords struct {
	pool *handlePool
	cs   int64
}

func (s shadowRecords) Record(num int64) ([]byte, error) {
	h := <-s.pool.ch
	defer func() { s.pool.ch <- h }()
	in := make([]byte, 8) // NTFS_FILE_RECORD_INPUT_BUFFER
	for i := 0; i < 8; i++ {
		in[i] = byte(num >> (8 * uint(i)))
	}
	out := make([]byte, 12+64<<10) // NTFS_FILE_RECORD_OUTPUT_BUFFER: reference, length, the record
	got, err := ioctl(h, fsctlGetNtfsFileRecord, in, out)
	if err != nil {
		return nil, fmt.Errorf("file record %d cannot be read: %v", num, err)
	}
	if got < 12 {
		return nil, fmt.Errorf("file record %d came back short (%d bytes)", num, got)
	}
	// Windows answers with the nearest record in use at or below the one
	// asked for: the one asked for is not in use when another comes back.
	if ref := le64(out) & 0xFFFFFFFFFFFF; ref != num {
		return nil, fmt.Errorf("file record %d is not in use (Windows answered with record %d)", num, ref)
	}
	n := int64(le32(out[8:]))
	if n < 48 || 12+n > int64(got) {
		return nil, fmt.Errorf("file record %d came back with a length of %d bytes", num, n)
	}
	rec := append([]byte(nil), out[12:12+n]...)
	if err := fixupRecord(rec, 512); err != nil {
		return nil, fmt.Errorf("file record %d: %v", num, err)
	}
	return rec, nil
}

func (s shadowRecords) Clusters(lcn, n int64) ([]byte, error) {
	b := make([]byte, n*s.cs)
	if _, err := s.pool.readAt(b, lcn*s.cs); err != nil {
		return nil, err
	}
	return b, nil
}

// shadowRewriteWays: placing from file records on the shadow copy whose
// device dev is read through pool (rewriteWays, writerareas.go).
func shadowRewriteWays(dev string, pool *handlePool, base, limit, cs, clusters int64) rewriteWays {
	src := shadowRecords{pool: pool, cs: cs}
	return rewriteWays{
		byRecord: func(num int64) ([]transfer.Extent, error) {
			runs, err := recordRuns(src, num, nil)
			if err != nil {
				return nil, err
			}
			return runExtents(runs, base, limit, cs, clusters)
		},
		refOf: func(rel string) (int64, error) { return shadowRef(dev, rel) },
		extend: func() (map[string]int64, error) {
			entries, err := folderEntries(src, recExtend, cs)
			if err != nil {
				return nil, err
			}
			return extendRecords(entries), nil
		},
	}
}

var procRegEnumValueW = advapi32.NewProc("RegEnumValueW")

// regValues reads every string value of a key of HKEY_LOCAL_MACHINE
// (REG_SZ, REG_EXPAND_SZ: one line; REG_MULTI_SZ: its lines), as
// FilesNotToSnapshot holds them (fnts.go). Nil when the key is not there.
func regValues(key string) []fntsValue {
	kp, _ := syscall.UTF16PtrFromString(key)
	var h syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, kp, 0, syscall.KEY_READ|0x0100 /* KEY_WOW64_64KEY */, &h) != nil {
		return nil
	}
	defer syscall.RegCloseKey(h)
	var out []fntsValue
	name := make([]uint16, 16384)
	data := make([]uint16, 32768)
	for i := uint32(0); i < 4096; i++ {
		nn := uint32(len(name))
		dn := uint32(len(data) * 2)
		var typ uint32
		r, _, _ := procRegEnumValueW.Call(uintptr(h), uintptr(i), uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(&nn)), 0,
			uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(&dn)))
		if r == 259 /* ERROR_NO_MORE_ITEMS */ {
			break
		}
		if r != 0 {
			continue // too long, or gone meanwhile
		}
		v := fntsValue{Name: syscall.UTF16ToString(name[:nn])}
		u := data[:dn/2]
		switch typ {
		case syscall.REG_SZ, syscall.REG_EXPAND_SZ:
			if s := syscall.UTF16ToString(u); s != "" {
				v.Lines = []string{s}
			}
		case 7: // REG_MULTI_SZ
			for len(u) > 0 {
				k := 0
				for k < len(u) && u[k] != 0 {
					k++
				}
				if k > 0 {
					v.Lines = append(v.Lines, syscall.UTF16ToString(u[:k]))
				}
				if k == len(u) {
					break
				}
				u = u[k+1:]
			}
		}
		if len(v.Lines) > 0 {
			out = append(out, v)
		}
	}
	return out
}

// profileDirs: the profile folders of the machine's accounts (ProfileList,
// each key's ProfileImagePath, variables expanded), for $UserProfile$.
func profileDirs() []string {
	const pl = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList`
	kp, _ := syscall.UTF16PtrFromString(pl)
	var h syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, kp, 0, syscall.KEY_READ|0x0100 /* KEY_WOW64_64KEY */, &h) != nil {
		return nil
	}
	var subs []string
	name := make([]uint16, 512)
	for i := uint32(0); i < 65536; i++ {
		n := uint32(len(name))
		if syscall.RegEnumKeyEx(h, i, &name[0], &n, nil, nil, nil, nil) != nil {
			break
		}
		subs = append(subs, syscall.UTF16ToString(name[:n]))
	}
	syscall.RegCloseKey(h)
	var out []string
	for _, s := range subs {
		if p := regString(pl+`\`+s, "ProfileImagePath"); p != "" {
			out = append(out, expandWinEnv(p, os.Getenv))
		}
	}
	return out
}

// shadowRef: the file record number of a file or folder of a shadow copy.
// A link is passed over (errFileMissing): its name is not the folder meant.
func shadowRef(dev, rel string) (int64, error) {
	p, err := syscall.UTF16PtrFromString(strings.TrimRight(dev, `\`) + rel)
	if err != nil {
		return 0, err
	}
	h, err := syscall.CreateFile(p, fileReadAttributes, shareAll, nil, syscall.OPEN_EXISTING, fileFlagBackupSemantics|fileFlagOpenReparsePoint, 0)
	if err != nil {
		if err == syscall.ERROR_FILE_NOT_FOUND || err == syscall.ERROR_PATH_NOT_FOUND {
			return 0, errFileMissing
		}
		return 0, fmt.Errorf("it cannot be opened on the shadow copy: %v", err)
	}
	defer syscall.CloseHandle(h)
	var fi syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &fi); err != nil {
		return 0, fmt.Errorf("its file record number cannot be read: %v", err)
	}
	if fi.FileAttributes&fileAttributeReparsePoint != 0 {
		return 0, errFileMissing
	}
	return (int64(fi.FileIndexHigh)<<32 | int64(fi.FileIndexLow)) & 0xFFFFFFFFFFFF, nil
}

// shadowDirLister lists folders of the shadow copy device dev (dirLister).
func shadowDirLister(dev string) dirLister {
	return func(rel string) (files, dirs []string) {
		p, err := syscall.UTF16PtrFromString(strings.TrimRight(dev, `\`) + rel + `\*`)
		if err != nil {
			return nil, nil
		}
		var fd syscall.Win32finddata
		h, err := syscall.FindFirstFile(p, &fd)
		if err != nil {
			return nil, nil
		}
		defer syscall.FindClose(h)
		for n := 0; n < 4096; n++ {
			name := syscall.UTF16ToString(fd.FileName[:])
			switch {
			case name == "." || name == "..":
			case fd.FileAttributes&fileAttributeReparsePoint != 0:
			case fd.FileAttributes&fileAttributeDirectory != 0:
				dirs = append(dirs, name)
			default:
				files = append(files, name)
			}
			if syscall.FindNextFile(h, &fd) != nil {
				break
			}
		}
		return files, dirs
	}
}

// appStores reads where the registry puts the writers' databases
// (writerareas.go, appStoreValues).
func appStores() []appStore {
	var out []appStore
	for _, v := range appStoreValues {
		if s := regString(`SYSTEM\CurrentControlSet\Services\`+v.Key, v.Value); s != "" {
			out = append(out, appStore{Path: expandWinEnv(s, os.Getenv), Dir: v.Dir, What: v.What})
		}
	}
	return out
}

// openShadowFile opens a file on a shadow copy device (dev, as
// Win32_ShadowCopy names it) by its path from the volume's root, with the
// least access that lets its clusters be listed (the live page file is held
// by the memory manager; the shadow copy's is not expected to be).
func openShadowFile(dev, rel string) (retrievalPointers, func(), error) {
	p, err := syscall.UTF16PtrFromString(strings.TrimRight(dev, `\`) + rel)
	if err != nil {
		return nil, nil, err
	}
	h, err := syscall.CreateFile(p, fileReadAttributes, shareAll, nil, syscall.OPEN_EXISTING, fileFlagBackupSemantics|fileFlagOpenReparsePoint, 0)
	if err != nil {
		if err == syscall.ERROR_FILE_NOT_FOUND || err == syscall.ERROR_PATH_NOT_FOUND {
			return nil, nil, errFileMissing
		}
		return nil, nil, fmt.Errorf("it cannot be opened on the shadow copy: %v", err)
	}
	var fi syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &fi); err != nil {
		syscall.CloseHandle(h)
		return nil, nil, fmt.Errorf("its attributes cannot be read on the shadow copy: %v", err)
	}
	// The name itself is opened, never what a link of that name points to.
	if fi.FileAttributes&(fileAttributeDirectory|fileAttributeReparsePoint) != 0 || fi.FileAttributes&fileAttributeSystem == 0 {
		syscall.CloseHandle(h)
		return nil, nil, errNotPlain
	}
	if fi.FileAttributes&fileAttributeCompressed != 0 {
		syscall.CloseHandle(h)
		return nil, nil, errCompressed
	}
	return shadowFile{h: h}, func() { syscall.CloseHandle(h) }, nil
}

func localOS() (osName, kernel string, memMB int64) {
	const cv = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`
	// The year from the build, not from ProductName (inventory.WindowsName).
	osName = inventory.WindowsName(regString(cv, "ProductName"), regString(cv, "CurrentBuildNumber"), regString(cv, "InstallationType"))
	if osName == "" {
		osName = "Windows"
	}
	// Windows 10 / Server 2016 and later keep "6.3" in CurrentVersion for
	// old programs and say their real version in two numbers beside it
	// (the lab, 2026-12-05: a Server 2022 was reported as 6.3.20348).
	ver := regString(cv, "CurrentVersion")
	if maj, ok := regDword(cv, "CurrentMajorVersionNumber"); ok {
		min, _ := regDword(cv, "CurrentMinorVersionNumber")
		ver = fmt.Sprintf("%d.%d", maj, min)
	}
	kernel = strings.Trim(ver+"."+regString(cv, "CurrentBuildNumber"), ".")
	if sp := regString(cv, "CSDVersion"); sp != "" {
		osName += " " + sp
	}
	var ms [64]byte
	*(*uint32)(unsafe.Pointer(&ms[0])) = 64
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms[0]))); r != 0 {
		memMB = int64(*(*uint64)(unsafe.Pointer(&ms[8])) >> 20)
	}
	// What the machine was given, not what Windows can use of it (the
	// firmware keeps a little back): the new VM gets the same size.
	if procInstalledMemory.Find() == nil {
		var kb uint64
		if r, _, _ := procInstalledMemory.Call(uintptr(unsafe.Pointer(&kb))); r != 0 {
			memMB = installedOr(int64(kb>>10), memMB)
		}
	}
	return
}

// localTPM: whether this machine has a TPM, from the TPM Base Services
// (Tbsi_GetDeviceInfo, Windows 8 / Server 2012 and later; on an older
// Windows not known). TBS_E_TPM_NOT_FOUND is no TPM.
func localTPM() string {
	if procTbsiGetDeviceInfo.Find() != nil {
		return ""
	}
	var info struct{ StructVersion, TPMVersion, Interface, ImpRevision uint32 }
	r, _, _ := procTbsiGetDeviceInfo.Call(uintptr(unsafe.Sizeof(info)), uintptr(unsafe.Pointer(&info)))
	switch uint32(r) {
	case 0:
		return tpmVersionWord(info.TPMVersion)
	case 0x8028400F: // TBS_E_TPM_NOT_FOUND
		return "none"
	}
	return ""
}

func localFirmware() string {
	if procGetFirmwareType.Find() != nil {
		return "" // Windows 7 / 2008 R2: decided from the partition table instead
	}
	var t uint32
	if r, _, _ := procGetFirmwareType.Call(uintptr(unsafe.Pointer(&t))); r == 0 {
		return ""
	}
	switch t {
	case 1:
		return "bios"
	case 2:
		return "uefi"
	}
	return ""
}

func localNICs() []inventory.NIC {
	return goNICs(func(name string) bool {
		l := strings.ToLower(name)
		for _, s := range []string{"loopback", "isatap", "teredo", "bluetooth", "wan miniport", "vethernet", "pseudo"} {
			if strings.Contains(l, s) {
				return false
			}
		}
		return true
	})
}

// localNotes lists storage that needs a decision before migrating.
func localNotes(disks []inventory.Disk) []string {
	var notes []string
	for _, d := range disks {
		if d.Bus == "iscsi" || d.Bus == "fc" {
			notes = append(notes, "disk "+d.Name+" ("+transfer.Human(d.Size)+") is a SAN LUN ("+d.Bus+"): it is copied like a local disk unless you leave it out")
		}
	}
	if regString(`SYSTEM\CurrentControlSet\Services\ClusSvc`, "ImagePath") != "" {
		notes = append(notes, "this is a Windows failover cluster node: shared cluster disks and the other nodes need a migration plan of their own; do not copy a shared disk from every node")
	}
	// Volumes made of several pieces of disk (dynamic disks): first, they
	// decide how the copy has to be made.
	var multi []string
	for _, m := range listMultiVolumes() {
		if _, kind, err := mapMultiVolume(m, 0); err == nil {
			multi = append(multi, multiVolumeMappedNote(volumeLabel(m.name), m.fs, kind, m.pieces))
		} else {
			multi = append(multi, multiVolumeNote(volumeLabel(m.name), m.fs, m.pieces, err.Error()))
		}
		chosen := map[int]bool{}
		for _, d := range disks {
			var n int
			if _, err := fmt.Sscanf(d.Name, "PhysicalDrive%d", &n); err == nil {
				chosen[n] = true
			}
		}
		for _, p := range m.pieces {
			if !chosen[p.Disk] {
				multi = append(multi, fmt.Sprintf("volume %s has a piece on PhysicalDrive%d, which is NOT among the disks of this migration: without it Windows cannot put the volume together on the new VM", volumeLabel(m.name), p.Disk))
				break
			}
		}
	}
	notes = append(multi, notes...)
	notes = append(notes, "mapped network drives and shares on other servers are not copied; the new VM reconnects to them")
	return notes
}

// fixedVolumes lists every fixed volume Windows names, with or without a
// file system it reads, and counts the volumes of every kind (all).
func fixedVolumes() (vols []winVolFact, all int) {
	buf := make([]uint16, 260)
	h, _, _ := procFindFirstVolumeW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if h == uintptr(syscall.InvalidHandle) {
		return nil, 0
	}
	defer procFindVolumeClose.Call(h)
	for {
		name := syscall.UTF16ToString(buf)
		all++
		np, _ := syscall.UTF16PtrFromString(name)
		if t, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(np))); t == driveFixed {
			v := winVolFact{Name: name}
			fsb := make([]uint16, 64)
			if r, _, _ := procGetVolumeInformationW.Call(uintptr(unsafe.Pointer(np)), 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&fsb[0])), uintptr(len(fsb))); r != 0 {
				v.FS = syscall.UTF16ToString(fsb)
			}
			if ps, err := volumePieces(strings.TrimRight(name, `\`)); err == nil {
				v.Pieces = ps
				vols = append(vols, v)
			}
		}
		if r, _, _ := procFindNextVolumeW.Call(h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); r == 0 {
			break
		}
	}
	return vols, all
}

// diskpartList asks Windows' disk management for its list of volumes.
func diskpartList() (string, error) {
	cmd := exec.Command("diskpart.exe")
	cmd.Stdin = strings.NewReader("list volume\r\nexit\r\n")
	done := make(chan struct{})
	var out []byte
	var err error
	go func() { out, err = cmd.CombinedOutput(); close(done) }()
	select {
	case <-done:
	case <-time.After(90 * time.Second):
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
		<-done
		return "", errors.New("no answer in 90 s")
	}
	return string(out), err
}

// localPlain: the plan of this machine, for the disks of this migration:
// its volumes on dynamic disks as plain disks (winplain.go). nil when it
// has none.
func localPlain(disks []inventory.Disk) *inventory.PlainPlan {
	vols, all := fixedVolumes()
	f := winPlainFacts{Dynamic: map[int]bool{}}
	probed := map[int]bool{}
	probe := func(n int) {
		if probed[n] {
			return
		}
		probed[n] = true
		p, err := newHandlePool(fmt.Sprintf(`\\.\PhysicalDrive%d`, n), 1)
		if err != nil {
			return
		}
		defer p.close()
		f.Dynamic[n] = inventory.ProbeDynamic(handleReader{p}, 512)
	}
	for _, d := range disks {
		var n int
		if _, err := fmt.Sscanf(d.Name, "PhysicalDrive%d", &n); err == nil {
			probe(n)
		}
	}
	any := false
	for _, v := range vols {
		for _, p := range v.Pieces {
			probe(p.Disk)
			any = any || f.Dynamic[p.Disk]
		}
	}
	if !any {
		return nil
	}
	sys := os.Getenv("SystemDrive")
	for i := range vols {
		v := &vols[i]
		on := false
		for _, p := range v.Pieces {
			on = on || f.Dynamic[p.Disk]
		}
		v.Label = volumeLabel(v.Name)
		if !on {
			continue
		}
		v.System = sys != "" && strings.EqualFold(v.Label, sys)
		if p, err := newHandlePool(strings.TrimRight(v.Name, `\`), 1); err == nil {
			ioctl(p.hs[0], fsctlAllowExtendedDasdIO, nil, nil)
			if l, err := deviceLength(p.hs[0]); err == nil {
				v.Length = l
			}
			b := make([]byte, 512)
			if n, _ := p.readAt(b, 0); n == 512 {
				v.Boot0 = b
			}
			p.close()
		}
		// The line the pre-check has for it when it is copied as it is
		// (localNotes): the plan's line takes its place.
		if len(v.Pieces) > 1 {
			m := multiVolume{name: v.Name, fs: v.FS, pieces: v.Pieces}
			if _, kind, err := mapMultiVolume(m, 0); err == nil {
				v.AsIs = multiVolumeMappedNote(v.Label, v.FS, kind, v.Pieces)
			} else {
				v.AsIs = multiVolumeNote(v.Label, v.FS, v.Pieces, err.Error())
			}
		}
	}
	f.Vols = vols
	// A failed volume has no device and is in no list above, while its
	// pieces are on the dynamic disks: Windows' disk management is asked
	// how many volumes it knows. Anything unclear: nothing is turned.
	out, err := diskpartList()
	switch n := diskpartVolumes(out); {
	case err != nil && n < 0:
		f.Unseen = "Windows' disk management could not be asked for its list of volumes (diskpart: " + err.Error() + "), so it is not known whether every volume on the dynamic disks was found"
	case n < 0:
		f.Unseen = "the answer of Windows' disk management (diskpart) holds no list of volumes, so it is not known whether every volume on the dynamic disks was found"
	case n != all:
		f.Unseen = fmt.Sprintf("Windows' disk management lists %d volumes and %d can be opened: a volume may be failed or offline, and it would be left behind", n, all)
	}
	return winPlain(disks, f)
}

// localSets: the volumes made of several pieces of disk, for the manager's
// warning about a migration that leaves out one of a volume's disks
// (inventory.LeftOut). A volume whose pieces all lie on one disk is none.
func localSets() []inventory.DiskSet {
	var out []inventory.DiskSet
	for _, m := range listMultiVolumes() {
		seen := map[int]bool{}
		var nums []int
		for _, p := range m.pieces {
			if !seen[p.Disk] {
				seen[p.Disk] = true
				nums = append(nums, p.Disk)
			}
		}
		if len(nums) < 2 {
			continue
		}
		sort.Ints(nums)
		set := inventory.DiskSet{Name: winSetName(volumeLabel(m.name), len(nums))}
		for _, n := range nums {
			set.Disks = append(set.Disks, "PhysicalDrive"+strconv.Itoa(n))
		}
		out = append(out, set)
	}
	return out
}

type handleReader struct{ p *handlePool }

func (r handleReader) ReadAt(b []byte, off int64) (int, error) {
	// Raw device reads must be whole sectors into an aligned buffer.
	n := (len(b) + 4095) &^ 4095
	buf := transfer.AlignedBuf(n)
	m, err := r.p.readAt(buf, off)
	if m > len(b) {
		m = len(b)
	}
	copy(b, buf[:m])
	if m == len(b) {
		err = nil
	}
	return m, err
}

// volumePieces returns the pieces of disk a volume is made of, as Windows
// lists them. One piece: a partition of a basic disk or a simple volume of
// a dynamic one. Several: a volume of Windows' own disk management that was
// extended, or is spanned, striped, mirrored or RAID-5 (the answer does not
// say which). More than the answer holds (64): the first 64.
func volumePieces(volPath string) ([]VolPiece, error) {
	h, err := openHandle(volPath, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.CloseHandle(h)
	const max = 64
	out := make([]byte, 8+24*max)
	if _, err = ioctl(h, ioctlVolumeGetDiskExtents, nil, out); err != nil && err != syscall.ERROR_MORE_DATA {
		return nil, err
	}
	n := int(le32(out))
	if n > max {
		n = max
	}
	var ps []VolPiece
	for i := 0; i < n; i++ {
		b := out[8+24*i:]
		ps = append(ps, VolPiece{Disk: int(le32(b)), Start: le64(b[8:]), Length: le64(b[16:])})
	}
	if len(ps) == 0 {
		return nil, fmt.Errorf("the volume names no piece of a disk")
	}
	return ps, nil
}

// volumeExtent returns the disk number and extent of a single-extent volume.
func volumeExtent(volPath string) (disk int, start, length int64, err error) {
	ps, err := volumePieces(volPath)
	if err != nil {
		return 0, 0, 0, err
	}
	if len(ps) != 1 {
		return 0, 0, 0, fmt.Errorf("volume spans %d disk extents", len(ps))
	}
	return ps[0].Disk, ps[0].Start, ps[0].Length, nil
}

// multiVolume is a fixed volume made of several pieces of disk.
type multiVolume struct {
	name, fs string
	pieces   []VolPiece
}

func listMultiVolumes() []multiVolume {
	_, multi := listAllVolumes()
	return multi
}

// mapMultiVolume asks Windows how the pieces of a volume lie in it
// (mapVolume). volLen 0: the length is not checked.
func mapMultiVolume(m multiVolume, volLen int64) ([]pieceRun, string, error) {
	h, err := openHandle(strings.TrimRight(m.name, `\`), 0)
	if err != nil {
		return nil, "", fmt.Errorf("the volume cannot be opened: %v", err)
	}
	defer syscall.CloseHandle(h)
	return mapVolume(m.pieces, volLen, func(disk int, off int64) (int64, error) {
		in := make([]byte, 16) // VOLUME_PHYSICAL_OFFSET: DiskNumber, (padding), Offset
		in[0], in[1], in[2], in[3] = byte(disk), byte(disk>>8), byte(disk>>16), byte(disk>>24)
		for i := 0; i < 8; i++ {
			in[8+i] = byte(off >> (8 * uint(i)))
		}
		out := make([]byte, 8) // VOLUME_LOGICAL_OFFSET
		if n, err := ioctl(h, ioctlVolumePhysicalToLogical, in, out); err != nil {
			return 0, err
		} else if n < 8 {
			return 0, fmt.Errorf("an answer of %d bytes", n)
		}
		return le64(out), nil
	})
}

// probeFree shows a person (Options.Detail) what the disk and the shadow
// copy answer at places of a piece that were free when the shadow copy was
// made. A copy never reads them and the piece check never looks there; this
// only says what Windows does at such a place, because release 76 compared
// them and found every one "different" where a separate read of both sides
// found zeros. Both buffers are filled with a pattern first, so a read
// that reports success without writing the buffer shows as "untouched".
func probeFree(detail func(string, ...interface{}), raw, shadow *handlePool, p VolPiece, run pieceRun, length int64, free []transfer.Extent) {
	const blk = 4096
	places := checkPlaces(run, length, blk, invertExtents(free, length))
	if len(places) > 24 {
		places = places[len(places)-24:] // the ones spread over the free space
	}
	if len(places) == 0 {
		detail("  free space of this piece: no whole free block to look at")
		return
	}
	a, b := transfer.AlignedBuf(blk), transfer.AlignedBuf(blk)
	kind := func(x []byte, n int, err error) string {
		if err != nil || n != blk {
			return fmt.Sprintf("unreadable (%d bytes, %v)", n, err)
		}
		zeros, pattern := true, true
		for _, c := range x {
			if c != 0 {
				zeros = false
			}
			if c != 0xA5 {
				pattern = false
			}
		}
		switch {
		case pattern:
			return "untouched"
		case zeros:
			return "zeros"
		}
		return "data"
	}
	count := map[string]int{}
	equal := 0
	for _, d := range places {
		for i := range a {
			a[i], b[i] = 0xA5, 0xA5
		}
		n, err := raw.readAt(a, p.Start+d)
		ka := kind(a, n, err)
		n, err = shadow.readAt(b, run.logical(d))
		kb := kind(b, n, err)
		count["disk "+ka]++
		count["shadow copy "+kb]++
		if bytes.Equal(a, b) {
			equal++
		}
		detail("  free at byte %d of the piece: PhysicalDrive%d byte %d: %s (begins %x); shadow copy byte %d: %s (begins %x)",
			d, p.Disk, p.Start+d, ka, a[:16], run.logical(d), kb, b[:16])
	}
	var keys []string
	for k := range count {
		keys = append(keys, fmt.Sprintf("%s %d", k, count[k]))
	}
	sort.Strings(keys)
	detail("  free space of this piece, %d places (not read by a copy, not part of the check): %s; the same on both sides at %d",
		len(places), strings.Join(keys, ", "), equal)
}

// sameContent reads up to 48 places of a piece twice (checkPlaces: places
// in use, outside skip, which are the piece's bytes a shadow copy does not
// keep), from the disk itself
// and from the shadow copy at the place the mapping names, and counts the
// places where both hold the same data (places that are all zeros on both
// sides say nothing). The mapping is believed only when the data agree: a
// wrong one would put other bytes on the new VM without any error.
//
// unread: places that could not be read from one side, with the first
// error (said in the trail: a check that compared nothing proves nothing).
func sameContent(raw, shadow *handlePool, p VolPiece, run pieceRun, length int64, skip []transfer.Extent, detail func(string, ...interface{})) (same, differ, empty, unread int, firstDiff string, first error) {
	const blk = 4096
	// Aligned buffers: Windows refuses a raw device read into any other
	// ("The parameter is incorrect."). With plain ones this check read
	// nothing at all on the lab (release 74, every piece: "none of 48
	// places could be read"), and before release 73 it said "0 of 0".
	a, b := transfer.AlignedBuf(blk), transfer.AlignedBuf(blk)
	zero := make([]byte, blk)
	say := func(d int64, what string) {
		if detail != nil {
			detail("  byte %d of the piece: PhysicalDrive%d byte %d begins %x, shadow copy byte %d begins %x: %s",
				d, p.Disk, p.Start+d, a[:16], run.logical(d), b[:16], what)
		}
	}
	for _, d := range checkPlaces(run, length, blk, skip) {
		// Cleared first: what a read leaves untouched must not look like
		// the data of the place before.
		copy(a, zero)
		copy(b, zero)
		if n, err := raw.readAt(a, p.Start+d); err != nil || n != blk {
			if unread++; first == nil {
				first = fmt.Errorf("reading byte %d of PhysicalDrive%d: %d of %d bytes, %v", p.Start+d, p.Disk, n, blk, err)
			}
			say(d, fmt.Sprintf("the disk could not be read (%d bytes, %v)", n, err))
			continue
		}
		if n, err := shadow.readAt(b, run.logical(d)); err != nil || n != blk {
			if unread++; first == nil {
				first = fmt.Errorf("reading byte %d of the shadow copy: %d of %d bytes, %v", run.logical(d), n, blk, err)
			}
			say(d, fmt.Sprintf("the shadow copy could not be read (%d bytes, %v)", n, err))
			continue
		}
		if bytes.Equal(a, zero) && bytes.Equal(b, zero) {
			empty++
			say(d, "zeros on both sides")
			continue
		}
		if bytes.Equal(a, b) {
			same++
			say(d, "the same")
		} else {
			if differ++; firstDiff == "" {
				firstDiff = firstDifference(p.Disk, p.Start+d, run.logical(d), a, b)
			}
			say(d, "DIFFERENT")
		}
	}
	return same, differ, empty, unread, firstDiff, first
}

func localDisks(o *Options) ([]inventory.Disk, error) {
	var out []inventory.Disk
	denied := false
	sysDisk := -1
	if sd := os.Getenv("SystemDrive"); sd != "" {
		// A mirrored system volume has a piece on each of two disks: the
		// first one listed is taken.
		if ps, err := volumePieces(`\\.\` + sd); err == nil {
			sysDisk = ps[0].Disk
		}
	}
	for n := 0; n < 64; n++ {
		path := fmt.Sprintf(`\\.\PhysicalDrive%d`, n)
		p, err := newHandlePool(path, 1)
		if err != nil {
			if err == syscall.ERROR_ACCESS_DENIED {
				denied = true
			}
			continue
		}
		h := p.hs[0]
		d := inventory.Disk{Name: fmt.Sprintf("PhysicalDrive%d", n), Path: path, SectorSize: 512}
		geo := make([]byte, 64)
		if _, err := ioctl(h, ioctlDiskGetDriveGeometry, nil, geo); err == nil {
			if le32(geo[8:]) == mediaRemovable {
				d.Removable = true
			}
			if ss := int(le32(geo[20:])); ss > 0 {
				d.SectorSize = ss
			}
			d.Size = le64(geo[24:])
		}
		if sz, err := deviceLength(h); err == nil {
			d.Size = sz
		}
		q := make([]byte, 12) // STORAGE_PROPERTY_QUERY: device property, standard query
		desc := make([]byte, 1024)
		if got, err := ioctl(h, ioctlStorageQueryProperty, q, desc); err == nil && got >= 36 {
			cstr := func(off uint32) string {
				if off == 0 || off >= got {
					return ""
				}
				e := off
				for e < got && desc[e] != 0 {
					e++
				}
				return strings.TrimSpace(string(desc[off:e]))
			}
			d.Model = strings.TrimSpace(cstr(le32(desc[12:])) + " " + cstr(le32(desc[16:])))
			if desc[10] != 0 {
				d.Removable = true
			}
			switch le32(desc[28:]) {
			case busTypeUSB:
				d.Bus, d.Removable = "usb", true // external disks are not migrated unless named
			case 9:
				d.Bus = "iscsi"
			case 6:
				d.Bus = "fc"
			case 17:
				d.Bus = "nvme"
			case 3, 11:
				d.Bus = "sata"
			case 14:
				d.Bus = "virtual"
			case busTypeFileBackedVirtual:
				// A virtual disk file (VHD, VHDX, ISO) mounted in this
				// Windows: its content travels as the file it is, on the
				// disk that holds it. Not migrated as a disk unless named.
				d.Bus, d.Removable = "vhd", true
			default:
				d.Bus = "scsi"
			}
		}
		if d.Size > 0 {
			d.Table, d.HasESP, d.Bootable, d.BIOSBoot = inventory.ProbeDisk(handleReader{p}, d.SectorSize)
			d.Encrypted = inventory.ProbeEncrypted(handleReader{p}, d.SectorSize)
			d.Boot = n == sysDisk && d.Bootable
			out = append(out, d)
		}
		p.close()
	}
	if len(out) == 0 && denied {
		return nil, errors.New("access denied opening the physical drives: run from an elevated (Administrator) prompt")
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// VSS

type volume struct {
	name   string // \\?\Volume{GUID}\
	disk   int
	start  int64
	length int64
	fs     string
}

func listVolumes() []volume {
	vols, _ := listAllVolumes()
	return vols
}

// listAllVolumes: the fixed volumes that are one piece of one disk, and
// those made of several pieces (no shadow copy of these is used: where a
// byte of such a volume lies on the disks is not a plain sum).
func listAllVolumes() (vols []volume, multi []multiVolume) {
	buf := make([]uint16, 260)
	h, _, _ := procFindFirstVolumeW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if h == uintptr(syscall.InvalidHandle) {
		return nil, nil
	}
	defer procFindVolumeClose.Call(h)
	for {
		name := syscall.UTF16ToString(buf)
		np, _ := syscall.UTF16PtrFromString(name)
		if t, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(np))); t == driveFixed {
			fsb := make([]uint16, 64)
			if r, _, _ := procGetVolumeInformationW.Call(uintptr(unsafe.Pointer(np)), 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&fsb[0])), uintptr(len(fsb))); r != 0 {
				v := volume{name: name, fs: syscall.UTF16ToString(fsb)}
				if ps, err := volumePieces(strings.TrimRight(name, `\`)); err == nil && len(ps) == 1 {
					v.disk, v.start, v.length = ps[0].Disk, ps[0].Start, ps[0].Length
					vols = append(vols, v)
				} else if err == nil {
					multi = append(multi, multiVolume{name: name, fs: v.fs, pieces: ps})
				}
			}
		}
		if r, _, _ := procFindNextVolumeW.Call(h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); r == 0 {
			break
		}
	}
	return vols, multi
}

// volumeLabel names a volume the way people know it: its drive letter or
// mount folder, else its GUID name.
func volumeLabel(name string) string {
	np, err := syscall.UTF16PtrFromString(name)
	if err != nil || procGetVolumePathNamesW.Find() != nil {
		return name
	}
	buf := make([]uint16, 1024)
	var n uint32
	if r, _, _ := procGetVolumePathNamesW.Call(uintptr(unsafe.Pointer(np)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&n))); r == 0 {
		return name
	}
	// A list of strings ending in two zeros; the first is enough.
	if p := syscall.UTF16ToString(buf); p != "" {
		if len(p) == 3 && p[1] == ':' {
			return p[:2]
		}
		return p
	}
	return name
}

// ntfsBitmap asks an NTFS volume (here: a shadow copy device) for its
// geometry and allocation bitmap (volumeBitmap). Both FSCTLs exist since
// Windows 2000.
type ntfsBitmap struct{ h syscall.Handle }

func (b ntfsBitmap) Geometry() (clusterSize, clusters int64, err error) {
	out := make([]byte, 96) // NTFS_VOLUME_DATA_BUFFER
	n, err := ioctl(b.h, fsctlGetNtfsVolumeData, nil, out)
	if err != nil {
		return 0, 0, fmt.Errorf("the file system data of the shadow copy cannot be read: %v", err)
	}
	if n < 48 {
		return 0, 0, fmt.Errorf("the file system data of the shadow copy came back short (%d bytes)", n)
	}
	return int64(le32(out[44:])), le64(out[16:]), nil
}

// bitmapChunk: the bitmap is asked for in pieces of this many bytes (each
// describes 8 times as many clusters: 32 GiB of 4 KiB clusters).
const bitmapChunk = 1 << 20

func (b ntfsBitmap) Bitmap(from int64) (start, n int64, bits []byte, err error) {
	in := make([]byte, 8) // STARTING_LCN_INPUT_BUFFER
	for i := 0; i < 8; i++ {
		in[i] = byte(from >> (8 * uint(i)))
	}
	out := make([]byte, 16+bitmapChunk) // VOLUME_BITMAP_BUFFER
	got, err := ioctl(b.h, fsctlGetVolumeBitmap, in, out)
	if err == syscall.ERROR_MORE_DATA {
		err = nil // the buffer is full; the caller asks again from where it ends
		if got < 16 {
			got = uint32(len(out))
		}
	}
	if err != nil {
		return 0, 0, nil, fmt.Errorf("the allocation bitmap of the shadow copy cannot be read from cluster %d: %v", from, err)
	}
	if got < 16 {
		return 0, 0, nil, fmt.Errorf("the allocation bitmap of the shadow copy came back short (%d bytes)", got)
	}
	start, n = le64(out[0:]), le64(out[8:])
	if have := int64(got-16) * 8; n > have {
		n = have
	}
	return start, n, out[16:got], nil
}

func powershell(script string) (string, error) {
	// -EncodedCommand avoids every quoting problem with braces and backslashes.
	u := utf16.Encode([]rune(script))
	b := make([]byte, len(u)*2)
	for i, c := range u {
		b[i*2], b[i*2+1] = byte(c), byte(c>>8)
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", b64(b))
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func b64(b []byte) string {
	const tbl = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var sb strings.Builder
	for i := 0; i < len(b); i += 3 {
		var v uint32
		n := 0
		for j := 0; j < 3; j++ {
			v <<= 8
			if i+j < len(b) {
				v |= uint32(b[i+j])
				n++
			}
		}
		sb.WriteByte(tbl[v>>18&63])
		sb.WriteByte(tbl[v>>12&63])
		if n > 1 {
			sb.WriteByte(tbl[v>>6&63])
		} else {
			sb.WriteByte('=')
		}
		if n > 2 {
			sb.WriteByte(tbl[v&63])
		} else {
			sb.WriteByte('=')
		}
	}
	return sb.String()
}

func createShadow(volName string) (id, device string, err error) {
	// The answer goes out through [Console]::Out, one short field per line.
	// Write-Output of one long line is cut at 80 columns by PowerShell 2.0
	// (Windows 7, Server 2008 R2) when nobody is at the console: seen on the
	// lab, the device name arrived as "...HarddiskVolumeS" and the volume
	// was read live.
	out, err := powershell(`$ErrorActionPreference='Stop'
$r=([WMICLASS]'Win32_ShadowCopy').Create('` + volName + `','ClientAccessible')
if($r.ReturnValue -ne 0){ [Console]::Out.WriteLine('ERR|' + $r.ReturnValue); exit 3 }
$s=Get-WmiObject Win32_ShadowCopy | Where-Object { $_.ID -eq $r.ShadowID }
[Console]::Out.WriteLine('ID|' + $r.ShadowID)
[Console]::Out.WriteLine('DEV|' + $s.DeviceObject)`)
	id, device, code := parseShadowAnswer(out)
	if code != "" {
		return "", "", fmt.Errorf("Win32_ShadowCopy.Create returned %s (is the Volume Shadow Copy service enabled, and is there free space on the volume?)", code)
	}
	if id != "" && device != "" {
		return id, device, nil
	}
	if id != "" {
		// Made, but its device is not known: do not leave it behind.
		deleteShadow(id)
		return "", "", fmt.Errorf("the shadow copy was made but Windows did not name its device; it was removed again: %s", clip(out, 300))
	}
	if err == nil {
		err = errors.New("unexpected output")
	}
	return "", "", fmt.Errorf("creating a shadow copy failed: %v: %s", err, clip(out, 300))
}

// deleteShadow deletes shadow copy id; an id not of the shape Windows
// gives is not put into a command.
func deleteShadow(id string) {
	if script, ok := shadowDeleteScript(id); ok {
		powershell(script)
	}
}

// shadowTryFile is the record of shadow copy sets begun and not ended
// (shadowset.go, shadowTryBegin); "" when the state folder cannot be made
// safe (nothing is then written or read).
func shadowTryFile() string {
	f, err := statedir.File("shadowset-try.txt")
	if err != nil {
		return ""
	}
	return f
}

// guardShadowTry runs f, which talks to the shadow copy service, with the
// try written down before and struck out after.
func guardShadowTry(o *Options, f func()) {
	b, _ := os.ReadFile(shadowTryFile())
	n := shadowTryState(string(b), o.Build)
	writeState(shadowTryFile(), []byte(fmt.Sprintf("%s %d", tryBuild(o.Build), n+1)))
	f()
	os.Remove(shadowTryFile())
}

// takeShadowSet asks Windows for one shadow copy set of the volumes and
// says in the pass's record how it went.
func takeShadowSet(o *Options, want []shadowVol) *shadowSet {
	off := ""
	if o.NoShadowSet {
		off = "switched off for this machine (shadow_set=off)"
	}
	var set *shadowSet
	if off == "" && len(want) > 0 {
		b, _ := os.ReadFile(shadowTryFile())
		write, why := shadowTryBegin(string(b), o.Build)
		if why != "" {
			off = why
		} else {
			writeState(shadowTryFile(), []byte(write))
			set = makeShadowSet(openVSS, want, "")
			os.Remove(shadowTryFile())
		}
	}
	if set == nil {
		set = makeShadowSet(nil, want, off)
	}
	for _, l := range set.lines {
		o.logf("%s", l)
	}
	// In the copy's own record, not only for "--try-open" (the lab,
	// release 143: the line was tied to Detail, which a copy never sets,
	// so no managed copy had it). It holds times only, nothing of the disks.
	if set.times != nil {
		o.logf("shadow copy set: how long each call took: %s", set.times)
	}
	return set
}

// writeState writes a record file in the state folder, made new and owned
// by Administrators ("" : the folder could not be made safe; nothing is
// written).
func writeState(f string, b []byte) {
	if f != "" {
		statedir.CreateNew(f, b)
	}
}

// stateFile is the record of the shadow copies a pass made, in hcimig's
// state folder (made safe first: only SYSTEM and Administrators can write
// there); "" when the folder cannot be made safe.
func stateFile() string {
	f, err := statedir.File("shadows.txt")
	if err != nil {
		return ""
	}
	return f
}

// cleanStaleShadows removes shadow copies left by a run that was killed.
func cleanStaleShadows(o *Options) {
	f, err := statedir.File("shadows.txt")
	if err != nil {
		o.logf("shadow copies left by an earlier run are not looked for: %v", err)
		return
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return
	}
	for _, id := range staleShadowIDs(string(b), o.logf) {
		o.logf("removing a shadow copy left by an earlier run: %s", id)
		deleteShadow(id)
	}
	os.Remove(f)
}

func openLocal(s *Session, o *Options) error {
	byNum := map[int]*winDisk{}
	// Volumes read as plain disks (winplain.go): each is a disk of its own
	// in this session, made of a partition table and the volume. Its
	// shadow copy is laid over the volume's part below, like that of any
	// volume that is one piece of a disk.
	plainVols := map[string]bool{}
	plainDisks := map[string]*winDisk{}
	var plainEntries []volume
	nextPlain := 1 << 20
	for _, info := range s.Machine.Disks {
		if p := info.Plain; p != nil {
			if p.Kind != "winvol" || volumeGUID(p.Dev) == "" {
				return fmt.Errorf("disk %s of this migration is a %q plain disk of %s, which this Windows agent cannot read", info.Name, p.Kind, p.Dev)
			}
			vp, err := newHandlePool(p.Dev, readHandles)
			if err != nil {
				return fmt.Errorf("open volume %s (read as the plain disk %s): %v (run as Administrator)", p.Dev, info.Name, err)
			}
			for _, h := range vp.hs {
				ioctl(h, fsctlAllowExtendedDasdIO, nil, nil)
			}
			volLen, err := deviceLength(vp.hs[0])
			if err == nil && (volLen <= 0 || volLen%512 != 0) {
				err = fmt.Errorf("its length reads as %d bytes", volLen)
			}
			if err != nil {
				vp.close()
				return fmt.Errorf("volume %s (read as the plain disk %s): %v", p.Dev, info.Name, err)
			}
			head, tail, size := winPlainTable(volumeGUID(p.Dev), volLen)
			if size != info.Size {
				vp.close()
				return fmt.Errorf("volume %s is %s long now, and its plain disk would be %s; this migration was set up with %s for %s. The volume was made larger or smaller since: remove this machine from the migration and set it up again",
					volumeLabel(p.Dev+`\`), transfer.Human(volLen), transfer.Human(size), transfer.Human(info.Size), info.Name)
			}
			d := &winDisk{info: info, raw: &plainRaw{head: head, tail: tail, size: size, volLen: volLen, vol: vp}, num: uint32(nextPlain), plain: true, logf: o.logf}
			s.Disks = append(s.Disks, d)
			s.onClose(d.close)
			byNum[nextPlain] = d
			plainEntries = append(plainEntries, volume{name: p.Dev + `\`, disk: nextPlain, start: winPlainPartStart, length: volLen, fs: "NTFS"})
			plainVols[strings.ToLower(p.Dev)] = true
			plainDisks[strings.ToLower(p.Dev)] = d
			o.logf("%s: volume %s (%s) is read as a plain disk of %s: a partition table made for it, then the volume from byte %d on", info.Name, volumeLabel(p.Dev+`\`), transfer.Human(volLen), transfer.Human(size), winPlainPartStart)
			nextPlain++
			continue
		}
		pool, err := newHandlePool(info.Path, readHandles)
		if err != nil {
			return fmt.Errorf("open %s: %v (run as Administrator)", info.Path, err)
		}
		var n int
		fmt.Sscanf(info.Name, "PhysicalDrive%d", &n)
		d := &winDisk{info: info, raw: pool, num: uint32(n), logf: o.logf}
		s.Disks = append(s.Disks, d)
		s.onClose(d.close)
		byNum[n] = d
	}
	// Write tracking starts with the first pass and keeps running between
	// passes. A pass cuts twice: once before its shadow copies (its token,
	// which the next pass asks from) and once after them (the end of what
	// it asks for itself). Writes between the two cuts are read by this
	// pass and again by the next one; none falls between two passes.
	var tracked []*winDisk
	if o.TrackWrites && len(plainDisks) > 0 {
		plainPieces(o, plainDisks)
	}
	if o.TrackWrites {
		if tr := localTracker(o); tr != nil {
			for _, sd := range s.Disks {
				d := sd.(*winDisk)
				if d.plain {
					// The record is kept per physical drive: this disk's
					// record is made of those of its pieces' drives.
					if len(d.pieces) == 0 {
						continue
					}
					var aerr error
					for _, p := range d.pieces {
						size, err := driveLength(p.Disk)
						if err == nil {
							err = tr.Add(uint32(p.Disk), size)
						}
						if err != nil {
							aerr = fmt.Errorf("PhysicalDrive%d, which a piece of the volume lies on: %v", p.Disk, err)
							break
						}
					}
					if aerr != nil {
						trackingOff(o, d.info.Name, aerr)
						continue
					}
					d.tracker = tr
					tracked = append(tracked, d)
					continue
				}
				if err := tr.Add(d.num, d.info.Size); err != nil {
					trackingOff(o, d.info.Name, err)
					continue
				}
				d.tracker = tr
				tracked = append(tracked, d)
			}
			cutTracked(o, tracked, true)
		}
	}
	if o.NoSnapshot {
		o.logf("reading live disks without shadow copies (--no-snapshot): the copy is crash-consistent at best")
		cutTracked(o, tracked, false)
		rememberFree(tracked)
		return nil
	}
	cleanStaleShadows(o)
	var mu sync.Mutex
	var ids []string   // shadow copies made one by one (createShadow)
	var set *shadowSet // the set of all volumes (shadowset.go), made below
	s.onClose(func() error {
		mu.Lock()
		defer mu.Unlock()
		for _, id := range ids {
			deleteShadow(id)
		}
		if len(ids) > 0 {
			o.logf("shadow copies released")
		}
		if set != nil && set.session != nil {
			guardShadowTry(o, func() { o.logf("%s", set.release()) })
		}
		os.Remove(stateFile())
		return nil
	})
	var pfVals []string // the registry's page files, read once (pfRead)
	pfRead := false
	allVols, multiVols := listAllVolumes()
	if len(plainVols) > 0 {
		// The volumes read as plain disks are not volumes of the disks of
		// this session: each is the volume of its own plain disk.
		isPlain := func(name string) bool { return plainVols[strings.ToLower(strings.TrimRight(name, `\`))] }
		var av []volume
		for _, v := range allVols {
			if !isPlain(v.name) {
				av = append(av, v)
			}
		}
		var mv []multiVolume
		for _, m := range multiVols {
			if !isPlain(m.name) {
				mv = append(mv, m)
			}
		}
		allVols, multiVols = append(av, plainEntries...), mv
	}
	// One shadow copy set of every volume that is read from a shadow copy
	// (shadowset.go): all of them from the same moment, with the
	// applications' writers. A volume the set does not hold gets a shadow
	// copy of its own below, as every volume did before.
	var want []shadowVol
	for _, m := range multiVols {
		if m.fs != "NTFS" && m.fs != "ReFS" {
			continue
		}
		if _, _, err := mapMultiVolume(m, 0); err == nil {
			want = append(want, shadowVol{name: m.name, label: volumeLabel(m.name)})
		}
	}
	for _, v := range allVols {
		if byNum[v.disk] != nil && (v.fs == "NTFS" || v.fs == "ReFS") {
			want = append(want, shadowVol{name: v.name, label: volumeLabel(v.name)})
		}
	}
	mu.Lock()
	set = takeShadowSet(o, want)
	if sid := set.ids(); len(sid) > 0 {
		writeState(stateFile(), []byte(strings.Join(sid, "\n")))
	}
	mu.Unlock()
	s.Shadow = &set.note
	// A set with the writers: they may have written into it (writerareas.go).
	writerSet := set.note.Mode == ShadowWriters
	var stores []appStore // read once, when first needed
	storesRead := false
	// FilesNotToSnapshot (fnts.go): read once, when first needed.
	var fntsSpecs []fntsSpec
	var profiles []string
	fntsRead := false
	fntsFor := func(label, dv string, ways rewriteWays) fntsResult {
		if !fntsRead {
			fntsRead = true
			fntsSpecs, profiles = parseFNTS(regValues(fntsKey)), profileDirs()
		}
		letter := ""
		if len(label) == 2 && label[1] == ':' {
			letter = label
		}
		dirs, skipped := fntsDirsOn(fntsSpecs, letter, os.Getenv, profiles)
		r := fntsPlace(dirs, shadowDirLister(dv), ways, fntsMaxDirs, fntsMaxTime, time.Now)
		r.Skipped = skipped
		return r
	}
	// shadowOf: the shadow copy of a volume: the set's, or one of its own.
	shadowOf := func(name string) (dev string, err error) {
		if m, ok := set.of(name); ok {
			return m.dev, nil
		}
		id, dev, err := createShadow(name)
		if err != nil {
			return "", err
		}
		mu.Lock()
		ids = append(ids, id)
		writeState(stateFile(), []byte(strings.Join(append(set.ids(), ids...), "\n")))
		mu.Unlock()
		return dev, nil
	}
	// A volume read while Windows runs (no shadow copy): nothing holds it
	// still, and a disk may hand back other data where the volume freed
	// space without a write. Until release 142 it was read and compared in
	// full at every copy; from release 143 it is read by the record and a
	// difference there is no evidence against it (diskEdges, partlayout.go).
	liveFull := map[int][]transfer.Extent{}
	liveNames := map[int][]string{}
	readFull := func(disk int, label string, e transfer.Extent) {
		if byNum[disk] == nil || byNum[disk].plain || e.Length <= 0 {
			return
		}
		liveFull[disk] = append(liveFull[disk], e)
		liveNames[disk] = append(liveNames[disk], label)
	}
	// Volumes without a drive letter or mount folder that no shadow copy
	// is made of (the EFI system partition): said quietly, once per disk.
	quiet := map[int][]string{}
	for _, m := range multiVols {
		// A volume of Windows' disk management made of several pieces of
		// disk: read from its shadow copy when Windows says how the pieces
		// lie in it and the data on the disks agree with that; else read
		// while Windows runs, and said at every copy.
		label := volumeLabel(m.name)
		live := func(why string) {
			o.logf("WARNING: %s", multiVolumeNote(label, m.fs, m.pieces, why))
			mu.Lock()
			set.note.readLive(label, why)
			mu.Unlock()
			for _, p := range m.pieces {
				readFull(p.Disk, label, transfer.Extent{Offset: p.Start, Length: p.Length})
			}
		}
		if m.fs != "NTFS" && m.fs != "ReFS" {
			live("a shadow copy needs NTFS or ReFS")
			continue
		}
		if _, _, err := mapMultiVolume(m, 0); err != nil {
			live(err.Error())
			continue
		}
		dev, err := shadowOf(m.name)
		if err != nil {
			live("no shadow copy: " + err.Error())
			continue
		}
		pool, err := newHandlePool(dev, readHandles)
		if err != nil {
			live("its shadow copy cannot be opened: " + err.Error())
			continue
		}
		s.onClose(func() error { pool.close(); return nil })
		for _, h := range pool.hs {
			ioctl(h, fsctlAllowExtendedDasdIO, nil, nil)
		}
		slen, err := deviceLength(pool.hs[0])
		if err != nil || slen <= 0 {
			live(fmt.Sprintf("the length of its shadow copy is not known (%v)", err))
			continue
		}
		// Asked again now that the shadow copy exists, with its length.
		runs, kind, err := mapMultiVolume(m, slen)
		if err != nil {
			live(err.Error())
			continue
		}
		// What the volume does not keep for a shadow copy is worked out
		// first (below), because the check of the pieces must not look
		// there: lines about it wait until the pieces are believed.
		var pending []string
		say := func(format string, a ...any) { pending = append(pending, fmt.Sprintf(format, a...)) }
		vn := VolumeNote{Name: label, FS: m.fs, Disk: fmt.Sprintf("%d pieces", len(m.pieces)), Size: slen}
		// What is not read of it, as for a volume of one piece: its free
		// space, its page files and (never relied on) its shadow copy
		// storage, from the shadow copy itself in the volume's own bytes,
		// then laid onto every piece (onPiece). Without this the lab's
		// copies of such volumes differed in a third to four fifths of
		// their blocks from one shadow copy to the next with nothing
		// written (Server 2022, 2026-12-06), which no write record explains.
		var vf *volumeFree
		ferr := errNotNTFS
		if m.fs == "NTFS" {
			vf, ferr = readVolumeFree(ntfsBitmap{h: pool.hs[0]}, 0, slen)
		}
		var vfree, vfiles, vstore []transfer.Extent // bytes of the volume
		var cs int64
		if ferr == nil {
			vfree, cs = vf.Free, vf.ClusterSize
			vn.Used, vn.Free, vn.NotRead = vf.UsedBytes(), vf.FreeClusters*vf.ClusterSize, vf.FreeBytes
		} else {
			vn.Why = ferr.Error()
		}
		say("%s", freeLine(label, m.fs, slen, vf, ferr))
		if m.fs == "NTFS" {
			var clusters int64
			var gerr error
			if vf != nil {
				clusters = vf.Clusters
			} else {
				cs, clusters, gerr = ntfsBitmap{h: pool.hs[0]}.Geometry()
			}
			if gerr != nil {
				cs = 0
				say("%s the page and hibernation files are read as before (%v)", withColon(label), gerr)
			} else {
				if !pfRead {
					pfRead = true
					pfVals = pageFileValues()
				}
				dv := dev
				files, missing, fwhy := volumeFiles(func(rel string) (retrievalPointers, func(), error) { return openShadowFile(dv, rel) },
					pageFilesOn(label, pfVals), 0, slen, cs, clusters)
				for _, w := range fwhy {
					say("%s %s", label, w)
				}
				if len(missing) > 0 {
					say("%s not on this volume: %s", withColon(label), strings.Join(missing, ", "))
				}
				if l := filesLine(label, files); l != "" {
					say("%s", l)
				}
				_, vfiles = withFiles(nil, files)
				for _, f := range files {
					vn.Files = append(vn.Files, FileNote{Name: f.Path, Bytes: f.Bytes})
					vn.FilesNotRead += f.Bytes
				}
				if names := shadowStorageNames(dv); len(names) > 0 {
					if perr := backupPrivilege(); perr != nil {
						say("%s the backup privilege could not be enabled for this program (%v)", withColon(label), perr)
					}
					stores, gone, swhy := volumeFiles(func(rel string) (retrievalPointers, func(), error) { return openShadowFile(dv, rel) },
						names, 0, slen, cs, clusters)
					for _, w := range swhy {
						say("%s %s", label, w)
					}
					per, cat := splitStores(stores)
					_, vstore = withFiles(nil, cat)
					if len(per) > 0 {
						_, own := withFiles(nil, per)
						vfiles = mergeExtents(append(append([]transfer.Extent(nil), vfiles...), own...))
						vn.Files = append(vn.Files, storageNote(per))
						vn.FilesNotRead += skipBytes(per)
					}
					if l := storageLine(label, per, cat); l != "" {
						say("%s", l)
					}
					if len(swhy)+len(gone) > 0 {
						say("%s where %d of the %d shadow copy storage file(s) lie is not known: a difference found in them is taken for a write the record missed, and every block is compared then", withColon(label), len(swhy)+len(gone), len(names))
					}
				}
				// The boot status files (bootLogNames): on a mirrored
				// volume its halves differ there without a write Windows
				// saw.
				if boots, _, _ := volumeFiles(func(rel string) (retrievalPointers, func(), error) { return openShadowFile(dv, rel) },
					bootLogNames(os.Getenv("SystemRoot"), label), 0, slen, cs, clusters); len(boots) > 0 {
					_, own := withFiles(nil, boots)
					vstore = mergeExtents(append(append([]transfer.Extent(nil), vstore...), own...))
					say("%s", bootLogLine(label, boots))
				}
				// What the writers write into the shadow copy itself
				// (writerareas.go), as for a volume of one piece.
				if _, inSet := set.of(m.name); inSet && writerSet {
					if !storesRead {
						storesRead, stores = true, appStores()
					}
					paths, dirs, what := rewrittenPaths(label, stores, shadowDirLister(dv))
					ways := shadowRewriteWays(dv, pool, 0, slen, cs, clusters)
					res := rewrittenAreas(func(rel string) (retrievalPointers, func(), error) { return openShadowAny(dv, rel) },
						ways, paths, dirs, 0, slen, cs, clusters)
					vstore = mergeExtents(append(append([]transfer.Extent(nil), vstore...), res.Ext...))
					if l := rewriteLine(withColon(label), res, what); l != "" {
						say("%s", l)
					}
					fr := fntsFor(label, dv, ways)
					vstore = mergeExtents(append(append([]transfer.Extent(nil), vstore...), fr.Ext...))
					if fr.Cut != "" {
						vstore = mergeExtents(append(vstore, transfer.Extent{Offset: 0, Length: slen}))
					}
					if l := fntsLine(withColon(label), fr, slen); l != "" {
						say("%s", l)
					}
				}
			}
		}
		// Compared only where the file system has data that a shadow copy
		// keeps. Its free space, its page files and its shadow copy storage
		// are not kept, so the disk and the shadow copy differ there with a
		// right mapping too: on release 76 the check looked all over each
		// piece and refused every such volume of the lab, C: included (17
		// to 30 of 48 places differed, in step with each volume's share of
		// free space), and they were read while Windows ran again.
		notKept := mergeExtents(append(append(append([]transfer.Extent(nil), vfree...), vfiles...), vstore...))
		var ovs []overlay
		var onDisk []*winDisk
		why := ""
		for i, p := range m.pieces {
			d := byNum[p.Disk]
			if d == nil {
				continue // a disk left out of this migration: said in the pre-check
			}
			length := clipPiece(runs[i], p.Length&^int64(d.info.SectorSize-1), slen)
			if length <= 0 {
				continue
			}
			if o.Detail != nil {
				o.Detail("%s piece %d on %s (%d bytes from byte %d; %s): the places compared", label, i+1, d.info.Name, length, p.Start, runs[i].text())
			}
			same, differ, empty, unread, firstDiff, rerr := sameContent(d.raw.(*handlePool), pool, p, runs[i], length, onPiece(notKept, runs[i], 0, length), o.Detail)
			if differ > 0 && same < 3*differ {
				why = fmt.Sprintf("the data on %s do not agree with the shadow copy at the places Windows names (%d of %d places in use differ; %s)", d.info.Name, differ, same+differ, firstDiff)
				break
			}
			if o.Detail != nil {
				probeFree(o.Detail, d.raw.(*handlePool), pool, p, runs[i], length, onPiece(vfree, runs[i], 0, length))
			}
			line := pieceCheckLine(label, i+1, d.info.Name, length, p.Start, same, differ, empty, unread, rerr)
			if differ > 0 {
				line += " (" + firstDiff + ")"
			}
			o.logf("%s", line)
			ovs = append(ovs, overlay{start: p.Start, length: length, run: runs[i], pool: pool, what: label})
			onDisk = append(onDisk, d)
		}
		if why != "" {
			live(why)
			continue
		}
		o.logf("shadow copy of %s (%s, %s volume of %d pieces, %s): every piece is read from it", label, m.fs, kind, len(m.pieces), transfer.Human(slen))
		for _, l := range pending {
			o.logf("%s", l)
		}
		for i := range ovs {
			ov := &ovs[i]
			ov.cs = cs
			ov.freeOnly = onPiece(vfree, ov.run, ov.start, ov.length)
			ov.files = onPiece(vfiles, ov.run, ov.start, ov.length)
			ov.unstable = onPiece(vstore, ov.run, ov.start, ov.length)
			ov.free = ov.freeOnly
			if len(ov.files) > 0 {
				ov.free = mergeExtents(append(append([]transfer.Extent(nil), ov.freeOnly...), ov.files...))
			}
			onDisk[i].overlays = append(onDisk[i].overlays, *ov)
		}
		s.Volumes = append(s.Volumes, vn)
	}
	for _, v := range allVols {
		d := byNum[v.disk]
		if d == nil {
			continue
		}
		vext := transfer.Extent{Offset: v.start, Length: v.length}
		if v.fs != "NTFS" && v.fs != "ReFS" {
			// No shadow copy is asked for (liveVolumeWhy). Until release
			// 142 such a volume was passed over in silence: read live, in
			// no list, the cutover not held (a FAT32 data volume, the lab,
			// 2026-12-11).
			label := volumeLabel(v.name)
			if !volumeHasPath(v.name, label) || d.plain {
				quiet[v.disk] = append(quiet[v.disk], quietVolume(v.fs, v.length))
				readFull(v.disk, "", vext)
				continue
			}
			why := liveVolumeWhy(v.fs)
			o.logf("WARNING: %s", liveVolumeLine(label, v.fs, v.length, d.info.Name, why))
			mu.Lock()
			set.note.readLive(label, why)
			mu.Unlock()
			readFull(v.disk, label, vext)
			continue
		}
		dev, err := shadowOf(v.name)
		if err != nil {
			o.logf("WARNING: volume %s (%s) on %s: %v; this volume is read live (in full at the first copy, then where the record of writes names a write)", v.name, v.fs, d.info.Name, err)
			mu.Lock()
			set.note.readLive(volumeLabel(v.name), "no shadow copy: "+err.Error())
			mu.Unlock()
			readFull(v.disk, volumeLabel(v.name), vext)
			continue
		}
		pool, err := newHandlePool(dev, readHandles)
		if err != nil {
			o.logf("WARNING: cannot open shadow copy %s: %v; volume %s is read live (in full at the first copy, then where the record of writes names a write)", dev, err, v.name)
			mu.Lock()
			set.note.readLive(volumeLabel(v.name), "its shadow copy cannot be opened: "+err.Error())
			mu.Unlock()
			readFull(v.disk, volumeLabel(v.name), vext)
			continue
		}
		s.onClose(func() error { pool.close(); return nil })
		length := v.length
		for _, h := range pool.hs {
			ioctl(h, fsctlAllowExtendedDasdIO, nil, nil)
		}
		if sl, err := deviceLength(pool.hs[0]); err == nil && sl > 0 && sl < length {
			length = sl
		}
		length &^= int64(d.info.SectorSize - 1)
		// One name for a volume in every line: its drive letter when it
		// has one (seen on the lab: "shadow copy of \\?\Volume{...}\" and
		// then "F: NTFS ..." for the same volume).
		ov := overlay{start: v.start, length: length, pool: pool, what: volumeLabel(v.name)}
		o.logf("shadow copy of %s (%s, %s) on %s", ov.what, v.fs, transfer.Human(v.length), d.info.Name)
		// The volume's free space, from the shadow copy itself: the same
		// point in time as the data read from it.
		var vf *volumeFree
		err = errNotNTFS
		if v.fs == "NTFS" {
			vf, err = readVolumeFree(ntfsBitmap{h: pool.hs[0]}, v.start, length)
		}
		label := volumeLabel(v.name)
		vn := VolumeNote{Name: label, FS: v.fs, Disk: d.info.Name, Size: v.length}
		if err == nil {
			ov.free, ov.freeOnly, ov.cs = vf.Free, vf.Free, vf.ClusterSize
			vn.Used, vn.Free, vn.NotRead = vf.UsedBytes(), vf.FreeClusters*vf.ClusterSize, vf.FreeBytes
		} else {
			vn.Why = err.Error()
		}
		o.logf("%s", freeLine(label, v.fs, v.length, vf, err))
		if v.fs == "NTFS" {
			// The page and hibernation files, from the same shadow copy.
			var cs, clusters int64
			var gerr error
			if vf != nil {
				cs, clusters = vf.ClusterSize, vf.Clusters
			} else {
				cs, clusters, gerr = ntfsBitmap{h: pool.hs[0]}.Geometry()
			}
			if gerr != nil {
				o.logf("%s the page and hibernation files are read as before (%v)", withColon(label), gerr)
			} else {
				ov.cs = cs
				if !pfRead {
					pfRead = true
					pfVals = pageFileValues()
				}
				dv := dev
				files, missing, why := volumeFiles(func(rel string) (retrievalPointers, func(), error) { return openShadowFile(dv, rel) },
					pageFilesOn(label, pfVals), v.start, length, cs, clusters)
				for _, w := range why {
					o.logf("%s %s", label, w)
				}
				if len(missing) > 0 {
					o.logf("%s not on this volume: %s", withColon(label), strings.Join(missing, ", "))
				}
				if l := filesLine(label, files); l != "" {
					o.logf("%s", l)
				}
				ov.free, ov.files = withFiles(ov.free, files)
				for _, f := range files {
					vn.Files = append(vn.Files, FileNote{Name: f.Path, Bytes: f.Bytes})
					vn.FilesNotRead += f.Bytes
				}
				// The shadow copy storage, from the same shadow copy: where
				// it lies, for a copy that relies on the write record. The
				// shadow copy lists its own store too. Windows lets nobody
				// open these files, SYSTEM included, on the running volume
				// with or without the backup privilege, and on a shadow
				// copy only with it (lab, Windows 7 SP1, 2026-12-05).
				if names := shadowStorageNames(dv); len(names) > 0 {
					if perr := backupPrivilege(); perr != nil {
						o.logf("%s the backup privilege could not be enabled for this program (%v)", withColon(label), perr)
					}
					stores, gone, swhy := volumeFiles(func(rel string) (retrievalPointers, func(), error) { return openShadowFile(dv, rel) },
						names, v.start, length, cs, clusters)
					for _, w := range swhy {
						o.logf("%s %s", label, w)
					}
					per, cat := splitStores(stores)
					_, ov.unstable = withFiles(nil, cat)
					if len(per) > 0 {
						var own []transfer.Extent
						ov.free, own = withFiles(ov.free, per)
						ov.files = mergeExtents(append(append([]transfer.Extent(nil), ov.files...), own...))
						vn.Files = append(vn.Files, storageNote(per))
						vn.FilesNotRead += skipBytes(per)
					}
					if l := storageLine(label, per, cat); l != "" {
						o.logf("%s", l)
					}
					if len(swhy)+len(gone) > 0 {
						o.logf("%s where %d of the %d shadow copy storage file(s) lie is not known: a difference found in them is taken for a write the record missed, and every block is compared then", withColon(label), len(swhy)+len(gone), len(names))
					}
				}
				// What the writers write into the shadow copy itself
				// (writerareas.go): read and compared at this copy and the
				// next whatever the record says.
				if _, inSet := set.of(v.name); inSet && writerSet {
					if !storesRead {
						storesRead, stores = true, appStores()
					}
					paths, dirs, what := rewrittenPaths(label, stores, shadowDirLister(dv))
					ways := shadowRewriteWays(dv, pool, v.start, length, cs, clusters)
					res := rewrittenAreas(func(rel string) (retrievalPointers, func(), error) { return openShadowAny(dv, rel) },
						ways, paths, dirs, v.start, length, cs, clusters)
					ov.unstable = mergeExtents(append(append([]transfer.Extent(nil), ov.unstable...), res.Ext...))
					if l := rewriteLine(withColon(label), res, what); l != "" {
						o.logf("%s", l)
					}
					// The folders of the files Windows deletes inside the
					// shadow copy (fnts.go).
					fr := fntsFor(label, dv, ways)
					ov.unstable = mergeExtents(append(append([]transfer.Extent(nil), ov.unstable...), fr.Ext...))
					if fr.Cut != "" {
						ov.unstable = mergeExtents(append(ov.unstable, transfer.Extent{Offset: v.start, Length: length}))
					}
					if l := fntsLine(withColon(label), fr, length); l != "" {
						o.logf("%s", l)
					}
				}
			}
		}
		s.Volumes = append(s.Volumes, vn)
		d.overlays = append(d.overlays, ov)
	}
	for _, d := range byNum {
		sort.Slice(d.overlays, func(i, j int) bool { return d.overlays[i].start < d.overlays[j].start })
		for _, ov := range d.overlays {
			d.free = append(d.free, ov.free...)
			d.files = append(d.files, ov.files...)
			d.unstable = append(d.unstable, ov.unstable...)
		}
	}
	diskEdges(o, byNum, allVols, multiVols, liveFull, liveNames, quiet)
	cutTracked(o, tracked, false)
	rememberFree(tracked)
	return nil
}

// diskEdges: for each disk of this machine (not a volume read as a plain
// disk), what the record of writes cannot speak for outside the volumes
// read from shadow copies (partlayout.go): its partition layout, kept for
// the next copy; the space outside every volume and the volumes read live,
// read by the record and never evidence against it (when the partition
// table cannot be read: in full at every copy, as until release 142); and
// one quiet line for volumes without a letter that no shadow copy is made
// of.
func diskEdges(o *Options, byNum map[int]*winDisk, vols []volume, multi []multiVolume, liveFull map[int][]transfer.Extent, liveNames map[int][]string, quiet map[int][]string) {
	nums := make([]int, 0, len(byNum))
	for n := range byNum {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	for _, n := range nums {
		d := byNum[n]
		if d.plain {
			continue
		}
		var volExt []transfer.Extent
		type at struct {
			name, fs string
		}
		byStart := map[int64]at{}
		for _, v := range vols {
			if v.disk == n {
				volExt = append(volExt, transfer.Extent{Offset: v.start, Length: v.length})
				byStart[v.start] = at{v.name, v.fs}
			}
		}
		for _, m := range multi {
			for _, p := range m.pieces {
				if p.Disk == n {
					volExt = append(volExt, transfer.Extent{Offset: p.Start, Length: p.Length})
					byStart[p.Start] = at{m.name, m.fs}
				}
			}
		}
		if p, ok := d.raw.(*handlePool); ok {
			slots, err := parsePartTable(handleReader{p}, d.info.SectorSize)
			if err != nil {
				o.logf("%s: its partition table cannot be read (%v): a change of its partitions is not looked for", d.info.Name, err)
			} else {
				for i := range slots {
					if v, ok := byStart[slots[i].Start]; ok {
						slots[i].ID += "|" + strings.ToLower(v.name) + "|" + v.fs
						if l := volumeLabel(v.name); volumeHasPath(v.name, l) {
							slots[i].Label = l
						}
					}
				}
				d.layout, d.layoutKnown = slots, true
			}
		}
		// Release 143: with the partition layout known (a change of it is
		// read in full: ChangedSince, layoutChange), the space outside every
		// volume and the volumes read without a shadow copy are read where
		// the record names a write, and a difference there is no evidence
		// against the record (LiveAreas). Without it, as before: read in
		// full at every copy.
		byRecord := d.layoutKnown
		outside := outsideVolumes(d.info.Size, volExt)
		if l, read := outsideLine(d.info.Name, outside, byRecord); l != "" {
			o.logf("%s", l)
			switch {
			case byRecord:
				d.live = append(d.live, outside...)
			case read:
				d.unstable = append(d.unstable, outside...)
			}
		}
		if full := liveFull[n]; len(full) > 0 {
			var sum int64
			for _, e := range full {
				sum += e.Length
			}
			var named []string
			for _, l := range liveNames[n] {
				if l != "" {
					named = append(named, l)
				}
			}
			if len(named) > 0 {
				o.logf("%s", liveAreasLine(d.info.Name, sum, named, byRecord))
			}
			if byRecord {
				d.live = append(d.live, full...)
			} else {
				d.unstable = append(d.unstable, full...)
			}
		}
		if q := quiet[n]; len(q) > 0 {
			o.logf("%s", quietLine(d.info.Name, q, byRecord))
		}
		d.unstable = mergeExtents(d.unstable)
		d.live = mergeExtents(d.live)
	}
}

// volumeHasPath: the volume has a drive letter or a mount folder
// (volumeLabel names it by its GUID name otherwise).
func volumeHasPath(name, label string) bool {
	return label != "" && !strings.EqualFold(strings.TrimRight(label, `\`), strings.TrimRight(name, `\`))
}

// rememberFree notes what this pass leaves unread on its tracked disks, for
// the pass after it (freeHist), and their partition layout (layoutHist).
func rememberFree(disks []*winDisk) {
	for _, d := range disks {
		if d.tracker != nil && d.change != "" {
			// With the shadow copy storage: what the new VM got of it in
			// this pass is no more to be relied on than zeros.
			freeHistOf(d.num).add(d.change, append(append([]transfer.Extent(nil), d.free...), d.unstable...))
			if !d.plain && d.layoutKnown {
				layoutHistOf(d.num).add(d.change, d.layout)
			}
		}
	}
}

// cutTracked cuts the tracked disks together. The first cut of a pass
// names its token. A disk whose cut fails is not tracked in this pass: it
// is compared in full, and so is it in the next pass.
func cutTracked(o *Options, disks []*winDisk, first bool) {
	var nums []uint32
	var ds []*winDisk
	at := map[uint32]int{} // a drive's place in nums: each drive is cut once
	for _, d := range disks {
		if d.tracker != nil {
			for _, n := range d.drives() {
				if _, ok := at[n]; !ok {
					at[n] = len(nums)
					nums = append(nums, n)
				}
			}
			ds = append(ds, d)
		}
	}
	if len(ds) == 0 {
		return
	}
	toks, errs := ds[0].tracker.CutDisks(nums)
	for _, d := range ds {
		if !d.plain {
			i := at[d.num]
			if errs[i] != nil {
				trackingOff(o, d.info.Name, errs[i])
				d.tracker, d.change = nil, ""
				continue
			}
			if first {
				d.change = toks[i]
			}
			continue
		}
		// A volume read as a plain disk: the cuts of its pieces' drives.
		var perr error
		ptoks := make([]string, len(d.pieces))
		for k, p := range d.pieces {
			i := at[uint32(p.Disk)]
			if errs[i] != nil {
				perr = fmt.Errorf("PhysicalDrive%d, which a piece of the volume lies on: %v", p.Disk, errs[i])
				break
			}
			ptoks[k] = toks[i]
		}
		if perr != nil {
			trackingOff(o, d.info.Name, perr)
			d.tracker, d.change = nil, ""
			continue
		}
		if first {
			d.change = plainToken(d.pieces, ptoks)
		}
	}
}

// driveLength: the size of \\.\PhysicalDriveN.
func driveLength(num int) (int64, error) {
	h, err := openHandle(fmt.Sprintf(`\\.\PhysicalDrive%d`, num), syscall.GENERIC_READ)
	if err != nil {
		return 0, err
	}
	defer syscall.CloseHandle(h)
	return deviceLength(h)
}

// plainPieces finds, for every volume read as a plain disk, the pieces of
// disk it is made of and how each lies in the volume, so that the drives'
// records of writes can be read as the plain disk's (winplain.go). A
// volume whose layout Windows does not give in a form this program knows
// (RAID-5) keeps none, and that is said: each copy compares it in full.
func plainPieces(o *Options, plain map[string]*winDisk) {
	key := func(name string) string { return strings.ToLower(strings.TrimRight(name, `\`)) }
	vols, multi := listAllVolumes()
	for _, v := range vols {
		if d := plain[key(v.name)]; d != nil {
			d.pieces = []plainPiece{{VolPiece: VolPiece{Disk: v.disk, Start: v.start, Length: v.length}}}
		}
	}
	for _, m := range multi {
		d := plain[key(m.name)]
		if d == nil {
			continue
		}
		pr, _ := d.raw.(*plainRaw)
		runs, kind, err := mapMultiVolume(m, pr.volLen)
		if err != nil || len(runs) != len(m.pieces) {
			if err == nil {
				err = errors.New("its pieces could not all be placed")
			}
			o.logf("%s: no record of what is written to volume %s is kept (%v): each copy compares this disk in full", d.info.Name, volumeLabel(m.name), err)
			continue
		}
		for i, p := range m.pieces {
			d.pieces = append(d.pieces, plainPiece{VolPiece: p, run: runs[i]})
		}
		if o.Detail != nil {
			o.Detail("%s: volume %s is %s over %d piece(s) of disk; what is written to them is read as written to this disk", d.info.Name, volumeLabel(m.name), kind, len(m.pieces))
		}
	}
	var names []string
	for k := range plain {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		d := plain[k]
		if len(d.pieces) == 0 {
			continue
		}
		var on []string
		for _, n := range d.drives() {
			on = append(on, fmt.Sprintf("PhysicalDrive%d", n))
		}
		o.logf("%s: what Windows writes to this volume is recorded through the record of %s, where its %d piece(s) lie", d.info.Name, strings.Join(on, ", "), len(d.pieces))
	}
}

// tracking is the one write tracker of this process (internal/wintrack).
// It is started at the first pass and kept running, because only a tracker
// that ran without a break since the last pass can say what that pass
// missed.
var tracking struct {
	sync.Mutex
	started bool
	ended   bool // StopTracking: never started again in this process
	t       *wintrack.Tracker
	said    map[string]bool
}

// trackingLog is where the tracker's own messages go: the current pass's
// log. It has its own lock: the tracker speaks while it is being started,
// with the lock of tracking held by whoever starts it.
var trackingLog struct {
	sync.Mutex
	logf func(string, ...interface{})
}

// localTracker returns the process's write tracker, starting it (with its
// self-test) at the first call; nil when tracking is not possible here
// (said once in the log).
func localTracker(o *Options) *wintrack.Tracker {
	tracking.Lock()
	defer tracking.Unlock()
	trackingLog.Lock()
	trackingLog.logf = o.Logf // the tracker's own messages go to the current pass's log
	trackingLog.Unlock()
	if tracking.ended {
		return nil
	}
	if tracking.t != nil {
		if err := tracking.t.Ended(); err != nil {
			// Something else on this machine ended the session (a trace
			// tool, or a task of Windows itself on a Windows that has only
			// the one NT Kernel Logger). A new tracker: its tokens are its
			// own, so this pass compares everything and the next one reads
			// only what was written again.
			tracking.t.Close()
			tracking.t, tracking.started = nil, false
			o.logf("write tracking ended since the pass before (%v): it is started again. This pass compares the whole disks; later passes read only what was written", err)
		}
	}
	if !tracking.started {
		tracking.started = true
		t, err := wintrack.Start(wintrack.Config{Logf: func(f string, a ...interface{}) {
			trackingLog.Lock()
			l := trackingLog.logf
			trackingLog.Unlock()
			if l != nil {
				l(f, a...)
			}
		}})
		if err != nil {
			// Tried again at the next pass: what stood in the way (another
			// program holding the session) may be gone by then.
			tracking.started = false
			o.logf("write tracking is not in use in this pass: %v. The next pass compares the whole disks, as before, and tries again.", err)
			return nil
		}
		tracking.t = t
		note := ""
		if f, ok := platform.GetFeature("windows", "write-tracking"); ok && f.Note != "" {
			note = "; " + f.Note
		}
		o.logf("write tracking: later passes read only the areas written since the pass before (%s%s)", t.Describe(), note)
	}
	return tracking.t
}

// StopTracking ends write tracking for good in this process: the kernel
// trace session is stopped, so that nothing keeps tracing the disks after
// the agent has gone. Later passes of this process compare everything.
func StopTracking() {
	tracking.Lock()
	t := tracking.t
	tracking.t, tracking.started, tracking.ended = nil, true, true
	tracking.Unlock()
	if t != nil {
		t.Close()
	}
}

// trackingOff says, once per disk and reason, why a disk's written areas
// are not known.
func trackingOff(o *Options, disk string, err error) {
	tracking.Lock()
	defer tracking.Unlock()
	if tracking.said == nil {
		tracking.said = map[string]bool{}
	}
	k := disk + "\x00" + err.Error()
	if tracking.said[k] {
		return
	}
	tracking.said[k] = true
	o.logf("write tracking is not in use for %s: %v. Later passes compare this disk in full.", disk, err)
}

// ThawGuard does nothing on Windows.
func ThawGuard(args []string) {}

// localAliases: hardware-bound device names are a Linux matter.
func localAliases([]inventory.Disk) map[string]string { return nil }
