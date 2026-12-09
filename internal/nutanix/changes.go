package nutanix

// Changed regions between two snapshots of a VM disk (transfer.ChangeTracker).
//
// Each pass takes a snapshot of the VM. With Options.TrackChanges the
// snapshot of a pass is kept on the cluster, and a later pass asks Prism
// which regions of each disk differ between that snapshot and its own. Only
// those are read and compared, so the last pass before a cutover reads what
// was written since an earlier pass, not the whole disk.
//
// Which snapshot a pass compares with is decided by the manager, not here:
// the sender passes the change token of the last pass that ENDED WELL
// (transfer.PassMemo.Changes). The reader cannot tell at Close whether its
// transfer ended well, so it keeps what a later pass may still be told to
// compare with:
//
//   - Between passes at most two snapshots of earlier passes are kept per VM
//     and manager (maxKept): the one of the last pass that ended well and
//     the one of the last pass that opened. Open removes any beyond that
//     (keeping the one last asked about in this process, then the newest),
//     so while a pass runs there are at most three, its own included.
//   - When ChangedSince is asked with a token naming kept snapshot X, X is
//     what the memo names; no other kept snapshot can be named again (older
//     ones are behind the memo, newer ones belong to passes that did not end
//     well). At Close they are removed and X stays, next to this pass's own
//     snapshot: the next pass is told X (this pass failed) or this one.
//   - A pass that did not ask keeps, besides its own, one earlier snapshot:
//     the one last asked about in this process, or else the newest.
//   - A last pass (Options.LastPass) removes its own snapshot at Close and
//     keeps only the one it asked about, so a retried cutover still compares
//     with it. Client.RemoveKept removes the rest when the VM is no longer
//     read (the manager calls it when the job goes).
//   - A pass whose Open fails removes its own snapshot and leaves the kept
//     ones as they were.
//
// Anything that does not add up gives an error, and the copy engine then
// compares the whole disk, as without tracking: an error from the cluster,
// a Prism version without the call (404), a disk whose size changed, a
// token for another disk, a token naming a snapshot that is no longer kept
// or is gone, or pages of the answer that do not fit together.
//
// With Options.ProtectionDomain (pd.go) the snapshots are those of a
// protection domain made for the VM, the same keep rules hold, and the
// tokens are of another format (tokenPrefixPD); a token of one route is
// never used on the other.
//
// The changed-regions request and answer were seen from a real Prism
// Element (AOS 7.3.0.6) for protection-domain snapshot files; the plain
// snapshot fields used for tokenPrefix are shaped from documentation.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/transfer"
)

var _ transfer.ChangeTracker = (*Disk)(nil)

// maxKept bounds the snapshots of earlier passes kept per VM and manager.
const maxKept = 2

// tokenPrefix starts every change token of this package; the version lets a
// later format be told apart.
const tokenPrefix = "nutanix-crt1"

// "nutanix-crt2" was the format of a Prism Central route that is gone: its
// tokens are refused (the whole disk is compared once).

// changeToken is what a token names: the snapshot this pass read, the disk
// (bus.index and the VM's own vmdisk uuid, which stay the same from pass to
// pass) and its size.
type changeToken struct {
	pd     bool // tokenPrefixPD (pd.go)
	snap   string
	disk   string
	vmdisk string
	size   int64
}

func (t changeToken) String() string {
	if t.pd {
		return fmt.Sprintf("%s snap=%s disk=%s vmdisk=%s size=%d", tokenPrefixPD, t.snap, t.disk, t.vmdisk, t.size)
	}
	return fmt.Sprintf("%s snap=%s disk=%s vmdisk=%s size=%d", tokenPrefix, t.snap, t.disk, t.vmdisk, t.size)
}

