package nutanix

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Protection domains of the fake Prism Element, in the shapes a real AOS
// 7.3.0.6 cluster answered (2026-12-09); ids, names and paths are made up.

// fakeIncarnation is the cluster_incarnation_id of the fake (a large
// number, as real ones are).
const fakeIncarnation int64 = 1700000000123456

// fakePDDir is the directory part of the fake's snapshot files.
var fakePDDir = "4321-" + strconv.FormatInt(fakeIncarnation, 10)

type fPDSnap struct {
	id, sched string
	created   time.Time
	hidden    int               // lists before it shows up
	pending   int               // lists it shows before AVAILABLE
	data      map[string][]byte // live vmdisk uuid -> frozen data (all its VMs)
	vms       []string          // the VMs it covers
	life      time.Duration     // how long the cluster keeps it
}

type fPD struct {
	name  string
	vms   []string // VM uuids
	snaps []*fPDSnap
	// A domain someone else made: Metro Availability, synchronous
	// replication, inactive (the standby side).
	metro, sync, inactive bool
	keeps                 map[string]interface{} // the retention policy of its schedule, what it holds of other sites
}

// pdState: the protection domains made through the API.
type pdState struct {
	doms     map[string]*fPD
	next     int64 // the next schedule id
	hidden   int   // lists a new snapshot stays hidden
	pending  int
	never    bool   // a snapshot asked for never appears
	alert    string // ... and the cluster says why in an alert of the domain
	alerts   []map[string]interface{}
	noAlerts bool // it has no such call
	// Snapshots of one VM (v3/vm_snapshots): off = the cluster has no such
	// call; vmSnapOdd: it answers without the disks' files.
	vmSnapOn, vmSnapOdd bool
	vmSnaps             map[string]*fVMSnap
	refuse              string // "create", "protect", "oob": that call answers 500
	quirk               bool   // DELETE answers 500 1202 although the domain goes
	linger              int    // a deleted domain is still listed for this many more GETs
	marked              bool   // ... and says marked_for_removal meanwhile
	deleted             map[string]*fPD
	ctrNames            map[string]string
	now                 func() time.Time
}

// raise adds an alert about a VM (documented shape, not seen on a cluster).
func (st *pdState) raise(msg, vm string) {
	st.alerts = append(st.alerts, map[string]interface{}{"id": "alert-" + strconv.Itoa(len(st.alerts)), "severity": "kWarning", "alert_title": "Snapshot failed",
		"message": msg, "context_types": []string{"vm_name"}, "context_values": []string{vm}})
}

func (f *fake) pdst() *pdState {
	if f.pdsx == nil {
		f.pdsx = &pdState{doms: map[string]*fPD{}, next: 49860, ctrNames: map[string]string{"ctr-1": "default-container", "ctr-2": "images"}}
	}
	return f.pdsx
}

func (f *fake) ctrName(uuid string) string {
	if n := f.pdst().ctrNames[uuid]; n != "" {
		return n
	}
	return uuid
}

// pdFile: the frozen data of a snapshot file path (lock held).
func (f *fake) pdFile(path string) []byte {
	for _, sn := range f.pdst().vmSnaps {
		for vd, data := range sn.data {
			if sn.file(vd) == path {
				return data
			}
		}
	}
	for _, d := range f.pdst().doms {
		for _, sn := range d.snaps {
			if sn.hidden > 0 {
				continue
			}
			for vd, data := range sn.data {
				abs, _, _ := pdSnapFile("/default-container/.acropolis/vmdisk/"+vd, sn.id, fakePDDir)
				if abs == path {
					return data
				}
			}
		}
	}
	return nil
}

// fVMSnap is a snapshot of one VM. The answers' shape is assumed, not seen.
type fVMSnap struct {
	name, vm string
	num      int64
	polls    int // GETs before it is complete
	data     map[string][]byte
}

func (sn *fVMSnap) file(vd string) string {
	abs, _, _ := pdSnapFile("/default-container/.acropolis/vmdisk/"+vd, strconv.FormatInt(sn.num, 10), fakePDDir)
	return abs
}

