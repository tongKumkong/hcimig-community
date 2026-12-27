package nutanix

// Reading through a volume group over iSCSI.
//
// Seen on AOS 7.3.0.6 (2026-12-09): the image download (v3
// images/{uuid}/file) ignores HTTP Range, so a disk can only be read as one
// stream from its first byte. The same cluster clones a snapshot's disks
// into a volume group in well under a second (POST v2.0 /volume_groups
// with clone_config: the VM's vmdisk_uuid, the snapshot's group and the
// disk's container), opens it for a named iSCSI initiator (POST
// /volume_groups/{uuid}/open) and serves it on the cluster's Data Services
// IP, port 3260, which hands the session to a controller VM. That is how
// backup products read AHV disks, it needs Prism Element only, and it gives
// random access: several readers at once, any order, no restart.
//
// Each disk gets a volume group of its own. A cluster shows a volume group
// not as one iSCSI target but as one per disk ("...-tgt0", "...-tgt1"; the
// documented layout since AOS 4.7, seen with one disk), so a group of
// several disks has no single target to log in to. One disk per group is one
// target with one disk in either layout, and every disk is served by the
// controller VM the cluster picks for it.
//
// So Open tries this first when the cluster has a Data Services IP and
// falls back to the image download when anything on the way fails (no
// Data Services IP, port 3260 not reachable from here, a refusal): the
// reason is said in the machine's notes and in the trail. Whatever was made
// for it is removed at once on a fallback and at Close otherwise; a
// volume group is closed for our initiator before it is deleted.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/iscsi"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// vgDTO is the part of get.dto.acropolis.VolumeGroupInfoDTO used here.
type vgDTO struct {
	UUID        string `json:"uuid"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Target      string `json:"iscsi_target"`
	Disks       []struct {
		Index      int    `json:"index"`
		VMDiskUUID string `json:"vmdisk_uuid"`
		Size       *num   `json:"vmdisk_size_bytes"`
		Path       string `json:"vmdisk_path"`
	} `json:"disk_list"`
	Attachments []struct {
		ClientUUID string `json:"client_uuid"`
		Initiator  string `json:"iscsi_initiator_name"`
		IP         string `json:"initiator_ip_address"`
		VM         string `json:"vm_uuid"`
	} `json:"attachment_list"`
}

// iscsiPort is where the Data Services IP serves volume groups.
const iscsiPort = "3260"

// iscsiConnectTimeout: how long a TCP connect to the portal or a
// controller VM may take.
const iscsiConnectTimeout = 10 * time.Second

// vgTries: how many volume groups are made for a disk when the cluster
// hands the login to a controller VM this machine cannot reach. Each volume
// group is served by one controller VM the cluster picks, so a new one often
// lands on another; each try costs about a second when the port is refused.
// vgTriesMore: once a disk of the VM got through, some controller VM can be
// reached, and it is worth more tries for the others.
const (
	vgTries     = 3
	vgTriesMore = 10
)

// vgRenewWithin: how long a lost disk may take to be opened anew. A copy that
// ends for it is made again by itself, and in a cutover the source is off.
const vgRenewWithin = 3 * time.Minute

// vgAtOnce: volume groups made at the same time. Making one, opening it and
// logging in takes about two seconds, and a final copy waits for all.
const vgAtOnce = 4

// cvmISCSIPort: the port the Data Services IP redirects each login to, on
// one of the controller VMs (seen on AOS 7.3).
const cvmISCSIPort = "3205"

// vgAnnotation names the VM by uuid, as image annotations do, so that
// leftovers can be told apart from anyone else's volume groups.
func vgAnnotation(vm, vmName string) string {
	return fmt.Sprintf("Temporary volume group made by hcimig from a snapshot of VM %q (vm %s) to copy its disks over iSCSI. "+
		"It is deleted when the copy pass ends; if hcimig is no longer running it is safe to delete.", vmName, vm)
}

// initiatorName is the iSCSI name this reader uses for one session: lower
// case, the VM's short id and the snapshot's time, so it says in Prism
// whose it is.
func initiatorName(vm, stamp string) string {
	return "iqn.2026-12.org.hcimig:" + strings.ToLower(ShortID(vm)+"-"+stamp)
}

// iscsiDial is how a session connects to the cluster's iSCSI ports. A blocked
// port is often dropped, not refused: it does not wait the whole command
// timeout to learn that an address cannot be reached.
func iscsiDial(o Options) func(ctx context.Context, addr string) (net.Conn, error) {
	base := o.ISCSIDial
	if base == nil {
		base = func(ctx context.Context, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		}
	}
	return func(ctx context.Context, addr string) (net.Conn, error) {
		cctx, cancel := context.WithTimeout(ctx, iscsiConnectTimeout)
		defer cancel()
		return base(cctx, addr)
	}
}

// iscsiAddress is where the volume groups are reached from here: of two
// addresses the first that answers, and first the one that did for the copy
// before.
func (c *Client) iscsiAddress(ctx context.Context, dial func(context.Context, string) (net.Conn, error)) (string, error) {
	l := c.about.iscsiAddresses()
	switch len(l) {
	case 0:
		return "", errors.New("the cluster has no iSCSI Data Services IP set (Prism: Settings > Cluster Details)")
	case 1:
		return l[0], nil
	}
	c.kmu.Lock()
	if c.iscsiAt == l[1] {
		l[0], l[1] = l[1], l[0]
	}
	c.kmu.Unlock()
	var said []string
	for _, ip := range l {
		conn, err := dial(ctx, net.JoinHostPort(ip, iscsiPort))
		if err != nil {
			said = append(said, err.Error())
			continue
		}
		conn.Close()
		c.kmu.Lock()
		c.iscsiAt = ip
		c.kmu.Unlock()
		return ip, nil
	}
	return "", fmt.Errorf("the cluster has a network of its own for iSCSI, and none of its iSCSI addresses answers from here (%s)", strings.Join(said, "; "))
}

// openVGs opens every disk of the snapshot over iSCSI and returns one Disk
// per VM disk, in v.disks order. On failure everything it made is removed
// again before it returns.
func (s *Session) openVGs(ctx context.Context, o Options, v *vmInfo, snap *snapshotDTO, snapDisks map[string]vmDiskInfo, infos []inventory.Disk) ([]*Disk, error) {
	c := s.c
	var err error
	if s.iscsiAt, err = c.iscsiAddress(ctx, iscsiDial(o)); err != nil {
		return nil, err
	}
	stamp := strings.TrimPrefix(s.snap.name, NamePrefix(s.vm))
	if i := strings.LastIndex(stamp, "-"); i >= 0 {
		stamp = stamp[i+1:]
	}
	iqn := o.ISCSIInitiator
	if iqn == "" {
		iqn = initiatorName(s.vm, stamp)
	}
	sp := s.tl.Step("source.volume-group", trace.F{"vm": s.vmName, "disks": len(v.disks), "snapshot": s.snap.name,
		"data_services": s.iscsiAt, "initiator": iqn})
	disks := make([]*Disk, len(v.disks))
	clones := make([]map[string]interface{}, len(v.disks))
	for i, d := range v.disks {
		var err error
		if clones[i], err = s.cloneConfig(d, snapDisks[diskKey(d.Bus, d.Index)], snap); err != nil {
			return nil, sp.End(err)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
		slots = make(chan struct{}, vgAtOnce)
	)
	open := func(i, tries int) {
		defer wg.Done()
		slots <- struct{}{}
		defer func() { <-slots }()
		err := ctx.Err()
		if err == nil {
			var vd *vgDisk
			if vd, err = s.openVGTries(ctx, o, v.disks[i], clones[i], iqn, tries); err == nil {
				disks[i] = &Disk{c: c, s: s, info: infos[i], size: v.disks[i].Size, imageName: vd.from,
					blk: &vgReader{cur: vd, again: func(ctx context.Context) (*vgDisk, error) {
						return s.openVGTries(ctx, o, v.disks[i], clones[i], iqn, vgTriesMore)
					}, ctx: s.ctx, logf: s.logf}}
			}
		}
		if err != nil {
			once.Do(func() { first = err })
			cancel() // all disks or none
		}
	}
	// The first disk shows whether this works at all; the others follow
	// together. All together when the copy before was read this way.
	c.kmu.Lock()
	works := c.iscsiReads
	c.kmu.Unlock()
	for i := range v.disks {
		wg.Add(1)
		if i == 0 && !works {
			open(i, vgTries)
		} else {
			go open(i, vgTriesMore)
		}
	}
	wg.Wait()
	c.kmu.Lock()
	c.iscsiReads = first == nil
	c.kmu.Unlock()
	if first != nil {
		s.objMu.Lock()
		vgs := s.vgs
		s.objMu.Unlock()
		s.closeISCSI()
		for _, vg := range vgs {
			s.dropVG(vg)
		}
		return nil, sp.End(first)
	}
	var at []string
	for _, d := range disks {
		at = append(at, d.info.Name+" "+d.imageName)
	}
	sp.Set("read_from", at)
	sp.End(nil)
	s.logf("nutanix: reading %d disk(s) over iSCSI: %s", len(disks), strings.Join(at, "; "))
	return disks, nil
}

// cloneConfig says which disk of the snapshot a volume group is made of.
func (s *Session) cloneConfig(d vdisk, sd vmDiskInfo, snap *snapshotDTO) (map[string]interface{}, error) {
	if s.pdRoute {
		// A snapshot of a protection domain (pd.go): its file, the path
		// inside the disk's container (an absolute path is refused), in
		// that container.
		rel := ""
		if sd.DiskAddress != nil {
			rel = pdRelative(sd.DiskAddress.NDFSFilepath)
		}
		if rel == "" || sd.StorageContainerUUID == "" {
			return nil, fmt.Errorf("the protection-domain snapshot gives no file or container for disk %s", d.Label)
		}
		return map[string]interface{}{
			"disk_address":           map[string]interface{}{"ndfs_filepath": rel},
			"storage_container_uuid": sd.StorageContainerUUID,
		}, nil
	}
	if sd.DiskAddress == nil || sd.DiskAddress.VMDiskUUID == "" {
		return nil, fmt.Errorf("snapshot %q gives no vmdisk_uuid for disk %s", s.snap.name, d.Label)
	}
	ct := sd.StorageContainerUUID
	if ct == "" {
		ct = d.Container
	}
	return map[string]interface{}{
		"disk_address":           map[string]interface{}{"vmdisk_uuid": sd.DiskAddress.VMDiskUUID},
		"snapshot_group_uuid":    snap.GroupUUID,
		"storage_container_uuid": ct,
	}, nil
}

// vgDisk is one disk of the snapshot, opened over iSCSI.
type vgDisk struct {
	*iscsi.Disk
	from string // where it is read from, for the log
}

// newVG notes a volume group that is about to be made for a disk. "-vg" ends
// its name so that none is the beginning of another (scsi.1, scsi.10): the
// target is found by it. One made while an earlier one of the disk still is
// there (vgReader.renew) gets a name of its own.
func (s *Session) newVG(d vdisk) *object {
	s.objMu.Lock()
	defer s.objMu.Unlock()
	name, n := s.snap.name+"-"+d.Label+"-", 1
	for _, o := range s.vgs {
		if !o.gone && strings.HasPrefix(o.name, name) {
			n++
		}
	}
	if n > 1 {
		name += strconv.Itoa(n) + "-"
	}
	vg := &object{kind: "volume group", name: name + "vg", uuid: newUUID(), sent: true}
	s.vgs = append(s.vgs, vg)
	return vg
}

// openVG makes a volume group of one disk of the snapshot, opens it for
// this reader and logs in over iSCSI. On failure what it made is removed
// again before it returns.
func (s *Session) openVG(ctx context.Context, o Options, d vdisk, clone map[string]interface{}, iqn string) (disk *vgDisk, err error) {
	c := s.c
	vg := s.newVG(d)
	var is *iscsi.Session
	defer func() {
		if err != nil {
			if is != nil {
				is.Close()
			}
			s.dropVG(vg)
		}
	}()
	body := map[string]interface{}{"uuid": vg.uuid, "name": vg.name, "description": vgAnnotation(s.vm, s.vmName),
		"is_shared": false, "disk_list": []map[string]interface{}{{"index": 0, "clone_config": clone}}}
	task, err := c.startTask(ctx, "POST", "/volume_groups", body)
	if err != nil {
		return nil, fmt.Errorf("creating volume group %q: %w", vg.name, err)
	}
	t, err := c.waitTask(ctx, task, fmt.Sprintf("creating volume group %q from snapshot %q", vg.name, s.snap.name), s.timeout)
	if err != nil {
		return nil, err
	}
	for _, e := range t.EntityList {
		if strings.EqualFold(e.Type, "VOLUME_GROUP") && e.ID != "" && e.ID != vg.uuid {
			vg.alt = e.ID
		}
	}
	id := vg.uuid
	got, err := c.getVG(ctx, id)
	if err != nil && vg.alt != "" {
		id = vg.alt
		got, err = c.getVG(ctx, id)
	}
	if err != nil {
		return nil, fmt.Errorf("reading volume group %q back: %w", vg.name, err)
	}
	s.objMu.Lock()
	vg.found = true
	s.objMu.Unlock()
	if got.Target == "" {
		return nil, fmt.Errorf("volume group %q has no iscsi_target", vg.name)
	}
	if len(got.Disks) != 1 {
		return nil, fmt.Errorf("volume group %q has %d disks, asked for one", vg.name, len(got.Disks))
	}
	if gd := got.Disks[0]; gd.Size != nil && int64(*gd.Size) != d.Size {
		return nil, fmt.Errorf("volume group %q holds a disk of %d bytes, the VM's %s is %d bytes", vg.name, int64(*gd.Size), d.Label, d.Size)
	}
	if err := c.openVGFor(ctx, id, iqn, true); err != nil {
		return nil, fmt.Errorf("opening volume group %q for iSCSI initiator %s: %w", vg.name, iqn, err)
	}

	portal := net.JoinHostPort(s.iscsiAt, iscsiPort)
	is, err = iscsi.Dial(ctx, iscsi.Config{Portal: portal, InitiatorName: iqn, TargetHint: got.Target, Dial: iscsiDial(o),
		Timeout: 60 * time.Second, Relogin: c.relogin, Logf: func(f string, a ...interface{}) { s.logf("nutanix: iscsi: "+f, a...) }})
	if err != nil {
		return nil, fmt.Errorf("iSCSI login to %s (target %s): %w", portal, got.Target, err)
	}
	ld, err := onlyLUN(ctx, is, d)
	if err != nil {
		return nil, err
	}
	s.objMu.Lock()
	over := atomic.LoadInt32(&s.closed) != 0 // closed while a lost disk was opened anew
	if !over {
		s.logins = append(s.logins, is)
	}
	s.objMu.Unlock()
	if over {
		return nil, ErrClosed
	}
	return &vgDisk{ld, fmt.Sprintf("from target %s LUN %d at %s", is.TargetName(), ld.LUN(), is.Address())}, nil
}

// onlyLUN opens the disk of a volume group that holds just this one,
// whatever its number.
func onlyLUN(ctx context.Context, is *iscsi.Session, d vdisk) (*iscsi.Disk, error) {
	luns, err := is.LUNs(ctx)
	if err != nil {
		return nil, fmt.Errorf("iSCSI REPORT LUNS on %s: %w", is.TargetName(), err)
	}
	if len(luns) != 1 {
		return nil, fmt.Errorf("iSCSI target %s of disk %s has %d LUNs %v, not one", is.TargetName(), d.Label, len(luns), luns)
	}
	ld, err := is.Open(ctx, luns[0])
	if err != nil {
		return nil, fmt.Errorf("iSCSI LUN %d of %s (disk %s): %w", luns[0], is.TargetName(), d.Label, err)
	}
	if ld.Size() != d.Size {
		return nil, fmt.Errorf("iSCSI LUN %d of %s is %d bytes but disk %s is %d bytes", luns[0], is.TargetName(), ld.Size(), d.Label, d.Size)
	}
	return ld, nil
}

// closeISCSI ends the iSCSI sessions, all at the same time: one whose
// controller VM is gone waits for its logout.
func (s *Session) closeISCSI() {
	s.objMu.Lock()
	l := s.logins
	s.logins = nil
	s.objMu.Unlock()
	var wg sync.WaitGroup
	for _, is := range l {
		wg.Add(1)
		go func(is *iscsi.Session) {
			defer wg.Done()
			is.Close()
		}(is)
	}
	wg.Wait()
}

// dropVG removes a volume group made for this session, whose iSCSI session
// has ended. Used on a fallback; Close does the same through cleanup.
func (s *Session) dropVG(vg *object) {
	s.objMu.Lock()
	todo := vg.sent && !vg.gone
	s.objMu.Unlock()
	if !todo {
		return
	}
	if err := s.c.removeObject(vg, s.timeout, s.logf); err != nil {
		s.logf("nutanix: %v", err)
	}
}

// vgGone: the error says the volume group does not exist: 404, or (seen
// on AOS 7.3 for a GET of a deleted one) 422 "Some VGs were not found ...
// error code 2900".
func vgGone(err error) bool {
	return IsStatus(err, 404) || (IsStatus(err, 422) && strings.Contains(err.Error(), "2900"))
}

func (c *Client) getVG(ctx context.Context, id string) (*vgDTO, error) {
	q := url.Values{}
	q.Set("include_disk_size", "true")
	var g vgDTO
	if _, err := c.call(ctx, "GET", v2Base, "/volume_groups/"+url0(id), q, nil, &g); err != nil {
		return nil, err
	}
	return &g, nil
}

func (c *Client) listVGs(ctx context.Context) ([]vgDTO, error) {
	var l struct {
		Entities []vgDTO `json:"entities"`
	}
	if _, err := c.call(ctx, "GET", v2Base, "/volume_groups", nil, nil, &l); err != nil {
		return nil, fmt.Errorf("listing volume groups: %w", err)
	}
	return l.Entities, nil
}

// openVGFor opens (attach) or closes (detach) a volume group for one iSCSI
// initiator name.
func (c *Client) openVGFor(ctx context.Context, id, iqn string, attach bool) error {
	op, path := "ATTACH", "/open"
	if !attach {
		op, path = "DETACH", "/close"
	}
	var ok struct {
		Value *bool `json:"value"`
	}
	body := map[string]interface{}{"uuid": id, "iscsi_client": map[string]interface{}{"client_address": iqn}, "operation": op}
	if _, err := c.call(ctx, "POST", v2Base, "/volume_groups/"+url0(id)+path, nil, body, &ok); err != nil {
		return err
	}
	if ok.Value != nil && !*ok.Value {
		return fmt.Errorf("Prism answered false to %s", strings.TrimPrefix(path, "/"))
	}
	return nil
}

// deleteVG closes a volume group for every iSCSI initiator of ours that is
// attached to it (names iqn.2026-12.org.hcimig:...) and deletes it. A
// volume group that has any other client attached is not deleted: that is
// not ours to cut off.
func (c *Client) deleteVG(ctx context.Context, id, name string, timeout time.Duration) error {
	g, err := c.getVG(ctx, id)
	if err != nil {
		if vgGone(err) {
			return nil
		}
		return err
	}
	for _, a := range g.Attachments {
		if !strings.HasPrefix(a.Initiator, "iqn.2026-12.org.hcimig:") {
			return fmt.Errorf("volume group %q is attached to %s%s%s, not only to hcimig; left alone", name, a.Initiator, a.IP, a.VM)
		}
		if err := c.openVGFor(ctx, id, a.Initiator, false); err != nil && !vgGone(err) {
			return fmt.Errorf("closing volume group %q for %s: %w", name, a.Initiator, err)
		}
	}
	task, err := c.startTask(ctx, "DELETE", "/volume_groups/"+url0(id), nil)
	if err != nil {
		if vgGone(err) {
			return nil
		}
		return err
	}
	_, err = c.waitTask(ctx, task, fmt.Sprintf("deleting volume group %q", name), timeout)
	return err
}

// vgReader reads a disk over iSCSI and lives through the loss of the
// controller VM that serves it. The iSCSI session looks for the disk for
// minutes by itself (the Data Services IP hands it to another controller VM
// within 15 to 20 s, says Nutanix). When it does not find it, a new volume
// group is made of the same disk of the same snapshot, which the cluster may
// serve from a controller VM that this machine does reach.
type vgReader struct {
	ctx   context.Context // the session's
	again func(context.Context) (*vgDisk, error)
	logf  func(format string, args ...interface{})

	mu  sync.Mutex
	cur *vgDisk
	err error // no way back: every further read fails with it
	// broke: so often a new volume group was made because a read ended connection
	// after connection. At most vgBrokeMost: a place of the disk that does so with
	// each of them is reported as one that cannot be read.
	broke int
}

const vgBrokeMost = 2

func (r *vgReader) ReadAt(p []byte, off int64) (int, error) {
	for try := 0; ; try++ {
		r.mu.Lock()
		cur, err := r.cur, r.err
		r.mu.Unlock()
		if err != nil {
			return 0, err
		}
		n, err := cur.ReadAt(p, off)
		var lost *iscsi.LostError
		var broke *iscsi.BrokenError
		if try > 0 || !errors.As(err, &lost) && !errors.As(err, &broke) {
			return n, err
		}
		if !r.renew(cur, err, lost == nil) {
			return n, err
		}
	}
}

// renew opens the disk anew unless another reader did so meanwhile. broke: the
// session is there still, and one read ended its connections; false then: that was
// tried often enough, or cannot be done now, and the old one goes on.
func (r *vgReader) renew(old *vgDisk, lost error, broke bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur != old || r.err != nil {
		return true
	}
	if broke {
		if r.broke++; r.broke > vgBrokeMost {
			return false
		}
	}
	r.logf("nutanix: %v; making a new volume group of the same snapshot", lost)
	// The old volume group goes at Close, with the others: the cluster may
	// not be in a state to remove anything now.
	ctx, cancel := context.WithTimeout(r.ctx, vgRenewWithin)
	defer cancel()
	d, err := r.again(ctx)
	if err != nil && broke {
		r.logf("nutanix: a new volume group could not be read either: %v", err)
		return false
	}
	if err != nil {
		r.err = fmt.Errorf("%w; and a new volume group could not be read either: %v", lost, err)
		return true
	}
	r.logf("nutanix: reading on %s", d.from)
	r.cur = d
	return true
}

// readBlock serves a ReadAt of a disk read over iSCSI.
func (d *Disk) readBlock(p []byte, off int64) (int, error) {
	n, err := d.blk.ReadAt(p, off)
	if d.closed() {
		return n, ErrClosed
	}
	if err == nil || err == io.EOF {
		return n, err
	}
	var lost *iscsi.LostError
	if errors.As(err, &lost) {
		// Not a bad place of the disk: nothing of it can be read any more.
		// The next copy opens the source anew, and is made by itself.
		return n, &transfer.SourceGoneError{Disk: d.info.Index, Offset: off, PartAnswer: transfer.PartAnswer{
			What: "disk " + d.info.Name + " of the Nutanix VM", Err: err,
			Why: "A controller VM of the cluster restarted or cannot be reached from here any more, and none took its place"}}
	}
	return n, fmt.Errorf("nutanix: disk %s (%s): %w", d.info.Name, d.imageName, err)
}

// openVGTries is openVG, again with a new volume group when the cluster
// handed the login to a controller VM that cannot be reached: another volume
// group is often served by another one.
func (s *Session) openVGTries(ctx context.Context, o Options, d vdisk, clone map[string]interface{}, iqn string, tries int) (*vgDisk, error) {
	var bad []string
	for try := 1; ; try++ {
		disk, err := s.openVG(ctx, o, d, clone, iqn)
		if err == nil {
			if len(bad) > 0 {
				s.logf("nutanix: disk %s is read over iSCSI on try %d; controller VM(s) %s could not be reached on port %s", d.Label, try, strings.Join(bad, ", "), cvmISCSIPort)
			}
			return disk, nil
		}
		var ue *iscsi.UnreachableError
		if !errors.As(err, &ue) || !ue.Redirected || try >= tries || ctx.Err() != nil {
			if len(bad) > 0 {
				return nil, fmt.Errorf("%w (%d volume groups tried for disk %s; controller VM(s) %s could not be reached on port %s)", err, try, d.Label, strings.Join(bad, ", "), cvmISCSIPort)
			}
			return nil, err
		}
		if !strings.Contains(","+strings.Join(bad, ",")+",", ","+ue.Addr+",") {
			bad = append(bad, ue.Addr)
		}
		s.logf("nutanix: the cluster served disk %s from %s, which cannot be reached from here; trying a new volume group (%d of %d)", d.Label, ue.Addr, try+1, tries)
	}
}
