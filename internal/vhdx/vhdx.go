// Package vhdx reads Hyper-V virtual disks: VHDX (.vhdx, .avhdx) and the
// older VHD (.vhd, .avhd), fixed, dynamic and differencing, without any
// driver or tool. It only ever reads. A disk is presented as an io.ReaderAt
// over its virtual size; areas that hold no data read as zeros and are left
// out of Allocated, so a sender can skip them without reading.
//
// Sources: [MS-VHDX] "Virtual Hard Disk v2 (VHDX) File Format" and the
// "Virtual Hard Disk Image Format Specification" (VHD, Microsoft, 2006).
//
// What is verified against a third-party producer (qemu-img, see
// testdata/make.sh): VHDX fixed and dynamic (two block sizes), VHD fixed and
// dynamic. The differencing paths (VHDX parent chains with sector bitmaps,
// VHD differencing) are tested only against a writer in this package's own
// tests: they are self-consistent and follow the published format, but no
// file written by Hyper-V has been read yet.
package vhdx

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"hcimig/internal/transfer"
)

// ErrLogNotEmpty: the VHDX file has log entries that were never applied
// (LogGuid set). The file was not closed cleanly or is open in a running VM;
// its metadata and data may be stale until Hyper-V replays the log.
var ErrLogNotEmpty = errors.New("the VHDX file has unreplayed log entries (it was not closed cleanly, or a running VM has it open); it cannot be read as if it were clean")

// ErrParentMismatch: a differencing file's parent is not the file it was
// created on (the parent was modified or replaced).
var ErrParentMismatch = errors.New("the parent file does not match the differencing file (its identity differs: it was modified, replaced or restored since the child was created)")

// File is one open file of a chain.
type File interface {
	io.ReaderAt
	io.Closer
	Size() (int64, error)
}

// Options controls OpenWith.
type Options struct {
	// OpenFile opens one file of the chain (nil: open read-only in a mode
	// that does not block or get blocked by a running VM, see OpenShared).
	OpenFile func(path string) (File, error)
	// ParentPath returns the paths to try for a parent, in order. locator
	// holds the parent locator entries ("relative_path",
	// "absolute_win32_path", "volume_path", "parent_linkage", ...). nil:
	// DefaultParentPaths.
	ParentPath func(child string, locator map[string]string) []string
}

// maxChain bounds a parent chain (and stops a loop of files naming each
// other).
const maxChain = 64

// layer is one file of a chain.
type layer interface {
	size() int64
	// read fills p with the virtual bytes at off (off+len(p) <= size()).
	// Ranges this file does not hold are read through parent.
	read(p []byte, off int64, parent func(p []byte, off int64) error) error
	// allocated appends the byte ranges this file holds data for.
	allocated(out []transfer.Extent) []transfer.Extent
	close() error
}

// Disk is an opened virtual disk with its parents.
type Disk struct {
	layers []layer
	files  []File // of the layers, in the same order
	paths  []string
	ends   []int64 // of the files, as they were opened
	format string
	kind   string
	lss    int
	pss    int
	bs     int64
}

// Open opens a virtual disk file and its parents read-only.
func Open(path string) (*Disk, error) { return OpenWith(path, Options{}) }

