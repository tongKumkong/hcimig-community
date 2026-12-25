package nutanix

// Change tracking through a snapshot of the VM alone (POST v3/vm_snapshots).
//
// Prism answers changed regions between snapshots of a protection domain, and
// a VM can be in one domain only. Backup programs therefore take this other
// kind: it covers one VM, whatever domain or policy the VM is in, and lies
// where the snapshots of a domain lie. It is used where hcimig's own domain
// cannot hold the VM (pd.go):
//
//   - the VM is in a domain with other VMs and hcimig may add snapshots there
//     (PDExisting): one of this VM instead of one of all of them;
//   - the cluster refuses to put the VM into hcimig's domain (a policy of
//     Prism Central protects it).
//
// NOT seen on a real cluster. A script of Nutanix's support (KB 3768) shows
// the kind, spec.resources.entity_uuid, the state and the DELETE; the rest of
// the request is from memory. So little of the answer is taken for granted:
// the disks' files are looked for in all of it, by the VM's own vmdisk uuids.
// A cluster that refuses the call, or answers without the files, is not asked
// again by this process, and the copy goes the way it went before. The
// snapshot carries an end date; a cluster that does not know the field refuses
// the request.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// vmSnap is a snapshot of one VM as Prism describes it.
type vmSnap struct {
	id, vm, state, why string
	files              map[string]string // vmdisk uuid -> the disk's file in it
}

