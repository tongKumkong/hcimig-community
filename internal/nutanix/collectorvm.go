package nutanix

// A collector on a Nutanix cluster: a small VM that hcimig creates through
// Prism Element, booted from the hcimig collector ISO, so that the disks of
// the cluster's VMs are read next to the cluster (Data Services IP and
// every controller VM reachable) and only changed blocks cross the link to
// the manager.
//
// The calls (Prism Element, same address and login as the reader):
//
//   - places: GET v2.0 /storage_containers and /networks (and /vms with
//     their NICs, to suggest the network most VMs use);
//   - image:  POST v2.0 /images {uuid, name, annotation, image_type
//     ISO_IMAGE} (falling back to POST v0.8 /images {name, annotation,
//     imageType ISO_IMAGE} when v2.0 refuses an image without a source),
//     then the bytes with PUT v0.8 /images/{uuid}/upload (header
//     X-Nutanix-Destination-Container: <container uuid>, body
//     application/octet-stream), or PUT v3 /images/{uuid}/file when v0.8
//     answers 404; then GET v2.0 /images/{uuid} until it has a vm_disk_id;
//   - VM:     POST v2.0 /vms {name, description, num_vcpus 2,
//     num_cores_per_vcpu 1, memory_mb 4096, vm_disks [CD-ROM on ide.0 cloned
//     from the image's vm_disk_id], vm_nics [{network_uuid}], boot
//     {boot_device_type CDROM, disk_address ide.0}} (sent again without
//     "boot" if the cluster refuses that part: a BIOS VM whose only disk is
//     the CD-ROM starts from it anyway);
//   - power:  POST v2.0 /vms/{uuid}/set_power_state {transition ON | OFF};
//   - remove: DELETE v2.0 /vms/{uuid} and DELETE v2.0 /images/{uuid}; a VM
//     or image that is gone already (404) counts as removed.
//
// STATUS: written from the v0.8, v2.0 and v3 API references and tested
// against the fake Prism of this package only. Proven on AOS 7.3.0.6 are
// v2.0 /images create (clone), /volume_groups and /tasks; the image upload
// and the VM create have not run on a real cluster yet. Every failure names
// the call, and the request that was sent (no secrets in it), so a field
// failure says which field the cluster did not accept.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// CollectorNote is the description of every collector VM hcimig creates.
// RemoveCollectorVM refuses a VM without it.
const CollectorNote = "hcimig collector: created by hcimig, safe to delete when no migration is running"

// CollectorPrefix starts the name of every collector VM and image.
const CollectorPrefix = "hcimig-collector-"

// Container is a storage container a collector's image can go to.
type Container struct {
	Name      string
	UUID      string
	FreeBytes int64 // 0 when the cluster does not say
}

// Network is an AHV network a collector can be connected to.
type Network struct {
	Name string
	UUID string
	VLAN int
	VMs  int // VMs with a NIC on it (to suggest the busiest one)
}

// CollectorPlaces is where a collector can go on this cluster: its storage
// containers (most free space first) and its networks (most VMs first).
type CollectorPlaces struct {
	Cluster    string
	Containers []Container
	Networks   []Network
}

type containerDTO struct {
	UUID        string                     `json:"storage_container_uuid"`
	AltUUID     string                     `json:"uuid"`
	Name        string                     `json:"name"`
	MaxCapacity *num                       `json:"max_capacity"`
	UsageStats  map[string]json.RawMessage `json:"usage_stats"`
}

func (d containerDTO) free() int64 {
	for _, k := range []string{"storage.user_free_bytes", "storage.free_bytes"} {
		if raw, ok := d.UsageStats[k]; ok {
			var n num
			if json.Unmarshal(raw, &n) == nil && n > 0 {
				return int64(n)
			}
		}
	}
	return 0
}

