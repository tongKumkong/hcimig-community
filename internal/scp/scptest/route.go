package scptest

// The SCP route (a VM made and run through SCP alone), as SCP 6.12.0
// answered on 2026-12-04: images uploaded and
// distributed to a pool, where their file is iso/<name>_acmp_<last 4 of
// the id>.iso on the pool's datastore; a VM made from a configuration with
// its CD drives given by path (HCI's tools ISO on "local"), its refusals
// coming in the task; a Windows guest type refused at creation with VirtIO
// disks and no tools, accepted by a later edit; a CD edit that keeps only
// the drives it is given; delete.

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// Datastores of the fake's pools.
const (
	DatastoreA = "ds00000a_vs_vol_rep2"
	DatastoreB = "ds00000b_vs_vol_rep2"
	ToolsISO   = "local:iso/vmtools/VMOptimizationTools.iso"
	// Storage policies of the virtual datastores (policy ids).
	PolicyDefault = "0a0a0a01" // "2_replica", the default
	PolicyFast    = "0a0a0a02" // "2_replica_high_performance"
)

// policies: the storage policies of a pool's virtual datastores, as SCP
// 6.12.0 lists them (seen 2026-12-05).
func (f *Fake) policies(pool string) []map[string]interface{} {
	var out []map[string]interface{}
	for _, ds := range f.datastores() {
		if ds["az_id"] != pool || ds["type"] != "vs" {
			continue
		}
		for _, p := range [][3]string{{PolicyFast, "2_replica_high_performance", "rep2_high_priority"}, {PolicyDefault, "2_replica", "rep2_default"}} {
			out = append(out, map[string]interface{}{"storage_tag_id": TagFast, "name": p[1], "attribute": p[2], "id": fmt.Sprint(ds["id"]) + "_" + p[0], "replica": "rep2",
				"storage_id": ds["id"], "type": "system", "az_id": pool, "compatibility": map[string]interface{}{"support": 1.0, "type": "", "policy_id": p[0]}})
		}
	}
	return out
}

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (f *Fake) datastores() []map[string]interface{} {
	return []map[string]interface{}{
		{"id": DatastoreA, "name": "VirtualDatastore1", "az_id": PoolA, "type": "vs", "total_mb": 4000000.0, "used_mb": 1000000.0, "status": "ok"},
		{"id": DatastoreB, "name": "VirtualDatastore1", "az_id": PoolB, "type": "vs", "total_mb": 2000000.0, "used_mb": 500000.0, "status": "ok"},
		// A larger external datastore: used only when named.
		{"id": "san-lun-a", "name": "SAN-LUN", "az_id": PoolA, "type": "iscsi", "total_mb": 9000000.0, "used_mb": 0.0, "status": "normal"},
	}
}

// files: the ISO files on the pools' datastores ("<ds>:iso/<file>") and
// the image each one is, "" for HCI's own.
func (f *Fake) files() map[string]string {
	out := map[string]string{ToolsISO: ""}
	if f.NoToolsISO {
		delete(out, ToolsISO)
	}
	for _, im := range f.images {
		if im["status"] != "active" {
			continue
		}
		id := fmt.Sprint(im["id"])
		for _, a := range im["azs"].([]interface{}) {
			az := a.(map[string]interface{})["id"]
			for _, ds := range f.datastores() {
				if ds["az_id"] == az {
					if f.OtherImageFiles { // a release that names the files otherwise
						out[fmt.Sprintf("%s:iso/%s.iso", ds["id"], id)] = id
						continue
					}
					out[fmt.Sprintf("%s:iso/%s_acmp_%s.iso", ds["id"], im["name"], id[len(id)-4:])] = id
				}
			}
		}
	}
	return out
}

// Images are the images the fake holds: name -> id.
func (f *Fake) Images() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for _, im := range f.images {
		out[fmt.Sprint(im["name"])] = fmt.Sprint(im["id"])
	}
	return out
}