// vmSnapCall answers v3 vm_snapshots[/...] (lock held).
func (f *fake) vmSnapCall(w http.ResponseWriter, r *http.Request, seg []string) {
	st := f.pdst()
	if !st.vmSnapOn {
		v3err(w, 404, "ENTITY_NOT_FOUND", "the requested URL was not found on the server")
		return
	}
	show := func(id string, sn *fVMSnap) map[string]interface{} {
		state, files := "COMPLETE", []map[string]string{}
		if sn.polls > 0 {
			state = "PENDING"
		} else if !st.vmSnapOdd {
			for vd := range sn.data {
				files = append(files, map[string]string{"file_path": "/default-container/.acropolis/vmdisk/" + vd, "snapshot_file_path": sn.file(vd)})
			}
		}
		spec := map[string]interface{}{"name": sn.name, "resources": map[string]interface{}{"entity_uuid": sn.vm}}
		return map[string]interface{}{"api_version": "3.0", "metadata": map[string]interface{}{"kind": "vm_snapshot", "uuid": id}, "spec": spec,
			"status": map[string]interface{}{"state": state, "resources": map[string]interface{}{"snapshot_file_list": files}}}
	}
	switch {
	case r.Method == "POST" && len(seg) == 1:
		var b struct {
			Metadata struct{ Kind, UUID string }
			Spec     struct {
				Name      string
				Expires   int64 `json:"expiration_time_msecs"`
				Resources struct {
					VM string `json:"entity_uuid"`
				}
			}
		}
		json.NewDecoder(r.Body).Decode(&b)
		vm := f.vms[b.Spec.Resources.VM]
		if b.Metadata.Kind != "vm_snapshot" || vm == nil || b.Spec.Expires < time.Now().Add(time.Hour).UnixMilli() {
			v3err(w, 422, "INVALID_REQUEST", "bad vm_snapshot")
			return
		}
		sn := &fVMSnap{name: b.Spec.Name, vm: vm.uuid, num: st.next, polls: 2, data: map[string][]byte{}}
		st.next += 20
		for _, dk := range vm.disks {
			if !dk.cdrom {
				sn.data[dk.vmdisk] = append([]byte(nil), dk.data...)
			}
		}
		if st.vmSnaps == nil {
			st.vmSnaps = map[string]*fVMSnap{}
		}
		st.vmSnaps[b.Metadata.UUID] = sn
		writeJSON(w, 202, show(b.Metadata.UUID, sn))
	case r.Method == "POST" && len(seg) == 2 && seg[1] == "list":
		ents := []map[string]interface{}{}
		for id, sn := range st.vmSnaps {
			ents = append(ents, show(id, sn))
		}
		writeJSON(w, 200, map[string]interface{}{"entities": ents})
	case len(seg) == 2 && st.vmSnaps[seg[1]] == nil:
		v3err(w, 404, "ENTITY_NOT_FOUND", "no such vm_snapshot")
	case r.Method == "GET" && len(seg) == 2:
		sn := st.vmSnaps[seg[1]]
		j := show(seg[1], sn)
		if sn.polls > 0 {
			sn.polls--
		}
		writeJSON(w, 200, j)
	case r.Method == "DELETE" && len(seg) == 2:
		delete(st.vmSnaps, seg[1])
		w.WriteHeader(202)
	default:
		v3err(w, 405, "METHOD_NOT_ALLOWED", "no such call")
	}
}

// isLivePath: path is a live VM disk's file, not a snapshot's.
func (f *fake) isLivePath(path string) bool {
	if path == "" {
		return false
	}
	for _, vm := range f.vms {
		for _, d := range vm.disks {
			if path == "/default-container/.acropolis/vmdisk/"+d.vmdisk {
				return true
			}
		}
	}
	return false
}

func (f *fake) clusterID() string {
	if f.noID {
		return ""
	}
	return "0005f1e2-aaaa-bbbb-0000-000000004321::4321"
}

func (f *fake) vmName(uuid string) string {
	if vm := f.vms[uuid]; vm != nil {
		return vm.name
	}
	return uuid
}

func (f *fake) pdJSON(d *fPD) map[string]interface{} {
	vms := []map[string]interface{}{}
	for _, v := range d.vms {
		vms = append(vms, map[string]interface{}{"vm_id": v, "vm_name": f.vmName(v), "consistency_group": f.vmName(v), "app_consistent_snapshots": false})
	}
	out := map[string]interface{}{"name": d.name, "active": !d.inactive, "vms": vms, "cron_schedules": []interface{}{}, "metro_avail": nil, "sync_replications": []interface{}{}}
	if d.keeps != nil {
		out["cron_schedules"] = []interface{}{map[string]interface{}{"type": "DAILY", "every_nth": 1, "retention_policy": d.keeps}}
	}
	if d.metro {
		out["metro_avail"] = map[string]interface{}{"role": "ACTIVE", "remote_site": "site-b", "storage_container": "default-container", "status": "ENABLED"}
	}
	if d.sync {
		out["sync_replications"] = []interface{}{map[string]interface{}{"remote_site": "site-b"}}
	}
	return out
}

