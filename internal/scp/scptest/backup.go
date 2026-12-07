package scptest

// The part of the fake that reading a running VM goes through: changed-
// block tracking, snapshots, the backup lock, the list of written areas
// and the disk ports. The shapes are the ones a real SCP 6.12.0 answered
// with on 2026-12-03 (addresses and names invented).

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// DiskHost is the cluster node the fake says disk ports are on.
const DiskHost = "192.0.2.14"

type bkWrite struct {
	disk     string
	off, n   int64
	afterSeq int // written after the checkpoint with this number was taken
}

type bkSnap struct {
	id, name string
	seq      int
	gen      int
}

type bkVM struct {
	tracking bool
	gen, seq int
	snaps    []*bkSnap
	lock     string
	lockSecs int
	extended int
	ports    map[string]string // port id -> disk id
	alloc    map[string][][2]int64
	writes   []bkWrite
	busy     int // snapshot attempts that still fail because "the platform backs it up"
	everOn   int // how often tracking was switched on
}

// BackupState is what a test can look at.
type BackupState struct {
	Tracking  bool
	Enabled   int // times tracking was switched on
	Snapshots []string
	Locked    bool
	Extended  int
	Ports     int
}

func (f *Fake) bk(id string) *bkVM {
	if f.backups == nil {
		f.backups = map[string]*bkVM{}
	}
	v := f.backups[id]
	if v == nil {
		v = &bkVM{ports: map[string]string{}, alloc: map[string][][2]int64{}}
		f.backups[id] = v
	}
	return v
}

// NoBackupAPI makes the fake an SCP older than 6.11.3: the calls are unknown.
func (f *Fake) NoBackupAPI() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noBackup = true
}

// SetCA sets the certificate authority (DER) the fake hands out with a lock,
// and which transports it offers ("nbd", "nbd_ssl").
func (f *Fake) SetCA(der []byte, transports ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ca, f.transports = der, transports
}

// AddDisk gives a VM one more disk and returns its id.
func (f *Fake) AddDisk(server string, sizeMB int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.server(server)
	disks := s["disks"].([]interface{})
	id := fmt.Sprintf("ide%d", len(disks))
	s["disks"] = append(disks, map[string]interface{}{"id": id, "size_mb": float64(sizeMB), "storage_tag_id": TagFast})
	return id
}

// AreaWindow makes the list of written areas come in answers that each
// cover n bytes of the disk (0: the whole disk at once).
func (f *Fake) AreaWindow(n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.areaWindow = n
}

// SetAllocated says which areas of a disk hold data.
func (f *Fake) SetAllocated(server, disk string, areas ...[2]int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bk(server).alloc[disk] = areas
}

// GuestWrites records that the VM wrote an area now.
func (f *Fake) GuestWrites(server, disk string, off, n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.bk(server)
	v.writes = append(v.writes, bkWrite{disk: disk, off: off, n: n, afterSeq: v.seq})
	v.alloc[disk] = append(v.alloc[disk], [2]int64{off, n})
}

// PlatformBacksUp makes the next n snapshot attempts fail while the VM
// shows as being backed up by the platform itself.
func (f *Fake) PlatformBacksUp(server string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bk(server).busy = n
	if s := f.server(server); s != nil && n > 0 {
		s["_status_before"] = s["status"]
		s["status"] = "run_backup"
	}
}

// SetTracking switches a VM's tracking as an administrator would; off and
// on again starts a new generation (older checkpoints are refused).
func (f *Fake) SetTracking(server string, on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setTracking(f.bk(server), on)
}

func (f *Fake) setTracking(v *bkVM, on bool) {
	if on && !v.tracking {
		v.gen++
		v.seq = 0
		v.everOn++
		v.writes = nil
	}
	v.tracking = on
}

// AddSnapshot puts a snapshot on a VM as if someone else had taken it.
func (f *Fake) AddSnapshot(server, name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addSnap(f.bk(server), name).id
}

func (f *Fake) addSnap(v *bkVM, name string) *bkSnap {
	f.nextID++
	sn := &bkSnap{id: fmt.Sprintf("snap-%04d", f.nextID), name: name, gen: v.gen}
	if v.tracking {
		v.seq++
		sn.seq = v.seq
	}
	v.snaps = append(v.snaps, sn)
	return sn
}

