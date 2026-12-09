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
// So Open tries this first when the cluster has a Data Services IP and
// falls back to the image download when anything on the way fails (no
// Data Services IP, port 3260 not reachable from here, a refusal): the
// reason is said in the machine's notes and in the trail. Whatever was made
// for it is removed at once on a fallback and at Close otherwise; the
// volume group is closed for our initiator before it is deleted.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/iscsi"
	"hcimig/internal/trace"
)

// vgDTO is the part of get.dto.acropolis.VolumeGroupInfoDTO used here.
type vgDTO struct {
	UUID        string `json:"uuid"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Target      string `json:"iscsi_target"`
	Disks       []struct {
		Index      *num   `json:"index"`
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

// vgTries: how many volume groups are made when the cluster hands the
// login to a controller VM this machine cannot reach. Each volume group is
// served by one controller VM the cluster picks, so a new one often lands
// on another; each try costs about a second when the port is refused.
const vgTries = 3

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

// openVG makes a volume group of the snapshot's disks, opens it for this
// reader and logs in over iSCSI. On success it returns one Disk per VM
// disk, in v.disks order. On failure everything it made is removed again
// before it returns.
func (s *Session) openVG(ctx context.Context, o Options, v *vmInfo, snap *snapshotDTO, snapDisks map[string]vmDiskInfo, infos []inventory.Disk) (disks []*Disk, err error) {
	c := s.c
	if c.about.DataServices == "" {
		return nil, fmt.Errorf("the cluster has no iSCSI Data Services IP set (Prism: Settings > Cluster Details)")
	}
	vg := &object{kind: "volume group", name: s.snap.name, uuid: newUUID()}
	stamp := strings.TrimPrefix(s.snap.name, NamePrefix(s.vm))
	if i := strings.LastIndex(stamp, "-"); i >= 0 {
		stamp = stamp[i+1:]
	}
	iqn := o.ISCSIInitiator
	if iqn == "" {
		iqn = initiatorName(s.vm, stamp)
	}
	sp := s.tl.Step("source.volume-group", trace.F{"vm": s.vmName, "volume_group": vg.name, "snapshot": s.snap.name,
		"data_services": c.about.DataServices, "initiator": iqn})
	defer func() {
		if err != nil {
			s.dropVG(vg, iqn)
			sp.End(err)
		}
	}()

	var list []map[string]interface{}
	for i, d := range v.disks {
		sd := snapDisks[diskKey(d.Bus, d.Index)]
		if s.pdRoute {
			// A snapshot of a protection domain (pd.go): its file, the
			// path inside the disk's container (an absolute path is
			// refused), in that container.
			rel := ""
			if sd.DiskAddress != nil {
				rel = pdRelative(sd.DiskAddress.NDFSFilepath)
			}
			if rel == "" || sd.StorageContainerUUID == "" {
				return nil, fmt.Errorf("the protection-domain snapshot gives no file or container for disk %s", d.Label)
			}
			list = append(list, map[string]interface{}{"index": i, "clone_config": map[string]interface{}{
				"disk_address":           map[string]interface{}{"ndfs_filepath": rel},
				"storage_container_uuid": sd.StorageContainerUUID,
			}})
			continue
		}
		if sd.DiskAddress == nil || sd.DiskAddress.VMDiskUUID == "" {
			return nil, fmt.Errorf("snapshot %q gives no vmdisk_uuid for disk %s", s.snap.name, d.Label)
		}
		ct := sd.StorageContainerUUID
		if ct == "" {
			ct = d.Container
		}
		list = append(list, map[string]interface{}{"index": i, "clone_config": map[string]interface{}{
			"disk_address":           map[string]interface{}{"vmdisk_uuid": sd.DiskAddress.VMDiskUUID},
			"snapshot_group_uuid":    snap.GroupUUID,
			"storage_container_uuid": ct,
		}})
	}
	body := map[string]interface{}{"uuid": vg.uuid, "name": vg.name, "description": vgAnnotation(s.vm, s.vmName),
		"is_shared": false, "disk_list": list}
	s.objMu.Lock()
	vg.sent = true
	s.vgs = append(s.vgs, vg)
	s.objMu.Unlock()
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
	if len(got.Disks) != len(v.disks) {
		return nil, fmt.Errorf("volume group %q has %d disk(s), the VM %d", vg.name, len(got.Disks), len(v.disks))
	}
	for _, gd := range got.Disks {
		if gd.Index == nil || int(*gd.Index) < 0 || int(*gd.Index) >= len(v.disks) {
			return nil, fmt.Errorf("volume group %q lists a disk at index %v", vg.name, gd.Index)
		}
		if want := v.disks[int(*gd.Index)].Size; gd.Size != nil && int64(*gd.Size) != want {
			return nil, fmt.Errorf("volume group %q: disk %d is %d bytes, the VM's %s is %d bytes", vg.name, int64(*gd.Index), int64(*gd.Size), v.disks[int(*gd.Index)].Label, want)
		}
	}
	if err := c.openVGFor(ctx, id, iqn, true); err != nil {
		return nil, fmt.Errorf("opening volume group %q for iSCSI initiator %s: %w", vg.name, iqn, err)
	}
	s.objMu.Lock()
	s.iqn = iqn
	s.objMu.Unlock()

	portal := net.JoinHostPort(c.about.DataServices, iscsiPort)
	base := o.ISCSIDial
	if base == nil {
		base = func(ctx context.Context, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		}
	}
	// A blocked port is often dropped, not refused: do not wait the whole
	// command timeout to learn that a controller VM cannot be reached.
	dial := func(ctx context.Context, addr string) (net.Conn, error) {
		cctx, cancel := context.WithTimeout(ctx, iscsiConnectTimeout)
		defer cancel()
		return base(cctx, addr)
	}
	is, err := iscsi.Dial(ctx, iscsi.Config{Portal: portal, InitiatorName: iqn, TargetHint: got.Target, Dial: dial,
		Timeout: 60 * time.Second, Logf: func(f string, a ...interface{}) { s.logf("nutanix: iscsi: "+f, a...) }})
	if err != nil {
		return nil, fmt.Errorf("iSCSI login to %s (target %s): %w", portal, got.Target, err)
	}
	s.objMu.Lock()
	s.is = is
	s.objMu.Unlock()
	luns, err := is.LUNs(ctx)
	if err != nil {
		return nil, fmt.Errorf("iSCSI REPORT LUNS on %s: %w", is.TargetName(), err)
	}
	have := map[uint64]bool{}
	for _, l := range luns {
		have[l] = true
	}
	for i, d := range v.disks {
		if !have[uint64(i)] {
			return nil, fmt.Errorf("iSCSI target %s has no LUN %d for disk %s (LUNs %v)", is.TargetName(), i, d.Label, luns)
		}
		ld, err := is.Open(ctx, uint64(i))
		if err != nil {
			return nil, fmt.Errorf("iSCSI LUN %d (disk %s): %w", i, d.Label, err)
		}
		if ld.Size() != d.Size {
			return nil, fmt.Errorf("iSCSI LUN %d is %d bytes but disk %s is %d bytes", i, ld.Size(), d.Label, d.Size)
		}
		disks = append(disks, &Disk{c: c, s: s, info: infos[i], imageName: vg.name + " LUN " + fmt.Sprint(i), size: d.Size, blk: ld})
	}
	sp.Set("target", is.TargetName())
	sp.Set("served_by", is.Address())
	sp.End(nil)
	s.logf("nutanix: reading %d disk(s) over iSCSI: volume group %q, target %s at %s", len(disks), vg.name, is.TargetName(), is.Address())
	return disks, nil
}

// dropVG ends the iSCSI session and removes a volume group made for this
// session (closing it for iqn first). Used on a fallback; Close does the
// same through cleanup.
func (s *Session) dropVG(vg *object, iqn string) {
	s.objMu.Lock()
	is := s.is
	s.is = nil
	s.objMu.Unlock()
	if is != nil {
		is.Close()
	}
	if !vg.sent || vg.gone {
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

// readBlock serves a ReadAt of a disk read over iSCSI.
func (d *Disk) readBlock(p []byte, off int64) (int, error) {
	n, err := d.blk.ReadAt(p, off)
	if d.closed() {
		return n, ErrClosed
	}
	if err != nil && err != io.EOF {
		return n, fmt.Errorf("nutanix: disk %s (%s): %w", d.info.Name, d.imageName, err)
	}
	return n, err
}

// openVGTries is openVG, again with a new volume group (up to vgTries) when
// the cluster handed the login to a controller VM that cannot be reached:
// another volume group is often served by another one.
func (s *Session) openVGTries(ctx context.Context, o Options, v *vmInfo, snap *snapshotDTO, snapDisks map[string]vmDiskInfo, infos []inventory.Disk) ([]*Disk, error) {
	var bad []string
	for try := 1; ; try++ {
		disks, err := s.openVG(ctx, o, v, snap, snapDisks, infos)
		if err == nil {
			if len(bad) > 0 {
				s.logf("nutanix: read over iSCSI on try %d; controller VM(s) %s could not be reached on port %s", try, strings.Join(bad, ", "), cvmISCSIPort)
			}
			return disks, nil
		}
		var ue *iscsi.UnreachableError
		if !errors.As(err, &ue) || !ue.Redirected || try >= vgTries || ctx.Err() != nil {
			if len(bad) > 0 {
				return nil, fmt.Errorf("%w (%d volume groups tried; controller VM(s) %s could not be reached on port %s)", err, try, strings.Join(bad, ", "), cvmISCSIPort)
			}
			return nil, err
		}
		if !strings.Contains(","+strings.Join(bad, ",")+",", ","+ue.Addr+",") {
			bad = append(bad, ue.Addr)
		}
		s.logf("nutanix: the cluster served the volume group from %s, which cannot be reached from here; trying a new volume group (%d of %d)", ue.Addr, try+1, vgTries)
	}
}