func (f *fake) snapEntry(d *fPD, sn *fPDSnap) map[string]interface{} {
	vms := []map[string]interface{}{}
	for _, u := range sn.vms {
		files := []string{}
		if vm := f.vms[u]; vm != nil {
			for _, dk := range vm.disks {
				if dk.cdrom {
					files = append(files, "/images/.acropolis/vmdisk/iso-"+dk.vmdisk)
					continue
				}
				files = append(files, "/default-container/.acropolis/vmdisk/"+dk.vmdisk)
			}
		}
		vms = append(vms, map[string]interface{}{"vm_id": u, "vm_name": f.vmName(u), "vm_files": files})
	}
	st := "AVAILABLE"
	if sn.pending > 0 {
		st = "PENDING"
	}
	sched := []int64{}
	if n, err := strconv.ParseInt(sn.sched, 10, 64); err == nil {
		sched = append(sched, n)
	}
	return map[string]interface{}{"snapshot_id": sn.id, "snapshot_uuid": "uuid-" + sn.id, "state": st, "oob_schedule_ids": sched,
		"snapshot_create_time_usecs": sn.created.UnixMicro(), "snapshot_expiry_time_usecs": sn.created.Add(sn.life).UnixMicro(),
		"protection_domain_name": d.name, "size_in_bytes": 1 << 20,
		"vms": vms}
}