func parseChangeToken(s string) (changeToken, error) {
	var t changeToken
	f := strings.Fields(s)
	if len(f) == 0 || (f[0] != tokenPrefix && f[0] != tokenPrefixPD) {
		return t, fmt.Errorf("the change token %q is not one of this reader's (%s or %s ...)", s, tokenPrefix, tokenPrefixPD)
	}
	t.pd = f[0] == tokenPrefixPD
	seen := map[string]bool{}
	for _, kv := range f[1:] {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			return t, fmt.Errorf("the change token %q is damaged (%q)", s, kv)
		}
		k, v := kv[:i], kv[i+1:]
		seen[k] = true
		switch k {
		case "snap":
			t.snap = v
		case "disk":
			t.disk = v
		case "vmdisk":
			t.vmdisk = v
		case "size":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 {
				return t, fmt.Errorf("the change token %q has no usable size", s)
			}
			t.size = n
		}
	}
	if t.snap == "" || t.disk == "" || !seen["size"] {
		return t, fmt.Errorf("the change token %q lacks the snapshot, the disk or the size", s)
	}
	return t, nil
}

// ChangeToken names the snapshot and disk this pass reads, for the next
// pass to ask what was written since (transfer.ChangeTracker). "" when the
// snapshot of this pass is not kept for the next one (no Options.TrackChanges,
// or Options.LastPass), or when the snapshot gives no file path for the disk.
func (d *Disk) ChangeToken() string {
	if d.s != nil && d.s.pdRoute {
		if !d.s.keepsSnapshot() || d.snapPath == "" || d.snapUUID == "" {
			return ""
		}
		return changeToken{pd: true, snap: d.snapUUID, disk: d.key, vmdisk: d.liveVMDisk, size: d.size}.String()
	}
	if d.s == nil || !d.s.keepsSnapshot() || d.snapPath == "" || d.snapUUID == "" {
		return ""
	}
	return changeToken{snap: d.snapUUID, disk: d.key, vmdisk: d.liveVMDisk, size: d.size}.String()
}

// ChangedSince returns the regions of the disk that differ between the
// snapshot named by token (an earlier pass's ChangeToken, kept on the
// cluster since) and the snapshot this pass reads. An error means "not
// known": the copy engine compares the whole disk. Every such case is
// logged with its reason.
func (d *Disk) ChangedSince(token string) ([]transfer.Extent, error) {
	ext, name, err := d.changedSince(token)
	if err != nil {
		err = fmt.Errorf("nutanix: disk %s: %w", d.info.Name, err)
		if !errors.Is(err, ErrClosed) {
			d.c.logf("%v; the whole disk is compared", err)
		}
		return nil, err
	}
	var sum int64
	for _, e := range ext {
		sum += e.Length
	}
	what := "snapshot"
	if d.s != nil && d.s.pdRoute {
		what = "protection-domain snapshot"
	}
	d.c.logf("nutanix: disk %s: %d bytes in %d region(s) changed since %s %q (Prism changed regions)", d.info.Name, sum, len(ext), what, name)
	return ext, nil
}