// Backup reports the state of a VM.
func (f *Fake) Backup(server string) BackupState {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.bk(server)
	st := BackupState{Tracking: v.tracking, Enabled: v.everOn, Locked: v.lock != "", Extended: v.extended, Ports: len(v.ports)}
	for _, s := range v.snaps {
		st.Snapshots = append(st.Snapshots, s.name)
	}
	return st
}

func (f *Fake) vmOfLock(id string) (string, *bkVM) {
	for sid, v := range f.backups {
		if v.lock == id && id != "" {
			return sid, v
		}
	}
	return "", nil
}

// backup answers the backup-interface calls; false = not one of them.
func (f *Fake) backup(w http.ResponseWriter, r *http.Request, p string, parts []string, in map[string]interface{}) bool {
	isBackupPath := strings.Contains(p, "/backup-resources") || strings.Contains(p, "/cbt/") || strings.Contains(p, "/snapshots")
	if !isBackupPath {
		return false
	}
	if f.noBackup && !strings.Contains(p, "/snapshots") {
		f.reply(w, 404, -1, "Resource does not exist. Please reload the page and try again.", nil)
		return true
	}
	q := r.URL.Query()
	// /janus/<ver>/servers/{id}/...
	if len(parts) >= 5 && parts[2] == "servers" {
		id := parts[3]
		s := f.server(id)
		if s == nil {
			f.reply(w, 404, -1, "The virtual machine does not exist.", nil)
			return true
		}
		v := f.bk(id)
		switch {
		case r.Method == "GET" && len(parts) == 6 && parts[4] == "cbt" && parts[5] == "status":
			var disks []interface{}
			for _, d := range s["disks"].([]interface{}) {
				disks = append(disks, map[string]interface{}{"id": d.(map[string]interface{})["id"], "is_enabled": v.tracking})
			}
			f.reply(w, 200, 0, "", map[string]interface{}{"is_enabled": v.tracking, "server_id": id, "disks": disks})
		case r.Method == "PUT" && len(parts) == 6 && parts[4] == "cbt" && parts[5] == "status":
			if in["action"] != "enable" {
				f.t.Errorf("tracking: only \"enable\" may ever be sent, got %v", in)
				f.reply(w, 400, 400, "refused by the fake", nil)
				return true
			}
			f.setTracking(v, true)
			f.reply(w, 200, 0, "", f.newTask("finish", "Enable CBT for VM"))
		case r.Method == "GET" && len(parts) == 6 && parts[4] == "cbt" && parts[5] == "changed-areas":
			f.changedAreas(w, s, v, q.Get("disk_id"), q.Get("snapshot_id"), q.Get("checkpoint_id"), q.Get("start_offset"))
		case r.Method == "POST" && len(parts) == 5 && parts[4] == "snapshots":
			if v.busy > 0 {
				v.busy--
				if v.busy == 0 {
					s["status"] = s["_status_before"]
				}
				f.reply(w, 201, 0, "", f.newTask("failure", "This operation is not allowed due to the VM status (Backing up)."))
				return true
			}
			sn := f.addSnap(v, fmt.Sprint(in["name"]))
			t := f.newTask("finish", "Created the VM snapshot")
			f.reply(w, 201, 0, "", map[string]interface{}{"task_id": t["task_id"], "resource_id": sn.id})
		case r.Method == "GET" && len(parts) == 5 && parts[4] == "snapshots":
			var rows []interface{}
			for _, sn := range v.snaps {
				rows = append(rows, map[string]interface{}{"id": sn.id, "name": sn.name})
			}
			f.reply(w, 200, 0, "", map[string]interface{}{"count": len(rows), "data": rows})
		case r.Method == "GET" && len(parts) == 6 && parts[4] == "snapshots":
			for _, sn := range v.snaps {
				if sn.id == parts[5] {
					f.reply(w, 200, 0, "", f.snapRecord(s, sn))
					return true
				}
			}
			f.reply(w, 404, -1, "snapshot not found", nil)
		case r.Method == "DELETE" && len(parts) == 6 && parts[4] == "snapshots":
			if v.lock != "" {
				f.reply(w, 200, 0, "", f.newTask("failure", "This operation is not allowed due to the VM status (Backing up)."))
				return true
			}
			for i, sn := range v.snaps {
				if sn.id == parts[5] {
					v.snaps = append(v.snaps[:i], v.snaps[i+1:]...)
					f.reply(w, 200, 0, "", f.newTask("finish", "Deleted the snapshot"))
					return true
				}
			}
			f.reply(w, 404, -1, "snapshot not found", nil)
		default:
			return false
		}
		return true
	}
	// /janus/20180725/backup-resources...
	if len(parts) < 3 || parts[2] != "backup-resources" {
		return false
	}
	rest := parts[3:]
	switch {
	case r.Method == "GET" && len(rest) == 1 && rest[0] == "supports":
		if f.server(q.Get("server_id")) == nil {
			f.reply(w, 404, -1, "Resource does not exist.", nil)
			return true
		}
		tr := f.transports
		if tr == nil {
			tr = []string{"nbd"}
		}
		f.reply(w, 200, 0, "", map[string]interface{}{"transport_modes": tr, "versions": []string{"6.10.0", "6.12.0"}})
	case r.Method == "POST" && len(rest) == 0:
		id := fmt.Sprint(in["server_id"])
		s := f.server(id)
		if s == nil || in["resource_type"] != "backup" {
			f.reply(w, 404, -1, "Resource does not exist.", nil)
			return true
		}
		v := f.bk(id)
		f.nextID++
		v.lock, v.lockSecs = fmt.Sprintf("cluster-1:lock-%04d", f.nextID), int(toF(in["lock_time"]))
		s["_status_before"], s["status"] = s["status"], "run_backup"
		t := f.newTask("finish", "Created the backup resource")
		f.reply(w, 201, 0, "", map[string]interface{}{"task_id": t["task_id"], "resource_id": v.lock})
	case len(rest) == 1 && rest[0] != "disk-resources":
		sid, v := f.vmOfLock(rest[0])
		if v == nil {
			f.reply(w, 404, -1, "Resource does not exist.", nil)
			return true
		}
		switch r.Method {
		case "GET":
			f.reply(w, 200, 0, "", map[string]interface{}{"status": "running", "server_id": sid, "remain_time": v.lockSecs - 2,
				"ca_cert": base64.StdEncoding.EncodeToString(f.ca)})
		case "PUT":
			v.lockSecs, v.extended = int(toF(in["lock_time"])), v.extended+1
			f.reply(w, 200, 0, "", f.newTask("finish", ""))
		case "DELETE":
			if len(v.ports) > 0 {
				f.t.Errorf("the backup lock of %s was ended with %d disk ports still open", sid, len(v.ports))
			}
			v.lock = ""
			if s := f.server(sid); s != nil {
				s["status"] = s["_status_before"]
			}
			f.reply(w, 200, 0, "", f.newTask("finish", ""))
		default:
			return false
		}
	case r.Method == "POST" && len(rest) == 1 && rest[0] == "disk-resources":
		id := fmt.Sprint(in["server_id"])
		v := f.bk(id)
		if f.server(id) == nil || v.lock == "" {
			f.reply(w, 400, -1, "the VM is not locked for backup", nil)
			return true
		}
		if in["read_only"] != true {
			f.t.Errorf("a disk port was asked for without read_only")
		}
		f.nextID++
		pid := fmt.Sprintf("cluster-1:port-%04d", f.nextID)
		v.ports[pid] = fmt.Sprint(in["disk_id"]) + "@" + fmt.Sprint(in["snapshot_id"])
		t := f.newTask("finish", "Created the disk resource")
		f.reply(w, 201, 0, "", map[string]interface{}{"task_id": t["task_id"], "resource_id": pid})
	case len(rest) == 2 && rest[0] == "disk-resources":
		for sid, v := range f.backups {
			if what, ok := v.ports[rest[1]]; ok {
				if r.Method == "DELETE" {
					delete(v.ports, rest[1])
					f.reply(w, 200, 0, "", f.newTask("finish", ""))
					return true
				}
				n, _ := strconv.Atoi(rest[1][len(rest[1])-4:])
				f.reply(w, 200, 0, "", map[string]interface{}{"ip": DiskHost, "port": 40000 + n, "token": PortToken(sid, what)})
				return true
			}
		}
		f.reply(w, 404, -1, "Resource does not exist.", nil)
	default:
		return false
	}
	return true
}

