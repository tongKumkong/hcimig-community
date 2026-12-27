package source

// Page files and the hibernation file of the Windows agent's NTFS volumes.
//
// Their clusters are treated exactly like free space (fsfree.go,
// transfer.FreeSpaceHinter): not read, compared as zeros, zeros on the new
// VM, and a block that touches them is never evidence against the record of
// written areas. Why: VSS does not keep their content. The memory manager
// writes the page file all the time and those writes are not saved before
// they land, so reading its clusters through two shadow copies gives two
// different answers with no write recorded in between. On a Windows Server
// 2019 lab machine with a 1408 MiB page file, 19 check blocks inside it
// differed in the second pass, the third pass took the record for wrong and
// compared the whole disk: every cutover would have taken time in
// proportion to the disk instead of to what changed.
//
// The files: the root pagefile.sys and swapfile.sys of every NTFS volume
// read from a shadow copy, every other page file the registry names on such
// a volume (Session Manager\Memory Management, ExistingPageFiles and
// PagingFiles), and the root hiberfil.sys. Their clusters stay allocated in
// the copied file system (the MFT is copied as it is): only their content
// becomes zeros. Why zeros are safe:
//
//   - A page file holds nothing a starting Windows reads back: the memory
//     manager takes it over at boot and writes a page before it reads it.
//     The one exception is a crash dump: after a blue screen Windows writes
//     the dump into the page file and turns it into MEMORY.DMP at the next
//     start. A dump waiting there when the copy is made is not carried over
//     (the log line says so).
//   - swapfile.sys (Windows 8 and later) is a page file for store apps, set
//     up anew at every start.
//   - hiberfil.sys: a zeroed file has no valid header ("hibr", "HIBR",
//     "wake"), so the boot manager finds no image to resume and starts
//     Windows normally (with fast startup too: there is no hibernated kernel
//     session to load). It is the state Windows itself leaves the file in
//     after it has resumed. A running source can never be resumed from its
//     hibernation file anyway: it is running. The guest adaptation
//     (bootimg/rootfs/usr/lib/hcimig/finalize.sh) does the same to the first
//     page of a file that does hold a hibernated system (a source that was
//     read while it was off); ntfs-3g, used when ntfs3 refuses the volume,
//     deletes such a file (remove_hiberfile). A zeroed one is the "not
//     hibernated" case for both. Windows writes the file anew when it
//     hibernates or shuts down with fast startup.
//
// The extents come from the shadow copy itself: the same point in time as
// the data and the allocation bitmap. A file that grew after the shadow
// copy took free clusters (free in this pass's bitmap); clusters it gave
// back and that another file then used were written, so the record names
// them. Each pass asks again.
//
// Any doubt reads the file as before: a file that is missing, cannot be
// opened, is a link or a folder, does not carry the system mark Windows
// gives these files, is resident in the MFT, is compressed, or gives any
// error halfway
// keeps none of its ranges, and the log says why (one line per file, never
// fatal).

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"hcimig/internal/transfer"
)

// retrievalPointers is one file on a shadow copy that can say where its
// clusters are (on Windows: FSCTL_GET_RETRIEVAL_POINTERS).
type retrievalPointers interface {
	// Pointers returns the raw RETRIEVAL_POINTERS_BUFFER that describes the
	// file from cluster vcn of the file on, and whether more of the file
	// follows (the buffer was full: ERROR_MORE_DATA).
	Pointers(vcn int64) (buf []byte, more bool, err error)
}

var (
	// errFileMissing: the file is not on the volume.
	errFileMissing = errors.New("not on this volume")
	// errNoClusters: the file has no clusters of its own (resident in the
	// MFT, or empty).
	errNoClusters = errors.New("it has no clusters of its own (resident in the file table, or empty)")
	// errCompressed: a compressed file's runs do not map to its content.
	errCompressed = errors.New("it is compressed")
	// errNotPlain: only a plain file that Windows marks as a system file is
	// taken for a page or hibernation file. A link of that name would lead
	// to another file's clusters, and an ordinary file that only has the
	// name holds somebody's data.
	errNotPlain = errors.New("it is not a plain system file (a link, a folder, or a file without the system mark), so it is not taken for a page or hibernation file")
)