func (d *Disk) changedSince(token string) ([]transfer.Extent, string, error) {
	if d.closed() {
		return nil, "", ErrClosed
	}
	s := d.s
	if s == nil || !s.track {
		return nil, "", errors.New("changed regions are not in use for this reader (Options.TrackChanges is off)")
	}
	t, err := parseChangeToken(token)
	if err != nil {
		return nil, "", err
	}
	switch {
	case t.pd && !s.pdRoute:
		return nil, "", errors.New("the last pass read a protection-domain snapshot, this one did not (the protection domain was not used for it)")
	case !t.pd && s.pdRoute:
		return nil, "", errors.New("the last pass did not read a protection-domain snapshot, this one does: there is nothing to compare with yet")
	}
	if t.disk != d.key || (t.vmdisk != "" && d.liveVMDisk != "" && t.vmdisk != d.liveVMDisk) {
		return nil, "", fmt.Errorf("the change token is for disk %s (vmdisk %s), not for this disk %s (vmdisk %s)", t.disk, t.vmdisk, d.key, d.liveVMDisk)
	}
	if t.size != d.size {
		return nil, "", fmt.Errorf("the disk size changed since the last pass (%d bytes then, %d now)", t.size, d.size)
	}
	kind := "snapshot"
	var k *object
	if t.pd {
		k = s.keptPD(t.snap)
	} else {
		k = s.keptByUUID(t.snap)
	}
	if k == nil {
		if len(s.kept) == 0 {
			return nil, "", fmt.Errorf("the %s named by the change token (%s) is not on the cluster any more (none of this manager's %ss of the VM was kept)", kind, t.snap, kind)
		}
		var l []string
		for _, o := range s.kept {
			l = append(l, o.String())
		}
		return nil, "", fmt.Errorf("the %s named by the change token (%s) is not on the cluster any more (kept: %s)", kind, t.snap, strings.Join(l, ", "))
	}
	// The memo names k: no other kept snapshot can be named again.
	s.markAsked(k)
	d.c.confirm(s.vm, s.owner, k.uuid)
	if t.pd {
		if t.snap == d.snapUUID {
			return nil, k.name, errors.New("the change token names this pass's own snapshot")
		}
		ext, err := d.regionsSincePD(k)
		if err == nil {
			d.delta.Store(true)
		}
		return ext, k.name, err
	}
	ext, err := d.regionsSince(t)
	return ext, k.name, err
}

// regionsSince asks Prism what changed between the kept snapshot of token
// t and this pass's snapshot, after checking the kept one still fits.
func (d *Disk) regionsSince(t changeToken) ([]transfer.Extent, error) {
	s := d.s
	if d.snapPath == "" {
		return nil, fmt.Errorf("snapshot %q gives no file path (ndfs_filepath) for this disk", s.snap.name)
	}
	ctx := d.sessionCtx()
	var prev snapshotDTO
	// Snapshot fields (deleted, vm_create_spec, ndfs_filepath) as documented
	// for v2.0; shape from documentation, not yet seen from a real cluster
	// for this use.
	if _, err := d.c.call(ctx, "GET", v2Base, "/snapshots/"+url0(t.snap), nil, nil, &prev); err != nil {
		if IsStatus(err, 404) {
			return nil, fmt.Errorf("the snapshot of the last pass (%s) is gone from the cluster: %w", t.snap, err)
		}
		return nil, fmt.Errorf("reading the snapshot of the last pass: %w", err)
	}
	if prev.Deleted {
		return nil, fmt.Errorf("the snapshot of the last pass (%s) is marked deleted", t.snap)
	}
	if prev.VMCreateSpec != nil && prev.VMCreateSpec.UUID != "" && prev.VMCreateSpec.UUID != s.vm {
		return nil, fmt.Errorf("the snapshot of the last pass (%s) belongs to VM %s, not %s", t.snap, prev.VMCreateSpec.UUID, s.vm)
	}
	var ref string
	if pd, ok := snapshotDisks(prev.VMCreateSpec.specDisks(), map[string]string{d.liveVMDisk: d.key})[d.key]; ok {
		if sz := pd.size(); sz > 0 && sz != d.size {
			return nil, fmt.Errorf("the disk is %d bytes in the snapshot of the last pass but %d bytes now", sz, d.size)
		}
		if pd.DiskAddress != nil {
			ref = pd.DiskAddress.NDFSFilepath
		}
	}
	if ref == "" {
		return nil, fmt.Errorf("the snapshot of the last pass (%s) has no file path (ndfs_filepath) for disk %s", t.snap, d.key)
	}
	if ref == d.snapPath {
		return nil, fmt.Errorf("the snapshot of the last pass and this one give the same file path %q for disk %s", ref, d.key)
	}
	return d.c.changedRegions(ctx, d.snapPath, ref, d.size)
}

// crtRegion and crtAnswer: the documented answer of POST
// v3/data/changed_regions.
type crtRegion struct {
	Offset *num   `json:"offset"`
	Length *num   `json:"length"`
	Type   string `json:"region_type"`
}

type crtAnswer struct {
	Regions    []crtRegion `json:"region_list"`
	NextOffset *num        `json:"next_offset"`
	FileSize   *num        `json:"file_size"`
}