// PortToken is the token the fake hands out for a disk of a snapshot
// ("disk@snapshot") of a VM.
func PortToken(server, diskAtSnap string) string { return "tok/" + server + "/" + diskAtSnap }

func (f *Fake) snapRecord(s map[string]interface{}, sn *bkSnap) map[string]interface{} {
	var disks []interface{}
	for _, d := range s["disks"].([]interface{}) {
		dm := d.(map[string]interface{})
		disks = append(disks, map[string]interface{}{"device_id": dm["id"], "size_gb": toF(dm["size_mb"]) / 1024, "adapter_type": "IDE", "disk_type": "VIRTUAL_DISK"})
	}
	var cards []interface{}
	for _, n := range s["networks"].([]interface{}) {
		nm := n.(map[string]interface{})
		cards = append(cards, map[string]interface{}{"type": "E1000", "mac_address": strings.ToUpper(fmt.Sprint(nm["mac_address"])), "connected": true, "vif_id": nm["vif_id"]})
	}
	bios := "SANGFOR_LINUX_UEFI"
	if s["_bios"] == "bios" {
		bios = ""
	}
	rec := map[string]interface{}{"id": sn.id, "name": sn.name, "is_protected": true, "type": "EXTERNAL_QCOW2", "description": "",
		"vmconf": map[string]interface{}{"name": s["name"],
			"compatibility_version": map[string]interface{}{"src_hci_version": "6.12.0"},
			"os_option":             map[string]interface{}{"kernel_name": "linux", "arch": "amd64", "distribution_name": "rocky"},
			"hardware_option": map[string]interface{}{"disks": disks, "network_adapters": cards,
				"cpu":    map[string]interface{}{"cores": s["cores"], "sockets": 1},
				"memory": map[string]interface{}{"size_gb": toF(s["memory_mb"]) / 1024},
				"bios":   map[string]interface{}{"bios_type": "CUSTOM", "path": bios}}}}
	if sn.seq > 0 {
		rec["checkpoint_id"] = int64(sn.gen)<<32 | int64(sn.seq)
	}
	return rec
}