// vcnRun is one entry of a RETRIEVAL_POINTERS_BUFFER: the file's clusters
// up to next (exclusive) start at lcn on the volume (-1: not allocated).
type vcnRun struct{ next, lcn int64 }

// parseRetrievalPointers reads a RETRIEVAL_POINTERS_BUFFER: ExtentCount
// (DWORD, then 4 bytes of padding), StartingVcn (LARGE_INTEGER), then
// ExtentCount pairs of NextVcn and Lcn (LARGE_INTEGER each).
func parseRetrievalPointers(buf []byte) (start int64, runs []vcnRun, err error) {
	if len(buf) < 16 {
		return 0, nil, fmt.Errorf("the file's cluster list came back short (%d bytes)", len(buf))
	}
	n := int64(uint32(buf[0]) | uint32(buf[1])<<8 | uint32(buf[2])<<16 | uint32(buf[3])<<24)
	if 16+16*n > int64(len(buf)) {
		return 0, nil, fmt.Errorf("the file's cluster list names %d runs in %d bytes", n, len(buf))
	}
	start = leInt64(buf[8:])
	for i := int64(0); i < n; i++ {
		e := buf[16+16*i:]
		runs = append(runs, vcnRun{next: leInt64(e), lcn: leInt64(e[8:])})
	}
	return start, runs, nil
}

func leInt64(b []byte) int64 {
	var v uint64
	for i := 7; i >= 0; i-- {
		v = v<<8 | uint64(b[i])
	}
	return int64(v)
}

// pointerCalls bounds the calls for one file (each gives at least one run):
// a page file fragmented beyond this many pieces is read as before.
var pointerCalls = 1 << 16

// fileRanges maps a file's runs to byte ranges of the disk, sorted and
// merged. base: where the volume starts on the disk; limit: the bytes of
// the volume that are read (ranges are cut there); cs: bytes per cluster;
// clusters: the volume's cluster count (a run beyond it is an error). Any
// error: nothing is kept.
func fileRanges(rp retrievalPointers, base, limit, cs, clusters int64) ([]transfer.Extent, error) {
	var out []transfer.Extent
	vcn := int64(0)
	for call := 0; ; call++ {
		if call == pointerCalls {
			return nil, fmt.Errorf("it lies in more pieces than are followed (%d calls)", call)
		}
		buf, more, err := rp.Pointers(vcn)
		if err != nil {
			if call > 0 && !more && errors.Is(err, errNoClusters) {
				break // the end of the file reached exactly
			}
			return nil, err
		}
		start, runs, err := parseRetrievalPointers(buf)
		if err != nil {
			return nil, err
		}
		if len(runs) == 0 {
			if more {
				return nil, errors.New("the file's cluster list came back empty but not complete")
			}
			break
		}
		if start < 0 || start > vcn {
			return nil, fmt.Errorf("the file's cluster list from cluster %d starts at cluster %d", vcn, start)
		}
		prev := start
		for _, r := range runs {
			if r.next <= prev {
				return nil, fmt.Errorf("the file's cluster list goes backwards at cluster %d", prev)
			}
			n := r.next - prev
			if r.lcn != -1 {
				if r.lcn < 0 || r.lcn+n > clusters {
					return nil, fmt.Errorf("the file's clusters %d to %d lie outside the volume's %d clusters", r.lcn, r.lcn+n, clusters)
				}
				a, b := r.lcn*cs, (r.lcn+n)*cs
				if b > limit {
					b = limit
				}
				if a < b {
					out = append(out, transfer.Extent{Offset: base + a, Length: b - a})
				}
			}
			prev = r.next
		}
		if prev <= vcn {
			return nil, fmt.Errorf("the file's cluster list does not move past cluster %d", vcn)
		}
		vcn = prev
		if !more {
			break
		}
	}
	return mergeExtents(out), nil
}