// OpenWith is Open with options.
func OpenWith(path string, o Options) (*Disk, error) {
	if o.OpenFile == nil {
		o.OpenFile = OpenShared
	}
	if o.ParentPath == nil {
		o.ParentPath = DefaultParentPaths
	}
	d := &Disk{}
	ok := false
	defer func() {
		if !ok {
			d.Close()
		}
	}()
	cur := path
	var want *identity // what the next file must be (from the child's locator)
	for depth := 0; ; depth++ {
		if depth >= maxChain {
			return nil, fmt.Errorf("vhdx: parent chain of %s is longer than %d files (loop?)", path, maxChain)
		}
		var (
			l     layer
			file  File
			info  *layerInfo
			err   error
			found string
		)
		if want == nil {
			f, ferr := o.OpenFile(cur)
			if ferr != nil {
				return nil, fmt.Errorf("vhdx: opening %s: %w", cur, ferr)
			}
			l, info, err = openLayer(f, cur)
			if err != nil {
				f.Close()
				return nil, err
			}
			file, found = f, cur
		} else {
			cands := o.ParentPath(cur, want.locator)
			var tried []string
			for _, c := range cands {
				f, ferr := o.OpenFile(c)
				if ferr != nil {
					tried = append(tried, fmt.Sprintf("%s: %v", c, ferr))
					continue
				}
				l, info, err = openLayer(f, c)
				if err != nil {
					f.Close()
					return nil, fmt.Errorf("vhdx: parent of %s: %w", cur, err)
				}
				file, found = f, c
				break
			}
			if l == nil {
				if len(tried) == 0 {
					return nil, fmt.Errorf("vhdx: %s is a differencing disk but its parent locator names no usable path", cur)
				}
				return nil, fmt.Errorf("vhdx: parent of %s not found; tried %s", cur, strings.Join(tried, "; "))
			}
			if info.format != want.format {
				l.close()
				return nil, fmt.Errorf("vhdx: parent %s of %s is a %s file, expected %s", found, cur, strings.ToUpper(info.format), strings.ToUpper(want.format))
			}
			if !want.matches(info) {
				l.close()
				return nil, fmt.Errorf("vhdx: %s (parent of %s): %w", found, cur, ErrParentMismatch)
			}
		}
		d.layers = append(d.layers, l)
		d.files = append(d.files, file)
		d.paths = append(d.paths, found)
		end, err := file.Size()
		if err != nil {
			return nil, fmt.Errorf("vhdx: the size of %s: %w", found, err)
		}
		d.ends = append(d.ends, end)
		if depth == 0 {
			d.format, d.kind, d.lss, d.pss, d.bs = info.format, info.kind, info.lss, info.pss, info.blockSize
		}
		if info.parent == nil {
			break
		}
		want, cur = info.parent, found
	}
	ok = true
	return d, nil
}

// layerInfo is what openLayer learns about a file.
type layerInfo struct {
	format    string // vhdx | vhd
	kind      string // fixed | dynamic | differencing
	lss, pss  int
	blockSize int64
	ids       []string  // identities a child's locator may name (VHDX DataWriteGuid; VHD UniqueId)
	parent    *identity // nil: no parent
}

// identity is what a child expects of its parent.
type identity struct {
	format  string
	ids     []string // any of these
	locator map[string]string
}

func (w *identity) matches(info *layerInfo) bool {
	for _, a := range w.ids {
		for _, b := range info.ids {
			if a != "" && strings.EqualFold(a, b) {
				return true
			}
		}
	}
	return false
}

func openLayer(f File, path string) (layer, *layerInfo, error) {
	sig := make([]byte, 8)
	if _, err := f.ReadAt(sig, 0); err != nil && err != io.EOF {
		return nil, nil, fmt.Errorf("vhdx: reading %s: %w", path, err)
	}
	if string(sig) == "vhdxfile" {
		l, info, err := openVHDX(f)
		if err != nil {
			return nil, nil, fmt.Errorf("vhdx: %s: %w", path, err)
		}
		return l, info, nil
	}
	l, info, err := openVHD(f)
	if err != nil {
		return nil, nil, fmt.Errorf("vhdx: %s: %w", path, err)
	}
	return l, info, nil
}

// Size is the virtual size in bytes.
func (d *Disk) Size() int64 { return d.layers[0].size() }

// Format is "vhdx" or "vhd".
func (d *Disk) Format() string { return d.format }

// Kind is "fixed", "dynamic" or "differencing" (of the file opened).
func (d *Disk) Kind() string { return d.kind }

// LogicalSectorSize is 512 or 4096 (VHD: 512).
func (d *Disk) LogicalSectorSize() int { return d.lss }

// PhysicalSectorSize is 512 or 4096 (VHD: 512).
func (d *Disk) PhysicalSectorSize() int { return d.pss }

// BlockSize is the allocation unit of the file opened (fixed VHD: 0).
func (d *Disk) BlockSize() int64 { return d.bs }

// Chain lists the files opened, the one given to Open first, the base last.
func (d *Disk) Chain() []string { return append([]string(nil), d.paths...) }

// MergedAway names a file of the chain that no longer holds what it held when it
// was opened; "" while every file does. When a checkpoint is removed, Hyper-V
// merges its file into the one below, cuts it to its first 4 MB and deletes it.
// That it is open here keeps nothing: every read past the cut says "end of
// file" (seen on Windows Server 2022). A file that is read has no other reason
// to become shorter.
func (d *Disk) MergedAway() string {
	for i, f := range d.files {
		if n, err := f.Size(); err != nil || n < d.ends[i] {
			return d.paths[i]
		}
	}
	return ""
}