// AddImage puts an ISO image a person uploaded in SCP's own pages into the
// fake, active in the pool; it returns its id.
func (f *Fake) AddImage(name, pool string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	id := fmt.Sprintf("img00000-0000-4000-8000-%012d", f.nextID)
	f.images = append(f.images, map[string]interface{}{"id": id, "name": name, "status": "active", "image_type": "private", "visibility": "private", "disk_format": "ISO",
		"os_type": "l2664", "owner_id": AdminID, "size_mb": 600.0, "description": "", "azs": []interface{}{map[string]interface{}{"id": pool, "is_available": 1, "arch_type": "hci_x86"}}})
	return id
}

// SetCores gives a VM other cores and memory, as a person does in SCP.
func (f *Fake) SetCores(id string, cores int, memMB int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.server(id); s != nil {
		s["cores"], s["memory_mb"] = float64(cores), float64(memMB)
	}
}

// Deleted lists the VMs deleted ("<id> force=<value>").
func (f *Fake) Deleted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

// ImageData is the file uploaded for the image with that name (nil: none).
func (f *Fake) ImageData(name string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, im := range f.images {
		if im["name"] == name {
			return f.imageData[fmt.Sprint(im["id"])]
		}
	}
	return nil
}

// Record is a copy of the fake's record of a VM (nil: none).
func (f *Fake) Record(id string) map[string]interface{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.server(id)
	if s == nil {
		return nil
	}
	out := map[string]interface{}{}
	for k, v := range s {
		out[k] = v
	}
	return out
}