// mergeExtents sorts byte ranges and merges those that touch or overlap.
func mergeExtents(ext []transfer.Extent) []transfer.Extent {
	out := make([]transfer.Extent, 0, len(ext))
	for _, e := range ext {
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

// shadowStorageSuffix ends the names of the files in a volume's System
// Volume Information folder in which Windows keeps its shadow copies (the
// provider's id): the catalogue is named so, and each shadow copy's store
// "{its id}{this}". What a shadow copy shows of these files is not held
// still, and it changes without a write that the disk trace records. Seen
// on the lab (Windows 7 SP1, twice): the check blocks that differed with no
// write recorded all lay in such a file ("fsutil volume querycluster"), the
// record was called wrong, and every later copy compared the whole disk.
// Windows itself lists them as not to be backed up (FilesNotToBackup).
const shadowStorageSuffix = "{3808876b-c176-4e48-b7ae-04046e6cc752}"

// shadowStorageDir is their folder, from the volume's root.
const shadowStorageDir = `\System Volume Information`

// isShadowStorage: the name (without its folder) is one of those files.
func isShadowStorage(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), shadowStorageSuffix)
}

// isShadowCatalog: the name (without its folder) is the catalogue of the
// volume's shadow copies, not the store of one of them.
func isShadowCatalog(name string) bool {
	return strings.EqualFold(name, shadowStorageSuffix)
}