// containers lists the storage containers, without the ones Nutanix keeps
// for itself.
func (c *Client) containers(ctx context.Context) ([]Container, error) {
	var l struct {
		Entities []containerDTO `json:"entities"`
	}
	if _, err := c.call(ctx, "GET", v2Base, "/storage_containers", nil, nil, &l); err != nil {
		return nil, fmt.Errorf("nutanix: listing storage containers: %w", err)
	}
	var out []Container
	for _, e := range l.Entities {
		id := e.UUID
		if id == "" {
			id = e.AltUUID
		}
		if id == "" || e.Name == "" || internalContainer(e.Name) {
			continue
		}
		out = append(out, Container{Name: e.Name, UUID: id, FreeBytes: e.free()})
	}
	// Containers usually share one storage pool and so report the same
	// free space: then the cluster's default container comes first.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].FreeBytes != out[j].FreeBytes {
			return out[i].FreeBytes > out[j].FreeBytes
		}
		return strings.HasPrefix(out[i].Name, "default-container") && !strings.HasPrefix(out[j].Name, "default-container")
	})
	return out, nil
}

// internalContainer: the containers Nutanix keeps for its own services
// (seen on AOS 7.3: NutanixMetadataContainer, SelfServiceContainer, and
// objects… for Nutanix Objects), not offered for the collector's image.
func internalContainer(name string) bool {
	switch name {
	case "NutanixManagementShare", "NutanixMetadataContainer", "SelfServiceContainer":
		return true
	}
	return strings.HasPrefix(name, "objects") && len(name) > 30
}

func (c *Client) networks(ctx context.Context) ([]Network, error) {
	var l struct {
		Entities []struct {
			UUID string `json:"uuid"`
			Name string `json:"name"`
			VLAN num    `json:"vlan_id"`
		} `json:"entities"`
	}
	if _, err := c.call(ctx, "GET", v2Base, "/networks", nil, nil, &l); err != nil {
		return nil, fmt.Errorf("nutanix: listing networks: %w", err)
	}
	var out []Network
	for _, e := range l.Entities {
		if e.UUID == "" {
			continue
		}
		name := e.Name
		if name == "" {
			name = e.UUID
		}
		out = append(out, Network{Name: name, UUID: e.UUID, VLAN: int(e.VLAN)})
	}
	return out, nil
}

// CollectorPlaces lists where a collector VM can be created.
func (c *Client) CollectorPlaces(ctx context.Context) (*CollectorPlaces, error) {
	cts, err := c.containers(ctx)
	if err != nil {
		return nil, err
	}
	nets, err := c.networks(ctx)
	if err != nil {
		return nil, err
	}
	// Best effort: how many VMs use each network.
	if vms, err := c.allVMs(ctx); err == nil {
		use := map[string]int{}
		for _, v := range vms {
			seen := map[string]bool{}
			for _, n := range v.VMNICs {
				if n.NetworkUUID != "" && !seen[n.NetworkUUID] {
					seen[n.NetworkUUID] = true
					use[n.NetworkUUID]++
				}
			}
		}
		for i := range nets {
			nets[i].VMs = use[nets[i].UUID]
		}
	} else {
		c.logf("nutanix: counting the VMs per network (to suggest one for the collector): %v", err)
	}
	sort.SliceStable(nets, func(i, j int) bool { return nets[i].VMs > nets[j].VMs })
	return &CollectorPlaces{Cluster: c.about.Name, Containers: cts, Networks: nets}, nil
}

func (c *Client) container(ctx context.Context, which string) (Container, error) {
	cts, err := c.containers(ctx)
	if err != nil {
		return Container{}, err
	}
	for _, ct := range cts {
		if ct.UUID == which {
			return ct, nil
		}
	}
	for _, ct := range cts {
		if ct.Name == which {
			return ct, nil
		}
	}
	return Container{}, fmt.Errorf("nutanix: the cluster has no storage container %q", which)
}

func (c *Client) network(ctx context.Context, which string) (Network, error) {
	nets, err := c.networks(ctx)
	if err != nil {
		return Network{}, err
	}
	for _, n := range nets {
		if n.UUID == which {
			return n, nil
		}
	}
	for _, n := range nets {
		if n.Name == which {
			return n, nil
		}
	}
	return Network{}, fmt.Errorf("nutanix: the cluster has no network %q", which)
}