func (f *Fake) changedAreas(w http.ResponseWriter, s map[string]interface{}, v *bkVM, disk, snapID, checkpoint, start string) {
	var sn *bkSnap
	for _, x := range v.snaps {
		if x.id == snapID {
			sn = x
		}
	}
	var size int64
	for _, d := range s["disks"].([]interface{}) {
		if dm := d.(map[string]interface{}); dm["id"] == disk {
			size = int64(toF(dm["size_mb"])) << 20
		}
	}
	if sn == nil || size == 0 || !v.tracking {
		f.reply(w, 500, 0, "The snapshot or the disk does not exist, or CBT is off.", nil)
		return
	}
	cp, _ := strconv.ParseInt(checkpoint, 10, 64)
	off, _ := strconv.ParseInt(start, 10, 64)
	var areas [][2]int64
	if cp == 0 {
		areas = append(areas, v.alloc[disk]...)
	} else {
		gen, seq := int(cp>>32), int(cp&0xffffffff)
		if gen != v.gen || seq < 1 || seq > sn.seq {
			f.reply(w, 500, 0, "The checkpoint_id value is invalid. Please pass in a valid checkpoint_id value and try again.", nil)
			return
		}
		for _, wr := range v.writes {
			if wr.disk == disk && wr.afterSeq >= seq && wr.afterSeq < sn.seq {
				areas = append(areas, [2]int64{wr.off, wr.n})
			}
		}
	}
	sort.Slice(areas, func(i, j int) bool { return areas[i][0] < areas[j][0] })
	end := size
	if f.areaWindow > 0 && off+f.areaWindow < size {
		end = off + f.areaWindow
	}
	out := []interface{}{}
	for _, a := range areas {
		// cut to this answer's window, as the platform does
		a0, a1 := a[0], a[0]+a[1]
		if a0 < off {
			a0 = off
		}
		if a1 > end {
			a1 = end
		}
		if a1 > a0 {
			out = append(out, map[string]interface{}{"start": a0, "length": a1 - a0})
		}
	}
	f.reply(w, 200, 0, "", map[string]interface{}{"start_offset": off, "length": end - off, "changed_area": out})
}