// splitStores parts a volume's shadow copy storage files into the stores of
// its shadow copies and the catalogue.
//
// The stores are not read, like a page file: zeros on the new VM. Windows
// itself names these files as not to be backed up (FilesNotToBackup), and a
// volume copied through a shadow copy loses its shadow copies at the first
// start of the new VM whatever was copied (lab, Windows Server 2022, three
// migrations: Volsnap 29 "the shadow copies of volume C: were aborted
// during detection", the store files left behind as dead weight). Reading
// them again at every copy cost 2.6 to 4 GiB of a copy that otherwise read
// 3 GiB, the final copy of the cutover included; a file server keeps tens
// of gigabytes there.
//
// The catalogue (a small file) is still read like any file, every time: the
// volume's boot area points at it, and Windows finds a catalogue it can
// read, naming stores that are empty.
func splitStores(files []skipFile) (stores, catalog []skipFile) {
	for _, f := range files {
		name := f.Path
		if i := strings.LastIndex(name, `\`); i >= 0 {
			name = name[i+1:]
		}
		if isShadowCatalog(name) {
			catalog = append(catalog, f)
		} else {
			stores = append(stores, f)
		}
	}
	return stores, catalog
}

// skipBytes: what is not read of the files, in all.
func skipBytes(files []skipFile) (n int64) {
	for _, f := range files {
		n += f.Bytes
	}
	return n
}

// storageNote is the entry for the stores among a volume's files that are
// not read (one for all of them: there can be hundreds).
func storageNote(stores []skipFile) FileNote {
	return FileNote{Name: fmt.Sprintf(`%s\*%s (shadow copy storage, %d file(s))`, shadowStorageDir, shadowStorageSuffix, len(stores)), Bytes: skipBytes(stores), Stores: len(stores)}
}

// storageLine is the log line for the shadow copy storage of one volume
// ("" when none).
func storageLine(label string, stores, catalog []skipFile) string {
	if len(stores)+len(catalog) == 0 {
		return ""
	}
	l := fmt.Sprintf("%s shadow copy storage: %s in %d file(s) in System Volume Information not read; they are zeros on the new VM. "+
		"Windows drops the shadow copies of a copied volume at its first start, so restore points and previous versions do not come along (the source keeps its own)",
		label, transfer.Human(skipBytes(stores)), len(stores))
	if len(stores) == 0 {
		l = label + " shadow copy storage: no shadow copy has a store on this volume"
	}
	if len(catalog) > 0 {
		l += fmt.Sprintf(". Their catalogue (%s) is read at every copy and is not used to check the record", transfer.Human(skipBytes(catalog)))
	}
	return l
}

// rootSkipFiles: the files looked for at the root of every NTFS volume.
var rootSkipFiles = []string{`\pagefile.sys`, `\swapfile.sys`, `\hiberfil.sys`}

// pageFilesOn returns, for the volume with the drive letter letter ("C:"),
// the page files the registry names on it, as paths from the volume's root
// (`\pagefile.sys`), together with the root files every volume is checked
// for, without repeats (case ignored). values: the strings of
// ExistingPageFiles ("\??\C:\pagefile.sys") and PagingFiles
// ("C:\pagefile.sys 1024 4096", "?:\pagefile.sys": a system-managed file on
// any volume, whose name is already in the root list). letter "" (a volume
// without a drive letter): the root list only.
func pageFilesOn(letter string, values []string) []string {
	out := append([]string(nil), rootSkipFiles...)
	seen := map[string]bool{}
	for _, s := range out {
		seen[strings.ToLower(s)] = true
	}
	if len(letter) != 2 || letter[1] != ':' {
		return out
	}
	for _, v := range values {
		p := strings.TrimSpace(v)
		p = strings.TrimPrefix(p, `\??\`)
		p = strings.TrimPrefix(p, `\\?\`)
		// PagingFiles: "path [min max]"; a path may hold spaces itself.
		for k := 0; k < 2; k++ {
			i := strings.LastIndexByte(p, ' ')
			if i < 0 || !allDigits(p[i+1:]) {
				break
			}
			p = strings.TrimSpace(p[:i])
		}
		if len(p) < 4 || p[1] != ':' || p[2] != '\\' || !strings.EqualFold(p[:2], letter) {
			continue
		}
		rel := p[2:]
		if k := strings.ToLower(rel); !seen[k] {
			seen[k] = true
			out = append(out, rel)
		}
	}
	return out
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// skipFile is one file of a volume whose clusters are not read.
type skipFile struct {
	Path  string // from the volume's root: \pagefile.sys
	Bytes int64  // what is not read of it
	Ext   []transfer.Extent
}

// volumeFiles looks up the files of one volume on its shadow copy. open
// opens a file by its path from the volume's root (errFileMissing when it
// is not there) and returns its cluster list and how to close it. It
// returns the files found, the missing ones, and one line per file that is
// read as before for another reason.
func volumeFiles(open func(rel string) (retrievalPointers, func(), error), rels []string, base, limit, cs, clusters int64) (files []skipFile, missing, why []string) {
	return placeFiles(func(rel string) ([]transfer.Extent, error) {
		rp, closeFn, err := open(rel)
		if err != nil {
			return nil, err
		}
		defer closeFn()
		return fileRanges(rp, base, limit, cs, clusters)
	}, rels)
}

// placeFiles is volumeFiles for files whose places lies says.
func placeFiles(lies func(rel string) ([]transfer.Extent, error), rels []string) (files []skipFile, missing, why []string) {
	for _, rel := range rels {
		ext, err := lies(rel)
		if errors.Is(err, errFileMissing) {
			missing = append(missing, strings.TrimPrefix(rel, `\`))
			continue
		}
		if err != nil {
			why = append(why, fmt.Sprintf("%s: read as before, %v", strings.TrimPrefix(rel, `\`), err))
			continue
		}
		f := skipFile{Path: rel, Ext: ext}
		for _, e := range ext {
			f.Bytes += e.Length
		}
		if f.Bytes > 0 {
			files = append(files, f)
		}
	}
	return files, missing, why
}

// filesLine is the log line for the files of one volume ("" when none).
func filesLine(label string, files []skipFile) string {
	if len(files) == 0 {
		return ""
	}
	var total int64
	var each []string
	for _, f := range files {
		total += f.Bytes
		each = append(each, strings.TrimPrefix(f.Path, `\`)+" "+transfer.Human(f.Bytes))
	}
	return fmt.Sprintf("%s page file and hibernation file: %s in %d file(s) not read (%s); they are zeros on the new VM and Windows makes them anew. A crash dump that a blue screen left in the page file is not carried over",
		label, transfer.Human(total), len(files), strings.Join(each, ", "))
}

// withFiles adds the files' ranges to a volume's free ranges (sorted and
// merged; the two may touch) and returns them with the files' own ranges.
func withFiles(free []transfer.Extent, files []skipFile) (all, own []transfer.Extent) {
	if len(files) == 0 {
		return free, nil
	}
	for _, f := range files {
		own = append(own, f.Ext...)
	}
	own = mergeExtents(own)
	all = mergeExtents(append(append([]transfer.Extent(nil), free...), own...))
	return all, own
}

// ---------------------------------------------------------------------------
// What holds a cluster (transfer.ClusterOwnerNamer)

// ownerCluster picks the cluster of a volume to ask about for a block at
// off (bytes of the disk, bs long): the first cluster of the block inside
// the volume [start, start+length) that the bitmap does not call free.
// ok false: none.
func ownerCluster(off, bs, start, length, cs int64, free []transfer.Extent) (lcn int64, ok bool) {
	a, b := off, off+bs
	if a < start {
		a = start
	}
	if b > start+length {
		b = start + length
	}
	if a >= b || cs <= 0 {
		return 0, false
	}
	c := (a - start) / cs
	for {
		at := start + c*cs
		if at >= b {
			return 0, false
		}
		i := sort.Search(len(free), func(i int) bool { return free[i].Offset+free[i].Length > at })
		if i < len(free) && free[i].Offset <= at && free[i].Offset+free[i].Length >= at+cs {
			// Wholly free: go past the free range.
			end := free[i].Offset + free[i].Length
			c = (end - start + cs - 1) / cs
			continue
		}
		return c, true
	}
}

// ownerClusters: up to parts clusters to ask about for a block, spread
// over it: the first one in use in each of its parts equal pieces.
func ownerClusters(off, bs, start, length, cs int64, free []transfer.Extent, parts int) []int64 {
	var out []int64
	if parts < 1 || bs < int64(parts) {
		parts = 1
	}
	step := bs / int64(parts)
	for k := 0; k < parts; k++ {
		n := step
		if k == parts-1 {
			n = bs - step*int64(k)
		}
		if c, ok := ownerCluster(off+step*int64(k), n, start, length, cs, free); ok && (len(out) == 0 || out[len(out)-1] != c) {
			out = append(out, c)
		}
	}
	return out
}

// parseStreamLookup reads a LOOKUP_STREAM_FROM_CLUSTER_OUTPUT: Offset (to
// the first entry), NumberOfMatches, BufferSizeRequired (DWORDs); each
// entry: OffsetToNext, Flags (DWORDs), Reserved, Cluster (LARGE_INTEGERs),
// then the file name (UTF-16, ending in a zero). need: the buffer size the
// answer wants when it did not fit.
func parseStreamLookup(buf []byte) (names []string, need int, err error) {
	hits, need, complete, err := parseStreamHits(buf)
	for _, h := range hits {
		names = append(names, h.Name)
	}
	if err == nil && len(hits) == 0 && !complete && need > len(buf) {
		return nil, need, nil
	}
	return names, need, err
}

// streamHit is one entry of a LOOKUP_STREAM_FROM_CLUSTER_OUTPUT: the cluster
// asked about and the stream that holds it.
type streamHit struct {
	Cluster int64
	Name    string
}

// parseStreamHits reads every entry with its cluster (at offset 16 of an
// entry). complete: every entry the answer counts (NumberOfMatches) was in
// the buffer; when not, need is the size the answer wants
// (BufferSizeRequired). Until release 143 only a buffer with no entry at
// all was asked again, so a 4096-byte answer for 255 clusters named the
// first file of a block alone (the lab: 1 of 9 files of the missed block).
func parseStreamHits(buf []byte) (hits []streamHit, need int, complete bool, err error) {
	if len(buf) < 12 {
		return nil, 0, false, fmt.Errorf("the answer came back short (%d bytes)", len(buf))
	}
	off := int(le32b(buf))
	n := int(le32b(buf[4:]))
	need = int(le32b(buf[8:]))
	got := 0
	for i := 0; i < n; i++ {
		if off < 12 || off+24 > len(buf) {
			break
		}
		e := buf[off:]
		next := int(le32b(e))
		end := len(e)
		if next > 0 && next < end {
			end = next
		}
		var u []uint16
		for k := 24; k+1 < end; k += 2 {
			c := uint16(e[k]) | uint16(e[k+1])<<8
			if c == 0 {
				break
			}
			u = append(u, c)
		}
		got++
		if s := utf16String(u); s != "" {
			hits = append(hits, streamHit{Cluster: leInt64(e[16:]), Name: s})
		}
		if next <= 0 {
			break
		}
		off += next
	}
	return hits, need, got >= n, nil
}

// ownerByCluster: the stream named for each cluster asked about (the first
// one named for it; several streams can share a cluster only for NTFS's
// own small files), "" when none was.
func ownerByCluster(lcns []int64, hits []streamHit) []string {
	by := map[int64]string{}
	for _, h := range hits {
		if _, ok := by[h.Cluster]; !ok {
			by[h.Cluster] = h.Name
		}
	}
	out := make([]string, len(lcns))
	for i, c := range lcns {
		out[i] = by[c]
	}
	return out
}

func le32b(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

// utf16String decodes UTF-16 (unpaired surrogates become U+FFFD).
func utf16String(u []uint16) string {
	var sb strings.Builder
	for i := 0; i < len(u); i++ {
		c := rune(u[i])
		if c >= 0xD800 && c < 0xDC00 && i+1 < len(u) && u[i+1] >= 0xDC00 && u[i+1] < 0xE000 {
			c = 0x10000 + (c-0xD800)<<10 + rune(u[i+1]-0xDC00)
			i++
		} else if c >= 0xD800 && c < 0xE000 {
			c = 0xFFFD
		}
		sb.WriteRune(c)
	}
	return sb.String()
}

// withColon ends a volume's name with one colon for the start of a line: a
// drive letter has its own ("C:"), a mount folder or a GUID name has none.
func withColon(label string) string {
	if strings.HasSuffix(label, ":") {
		return label
	}
	return label + ":"
}

// bootLogNames: the boot status files to look for on a volume, from its
// root. Windows' boot programs write them before Windows runs, through the
// firmware, to the one disk they started from. On a mirrored volume the
// other half never gets that write, the mirror still calls itself healthy,
// and a read through the volume returns either half (lab, Windows Server
// 2022 with a mirrored C:, 2026-12-06: the halves differed in 373 bytes of
// \Windows\bootstat.dat and nowhere else in that megabyte; the compare
// before the cutover took it for a write the record had missed, held the
// cutover and switched short cutovers off for the machine). So they are
// read at every copy and never used to check the record, like the
// catalogue of the shadow copies. systemRoot is %SystemRoot% of this
// Windows, label the volume's drive letter ("C:") or other name.
func bootLogNames(systemRoot, label string) []string {
	names := []string{`\Boot\bootstat.dat`}
	win := `\Windows`
	if len(systemRoot) > 3 && len(label) == 2 && strings.EqualFold(systemRoot[:2], label) && systemRoot[2] == '\\' {
		win = strings.TrimRight(systemRoot[2:], `\`)
	}
	return append(names, win+`\bootstat.dat`)
}

// bootLogLine is the log line for the boot status files of one volume.
func bootLogLine(label string, files []skipFile) string {
	var each []string
	for _, f := range files {
		each = append(each, strings.TrimPrefix(f.Path, `\`)+" "+transfer.Human(f.Bytes))
	}
	return fmt.Sprintf("%s boot status file (%s): Windows' boot programs write it to one disk only, so on a mirrored volume the halves differ there without a write Windows saw. It is read at every copy and is not used to check the record",
		withColon(label), strings.Join(each, ", "))
}