// crtMaxPages bounds the pages of one question; a server that keeps
// answering with tiny pages is not followed for ever.
var crtMaxPages = 100000

// ErrNoChangedRegions: the cluster has no changed-regions call.
var ErrNoChangedRegions = errors.New("this Prism version has no changed-regions call (POST v3/data/changed_regions)")

// changedRegions asks which regions of the snapshot file cur differ from
// the snapshot file ref, page by page from offset 0 to size. Both regular
// regions (data written) and zeroed regions (data removed or written as
// zeros) are returned: both have to be read and compared.
func (c *Client) changedRegions(ctx context.Context, cur, ref string, size int64) ([]transfer.Extent, error) {
	var out []transfer.Extent
	start := int64(0)
	for page := 0; start < size; page++ {
		if page >= crtMaxPages {
			return nil, fmt.Errorf("changed regions: still not at the end of the disk after %d pages (at offset %d of %d)", page, start, size)
		}
		// Request and answer shape from Nutanix documentation (Changed
		// Regions Tracking, v3 data/changed_regions), not yet seen from a
		// real cluster.
		body := map[string]interface{}{
			"snapshot_file_path":           cur,
			"reference_snapshot_file_path": ref,
			"start_offset":                 start,
			"end_offset":                   size,
		}
		var a crtAnswer
		if _, err := c.call(ctx, "POST", v3Base, "/data/changed_regions", nil, body, &a); err != nil {
			if IsStatus(err, 404, 405, 501) {
				return nil, fmt.Errorf("%w: %v", ErrNoChangedRegions, err)
			}
			return nil, fmt.Errorf("changed regions: %w", err)
		}
		if a.FileSize != nil && int64(*a.FileSize) != size {
			return nil, fmt.Errorf("changed regions: the snapshot file is %d bytes (file_size) but the disk is %d bytes", int64(*a.FileSize), size)
		}
		pos := start
		for i, r := range a.Regions {
			if r.Offset == nil || r.Length == nil {
				return nil, fmt.Errorf("changed regions: region %d of the page at %d has no offset or length", i, start)
			}
			off, n := int64(*r.Offset), int64(*r.Length)
			switch strings.ToUpper(strings.TrimSpace(r.Type)) {
			case "REGULAR", "ZEROED", "ZERO", "ZEROES", "ZEROS", "":
			default:
				return nil, fmt.Errorf("changed regions: unknown region type %q at offset %d", r.Type, off)
			}
			if n <= 0 || off < pos || off+n > size {
				return nil, fmt.Errorf("changed regions: region %d-%d of the page at %d does not fit (the regions so far end at %d, the disk at %d)", off, off+n, start, pos, size)
			}
			if l := len(out); l > 0 && out[l-1].Offset+out[l-1].Length == off {
				out[l-1].Length += n
			} else {
				out = append(out, transfer.Extent{Offset: off, Length: n})
			}
			pos = off + n
		}
		if a.NextOffset == nil {
			break // the answer covers the rest of the disk
		}
		next := int64(*a.NextOffset)
		if next >= size {
			break
		}
		if next <= start || next < pos {
			return nil, fmt.Errorf("changed regions: the page at %d gives next_offset %d (regions up to %d); the pages do not add up", start, next, pos)
		}
		start = next
	}
	return out, nil
}

// keepsSnapshot: the snapshot of this session stays on the cluster at Close,
// for the next pass to compare with.
func (s *Session) keepsSnapshot() bool {
	s.objMu.Lock()
	defer s.objMu.Unlock()
	return s.keep
}

// KeptSnapshot is the name of the newest snapshot of an earlier pass that
// this session can compare with ("" when there is none).
func (s *Session) KeptSnapshot() string {
	if len(s.kept) == 0 {
		return ""
	}
	return s.kept[0].name
}

// KeptSnapshots names every snapshot of an earlier pass that this session
// can compare with, newest first (at most maxKept).
func (s *Session) KeptSnapshots() []string {
	var l []string
	for _, o := range s.kept {
		l = append(l, o.name)
	}
	return l
}