// shown is a request body for an error message, cut to about 2 KB. The
// bodies this file sends hold names, uuids and sizes, never a secret.
func shown(body interface{}) string {
	b, err := json.Marshal(body)
	if err != nil {
		return fmt.Sprintf("%v", body)
	}
	s := string(b)
	if len(s) > 2048 {
		s = s[:2048] + "...(cut)"
	}
	return s
}

// taskOf reads a task id from an answer: v2.0 says task_uuid, v0.8
// taskUuid, v3 status.execution_context.task_uuid.
func taskOf(data []byte) string {
	var a struct {
		TaskUUID  string `json:"task_uuid"`
		TaskUUID2 string `json:"taskUuid"`
		Status    *struct {
			Exec *struct {
				TaskUUID string `json:"task_uuid"`
			} `json:"execution_context"`
		} `json:"status"`
	}
	if json.Unmarshal(data, &a) != nil {
		return ""
	}
	switch {
	case a.TaskUUID != "":
		return a.TaskUUID
	case a.TaskUUID2 != "":
		return a.TaskUUID2
	case a.Status != nil && a.Status.Exec != nil:
		return a.Status.Exec.TaskUUID
	}
	return ""
}

// rawCall is call with the answer kept as bytes (the task id is under
// different names in v0.8 and v2.0).
func (c *Client) rawCall(ctx context.Context, method, api, path string, body interface{}) ([]byte, error) {
	var raw json.RawMessage
	_, err := c.call(ctx, method, api, path, nil, body, &raw)
	return raw, err
}

// UploadCollectorImage creates an ISO image named name in the storage
// container (name or uuid) and uploads size bytes into it; body is called
// once per attempt and must return the bytes from the start. It returns the
// image's uuid once the image has a disk (vm_disk_id).
func (c *Client) UploadCollectorImage(ctx context.Context, name, container string, body func() io.Reader, size int64) (string, error) {
	if !strings.HasPrefix(name, CollectorPrefix) {
		return "", fmt.Errorf("nutanix: a collector image is named %s…, not %q", CollectorPrefix, name)
	}
	ct, err := c.container(ctx, container)
	if err != nil {
		return "", err
	}
	id, err := c.createISOImage(ctx, name)
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if ok {
			return
		}
		// A half-made image is no use to anybody: it goes.
		dctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if derr := c.deleteOne(dctx, "image", id, name, 10*time.Minute); derr != nil {
			c.logf("nutanix: deleting the image %q (%s) after the failed upload: %v; delete it in Prism", name, id, derr)
		}
	}()
	hdr := map[string]string{"X-Nutanix-Destination-Container": ct.UUID}
	status, data, err := c.putBytes(ctx, v08Base, "/images/"+url0(id)+"/upload", hdr, body(), size)
	via := "v0.8"
	if err != nil && status == 404 {
		c.logf("nutanix: PUT v0.8/images/%s/upload answered 404; uploading through v3 instead", id)
		via = "v3"
		status, data, err = c.putBytes(ctx, v3Base, "/images/"+url0(id)+"/file", nil, body(), size)
	}
	if err != nil {
		return id, fmt.Errorf("nutanix: uploading %d bytes into image %q (%s) in container %s (%s) through %s: %w",
			size, name, id, ct.Name, ct.UUID, via, err)
	}
	if t := taskOf(data); t != "" {
		if _, err := c.waitTask(ctx, t, fmt.Sprintf("uploading image %q", name), time.Hour); err != nil {
			return id, fmt.Errorf("nutanix: %w", err)
		}
	}
	if err := c.waitImageReady(ctx, id, name, 30*time.Minute); err != nil {
		return id, err
	}
	ok = true
	return id, nil
}

