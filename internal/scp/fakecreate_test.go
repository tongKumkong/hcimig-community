package scp

import (
	"fmt"
	"net/http"
	"strings"
)

// createImage makes an image record waiting for its file. SCP refuses an
// os_type outside its list ("linux-other" was refused on SCP 6.12).
func (f *fakeSCP) createImage(w http.ResponseWriter, in map[string]interface{}) {
	if in["os_type"] == "linux-other" {
		f.reply(w, 400, 400, "os_type is not supported", nil)
		return
	}
	if in["disk_format"] != "ISO" || in["image_type"] == nil {
		f.reply(w, 400, 400, "disk_format and image_type are required", nil)
		return
	}
	owner, _ := in["owner_id"].(string)
	if owner == "" {
		owner = adminID
	}
	var azs []interface{}
	for _, a := range in["azs"].([]interface{}) {
		azs = append(azs, map[string]interface{}{"id": a, "is_available": 0, "arch_type": "hci_x86"})
	}
	f.nextID++
	id := fmt.Sprintf("img-%04d", f.nextID)
	f.images = append(f.images, map[string]interface{}{"id": id, "name": in["name"], "status": "queued", "image_type": in["image_type"],
		"visibility": in["image_type"], "disk_format": "ISO", "size_mb": 0, "os_type": in["os_type"], "owner_id": owner, "azs": azs})
	tk := f.newTask("创建镜像", "finish", "Distribution successful: Pool-A")
	f.tasks[tk["task_id"]].image = id
	f.reply(w, 201, 0, "", map[string]string{"id": id, "task_id": tk["task_id"]})
}

// upload takes the file of an image. The signature (checked before) covers
// the body's SHA-256; the length must match Content-Length.
func (f *fakeSCP) upload(w http.ResponseWriter, r *http.Request, id string, body []byte) {
	if r.Header.Get("Content-Type") != "application/octet-stream" {
		f.reply(w, 400, 400, "Content-Type must be application/octet-stream", nil)
		return
	}
	if r.ContentLength != int64(len(body)) || len(body) == 0 {
		f.reply(w, 400, 400, fmt.Sprintf("upload length %d does not match Content-Length %d", len(body), r.ContentLength), nil)
		return
	}
	for _, im := range f.images {
		if im["id"] == id {
			f.uploads[id] = body
			if f.imageLag > 0 {
				if f.imageHidden == nil {
					f.imageHidden = map[string]int{}
				}
				f.imageHidden[id] = f.imageLag
			}
			im["status"], im["size_mb"] = "active", float64(len(body))/(1<<20)
			for _, a := range im["azs"].([]interface{}) {
				a.(map[string]interface{})["is_available"] = 1
			}
			f.reply(w, 200, 0, "", nil)
			return
		}
	}
	f.reply(w, 404, 404, "镜像不存在", nil)
}

// createServer makes a VM as POST /janus/20210725/servers did on SCP 6.12;
// a tenant's quota is checked like an allocation's.
func (f *fakeSCP) createServer(w http.ResponseWriter, in map[string]interface{}) {
	az, _ := in["az_id"].(string)
	project, _ := in["project_id"].(string)
	if project == "" {
		project = adminID
	}
	var img map[string]interface{}
	for _, im := range f.images {
		if im["id"] == in["image_id"] {
			img = im
		}
	}
	if img == nil || img["status"] != "active" {
		f.reply(w, 400, 400, "镜像不存在或不可用", nil)
		return
	}
	cdroms, _ := in["cdroms"].([]interface{})
	if len(cdroms) != 1 || cdroms[0].(map[string]interface{})["image_id"] != in["image_id"] {
		f.reply(w, 400, 400, "cdroms must carry the image", nil)
		return
	}
	tag, _ := in["storage_tag_id"].(string)
	cores, ram := int64(toF(in["cores"])), int64(toF(in["memory_mb"]))
	var disk int64
	var disks []interface{}
	for _, d := range in["disks"].([]interface{}) {
		dm := d.(map[string]interface{})
		disk += int64(toF(dm["size_mb"]))
		disks = append(disks, map[string]interface{}{"id": dm["id"], "size_mb": dm["size_mb"], "storage_tag_id": tag})
	}
	if project != adminID {
		var short []string
		if v := f.q(project, "storage_tag::"+tag, az); v.limit >= 0 && v.limit-v.inUse < disk {
			short = append(short, "storage tag "+orText(v.name, tag))
		}
		if v := f.q(project, "cores", az); v.limit >= 0 && v.limit-v.inUse < cores {
			short = append(short, "CPU")
		}
		if v := f.q(project, "ram", az); v.limit >= 0 && v.limit-v.inUse < ram {
			short = append(short, "memory")
		}
		if len(short) > 0 {
			f.nextID++
			f.reply(w, 201, 0, "", map[string]interface{}{"uuids": []string{fmt.Sprintf("srv-new-%04d", f.nextID)},
				"task_id": f.newTask("创建云主机", "failure", "Resource pool Pool-A: insufficient quota for "+strings.Join(short, ", "))["task_id"]})
			return
		}
		for k, n := range map[string]int64{"cores": cores, "ram": ram, "storage_tag::" + tag: disk} {
			if f.quota[project] == nil || f.quota[project][k] == nil || f.quota[project][k][az] == nil {
				f.setQuota(project, k, az, 0, 0, "")
			}
			f.quota[project][k][az].inUse += n
		}
	}
	f.nextID++
	id := fmt.Sprintf("srv-new-%04d", f.nextID)
	var nets []interface{}
	for i, n := range in["networks"].([]interface{}) {
		nm := n.(map[string]interface{})
		card := map[string]interface{}{"vif_id": nm["vif_id"], "connect": nm["connect"], "model": nm["model"],
			"mac_address": fmt.Sprintf("fe:fc:fe:aa:00:%02x", i), "vpc_id": nm["vpc_id"], "subnet_id": nm["subnet_id"], "device_id": nm["device_id"],
			"name": nm["name"], "network_type": "", "ip_address": nil}
		if nm["vpc_id"] != nil {
			card["network_type"] = "vpc"
		}
		nets = append(nets, card)
	}
	s := map[string]interface{}{"id": id, "name": in["name"], "az_id": az, "project_id": project, "group_id": in["group_id"], "group_name": "",
		"status": "stopped", "power_state": "off", "host_name": "<自动选择>", "cores": cores, "memory_mb": ram, "disks": disks, "networks": nets,
		"_cdrom": img["name"]}
	if in["power_on"] == 1.0 {
		s["status"], s["power_state"], s["host_name"] = "running", "on", "192.0.2.21"
	}
	f.servers = append(f.servers, s)
	f.reply(w, 201, 0, "", map[string]interface{}{"uuids": []string{id}, "task_id": f.newTask("创建云主机", "finish", "Created the VM")["task_id"]})
}
