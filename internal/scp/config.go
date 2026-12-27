package scp

// Making and changing a VM through SCP alone, for a pool hcimig has no
// HCI sign-in for (the SCP route). Run on SCP 6.12.0 on 2026-12-04 with
// throwaway VMs: a VM made by CreateFromConfig as
// Linux with a VirtIO disk, the boot image in ide2 and HCI's tools ISO in
// ide3, both given by path; changed to Windows Server 2019 by SetOS while
// its disk stayed VirtIO and its tools were not installed; started.
//
// Why this call and not CreateServer: only POST /janus/20180725/servers/
// config takes a CD drive by datastore and path, and HCI's tools ISO
// (local:iso/vmtools/VMOptimizationTools.iso) is not an SCP image. Neither
// edit adds it later ("Resource pool residing the virtual machine does not
// have the image mounted", "Extra argument (cdroms) is not accepted").

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ToolsISO is where HCI keeps its guest tools ISO (VirtIO drivers for
// Windows among them): the "local" datastore of every node. The SCP
// document's own example uses this path; seen on the lab's HCI 6.12.
var ToolsISO = CDPath{Datastore: "local", Path: "iso/vmtools/VMOptimizationTools.iso"}

// CDPath is an ISO file on a datastore, as a CD drive takes it.
type CDPath struct {
	Datastore string // datastore id, or "local"
	Path      string // "iso/<file>.iso"
}

func (p CDPath) String() string { return p.Datastore + ":" + p.Path }

// ImagePath is where SCP puts the file of an ISO image it distributed to
// a pool: "iso/<name>_acmp_<last 4 characters of the image id>.iso" on
// the pool's datastore (seen on SCP 6.12: image "hcimig-scptest-iso", id
// ...abed, became iso/hcimig-scptest-iso_acmp_abed.iso). SCP's image
// records do not say it; CreateFromConfig confirms it, because SCP links a
// CD drive given this path to the image.
func ImagePath(datastoreID string, im Image) CDPath {
	id := im.ID
	if len(id) > 4 {
		id = id[len(id)-4:]
	}
	return CDPath{Datastore: datastoreID, Path: "iso/" + im.Name + "_acmp_" + id + ".iso"}
}

// ConfigSpec is a VM for CreateFromConfig. It is made under the admin
// project (the call has no tenant), stopped, HCI choosing the node.
type ConfigSpec struct {
	Name, Description string
	PoolID            string
	DatastoreID       string
	GroupID           string // "" = none
	Cores             int
	// Sockets: as how many processors the VM shows its cores; 0: one.
	Sockets int
	// AsOnHCI: with what a VM made on HCI has and SCP leaves out unless it is
	// asked: its cores and memory placed by the node's processors (NUMA), the
	// KVM clock for a Linux system (without it its clock can run at another
	// speed after a live migration), and Pause-Loop Exiting (a VM that waits
	// for a lock gives its processor away). Allocation: how each disk's space
	// is given out ("METADATA" dynamic, "OFF" thin, "FULL"); nil: SCP's own
	// choice. From the 6.10 document, not yet seen taken by a real SCP.
	AsOnHCI    bool
	Allocation []string
	MemoryMB   int64 // rounded up to whole GB: the call takes GB
	DiskMB     []int64
	VirtIO     bool // VirtIO disks (and VirtIO block on)
	UEFI       bool
	CDFirst    bool     // boot from the CD before the disk
	CDs        []CDPath // in drive order: ide2, then the next free slots
	Cards      []ConfigCard
	// OS: the guest type while the VM is made; "" = Linux ("ubuntu"),
	// what runs in it while hcimig's boot image copies.
	OS GuestOS
	// StoragePolicyID: a storage policy of the datastore (StoragePolicy.
	// PolicyID); "" = not sent, SCP takes the datastore's default.
	StoragePolicyID string
	// TPM: the VM gets a virtual TPM 2.0 (advanced_option.tpm_enabled 1).
	TPM bool
	// UUID: the hardware id the VM is made with; "" = SCP chooses. Only here: a change of
	// the VM later on is answered as done, does nothing and empties the CD drive (the lab,
	// SCP 6.12, 2026-12-26).
	UUID string
	// Named, when set, is told the VM's id as soon as SCP says it, before
	// the VM is made.
	Named func(id string)
}

// ConfigCard is a network card on a classic switch.
type ConfigCard struct {
	SwitchID  string // a classic switch, or an edge
	PortID    string // an edge's VLAN port group ("port_id")
	MAC       string // "" = SCP chooses
	Model     string // "e1000" (default), "virtio", "rtl8139"
	Connected bool
}

// GuestOS is SCP's os_option. Linux takes only a family word.
type GuestOS struct{ Kernel, Distribution string }

// LinuxOS is the guest type of a VM while the boot image runs in it.
var LinuxOS = GuestOS{Kernel: "linux", Distribution: "ubuntu"}

// GuestOSFor maps a system's name ("Microsoft Windows Server 2019 ...",
// "Ubuntu 22.04") to SCP's os_option. The Windows names and the Linux
// family words are the ones SCP 6.12 lists in its refusal of others.
func GuestOSFor(system string) GuestOS {
	o := strings.ToLower(system)
	has := func(s ...string) bool {
		for _, x := range s {
			if !strings.Contains(o, x) {
				return false
			}
		}
		return true
	}
	win := func(d string) GuestOS { return GuestOS{Kernel: "windows", Distribution: d} }
	switch {
	case has("server", "2025"):
		return win("server-2025")
	case has("server", "2022"):
		return win("server-2022")
	case has("server", "2019"):
		return win("server-2019")
	case has("server", "2016"):
		return win("server-2016")
	case has("server", "2012"):
		return win("server-2012")
	case has("server", "2008"):
		return win("server-2008")
	case has("server", "2003"):
		return win("server-2003")
	case has("windows", "11"):
		return win("desktop-11")
	case has("windows", "10"):
		return win("desktop-10")
	case has("windows", "8"):
		return win("desktop-8")
	case has("windows", "7"):
		return win("desktop-7")
	case has("windows"):
		return win("server-2019")
	}
	for _, f := range []string{"ubuntu", "centos", "debian", "rocky", "almalinux", "oracle", "suse", "fedora", "kylin", "uos", "openeuler", "anolis"} {
		if strings.Contains(o, f) {
			if f == "almalinux" {
				f = "almaLinux"
			}
			if f == "openeuler" {
				f = "openEuler"
			}
			return GuestOS{Kernel: "linux", Distribution: f}
		}
	}
	switch {
	case strings.Contains(o, "red hat") || strings.Contains(o, "rhel"):
		return GuestOS{Kernel: "linux", Distribution: "redhat"}
	case strings.Contains(o, "linux"):
		return GuestOS{Kernel: "linux", Distribution: "kernel-5.X"}
	}
	return GuestOS{Kernel: "linux", Distribution: "ubuntu"}
}

func (g GuestOS) String() string { return g.Kernel + " " + g.Distribution }

// Windows: the guest type is a Windows one.
func (g GuestOS) Windows() bool { return g.Kernel == "windows" }

func (g GuestOS) body() map[string]interface{} {
	return map[string]interface{}{"arch": "amd64", "kernel_name": g.Kernel, "distribution_name": g.Distribution}
}

// slots: the drive ids of n disks and m CD drives, two at most. SCP takes a CD drive at
// ide2 and ide3 only: "The disk tag of the CD/DVD drive cannot be IDE1", and from ide4 on
// "The device ID is not in the range of 1 to %v" (6.12, 2026-12-26: while the second drive
// came after the disks, no machine with three disks or more got its new VM). The disks take
// the other places: ide0, ide1, ide3 without a second CD drive, ide4, ...
func slots(disks, cds int) (d, c []string) {
	for i := 0; i < cds; i++ {
		c = append(c, fmt.Sprintf("ide%d", 2+i))
	}
	for i := 0; len(d) < disks; i++ {
		if i < 2 || i >= 2+cds {
			d = append(d, fmt.Sprintf("ide%d", i))
		}
	}
	return d, c
}

func randomUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// configBody is the body that SCP 6.12 accepted. The call checks it field
// by field and wants nearly all of them (graphics, mouse, USB and keyboard
// type, the whole advanced_option); board type Q35 is the only one it
// takes, the VM's UUID must be one, the guest needs a host name, and a
// Windows guest needs kvmclock on.
func (s ConfigSpec) configBody() (map[string]interface{}, error) {
	switch {
	case strings.TrimSpace(s.Name) == "":
		return nil, errors.New("scp: the VM needs a name")
	case s.PoolID == "" || s.DatastoreID == "":
		return nil, errors.New("scp: the VM needs a pool and a datastore")
	case s.Cores <= 0 || s.MemoryMB <= 0:
		return nil, errors.New("scp: the VM needs cores and memory")
	case len(s.DiskMB) == 0:
		return nil, errors.New("scp: the VM needs at least one disk")
	case len(s.CDs) > 2:
		return nil, errors.New("scp: a VM has two CD drives at most")
	}
	osv := s.OS
	if osv.Kernel == "" {
		osv = LinuxOS
	}
	dIDs, cIDs := slots(len(s.DiskMB), len(s.CDs))
	adapter := "IDE"
	if s.VirtIO {
		adapter = "VIRTIO"
	}
	var disks []map[string]interface{}
	for i, mb := range s.DiskMB {
		if mb <= 0 {
			return nil, fmt.Errorf("scp: disk %d has no size", i+1)
		}
		dm := map[string]interface{}{"device_id": dIDs[i], "size_gb": (mb + 1023) / 1024, "adapter_type": adapter}
		if i < len(s.Allocation) {
			dm["format_type"] = s.Allocation[i]
		}
		disks = append(disks, dm)
	}
	cds := []map[string]interface{}{}
	for i, p := range s.CDs {
		cd := map[string]interface{}{"id": cIDs[i]}
		if p.Path != "" {
			cd["drive"] = map[string]string{"datastore_id": p.Datastore, "path": p.Path}
		}
		cds = append(cds, cd)
	}
	cards := []map[string]interface{}{}
	for i, c := range s.Cards {
		if c.SwitchID == "" {
			return nil, fmt.Errorf("scp: card %d has no network", i+1)
		}
		model := strings.ToUpper(c.Model)
		if model == "" {
			model = "E1000"
		}
		n := map[string]interface{}{"vif_id": fmt.Sprintf("net%d", i), "device_id": c.SwitchID, "type": model, "connected": 0}
		if c.Connected {
			n["connected"] = 1
		}
		if c.MAC != "" {
			n["mac_address"] = strings.ToLower(c.MAC)
		}
		if c.PortID != "" {
			n["port_id"] = c.PortID
		}
		cards = append(cards, n)
	}
	bios := map[string]interface{}{"bios_type": "SEABIOS", "boot_order": bootOrder(s.CDFirst), "boot_disk": dIDs[0]}
	if s.UEFI {
		bios["bios_type"] = "UEFI"
	}
	gb := (s.MemoryMB + 1023) / 1024
	sockets := s.Sockets
	if sockets < 1 || s.Cores%sockets != 0 {
		sockets = 1
	}
	vblk, kvmclock, tpm, numa, ple := 0, 0, 0, 0, 0
	if s.AsOnHCI {
		numa, kvmclock, ple = 1, 1, 1
	}
	if s.TPM {
		tpm = 1
	}
	if s.VirtIO {
		vblk = 1
	}
	if osv.Windows() {
		kvmclock = 1
	}
	id := map[string]interface{}{"enable": 0, "uuid": randomUUID(), "only_2_qemu": 0}
	if s.UUID != "" {
		id["enable"], id["uuid"] = 1, s.UUID
	}
	body := map[string]interface{}{
		"az_id": s.PoolID, "name": s.Name, "datastore_id": s.DatastoreID,
		"os_option": osv.body(),
		"hardware_option": map[string]interface{}{
			"bios":   bios,
			"cpu":    map[string]interface{}{"cores": s.Cores / sockets, "sockets": sockets, "exclusive_enabled": 0, "invtsc_enabled": 0, "hotplug_enabled": 0, "numa_enabled": numa, "cpu_reserve_enabled": 0},
			"memory": map[string]interface{}{"size_gb": gb, "huge_page_enabled": 0, "balloon_enabled": 0, "hotplug_enabled": 0},
			"disks":  disks, "cdroms": cds, "network_adapters": cards, "usb_disks": []interface{}{},
			"graphics": map[string]string{"graphics_type": "CIRRUS"}, "mouse_type": "PS2", "usb_type": "HCI", "keyboard_type": "en-us",
		},
		"advanced_option": map[string]interface{}{
			"ha_enabled": 1, "abnormal_recovery_enabled": 1, "important": 0, "encrypted": 0, "fully_clone": 0, "kvm_clock_enabled": kvmclock,
			"tpm_enabled": tpm, "board_type": "Q35", "file_filter_enabled": 0, "ple_enabled": ple, "network_affinity_enabled": 0, "sand_box_enabled": 0,
			"boot_with_host_enabled": 0, "timing_sync_vm_clock_enabled": 0, "l3_cache_enabled": 0, "dual_screen_enabled": 0,
			"nested_virtualization_enabled": 0, "vd_agent_enabled": 0, "has_3d_fast_path": 0, "vmtools_install_state": "NOT_INSTALLED",
			"turbo_mode_enabled": 0, "uuid": id,
			// No "hostname": it is optional (6.10 document, guest), the
			// migrated system keeps its own, and SCP refuses one with
			// anything but letters, digits and hyphens (field report
			// 2026-12-04: "Hostname (nutanix_to_sangfor) can contain only
			// letters, digits, and hyphens"), which every default name
			// mig_<source>_<date> has.
			"guest":                     map[string]interface{}{"os_installed": 0, "grub_prompt": 0},
			"virtio":                    map[string]interface{}{"vblk_enabled": vblk, "vnet_enabled": 1},
			"resource_reserve_policies": []interface{}{},
		},
	}
	if s.Description != "" {
		body["description"] = clip(s.Description, 100)
	}
	if s.GroupID != "" {
		body["group_id"] = s.GroupID
	}
	// Optional in the SCP document ("storage_policy_id", body); the list
	// call was seen on SCP 6.12, a VM made with it was not.
	if s.StoragePolicyID != "" {
		body["storage_policy_id"] = s.StoragePolicyID
	}
	return body, nil
}

// CreateFromConfig makes a VM (POST /janus/20180725/servers/config),
// waits for SCP's task and reads the VM back. The call answers at once
// with the VM's id; HCI's refusals (a wrong path, a setting it does not
// allow) come in the task. An error after SCP named the VM comes with its
// id: SCP may keep what it began.
func (c *Client) CreateFromConfig(ctx context.Context, spec ConfigSpec) (Server, error) {
	body, err := spec.configBody()
	if err != nil {
		return Server{}, err
	}
	var r struct {
		UUID   str `json:"uuid"`
		TaskID str `json:"task_id"`
	}
	if err := c.call(ctx, http.MethodPost, "/janus/20180725/servers/config", nil, body, &r); err != nil {
		return Server{}, err
	}
	if spec.Named != nil && r.UUID != "" {
		spec.Named(string(r.UUID))
	}
	if r.TaskID != "" {
		if _, err := c.follow(ctx, string(r.TaskID), c.vmMade(string(r.UUID), spec)); err != nil {
			return Server{ID: string(r.UUID), Name: spec.Name}, err
		}
	}
	if r.UUID == "" {
		return Server{}, fmt.Errorf("SCP made VM %q but did not return its id: look for it with FindServer", spec.Name)
	}
	s, err := c.Server(ctx, string(r.UUID))
	if err != nil {
		return Server{ID: string(r.UUID), Name: spec.Name}, err
	}
	return s, nil
}

// vmMade is the proof of a VM's creation: SCP names the VM before it makes it,
// so it is there when it is off and has all that it was asked with.
func (c *Client) vmMade(serverID string, spec ConfigSpec) *proof {
	if serverID == "" {
		return nil
	}
	there := c.vmShows(serverID, func(s Server) bool {
		cards := 0
		for _, cd := range s.Cards {
			if cd.MAC != "" {
				cards++
			}
		}
		return s.Off() && len(s.Disks) >= len(spec.DiskMB) && cards >= len(spec.Cards) && (len(s.CDs) == 0 || len(s.CDs) >= len(spec.CDs))
	})
	there.still = c.settled()
	return there
}

// SetOS gives a VM its guest type (PUT /janus/20180725/servers/{id}/config
// with os_option; the KVM clock on, which HCI wants for a Windows type).
// Seen on SCP 6.12: accepted for a stopped VM made as Linux with a VirtIO
// disk and no tools, which then started, its disk on VirtIO as before (2026-12-27; how its
// record shows that: SwitchToDisk). cores: its number of cores in the same order, as
// one socket (SetCores; 0 = as it is); the caller looks whether SCP took that too. was: the
// VM's record, when the caller has it.
func (c *Client) SetOS(ctx context.Context, serverID string, g GuestOS, cores int, was ...Server) (string, error) {
	if serverID == "" || g.Kernel == "" {
		return "", errors.New("scp: SetOS needs the VM id and a guest type")
	}
	path := "/janus/20180725/servers/" + url.PathEscape(serverID) + "/config"
	// Also for a VM made by an older hcimig, without them (AsOnHCI).
	body := map[string]interface{}{"os_option": g.body(), "advanced_option": map[string]interface{}{"kvm_clock_enabled": 1, "ple_enabled": 1}}
	if cores > 0 {
		body["hardware_option"] = cpuOption(cores, 1)
	}
	// How the record names a type is SCP's own: another name than before the
	// edit proves it, the same one nothing.
	var there *proof
	if len(was) == 0 {
		if s, err := c.Server(ctx, serverID); err == nil {
			was = append(was, s)
		}
	}
	if len(was) > 0 {
		there = c.vmEdited(serverID, func(s Server) bool { return s.OSType != was[0].OSType || s.OSName != was[0].OSName })
	}
	said, err := c.runShown(ctx, http.MethodPut, path, body, there)
	if err == nil || Unanswered(err) && !OwnError(err) || errors.As(err, new(*TaskStillError)) || ctx.Err() != nil {
		return said, err
	}
	// Refused: the guest type is what matters, asked for as it was seen taken.
	delete(body, "advanced_option")
	delete(body, "hardware_option")
	if g.Windows() {
		body["advanced_option"] = map[string]interface{}{"kvm_clock_enabled": 1}
	}
	return c.runShown(ctx, http.MethodPut, path, body, there)
}

func cpuOption(cores, sockets int) map[string]interface{} {
	return map[string]interface{}{"cpu": map[string]interface{}{"cores": cores / sockets, "sockets": sockets}}
}

// SetCores gives a stopped VM its number of cores, as so many sockets, by the
// same call as SetOS with the cpu part of hardware_option alone, and reads
// the VM back: the number must be there. Taken by SCP 6.12 (the lab, 2026-12-25:
// 4 cores as 2 sockets, in its record after 27 s, which says them as the total
// and the sockets). A caller treats a refusal as something to tell the person,
// never as a reason to stop.
func (c *Client) SetCores(ctx context.Context, serverID string, cores, sockets int) error {
	if serverID == "" || cores < 1 || sockets < 1 || cores%sockets != 0 {
		return errors.New("scp: SetCores needs the VM id and a number of cores")
	}
	body := map[string]interface{}{"hardware_option": cpuOption(cores, sockets)}
	if _, err := c.runShown(ctx, http.MethodPut, "/janus/20180725/servers/"+url.PathEscape(serverID)+"/config", body, c.vmEdited(serverID, func(s Server) bool { return s.Cores == cores })); err != nil && !Unanswered(err) && !errors.As(err, new(*TaskStillError)) {
		return err
	}
	s, err := c.Server(ctx, serverID)
	if err != nil {
		return fmt.Errorf("the change was sent, but the VM could not be read back: %w", err)
	}
	if s.Cores != cores && s.Cores != cores/sockets {
		return fmt.Errorf("SCP took the change without an error, but the VM still has %d cores", s.Cores)
	}
	return nil
}

// SetCDImage puts an SCP image into a stopped VM's CD drive (PUT
// /janus/20180725/servers/{id} with cdroms). Seen on SCP 6.12: the list
// replaces the VM's drives, so a drive left out is removed, and a drive
// can only be given an SCP image, not a path.
func (c *Client) SetCDImage(ctx context.Context, serverID, drive, imageID string) (string, error) {
	if serverID == "" || drive == "" || imageID == "" {
		return "", errors.New("scp: SetCDImage needs the VM id, the drive and the image")
	}
	body := map[string]interface{}{"cdroms": []map[string]string{{"id": drive, "image_id": imageID}}}
	return c.runShown(ctx, http.MethodPut, "/janus/20180725/servers/"+url.PathEscape(serverID), body, c.vmEdited(serverID, func(s Server) bool {
		for _, cd := range s.CDs {
			if cd.ID == drive {
				return cd.ImageID == imageID
			}
		}
		return false
	}))
}

// EmptyCDs takes what is in these CD drives of a VM out of them: each by its id alone, as
// SwitchToDisk empties them. For a VM that runs (not seen there: SCP may refuse it).
func (c *Client) EmptyCDs(ctx context.Context, serverID string, drives []string) (string, error) {
	if serverID == "" || len(drives) == 0 {
		return "", errors.New("scp: EmptyCDs needs the VM id and its drives")
	}
	var cds []map[string]string
	for _, id := range drives {
		cds = append(cds, map[string]string{"id": id})
	}
	return c.runShown(ctx, http.MethodPut, "/janus/20180725/servers/"+url.PathEscape(serverID), map[string]interface{}{"cdroms": cds}, c.vmEdited(serverID, func(s Server) bool {
		for _, cd := range s.CDs {
			if cd.ImageID != "" || cd.Location != "" {
				return false
			}
		}
		return true
	}))
}

// Datastore is a datastore of a pool.
type Datastore struct {
	ID      string
	Name    string
	PoolID  string
	Type    string
	TotalMB int64
	UsedMB  int64
	Status  string // "ok"
}

// Virtual: SCP's type "vs", the HCI virtual datastore (aSAN). The others
// ("local", "vmfs", "iscsi", ...) are used only when named.
func (d Datastore) Virtual() bool { return strings.EqualFold(d.Type, "vs") }

// FreeMB is what is left (0 when it is not known or full).
func (d Datastore) FreeMB() int64 {
	if d.TotalMB <= d.UsedMB {
		return 0
	}
	return d.TotalMB - d.UsedMB
}

// Datastores lists the datastores of a pool (GET /janus/20180725/storages).
func (c *Client) Datastores(ctx context.Context, poolID string) ([]Datastore, error) {
	rows, err := listOf[struct {
		ID      str `json:"id"`
		Name    str `json:"name"`
		AZ      str `json:"az_id"`
		Type    str `json:"type"`
		TotalMB num `json:"total_mb"`
		UsedMB  num `json:"used_mb"`
		Status  str `json:"status"`
	}](ctx, c, "/janus/20180725/storages", filter("az_id", poolID))
	var out []Datastore
	for _, r := range rows {
		if !match(string(r.AZ), poolID) {
			continue
		}
		out = append(out, Datastore{ID: string(r.ID), Name: string(r.Name), PoolID: string(r.AZ), Type: string(r.Type),
			TotalMB: r.TotalMB.Int64(), UsedMB: r.UsedMB.Int64(), Status: string(r.Status)})
	}
	return out, err
}

// StoragePolicy is a storage policy of a datastore (replicas, performance
// class). PolicyID is what a VM is made with; ID is SCP's joint id
// ("<datastore>_<policy>").
type StoragePolicy struct {
	ID, Name, PolicyID string
	StorageID          string
	Replica, Attribute string // "rep2", "rep2_default" | "rep2_high_priority" ...
	Supported          bool   // the datastore takes it
}

// Default reports the policy SCP's own pages mark as the default of its
// number of replicas ("rep2_default").
func (p StoragePolicy) Default() bool { return strings.HasSuffix(p.Attribute, "_default") }

// StoragePolicies lists the storage policies of a pool's datastore (GET
// /janus/20180725/azs/{pool}/storage-policies, SCP 6.9.0 and newer; seen
// on 6.12.0 with storage_id as a query). storageID "" = of every
// datastore of the pool.
func (c *Client) StoragePolicies(ctx context.Context, poolID, storageID string) ([]StoragePolicy, error) {
	if poolID == "" {
		return nil, errors.New("scp: storage policies need a resource pool")
	}
	rows, err := listOf[struct {
		ID        str `json:"id"`
		Name      str `json:"name"`
		Storage   str `json:"storage_id"`
		Replica   str `json:"replica"`
		Attribute str `json:"attribute"`
		Compat    struct {
			Policy  str `json:"policy_id"`
			Support num `json:"support"`
		} `json:"compatibility"`
	}](ctx, c, "/janus/20180725/azs/"+url.PathEscape(poolID)+"/storage-policies", filter("storage_id", storageID))
	var out []StoragePolicy
	for _, r := range rows {
		if !match(string(r.Storage), storageID) || r.Compat.Policy == "" {
			continue
		}
		out = append(out, StoragePolicy{ID: string(r.ID), Name: string(r.Name), PolicyID: string(r.Compat.Policy), StorageID: string(r.Storage),
			Replica: string(r.Replica), Attribute: string(r.Attribute), Supported: r.Compat.Support.Int() != 0})
	}
	return out, err
}

// clip keeps at most n characters of s: SCP refuses longer descriptions
// ("The string cannot exceed 100 characters").
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