// createISOImage makes an empty ISO image and returns its uuid.
func (c *Client) createISOImage(ctx context.Context, name string) (string, error) {
	id := newUUID()
	ann := "hcimig collector boot image (" + name + "): " + CollectorNote
	v2 := map[string]interface{}{"uuid": id, "name": name, "annotation": ann, "image_type": "ISO_IMAGE"}
	raw, err := c.rawCall(ctx, "POST", v2Base, "/images", v2)
	if err != nil {
		var ae *APIError
		if !errors.As(err, &ae) || ae.Status < 400 || ae.Status >= 500 {
			return "", fmt.Errorf("nutanix: creating image %q: %w (sent %s)", name, err, shown(v2))
		}
		// v2.0 may want a source for an image: v0.8 makes an empty one.
		v08 := map[string]interface{}{"name": name, "annotation": ann, "imageType": "ISO_IMAGE"}
		raw2, err2 := c.rawCall(ctx, "POST", v08Base, "/images", v08)
		if err2 != nil {
			return "", fmt.Errorf("nutanix: creating image %q: v2.0 refused it (%v; sent %s) and so did v0.8 (%v; sent %s)", name, err, shown(v2), err2, shown(v08))
		}
		raw, id = raw2, ""
	}
	task := taskOf(raw)
	if task == "" {
		if id != "" {
			return id, nil // answered without a task: the image exists under our uuid
		}
		return "", fmt.Errorf("nutanix: creating image %q answered without a task: %s", name, snippet(raw))
	}
	t, err := c.waitTask(ctx, task, fmt.Sprintf("creating image %q", name), 10*time.Minute)
	if err != nil {
		return "", fmt.Errorf("nutanix: %w", err)
	}
	if id == "" {
		for _, e := range t.EntityList {
			if strings.Contains(strings.ToUpper(e.Type), "IMAGE") && e.ID != "" {
				id = e.ID
			}
		}
	}
	if id == "" {
		ids, err := c.findByName(ctx, &object{kind: "image", name: name})
		if err != nil {
			return "", fmt.Errorf("nutanix: image %q was created but cannot be found: %w", name, err)
		}
		if len(ids) == 0 {
			return "", fmt.Errorf("nutanix: image %q was created (task %s) but is not listed", name, task)
		}
		id = ids[0]
	}
	return id, nil
}

// putBytes sends size bytes with PUT, without retries (the body is read
// once). It returns the status and the answer.
func (c *Client) putBytes(ctx context.Context, api, path string, hdr map[string]string, body io.Reader, size int64) (int, []byte, error) {
	shownPath := apiName(api) + path
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "PUT", c.base+api+path, body)
	if err != nil {
		return 0, nil, &APIError{Method: "PUT", Path: shownPath, Err: err}
	}
	req.ContentLength = size
	req.SetBasicAuth(c.cfg.User, c.cfg.Password)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/octet-stream")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	start := time.Now()
	resp, err := c.hc.Do(req)
	if err != nil {
		e := &APIError{Method: "PUT", Path: shownPath, Err: err}
		c.traceCall("PUT", shownPath, nil, 0, start, e.Error())
		return 0, nil, e
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		e := &APIError{Method: "PUT", Path: shownPath, Status: resp.StatusCode, Message: errorMessage(data)}
		c.traceCall("PUT", shownPath, nil, resp.StatusCode, start, e.Message)
		return resp.StatusCode, data, e
	}
	c.traceCall("PUT", shownPath, nil, resp.StatusCode, start, "")
	return resp.StatusCode, data, nil
}