// SetField sets one field of a VM's record, as a change that somebody makes in SCP.
func (f *Fake) SetField(id, field string, v interface{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.server(id); s != nil {
		s[field] = v
	}
}

// SetNoPolicyList sets NoPolicyList while the fake is being asked.
func (f *Fake) SetNoPolicyList(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.NoPolicyList = on
}

// noTools: a VM of a Windows type without the platform's tools.
func noTools(s map[string]interface{}) bool {
	return s["_kernel"] == "windows" && fmt.Sprint(s["vtool_installed"]) != "1"
}

// SetTools sets a VM's vtool_installed (1 once the tools run in it).
func (f *Fake) SetTools(id string, v int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.server(id); s != nil {
		s["vtool_installed"] = v
	}
}

func (f *Fake) route(w http.ResponseWriter, r *http.Request, p string, parts []string, in map[string]interface{}, q map[string][]string, body []byte) bool {
	switch {
	case p == "/janus/20180725/servers/tags" && f.NoTagAPI:
		f.reply(w, 404, 404, "no such API", nil)
	case r.Method == "GET" && p == "/janus/20180725/servers/tags":
		if f.TagsBare {
			f.reply(w, 200, 0, "", f.tags)
		} else {
			f.page(w, q, f.tags)
		}
	case r.Method == "POST" && p == "/janus/20180725/servers/tags":
		tg, _ := in["tag"].(map[string]interface{})
		name, _ := tg["name"].(string)
		if name == "" {
			f.reply(w, 400, 400, "标签名称不能为空", nil)
			return true
		}
		f.nextID++
		t := map[string]interface{}{"id": fmt.Sprintf("tag-%04d", f.nextID), "name": name, "project_id": AdminID}
		f.tags = append(f.tags, t)
		f.reply(w, 201, 0, "", map[string]interface{}{"id": t["id"]})
	case r.Method == "GET" && p == "/janus/20180725/storages":
		f.page(w, q, filterRows(append(f.datastores(), f.stores...), q, "az_id"))
	case r.Method == "GET" && len(parts) == 5 && parts[1] == "20180725" && parts[2] == "azs" && parts[4] == "storage-policies":
		if f.NoPolicyList { // SCP older than 6.9.0
			f.reply(w, 404, 404, "Not Found", nil)
			return true
		}
		f.page(w, q, filterRows(f.policies(parts[3]), q, "storage_id"))
	case r.Method == "GET" && p == "/janus/20180725/images":
		f.page(w, q, filterRows(f.images, q, "owner_id"))
	case r.Method == "POST" && p == "/janus/20180725/images":
		if in["image_type"] == "private" && in["owner_id"] == nil {
			f.reply(w, 400, -1, "Missing parameter: owner", nil)
			return true
		}
		// As SCP 6.12.0 answers (seen 2026-12-04).
		if d, _ := in["description"].(string); len([]rune(d)) > 100 {
			f.reply(w, 400, -1, "Invalid description: The string cannot exceed 100 characters", nil)
			return true
		}
		f.nextID++
		id := fmt.Sprintf("img00000-0000-4000-8000-%012d", f.nextID)
		var azs []interface{}
		for _, a := range in["azs"].([]interface{}) {
			azs = append(azs, map[string]interface{}{"id": a, "is_available": 1, "arch_type": "hci_x86"})
		}
		f.images = append(f.images, map[string]interface{}{"id": id, "name": in["name"], "status": "queued", "image_type": in["image_type"],
			"visibility": "private", "disk_format": "ISO", "os_type": in["os_type"], "owner_id": in["owner_id"], "azs": azs, "description": in["description"]})
		t := f.newTask("finish", "已上传镜像"+fmt.Sprint(in["name"]))
		f.reply(w, 201, 0, "", map[string]interface{}{"id": id, "task_id": t["task_id"]})
	case r.Method == "PUT" && len(parts) == 6 && parts[1] == "files" && parts[3] == "images" && parts[5] == "upload":
		return f.route(w, r, p, append([]string{"janus"}, parts[2:]...), in, q, body)
	case r.Method == "PUT" && len(parts) == 5 && parts[2] == "images" && parts[4] == "upload":
		for _, im := range f.images {
			if im["id"] == parts[3] {
				im["status"], im["size_mb"] = "active", float64(len(body))/(1<<20)
				f.uploads++
				if f.imageData == nil {
					f.imageData = map[string][]byte{}
				}
				f.imageData[parts[3]] = body
				f.reply(w, 200, 0, "", nil)
				return true
			}
		}
		f.reply(w, 404, -1, "image not found", nil)
	case r.Method == "DELETE" && len(parts) == 4 && parts[2] == "images":
		for i, im := range f.images {
			if im["id"] == parts[3] {
				f.images = append(f.images[:i], f.images[i+1:]...)
				f.reply(w, 200, 0, "", f.newTask("finish", ""))
				return true
			}
		}
		f.reply(w, 404, -1, "Failed to find image "+parts[3]+" to delete", nil)
	case r.Method == "POST" && p == "/janus/20180725/servers/config":
		f.createFromConfig(w, in)
	case r.Method == "PUT" && len(parts) == 5 && parts[1] == "20180725" && parts[2] == "servers" && parts[4] == "config":
		s := f.server(parts[3])
		if s == nil {
			f.reply(w, 404, 404, "云主机不存在", nil)
			return true
		}
		for k := range in {
			if k != "os_option" && k != "advanced_option" && k != "name" && k != "description" && k != "group_id" && k != "hardware_option" {
				f.reply(w, 400, -1, "Extra argument ("+k+") is not accepted", nil)
				return true
			}
		}
		if hw, ok := in["hardware_option"].(map[string]interface{}); ok && hw["cdroms"] != nil {
			f.reply(w, 400, -1, "Extra argument (cdroms) is not accepted", nil)
			return true
		}
		if o, ok := in["os_option"].(map[string]interface{}); ok {
			s["os_type"], s["os_name"], s["_kernel"] = osType(o), fmt.Sprint(o["distribution_name"]), o["kernel_name"]
			if ap, ok := s["advance_param"].(map[string]interface{}); ok && noTools(s) {
				ap["use_vblk"] = 0 // and its disks stay on VirtIO (seen 2026-12-27)
			}
		}
		if adv, ok := in["advanced_option"].(map[string]interface{}); ok {
			s["_kvmclock"], s["_ple"] = adv["kvm_clock_enabled"], adv["ple_enabled"]
		}
		// The cpu part alone (cores of a stopped VM). Not seen on a real
		// SCP: the fake takes it as the create call writes it.
		if hw, ok := in["hardware_option"].(map[string]interface{}); ok {
			if cpu, ok := hw["cpu"].(map[string]interface{}); ok && cpu["cores"] != nil {
				if f.FailCores != "" {
					f.reply(w, 400, -1, f.FailCores, nil)
					return true
				}
				if n := int64(toF(cpu["cores"])); n > 1 && n%2 != 0 {
					f.reply(w, 200, 0, "", f.newTask("failure", OddCores))
					return true
				}
				s["cores"] = cpu["cores"]
			}
		}
		f.reply(w, 200, 0, "", f.newTask("finish", "Modified: guest type"))
	case r.Method == "PUT" && len(parts) == 4 && parts[1] == "20180725" && parts[2] == "servers":
		s := f.server(parts[3])
		if s == nil {
			f.reply(w, 404, 404, "云主机不存在", nil)
			return true
		}
		cds, ok := in["cdroms"].([]interface{})
		if !ok {
			f.reply(w, 400, -1, "the fake knows only cdroms here", nil)
			return true
		}
		var out []interface{}
		for _, c := range cds {
			cm := c.(map[string]interface{})
			img, _ := cm["image_id"].(string)
			if cm["location"] != nil {
				f.reply(w, 200, 0, "", f.newTask("failure", "Resource pool residing the virtual machine does not have the image mounted with the driver, possibly because the image has been deleted. Please check and try again."))
				return true
			}
			loc := ""
			for path, id := range f.files() {
				if id != "" && id == img && strings.HasPrefix(path, f.dsOf(s)+":") {
					loc = path
				}
			}
			out = append(out, map[string]interface{}{"id": cm["id"], "image_id": img, "location": loc, "image_name": ""})
		}
		// The list replaces the VM's drives (seen on SCP 6.12).
		s["cdroms"] = out
		f.reply(w, 200, 0, "", f.newTask("finish", "Modified: CD/DVD"))
	case r.Method == "DELETE" && len(parts) == 4 && parts[2] == "servers":
		if f.FailDelete != "" {
			f.reply(w, 400, -1, f.FailDelete, nil)
			return true
		}
		for i, s := range f.servers {
			if s["id"] == parts[3] {
				f.servers = append(f.servers[:i], f.servers[i+1:]...)
				f.deleted = append(f.deleted, parts[3]+" force="+r.URL.Query().Get("force")+fmt.Sprint(in["force"]))
				f.reply(w, 200, 0, "", f.newTask("finish", "The status of the task (Delete VM) is Completed."))
				return true
			}
		}
		f.reply(w, 404, 404, "云主机不存在", nil)
	default:
		return false
	}
	return true
}

func (f *Fake) dsOf(s map[string]interface{}) string {
	for _, ds := range f.datastores() {
		if ds["az_id"] == s["az_id"] {
			return fmt.Sprint(ds["id"])
		}
	}
	return ""
}

func osType(o map[string]interface{}) string {
	if o["kernel_name"] == "windows" {
		return "ws" + strings.TrimPrefix(fmt.Sprint(o["distribution_name"]), "server-")
	}
	return "l2664"
}

// createFromConfig checks what SCP 6.12 checked, field by field and then
// in the task, and makes the VM stopped.
func (f *Fake) createFromConfig(w http.ResponseWriter, in map[string]interface{}) {
	hw, _ := in["hardware_option"].(map[string]interface{})
	adv, _ := in["advanced_option"].(map[string]interface{})
	osv, _ := in["os_option"].(map[string]interface{})
	switch {
	case hw == nil || osv == nil || in["datastore_id"] == nil || in["az_id"] == nil:
		f.reply(w, 400, -1, "Parameter (hardware_option) is missing", nil)
		return
	case hw["graphics"] == nil:
		f.reply(w, 400, -1, "Parameter (graphics) is missing", nil)
		return
	case adv == nil || adv["virtio"] == nil:
		f.reply(w, 400, -1, "Parameter (vnet_enabled) is missing", nil)
		return
	case adv["board_type"] != "Q35":
		f.reply(w, 400, -1, "Invalid board_type: The value allowed can be: Q35", nil)
		return
	}
	u, _ := adv["uuid"].(map[string]interface{})
	if u == nil || !uuidRE.MatchString(fmt.Sprint(u["uuid"])) {
		f.reply(w, 400, -1, "Invalid uuid: Value must be in format of UUID", nil)
		return
	}
	f.nextID++
	id := fmt.Sprintf("cfg00000-0000-4000-8000-%012d", f.nextID)
	fail := func(text string) {
		if f.KeepRefused {
			f.servers = append(f.servers, map[string]interface{}{"id": id, "name": in["name"], "az_id": in["az_id"], "status": "stopped", "power_state": "off"})
		}
		t := f.newTask("failure", text)
		f.reply(w, 201, 0, "", map[string]interface{}{"uuid": id, "task_id": t["task_id"]})
	}
	if f.FailCreate != "" {
		fail(f.FailCreate)
		return
	}
	given := fmt.Sprint(u["enable"]) == "1"
	if given && f.RefuseUUID {
		fail("The UUID is not allowed.")
		return
	}
	policy, _ := in["storage_policy_id"].(string)
	if policy != "" {
		known := false
		for _, pl := range f.policies(fmt.Sprint(in["az_id"])) {
			known = known || (pl["storage_id"] == in["datastore_id"] && pl["compatibility"].(map[string]interface{})["policy_id"] == policy)
		}
		if !known {
			fail("The storage policy does not exist or the datastore does not support it.")
			return
		}
	}
	g, _ := adv["guest"].(map[string]interface{})
	if g == nil || fmt.Sprint(g["hostname"]) == "" {
		fail("The length of hostname('s element) is 0, which is less than the minimum length (1).")
		return
	}
	disks, _ := hw["disks"].([]interface{})
	virtio := false
	var rec []interface{}
	for _, d := range disks {
		dm := d.(map[string]interface{})
		alloc, ok := map[interface{}]string{"METADATA": "metadata", "OFF": "off", "FULL": "full", nil: "off"}[dm["format_type"]]
		if !ok || f.OldDisks && dm["format_type"] != nil {
			fail("Invalid format_type.")
			return
		}
		v := dm["adapter_type"] == "VIRTIO"
		virtio = virtio || v
		uv := 0
		if v {
			uv = 1
		}
		rec = append(rec, map[string]interface{}{"id": dm["device_id"], "size_mb": num(dm["size_gb"]) * 1024, "use_virtio": uv, "storage_tag_id": TagFast, "preallocate": alloc,
			"storage_policy": map[string]interface{}{"id": "pol-1"}})
	}
	if osv["kernel_name"] == "windows" {
		if fmt.Sprint(adv["kvm_clock_enabled"]) != "1" {
			fail("Kvmclock cannot be disabled for Windows VMs. Please check the VM configuration and try again.")
			return
		}
		if virtio && adv["vmtools_install_state"] != "INSTALLED" {
			fail("VirtIO disks can be used on Windows VMs only after vmTools is installed.")
			return
		}
	}
	files := f.files()
	var cds []interface{}
	for _, c := range hw["cdroms"].([]interface{}) {
		cm := c.(map[string]interface{})
		// As SCP 6.12.0 answers (seen 2026-12-04): ide0 and ide1 are disks only.
		if id := fmt.Sprint(cm["id"]); id == "ide0" || id == "ide1" {
			fail("The disk tag of the CD/DVD drive cannot be " + strings.ToUpper(id) + ".")
			return
		} else if id != "ide2" && id != "ide3" { // as it answers for ide4 and ide5 (seen 2026-12-26)
			fail("The device ID is not in the range of 1 to %v. Device ID: %v")
			return
		}
		cd := map[string]interface{}{"id": cm["id"], "image_id": "", "location": "", "image_name": ""}
		if dr, ok := cm["drive"].(map[string]interface{}); ok {
			loc := fmt.Sprint(dr["datastore_id"]) + ":" + fmt.Sprint(dr["path"])
			img, ok := files[loc]
			if !ok {
				if f.ISOWording612 { // as SCP 6.12.0 said it for an image named by hand, 2026-12-05
					fail("The ISO file does not exist. Please check the CD/DVD configuration of the VM and try again.")
					return
				}
				if f.OtherImageFiles { // as SCP 6.11.3 said it at a site, 2026-12-04
					fail("Create VM operation failed. Error: The image file (" + strings.Replace(loc, ":", "/", 1) + ") does not exist.")
					return
				}
				fail("Resource pool residing the virtual machine does not have the image mounted with the driver, possibly because the image has been deleted. Please check and try again.")
				return
			}
			cd["location"], cd["image_id"] = loc, img
		}
		cds = append(cds, cd)
	}
	var nets []interface{}
	for i, n := range hw["network_adapters"].([]interface{}) {
		nm := n.(map[string]interface{})
		mac, _ := nm["mac_address"].(string)
		if mac == "" {
			mac = fmt.Sprintf("fe:fc:fe:00:%02x:%02x", f.nextID%256, i)
		}
		name := ""
		for _, sw := range f.switches {
			if sw["id"] == nm["device_id"] {
				name = fmt.Sprint(sw["name"])
			}
		}
		nets = append(nets, map[string]interface{}{"vif_id": nm["vif_id"], "connect": nm["connected"], "model": strings.ToLower(fmt.Sprint(nm["type"])),
			"mac_address": mac, "vpc_id": "", "subnet_id": "", "ip_address": "", "device_id": nm["device_id"], "name": name, "network_type": ""})
	}
	bios, _ := hw["bios"].(map[string]interface{})
	mem, _ := hw["memory"].(map[string]interface{})
	cpu, _ := hw["cpu"].(map[string]interface{})
	if n := int64(toF(cpu["cores"])); n > 1 && n%2 != 0 {
		fail(OddCores)
		return
	}
	vblk := 0
	if vb, _ := adv["virtio"].(map[string]interface{}); vb != nil && fmt.Sprint(vb["vblk_enabled"]) == "1" {
		vblk = 1
	}
	group, _ := in["group_id"].(string)
	params := map[string]interface{}{"boot_order": bios["boot_order"], "boot_disk": bios["boot_disk"], "use_vblk": vblk, "tpm": tpmOr0(adv["tpm_enabled"]), "use_uuid": 0,
		"bios": map[string]interface{}{"bios_type": bios["bios_type"], "path": "", "boot_delay_seconds": 0}}
	if given {
		params["use_uuid"], params["uuid"] = 1, u["uuid"]
	}
	f.servers = append(f.servers, map[string]interface{}{
		"id": id, "name": in["name"], "description": in["description"], "az_id": in["az_id"], "project_id": AdminID, "project_name": "admin", "group_id": group, "group_name": "",
		"status": "stopped", "power_state": "off", "host_name": "<自动选择>", "cores": cpu["cores"], "_sockets": cpu["sockets"], "_numa": cpu["numa_enabled"], "_kvmclock": adv["kvm_clock_enabled"], "_ple": adv["ple_enabled"], "memory_mb": num(mem["size_gb"]) * 1024,
		"os_type": osType(osv), "os_name": osv["distribution_name"], "_kernel": osv["kernel_name"], "vtool_installed": 0,
		"disks": rec, "networks": nets, "cdroms": cds, "_made": "config", "storage_policy_id": policy, "_tpm": adv["tpm_enabled"],
		// SCP 6.12 reads a TPM given at the create back as advance_param.tpm.
		"advance_param": params,
	})
	t := f.newTask("finish", "")
	f.reply(w, 201, 0, "", map[string]interface{}{"uuid": id, "task_id": t["task_id"]})
}

func num(v interface{}) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	}
	return 0
}

// tpmOr0: the create body's tpm_enabled as the record reads it back.
func tpmOr0(v interface{}) interface{} {
	if v == nil {
		return 0
	}
	return v
}