// Close closes every file of the chain.
func (d *Disk) Close() error {
	var first error
	for _, l := range d.layers {
		if err := l.close(); err != nil && first == nil {
			first = err
		}
	}
	d.layers = nil
	return first
}

// ReadAt reads the virtual disk. It is safe for concurrent use. Like
// os.File, it returns io.EOF when the read reaches past the end.
func (d *Disk) ReadAt(p []byte, off int64) (int, error) {
	if len(d.layers) == 0 {
		return 0, errors.New("vhdx: disk is closed")
	}
	if off < 0 {
		return 0, errors.New("vhdx: negative offset")
	}
	size := d.Size()
	if off >= size {
		return 0, io.EOF
	}
	n := len(p)
	var eof error
	if int64(n) > size-off {
		n, eof = int(size-off), io.EOF
	}
	if err := d.readLayer(0, p[:n], off); err != nil {
		return 0, err
	}
	return n, eof
}

func (d *Disk) readLayer(i int, p []byte, off int64) error {
	if i >= len(d.layers) {
		zero(p)
		return nil
	}
	l := d.layers[i]
	sz := l.size()
	if off >= sz {
		zero(p) // a parent smaller than its child: the rest is zeros
		return nil
	}
	if int64(len(p)) > sz-off {
		zero(p[sz-off:])
		p = p[:sz-off]
	}
	return l.read(p, off, func(q []byte, o int64) error { return d.readLayer(i+1, q, o) })
}

// Allocated returns the sorted, merged byte ranges that hold data in any
// file of the chain; everything else reads as zeros (transfer.AllocHinter).
// Fixed files report their whole size. ok is always true for an open disk.
func (d *Disk) Allocated() ([]transfer.Extent, bool) {
	if len(d.layers) == 0 {
		return nil, false
	}
	var all []transfer.Extent
	for _, l := range d.layers {
		all = l.allocated(all)
	}
	return mergeExtents(all, d.Size()), true
}

var _ transfer.AllocHinter = (*Disk)(nil)

func mergeExtents(in []transfer.Extent, size int64) []transfer.Extent {
	sort.Slice(in, func(i, j int) bool { return in[i].Offset < in[j].Offset })
	var out []transfer.Extent
	for _, e := range in {
		if e.Offset >= size || e.Length <= 0 {
			continue
		}
		if e.Offset+e.Length > size {
			e.Length = size - e.Offset
		}
		if n := len(out); n > 0 && out[n-1].Offset+out[n-1].Length >= e.Offset {
			if end := e.Offset + e.Length; end > out[n-1].Offset+out[n-1].Length {
				out[n-1].Length = end - out[n-1].Offset
			}
			continue
		}
		out = append(out, e)
	}
	return out
}

func zero(p []byte) {
	for i := range p {
		p[i] = 0
	}
}

// readFull reads exactly len(p) bytes of f at off.
func readFull(f io.ReaderAt, p []byte, off int64) error {
	n, err := f.ReadAt(p, off)
	if n == len(p) {
		return nil
	}
	if err == nil || err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return fmt.Errorf("reading %d bytes at file offset %d: %w", len(p), off, err)
}

// DefaultParentPaths resolves a parent locator: the relative path next to
// the child first, then the absolute Win32 path, then the volume path.
// Backslashes are path separators on every system.
func DefaultParentPaths(child string, loc map[string]string) []string {
	var out []string
	add := func(p string) {
		if p == "" {
			return
		}
		for _, x := range out {
			if x == p {
				return
			}
		}
		out = append(out, p)
	}
	dir := filepath.Dir(child)
	if rel := loc["relative_path"]; rel != "" {
		add(filepath.Join(dir, nativeSep(rel)))
	}
	if abs := loc["absolute_win32_path"]; abs != "" {
		if runtime.GOOS == "windows" {
			add(abs)
		} else {
			// On another system only the file name can help: try it next
			// to the child.
			add(nativeSep(abs))
			add(filepath.Join(dir, baseWin(abs)))
		}
	}
	if vol := loc["volume_path"]; vol != "" && runtime.GOOS == "windows" {
		add(vol)
	}
	return out
}

func nativeSep(p string) string {
	if os.PathSeparator == '\\' {
		return strings.ReplaceAll(p, "/", `\`)
	}
	return strings.ReplaceAll(p, `\`, "/")
}

func baseWin(p string) string {
	if i := strings.LastIndexAny(p, `\/`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// osFile adapts *os.File to File.
type osFile struct{ *os.File }

func (f osFile) Size() (int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}