// keptByUUID: the kept snapshot with this uuid, or nil.
func (s *Session) keptByUUID(id string) *object {
	for _, o := range s.kept {
		if strings.EqualFold(o.uuid, id) || (o.alt != "" && strings.EqualFold(o.alt, id)) {
			return o
		}
	}
	return nil
}

func (s *Session) markAsked(k *object) {
	s.objMu.Lock()
	defer s.objMu.Unlock()
	if s.asked == nil {
		s.asked = map[string]bool{}
	}
	s.asked[strings.ToLower(k.uuid)] = true
}

// retainedLocked: the kept snapshots of earlier passes that stay at Close
// (s.objMu held). Those a token named, when this pass asked; otherwise one,
// the one last asked about in this process or else the newest.
func (s *Session) retainedLocked() map[*object]bool {
	r := map[*object]bool{}
	if len(s.asked) > 0 {
		for _, o := range s.kept {
			if s.asked[strings.ToLower(o.uuid)] {
				r[o] = true
			}
		}
		return r
	}
	for _, o := range pickKept(s.kept, 1, s.c.confirmed(s.vm, s.owner)) {
		r[o] = true
	}
	return r
}

// pickKept chooses up to n of objs (newest first): prefer (a uuid) when it
// is among them, then the newest. The result is newest first.
func pickKept(objs []*object, n int, prefer string) []*object {
	in := map[*object]bool{}
	var out []*object
	if prefer != "" {
		for _, o := range objs {
			if len(out) < n && strings.EqualFold(o.uuid, prefer) {
				in[o] = true
				out = append(out, o)
			}
		}
	}
	for _, o := range objs {
		if len(out) < n && !in[o] {
			in[o] = true
			out = append(out, o)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].name > out[j].name })
	return out
}

func confirmKey(vm, owner string) string { return strings.ToLower(vm) + "/" + owner }

// confirm records that a pass asked changed regions since snapshot id of
// vm: the memo of a pass that ended well named it.
func (c *Client) confirm(vm, owner, id string) {
	c.kmu.Lock()
	defer c.kmu.Unlock()
	if c.confirmedSnap == nil {
		c.confirmedSnap = map[string]string{}
	}
	c.confirmedSnap[confirmKey(vm, owner)] = id
}

func (c *Client) confirmed(vm, owner string) string {
	c.kmu.Lock()
	defer c.kmu.Unlock()
	return c.confirmedSnap[confirmKey(vm, owner)]
}

// RemoveKept removes what this reader keeps of a VM between passes for
// owner (the snapshots of earlier passes, kept with Options.TrackChanges,
// including the one a last pass compared with), any leftover image or
// snapshot of that owner, and the protection domain made for the VM with
// Options.ProtectionDomain (its snapshots, the VM's membership, the domain). Call it when the VM is no longer read: its job is
// deleted, moved, or done after its last pass. Another manager's objects
// are left alone (OtherManagerError).
func (c *Client) RemoveKept(ctx context.Context, vm, owner string) error {
	c.kmu.Lock()
	delete(c.confirmedSnap, confirmKey(vm, owner))
	c.kmu.Unlock()
	mine := map[string]bool{owner: true, "": true}
	note, _, other := c.removeLeftovers(ctx, vm, "", mine, 0, "", owner, c.logf, nil, 30*time.Minute)
	if other != nil {
		return other
	}
	// The protection domain hcimig made for the VM (pd.go), with its
	// snapshots and the VM's membership.
	probs, pother := c.removePDs(ctx, vm, mine)
	if pother != nil {
		pother.VM = vm
		return pother
	}
	if len(probs) > 0 {
		pn := "protection domains of hcimig could not all be removed: " + strings.Join(probs, "; ")
		if note != "" {
			note += "; " + pn
		} else {
			note = pn
		}
	}
	if note != "" {
		return errors.New("nutanix: " + note)
	}
	return nil
}