func parseVMSnap(raw json.RawMessage) (*vmSnap, error) {
	var d struct {
		Metadata struct {
			UUID string `json:"uuid"`
		} `json:"metadata"`
		Spec struct {
			Resources struct {
				VM string `json:"entity_uuid"`
			} `json:"resources"`
		} `json:"spec"`
		Status struct {
			State    string `json:"state"`
			Messages []struct {
				Message string `json:"message"`
			} `json:"message_list"`
		} `json:"status"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	sn := &vmSnap{id: d.Metadata.UUID, vm: d.Spec.Resources.VM, state: strings.ToUpper(d.Status.State), files: map[string]string{}}
	for _, m := range d.Status.Messages {
		sn.why = strings.TrimSpace(sn.why + " " + m.Message)
	}
	var all interface{}
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	var walk func(v interface{})
	walk = func(v interface{}) {
		switch x := v.(type) {
		case map[string]interface{}:
			for _, y := range x {
				walk(y)
			}
		case []interface{}:
			for _, y := range x {
				walk(y)
			}
		case string:
			const dir = "/.acropolis/vmdisk/"
			if i := strings.LastIndex(x, dir); i >= 0 && strings.HasPrefix(x, "/") && strings.Contains(x[:i], "/.snapshot/") {
				disk := x[i+len(dir):]
				if was, two := sn.files[disk]; two && was != x {
					x = "" // files of two snapshots: which one is this is not said
				}
				sn.files[disk] = x
			}
		}
	}
	walk(all)
	return sn, nil
}

func (sn *vmSnap) ready() bool { return strings.Contains(sn.state, "COMPLETE") }

func (sn *vmSnap) failed() bool {
	return strings.Contains(sn.state, "ERROR") || strings.Contains(sn.state, "FAIL")
}

func (c *Client) getVMSnap(ctx context.Context, id string) (*vmSnap, error) {
	var raw json.RawMessage
	if _, err := c.call(ctx, "GET", v3Base, "/vm_snapshots/"+url0(id), nil, nil, &raw); err != nil {
		return nil, err
	}
	return parseVMSnap(raw)
}

func (c *Client) deleteVMSnap(ctx context.Context, id string) error {
	if _, err := c.call(ctx, "DELETE", v3Base, "/vm_snapshots/"+url0(id), nil, nil, nil); err != nil && !IsStatus(err, 404) {
		return err
	}
	return nil
}

// noteVMSnap keeps why this cluster is not asked for snapshots of one VM.
func (c *Client) noteVMSnap(why string) {
	c.kmu.Lock()
	defer c.kmu.Unlock()
	c.pdr.noVMSnap = why
}

// vmSnapsOf: the snapshots of a VM alone that this process keeps, the newest
// first.
func (c *Client) vmSnapsOf(vm, owner string) []*object {
	c.kmu.Lock()
	defer c.kmu.Unlock()
	var out []*object
	for _, o := range c.pdr.vmSnaps[confirmKey(vm, owner)] {
		if !o.gone {
			out = append(out, o)
		}
	}
	return out
}

func (c *Client) keepVMSnap(vm, owner string, o *object) {
	l := append([]*object{o}, c.vmSnapsOf(vm, owner)...)
	c.kmu.Lock()
	defer c.kmu.Unlock()
	if c.pdr.vmSnaps == nil {
		c.pdr.vmSnaps = map[string][]*object{}
	}
	c.pdr.vmSnaps[confirmKey(vm, owner)] = l
}

// openVMSnap reads the pass through a snapshot of this VM alone; as openPDSnap
// otherwise. On failure nothing of it is left on the cluster.
func (s *Session) openVMSnap(ctx context.Context, o Options, v *vmInfo, infos []inventory.Disk, keepN int, logf func(string, ...interface{})) (disks []*Disk, kept []*object, err error) {
	c := s.c
	c.kmu.Lock()
	no := c.pdr.noVMSnap
	c.kmu.Unlock()
	if no != "" {
		return nil, nil, &pdErr{no}
	}
	name := s.snap.name
	snap := object{kind: pdKind, name: name, uuid: newUUID(), sent: true}
	defer func() {
		if err == nil {
			return
		}
		s.dropPDSnap(logf)
		s.objMu.Lock()
		s.pdRoute, s.snap = false, object{kind: "snapshot", name: name, uuid: newUUID()}
		s.objMu.Unlock()
	}()
	s.objMu.Lock()
	s.snap = snap
	s.objMu.Unlock()
	body := map[string]interface{}{"api_version": "3.0",
		"metadata": map[string]interface{}{"kind": "vm_snapshot", "uuid": snap.uuid},
		"spec": map[string]interface{}{"name": name, "snapshot_type": "CRASH_CONSISTENT",
			"expiration_time_msecs": time.Now().Add(pdRetention).UnixMilli(),
			"resources":             map[string]interface{}{"entity_uuid": s.vm}}}
	var raw json.RawMessage
	// Not repeated on a lost answer: it would be a second snapshot.
	if _, err := c.callOnce(ctx, "POST", v3Base, "/vm_snapshots", nil, mustJSON(body), &raw); err != nil {
		if IsStatus(err, 400, 403, 404, 405, 422, 501) {
			s.objMu.Lock()
			s.snap.sent = false // refused: there is nothing to remove
			s.objMu.Unlock()
			c.noteVMSnap("this cluster takes no snapshot of one VM through v3/vm_snapshots: " + err.Error())
		}
		return nil, nil, &pdErr{fmt.Sprintf("asking for a snapshot of this VM alone: %v", err)}
	}
	sn, err := parseVMSnap(raw)
	if err == nil && sn.id != "" && sn.id != snap.uuid {
		s.objMu.Lock()
		s.snap.uuid = sn.id
		s.objMu.Unlock()
	}
	if sn, err = s.waitVMSnap(ctx, s.SnapshotUUID()); err != nil {
		return nil, nil, &pdErr{err.Error()}
	}
	snapDisks := map[string]vmDiskInfo{}
	for _, d := range v.disks {
		file := sn.files[d.VMDiskUUID]
		if file == "" || d.VMDiskUUID == "" || d.Container == "" {
			why := fmt.Sprintf("the snapshot of this VM alone names no file or container for disk %s", d.Label)
			c.noteVMSnap(why)
			return nil, nil, &pdErr{why}
		}
		snapDisks[diskKey(d.Bus, d.Index)] = vmDiskInfo{DiskAddress: &diskAddress{DeviceBus: d.Bus, NDFSFilepath: file}, StorageContainerUUID: d.Container}
	}
	s.objMu.Lock()
	s.snap.found, s.snap.files, s.pdRoute = true, sn.files, true
	s.objMu.Unlock()
	if disks, err = s.openVGs(ctx, o, v, &snapshotDTO{}, snapDisks, infos); err != nil {
		return nil, nil, &pdErr{"reading the snapshot over iSCSI: " + err.Error()}
	}
	id := s.SnapshotUUID()
	for i, d := range v.disks {
		disks[i].snapUUID, disks[i].snapPath = id, sn.files[d.VMDiskUUID]
		disks[i].key, disks[i].liveVMDisk = diskKey(d.Bus, d.Index), d.VMDiskUUID
	}
	s.vmAlone = true
	logf("nutanix: snapshot %s of VM %q alone taken", id, s.vmName)

	// Those of earlier passes: the ones a later pass may compare with stay.
	earlier := c.vmSnapsOf(s.vm, s.owner)
	kept = pickKept(earlier, keepN, c.confirmed(s.vm, s.owner))
	in := map[*object]bool{}
	for _, k := range kept {
		in[k] = true
	}
	for _, ob := range earlier {
		if in[ob] {
			continue
		}
		if err := c.deleteVMSnap(ctx, ob.uuid); err != nil {
			logf("nutanix: removing snapshot %s of this VM alone: %v (it expires by itself)", ob.uuid, err)
		}
		ob.gone = true
	}
	return disks, kept, nil
}

func (s *Session) waitVMSnap(ctx context.Context, id string) (*vmSnap, error) {
	c := s.c
	start, limit, delay := time.Now(), c.pdSnapLimit(s.timeout), c.pollMin
	for {
		sn, err := c.getVMSnap(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("reading the snapshot of this VM alone: %w", err)
		}
		if sn.ready() {
			return sn, nil
		}
		if sn.failed() {
			return nil, fmt.Errorf("the cluster made no snapshot of this VM alone: %s", orWhat(sn.why, sn.state))
		}
		if time.Since(start) > limit {
			return nil, fmt.Errorf("the snapshot of this VM alone was not ready after %s (state %s)", time.Since(start).Round(time.Second), sn.state)
		}
		if !sleepCtx(ctx, delay) {
			return nil, ctx.Err()
		}
		if delay *= 2; delay > c.pollMax {
			delay = c.pollMax
		}
	}
}

// adoptVMSnap finds a snapshot of this VM that a change token names and this
// process has not seen (its reader was restarted).
func (s *Session) adoptVMSnap(id string) *object {
	sn, err := s.c.getVMSnap(s.sessionCtx(), id)
	if err != nil || !sn.ready() || !strings.EqualFold(sn.vm, s.vm) || len(sn.files) == 0 {
		s.logf("nutanix: snapshot %s of this VM alone, which the last copy read, is not on the cluster any more (%v)", id, err)
		return nil
	}
	own := ""
	if s.owner != "" {
		own = "m" + s.owner + "-"
	}
	ob := &object{kind: pdKind, name: NamePrefix(s.vm) + own + "00000000T000000Z-" + id, uuid: id, files: sn.files, found: true, sent: true}
	s.c.keepVMSnap(s.vm, s.owner, ob)
	s.objMu.Lock()
	s.kept = append(s.kept, ob)
	s.objMu.Unlock()
	return ob
}

// removeVMSnaps removes the snapshots of a VM alone that hcimig made for this
// owner: those this process knows of and those that carry its name.
func (c *Client) removeVMSnaps(ctx context.Context, vm, owner string) []string {
	ids := []string{}
	for _, o := range c.vmSnapsOf(vm, owner) {
		ids = append(ids, o.uuid)
	}
	var l struct {
		Entities []json.RawMessage `json:"entities"`
	}
	// A cluster without the call has none.
	if _, err := c.callOnce(ctx, "POST", v3Base, "/vm_snapshots/list", nil, mustJSON(map[string]interface{}{"kind": "vm_snapshot", "length": 500}), &l); err == nil {
		for _, raw := range l.Entities {
			var n struct {
				Spec struct {
					Name string `json:"name"`
				} `json:"spec"`
			}
			sn, err := parseVMSnap(raw)
			if err != nil || json.Unmarshal(raw, &n) != nil || sn.id == "" || !strings.EqualFold(sn.vm, vm) {
				continue
			}
			if p := NamePrefix(vm); strings.HasPrefix(n.Spec.Name, p) && nameOwner(n.Spec.Name, p) == owner {
				ids = append(ids, sn.id)
			}
		}
	}
	var probs []string
	for _, id := range uniq(ids) {
		if err := c.deleteVMSnap(ctx, id); err != nil {
			probs = append(probs, fmt.Sprintf("snapshot %s of the VM: %v", id, err))
			continue
		}
		c.logf("nutanix: removed snapshot %s of VM %s", id, vm)
	}
	c.kmu.Lock()
	delete(c.pdr.vmSnaps, confirmKey(vm, owner))
	c.kmu.Unlock()
	return probs
}