// pdCall answers v2.0 protection_domains[/...] (lock held).
func (f *fake) pdCall(w http.ResponseWriter, r *http.Request, seg []string) {
	st := f.pdst()
	gone := func(name string) {
		v2err(w, 404, "Specified protection domain "+name+" does not exist; error code 1103")
	}
	switch {
	case r.Method == "GET" && len(seg) == 1:
		ents := append([]map[string]interface{}{}, f.pds...)
		for _, d := range st.doms {
			ents = append(ents, f.pdJSON(d))
		}
		writeJSON(w, 200, map[string]interface{}{"metadata": meta(len(ents)), "entities": ents})
	case r.Method == "POST" && len(seg) == 1:
		var body struct {
			Value string `json:"value"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if st.refuse == "create" {
			v2err(w, 500, "injected: cannot create protection domain")
			return
		}
		if body.Value == "" || st.doms[body.Value] != nil {
			v2err(w, 400, "Protection domain "+body.Value+" already exists")
			return
		}
		d := &fPD{name: body.Value}
		st.doms[d.name] = d
		writeJSON(w, 200, f.pdJSON(d))
	case r.Method == "GET" && len(seg) == 2 && st.doms[seg[1]] == nil && st.deleted[seg[1]] != nil && st.linger > 0:
		st.linger--
		j := f.pdJSON(st.deleted[seg[1]])
		j["marked_for_removal"] = st.marked
		writeJSON(w, 200, j)
	case len(seg) >= 2 && st.doms[seg[1]] == nil:
		if r.Method == "DELETE" && len(seg) == 2 {
			v2err(w, 422, "Specified protection domain "+seg[1]+" does not exist; error code 1103")
			return
		}
		gone(seg[1])
	case r.Method == "GET" && len(seg) == 2:
		writeJSON(w, 200, f.pdJSON(st.doms[seg[1]]))
	case r.Method == "DELETE" && len(seg) == 2:
		if d := st.doms[seg[1]]; d != nil && len(d.snaps) > 0 {
			v2err(w, 422, "injected: the protection domain has snapshots")
			return
		}
		if st.deleted == nil {
			st.deleted = map[string]*fPD{}
		}
		st.deleted[seg[1]] = st.doms[seg[1]]
		delete(st.doms, seg[1])
		if st.quirk {
			v2err(w, 500, "Entity does not exist in the cluster; error code 1202")
			return
		}
		writeJSON(w, 200, map[string]interface{}{"value": true})
	case r.Method == "POST" && len(seg) == 3 && seg[2] == "protect_vms":
		d := st.doms[seg[1]]
		var body struct {
			UUIDs []string `json:"uuids"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if st.refuse == "protect" {
			v2err(w, 500, "injected: cannot protect")
			return
		}
		for _, u := range body.UUIDs {
			for _, o := range st.doms {
				for _, v := range o.vms {
					if v == u {
						v2err(w, 400, "VM "+u+" is already protected by "+o.name)
						return
					}
				}
			}
			for _, o := range f.pds {
				l, _ := o["vms"].([]map[string]interface{})
				for _, v := range l {
					if v["vm_id"] == u {
						v2err(w, 400, "VM "+u+" is already protected")
						return
					}
				}
			}
			d.vms = append(d.vms, u)
		}
		writeJSON(w, 200, f.pdJSON(d))
	case r.Method == "POST" && len(seg) == 3 && seg[2] == "unprotect_vms":
		d := st.doms[seg[1]]
		var names []string
		if err := json.NewDecoder(r.Body).Decode(&names); err != nil {
			v2err(w, 400, "body must be a list of VM names")
			return
		}
		var keep []string
		for _, v := range d.vms {
			drop := false
			for _, n := range names {
				if f.vmName(v) == n {
					drop = true
				}
			}
			if !drop {
				keep = append(keep, v)
			}
		}
		d.vms = keep
		writeJSON(w, 200, f.pdJSON(d))
	case r.Method == "POST" && len(seg) == 3 && seg[2] == "oob_schedules":
		d := st.doms[seg[1]]
		var body struct {
			App    *bool    `json:"app_consistent"`
			Secs   int64    `json:"snapshot_retention_time_secs"`
			Remote []string `json:"remote_site_names"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if st.refuse == "oob" {
			v2err(w, 500, "injected: no snapshot")
			return
		}
		if d.metro || d.sync || d.inactive {
			v2err(w, 400, "injected: hcimig must not ask a metro, synchronous or inactive domain for snapshots")
			return
		}
		if body.App == nil || *body.App || body.Secs <= 0 || len(d.vms) == 0 || len(body.Remote) > 0 {
			v2err(w, 400, "bad out-of-band schedule")
			return
		}
		sched := st.next
		st.next += 20
		now := time.Now()
		if st.now != nil {
			now = st.now()
		}
		if st.alert != "" {
			st.raise(st.alert, "web01")
		}
		if !st.never {
			sn := &fPDSnap{id: strconv.FormatInt(sched+4, 10), sched: strconv.FormatInt(sched, 10), created: now, hidden: st.hidden, pending: st.pending, life: time.Duration(body.Secs) * time.Second,
				vms: append([]string(nil), d.vms...), data: map[string][]byte{}}
			for _, u := range d.vms {
				if vm := f.vms[u]; vm != nil {
					for _, dk := range vm.disks {
						if !dk.cdrom {
							sn.data[dk.vmdisk] = append([]byte(nil), dk.data...)
						}
					}
				}
			}
			d.snaps = append(d.snaps, sn)
		}
		writeJSON(w, 200, map[string]interface{}{"schedule_id": sched, "schedule_start_time_usecs": now.UnixMicro(), "remote_site_names": []string{}})
	case r.Method == "GET" && len(seg) == 3 && seg[2] == "alerts" && !st.noAlerts:
		writeJSON(w, 200, map[string]interface{}{"metadata": meta(len(st.alerts)), "entities": append([]map[string]interface{}{}, st.alerts...)})
	case r.Method == "GET" && len(seg) == 3 && seg[2] == "dr_snapshots":
		d := st.doms[seg[1]]
		ents := []map[string]interface{}{}
		for _, sn := range d.snaps {
			if sn.hidden > 0 {
				sn.hidden--
				continue
			}
			ents = append(ents, f.snapEntry(d, sn))
			if sn.pending > 0 {
				sn.pending--
			}
		}
		writeJSON(w, 200, map[string]interface{}{"metadata": meta(len(ents)), "entities": ents})
	case r.Method == "DELETE" && len(seg) == 4 && seg[2] == "dr_snapshots":
		d := st.doms[seg[1]]
		for i, sn := range d.snaps {
			if sn.id == seg[3] {
				d.snaps = append(d.snaps[:i], d.snaps[i+1:]...)
				w.WriteHeader(204)
				return
			}
		}
		v2err(w, 404, "Snapshot "+seg[3]+" does not exist")
	default:
		v2err(w, 404, fmt.Sprintf("no such fake call %s %s", r.Method, strings.Join(seg, "/")))
	}
}

// pdNames: the protection domains the fake holds, with their snapshots.
func (f *fake) pdInfo() map[string][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string][]string{}
	for n, d := range f.pdst().doms {
		l := []string{}
		for _, sn := range d.snaps {
			l = append(l, sn.id)
		}
		out[n] = l
	}
	return out
}