// waitImageReady polls the image until it has a disk and is not inactive.
func (c *Client) waitImageReady(ctx context.Context, id, name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	delay := c.pollMin
	var last imageDTO
	var raw json.RawMessage
	for {
		_, err := c.call(ctx, "GET", v2Base, "/images/"+url0(id), nil, nil, &raw)
		if err != nil && !IsStatus(err, 404) {
			return fmt.Errorf("nutanix: reading image %q (%s) after the upload: %w", name, id, err)
		}
		if err == nil {
			last = imageDTO{}
			json.Unmarshal(raw, &last)
			st := strings.ToUpper(last.State)
			if last.VMDiskID != "" && st != "INACTIVE" && !last.Deleted {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("nutanix: image %q (%s) has no disk %s after the upload (the cluster says: %s)", name, id, timeout, snippet(raw))
		}
		if !sleepCtx(ctx, delay) {
			return fmt.Errorf("nutanix: waiting for image %q: %w", name, ctxErr(ctx))
		}
		if delay *= 2; delay > c.pollMax {
			delay = c.pollMax
		}
	}
}

// collectorImage finds an image by name: its uuid and disk.
func (c *Client) collectorImage(ctx context.Context, name string) (imageDTO, error) {
	imgs, err := c.listImages(ctx)
	if err != nil {
		return imageDTO{}, fmt.Errorf("nutanix: %w", err)
	}
	for _, im := range imgs {
		if im.Name == name && !im.Deleted && im.VMDiskID != "" {
			return im, nil
		}
	}
	return imageDTO{}, fmt.Errorf("nutanix: the cluster has no image %q with a disk (upload it first)", name)
}

// CollectorVMSpec is the collector VM to create.
type CollectorVMSpec struct {
	Name     string // hcimig-collector-xxxx
	Image    string // name of the image it boots from (UploadCollectorImage)
	Network  string // name or uuid
	CPUs     int    // 0: 4
	MemoryMB int    // 0: 4096
}

// CreateCollectorVM creates the collector VM (powered off) and returns its
// uuid.
func (c *Client) CreateCollectorVM(ctx context.Context, s CollectorVMSpec) (string, error) {
	if !strings.HasPrefix(s.Name, CollectorPrefix) {
		return "", fmt.Errorf("nutanix: a collector VM is named %s…, not %q", CollectorPrefix, s.Name)
	}
	if s.CPUs <= 0 {
		s.CPUs = 4
	}
	if s.MemoryMB <= 0 {
		s.MemoryMB = 4096
	}
	im, err := c.collectorImage(ctx, s.Image)
	if err != nil {
		return "", err
	}
	nw, err := c.network(ctx, s.Network)
	if err != nil {
		return "", err
	}
	ide0 := map[string]interface{}{"device_bus": "ide", "device_index": 0}
	body := map[string]interface{}{
		"name": s.Name, "description": CollectorNote,
		"num_vcpus": s.CPUs, "num_cores_per_vcpu": 1, "memory_mb": s.MemoryMB,
		"vm_disks": []map[string]interface{}{{
			"is_cdrom":      true,
			"disk_address":  ide0,
			"vm_disk_clone": map[string]interface{}{"disk_address": map[string]interface{}{"vmdisk_uuid": im.VMDiskID}},
		}},
		"vm_nics": []map[string]interface{}{{"network_uuid": nw.UUID}},
		"boot":    map[string]interface{}{"boot_device_type": "CDROM", "disk_address": ide0},
	}
	what := fmt.Sprintf("creating the collector VM %q", s.Name)
	t, err := c.createVM(ctx, body, what)
	if bootRefused(err) {
		// The boot part was refused: a BIOS VM whose only disk is the
		// CD-ROM starts from it without it.
		c.logf("nutanix: %v; creating the VM again without the boot setting", err)
		delete(body, "boot")
		var err2 error
		if t, err2 = c.createVM(ctx, body, what); err2 != nil {
			return "", fmt.Errorf("%v; without the boot setting: %v", err, err2)
		}
		err = nil
	}
	if err != nil {
		return "", err
	}
	for _, e := range t.EntityList {
		if strings.Contains(strings.ToUpper(e.Type), "VM") && e.ID != "" {
			return e.ID, nil
		}
	}
	// No VM in the task: find it by its name.
	vms, err := c.allVMs(ctx)
	if err != nil {
		return "", fmt.Errorf("nutanix: the collector VM %q was created but the VMs cannot be listed to find it: %w", s.Name, err)
	}
	for _, v := range vms {
		if v.Name == s.Name && strings.Contains(v.Description, "hcimig collector") {
			return v.UUID, nil
		}
	}
	return "", fmt.Errorf("nutanix: the collector VM %q was created (task %s) but is not listed", s.Name, t.UUID)
}

// bootRefused: the cluster's own answer (not the request shown with it)
// names the boot setting.
func bootRefused(err error) bool {
	if err == nil {
		return false
	}
	var ae *APIError
	if errors.As(err, &ae) {
		return strings.Contains(strings.ToLower(ae.Message), "boot")
	}
	var te *TaskError
	if errors.As(err, &te) {
		return strings.Contains(strings.ToLower(te.Message), "boot")
	}
	return false
}

func (c *Client) createVM(ctx context.Context, body map[string]interface{}, what string) (*taskDTO, error) {
	raw, err := c.rawCall(ctx, "POST", v2Base, "/vms", body)
	if err != nil {
		return nil, fmt.Errorf("nutanix: %s: %w (sent %s)", what, err, shown(body))
	}
	task := taskOf(raw)
	if task == "" {
		return nil, fmt.Errorf("nutanix: %s: answered without a task: %s (sent %s)", what, snippet(raw), shown(body))
	}
	t, err := c.waitTask(ctx, task, what, 10*time.Minute)
	if err != nil {
		return nil, fmt.Errorf("nutanix: %w (sent %s)", err, shown(body))
	}
	if t.UUID == "" {
		t.UUID = task
	}
	return t, nil
}

// PowerOn starts a VM (an error if it does not run afterwards).
func (c *Client) PowerOn(ctx context.Context, uuid string) error {
	// What the VM shows counts: an order without an answer may have been carried
	// out, and its repeat is refused then.
	order := c.setPower(ctx, uuid, "ON", "starting VM "+uuid)
	switch st, err := c.powerState(ctx, uuid); {
	case err == nil && st == "on":
		return nil
	case order != nil:
		return order
	case err != nil:
		return err
	default:
		return fmt.Errorf("nutanix: VM %s is %q after it was started", uuid, st)
	}
}

// RemoveCollectorVM powers a collector VM off and deletes it. A VM that is
// gone already is no error; a VM that hcimig did not create (no
// CollectorNote in its description) is refused.
func (c *Client) RemoveCollectorVM(ctx context.Context, uuid string) error {
	var v vmConfig
	if _, err := c.call(ctx, "GET", v2Base, "/vms/"+url0(uuid), nil, nil, &v); err != nil {
		if IsStatus(err, 404) {
			return nil
		}
		return fmt.Errorf("nutanix: reading the collector VM %s: %w", uuid, err)
	}
	if !strings.Contains(v.Description, "hcimig collector") {
		return fmt.Errorf("nutanix: VM %s (%s) was not created by hcimig (its description does not say so); it is not deleted", v.Name, uuid)
	}
	if !strings.EqualFold(v.PowerState, "off") {
		if err := c.setPower(ctx, uuid, "OFF", "powering the collector VM "+v.Name+" off"); err != nil && !IsStatus(err, 404) {
			return err
		}
	}
	task, err := c.startTask(ctx, "DELETE", "/vms/"+url0(uuid), nil)
	if err != nil {
		if IsStatus(err, 404) {
			return nil
		}
		return fmt.Errorf("nutanix: deleting the collector VM %s: %w", v.Name, err)
	}
	if _, err := c.waitTask(ctx, task, fmt.Sprintf("deleting the collector VM %q", v.Name), 10*time.Minute); err != nil {
		return fmt.Errorf("nutanix: %w", err)
	}
	return nil
}

// DeleteCollectorImage deletes every image of that name (a collector
// image: the name starts with CollectorPrefix). It returns how many there
// were; none is no error.
func (c *Client) DeleteCollectorImage(ctx context.Context, name string) (int, error) {
	if !strings.HasPrefix(name, CollectorPrefix) {
		return 0, fmt.Errorf("nutanix: only collector images (%s…) are deleted here, not %q", CollectorPrefix, name)
	}
	ids, err := c.findByName(ctx, &object{kind: "image", name: name})
	if err != nil {
		return 0, fmt.Errorf("nutanix: %w", err)
	}
	for _, id := range ids {
		if err := c.deleteOne(ctx, "image", id, name, 10*time.Minute); err != nil {
			return 0, fmt.Errorf("nutanix: deleting image %q (%s): %w", name, id, err)
		}
	}
	return len(ids), nil
}

// CollectorVMSize reads the CPUs (vCPUs times cores) and memory a collector
// VM has now, so that an update gives the new VM what a person set in
// Prism. A VM that is gone gives 0, 0 and no error.
func (c *Client) CollectorVMSize(ctx context.Context, uuid string) (cpus, memoryMB int, err error) {
	var v vmConfig
	if _, err := c.call(ctx, "GET", v2Base, "/vms/"+url0(uuid), nil, nil, &v); err != nil {
		if IsStatus(err, 404) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	return v.cpus(), int(v.MemoryMB), nil
}
