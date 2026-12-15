package hci

// Sangfor HCI as a SOURCE: what the manager needs to read a VM's settings,
// start it from the hcimig boot image and put it back exactly as it was.
//
// Every call here is one the destination driver already makes and that was
// seen on the lab's HCI 6.12 (config, vm_status, edit, status/start|stop,
// the image list and the image upload), with ONE exception: ListVMs, whose
// path and answer were not recorded from a real HCI (see vmListPath).

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/dest"
)

// vmListPath lists the VMs of the cluster: one call for all of them.
//
// Seen on a real HCI 6.12.0 on 2026-12-03 (179 entries, 566 KB, 1.8 s):
// {"success":1,"data":[{...}]}, one object per VM with, among much else,
// vmid (number), name, status ("running" | "stopped"), vmtype ("vm",
// "derive", "tpl" = template, "placeholder"), ostype, cpus, mem_total and
// disk_total (bytes), each_disk (one entry per disk slot and "total"),
// cfgstorage, hostname (the node it runs on), groupname and uuid. It holds
// no MAC address and nothing about the CD drive: those come from the VM's
// configuration (VMInfo), which costs a call per VM and is therefore asked
// only for a VM that is being added. The answer is still read leniently
// (another version may nest or rename), and the console offers to add a VM
// by its ID when this list fails.
const vmListPath = "/vapi/extjs/cluster/vms"

// VMBrief is one VM of the cluster's list. Everything but ID and Name may
// be empty on a version that lists less.
type VMBrief struct {
	ID        string
	Name      string
	Status    string // as HCI says it ("running", "stopped", ...); may be empty
	Type      string // vmtype: "vm", "derive", "tpl", "placeholder"
	OSType    string
	UUID      string
	CPUs      int
	MemBytes  int64
	DiskBytes int64
	Disks     int // disk slots; -1: the list does not say
	Storage   string
	Host      string
	Group     string
}

// ListVMs returns the VMs HCI lists (see vmListPath: assumed, not recorded).
func (c *Client) ListVMs() ([]VMBrief, error) {
	var raw json.RawMessage
	if err := c.call("GET", vmListPath, nil, &raw); err != nil {
		return nil, fmt.Errorf("listing the VMs of this HCI: %v", err)
	}
	out := parseVMList(raw)
	if out == nil {
		return nil, errors.New("listing the VMs of this HCI: HCI answered in a form this version of hcimig does not understand")
	}
	return out, nil
}

// parseVMList collects every object in the answer that looks like a VM: an
// id (vmid, or id together with a status) and a name. Groups and folders
// that hold VMs are walked into. nil: nothing that looks like a VM list.
func parseVMList(raw json.RawMessage) []VMBrief {
	var v interface{}
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []VMBrief
	var walk func(x interface{}, depth int)
	walk = func(x interface{}, depth int) {
		if depth > 8 {
			return
		}
		switch t := x.(type) {
		case []interface{}:
			for _, e := range t {
				walk(e, depth+1)
			}
		case map[string]interface{}:
			name, _ := t["name"].(string)
			id, _ := scalar(t["vmid"])
			_, hasStatus := t["status"]
			if id == "" && hasStatus {
				id, _ = scalar(t["id"])
			}
			if id != "" && name != "" && isNumber(id) && !seen[id] {
				seen[id] = true
				str := func(k string) string { v, _ := t[k].(string); return v }
				num := func(k string) int64 {
					v, _ := scalar(t[k])
					f, err := strconv.ParseFloat(v, 64)
					if err != nil || f < 0 {
						return 0
					}
					return int64(f)
				}
				b := VMBrief{ID: id, Name: name, Status: str("status"), Type: str("vmtype"), OSType: str("ostype"), UUID: str("uuid"),
					CPUs: int(num("cpus")), MemBytes: num("mem_total"), DiskBytes: num("disk_total"), Disks: -1,
					Storage: str("cfgstorage"), Host: str("hostname"), Group: str("groupname")}
				if ed, ok := t["each_disk"].(map[string]interface{}); ok {
					b.Disks = 0
					for k := range ed {
						if k != "total" {
							b.Disks++
						}
					}
					// A stopped VM is often listed with its size and no disk
					// slots (50 of the lab's 179 on 2026-12-03): the count is
					// unknown then, not zero.
					if b.Disks == 0 && b.DiskBytes > 0 {
						b.Disks = -1
					}
				}
				out = append(out, b)
				return
			}
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				switch t[k].(type) {
				case []interface{}, map[string]interface{}:
					walk(t[k], depth+1)
				}
			}
		}
	}
	walk(v, 0)
	if out == nil {
		if _, isList := v.([]interface{}); isList {
			return []VMBrief{} // an empty list is an answer
		}
	}
	return out
}

func isNumber(s string) bool {
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}

// SourceVM is what the manager reads of a VM before it touches it.
type SourceVM struct {
	ID        string
	Name      string
	Power     string // "running", "stopped", ... (vm_status)
	OSType    string
	UEFI      bool
	CPUs      int
	MemoryMB  int64
	Storage   string   // cfgstorage: the datastore that holds the VM's configuration
	CDSlot    string   // the CD drive the image goes into ("" = the VM has none)
	CD        string   // what is in that drive now, as the edit call takes it
	Boot      string   // boot order ("cd": disk first, "dc": CD first)
	BootDisk  string   // bootdisk
	MACs      []string // lower case
	Disks     []string // disk slots, in slot order
	DiskBytes int64
	// Settings: every setting the edit call sends back, as HCI reported it
	// (Snapshot). Compared after a change to see whether HCI changed
	// anything else.
	Settings map[string]string
}

// VMInfo reads a VM's configuration and power state (recorded calls).
func (c *Client) VMInfo(vmid string) (*SourceVM, error) {
	cfg, err := c.config(vmid)
	if err != nil {
		return nil, fmt.Errorf("reading the configuration of VM %s: %v", vmid, err)
	}
	st, err := c.Status(vmid)
	if err != nil {
		return nil, fmt.Errorf("reading the power state of VM %s: %v", vmid, err)
	}
	v := sourceVMFrom(vmid, cfg)
	v.Power = st
	return v, nil
}

func sourceVMFrom(vmid string, cfg Config) *SourceVM {
	v := &SourceVM{ID: vmid, Settings: Snapshot(cfg)}
	str := func(k string) string { s, _ := scalar(cfg[k]); return s }
	v.Name, v.OSType, v.Storage, v.Boot, v.BootDisk = str("name"), str("ostype"), str("cfgstorage"), str("boot"), str("bootdisk")
	v.UEFI = cfg.UEFI()
	sockets, _ := strconv.Atoi(str("sockets"))
	cores, _ := strconv.Atoi(str("cores"))
	if sockets < 1 {
		sockets = 1
	}
	v.CPUs = sockets * cores
	v.MemoryMB, _ = strconv.ParseInt(str("memory"), 10, 64)
	var slots []string
	for k := range cfg {
		if isSlot(k, "ide") || isSlot(k, "scsi") || isSlot(k, "virtio") || isSlot(k, "sata") || isSlot(k, "net") {
			slots = append(slots, k)
		}
	}
	sort.Strings(slots)
	for _, k := range slots {
		s, _ := cfg[k].(string)
		if isSlot(k, "net") {
			if i := strings.Index(s, "="); i >= 0 {
				if mac := strings.ToLower(strings.SplitN(s[i+1:], ",", 2)[0]); mac != "" {
					v.MACs = append(v.MACs, mac)
				}
			}
			continue
		}
		if strings.Contains(s, "media=cdrom") {
			// HCI's own CD drive is ide2 (new VMs get it there, disks skip
			// it); any other CD drive is used only when there is no ide2.
			if v.CDSlot == "" || k == "ide2" {
				v.CDSlot, v.CD = k, CDValue(s)
			}
			continue
		}
		if s == "" || strings.HasPrefix(s, "none") {
			continue
		}
		v.Disks = append(v.Disks, k)
		v.DiskBytes += sizeOf(s)
	}
	return v
}

// CDValue is a CD drive's setting as the edit call takes it: the image (or
// "none") and the settings the console sends, without the details HCI adds
// when it reports the drive (the same rule edit applies to every slot).
func CDValue(s string) string {
	parts := strings.Split(s, ",")
	keep := parts[:1]
	for _, p := range parts[1:] {
		if kv := strings.SplitN(p, "=", 2); diskSubKeys[kv[0]] {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, ",")
}

// sizeOf reads "size=60G" (or M, T, a plain number of bytes) from a disk's
// setting; 0 when it has none.
func sizeOf(s string) int64 {
	for _, p := range strings.Split(s, ",") {
		if !strings.HasPrefix(p, "size=") {
			continue
		}
		n := strings.TrimPrefix(p, "size=")
		mul := int64(1)
		switch {
		case strings.HasSuffix(n, "T"):
			mul, n = 1<<40, strings.TrimSuffix(n, "T")
		case strings.HasSuffix(n, "G"):
			mul, n = 1<<30, strings.TrimSuffix(n, "G")
		case strings.HasSuffix(n, "M"):
			mul, n = 1<<20, strings.TrimSuffix(n, "M")
		case strings.HasSuffix(n, "K"):
			mul, n = 1<<10, strings.TrimSuffix(n, "K")
		}
		f, err := strconv.ParseFloat(n, 64)
		if err != nil {
			return 0
		}
		return int64(f * float64(mul))
	}
	return 0
}

// editDefaults are the values edit sends on every save whatever the VM had
// (they come from the console's own save). For a VM hcimig did not create,
// its own values are sent back instead, so nothing but what was asked for
// changes.
var editDefaults = []string{"set_net", "splash_time", "keyboard", "osname", "set_hostname"}

// Snapshot is the part of a configuration hcimig compares before and after
// it changes a VM: every key the edit call sends, the disk, CD and network
// slots, and the values edit would otherwise default. Bookkeeping that
// changes with every save (digest, version) is left out.
func Snapshot(cfg Config) map[string]string {
	out := map[string]string{}
	keep := map[string]bool{}
	for _, k := range editKeys {
		keep[k] = true
	}
	for _, k := range editDefaults {
		keep[k] = true
	}
	delete(keep, "digest")
	delete(keep, "version")
	for k, v := range cfg {
		s, ok := scalar(v)
		if !ok {
			continue
		}
		if keep[k] || isSlot(k, "ide") || isSlot(k, "scsi") || isSlot(k, "virtio") || isSlot(k, "sata") || isSlot(k, "net") {
			out[k] = s
		}
	}
	return out
}

// Differences lists the settings that differ between two snapshots, except
// the keys named in skip: "boot: dc -> cd".
func Differences(before, after map[string]string, skip ...string) []string {
	sk := map[string]bool{}
	for _, k := range skip {
		sk[k] = true
	}
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		if sk[k] || before[k] == after[k] {
			continue
		}
		b, a := before[k], after[k]
		if b == "" {
			b = "(none)"
		}
		if a == "" {
			a = "(none)"
		}
		out = append(out, fmt.Sprintf("%s: %s -> %s", k, b, a))
	}
	sort.Strings(out)
	return out
}

// SetCDAndBoot puts cd into the VM's CD drive slot and sets its boot order,
// with the recorded edit call. The values edit would otherwise default are
// sent back as the VM has them.
func (c *Client) SetCDAndBoot(vmid, slot, cd, boot string) error {
	return c.setCDAndBoot(vmid, slot, cd, boot, nil)
}

// SetCDBootMemory is SetCDAndBoot, and gives the VM memMB of memory in the
// same edit.
func (c *Client) SetCDBootMemory(vmid, slot, cd, boot string, memMB int64) error {
	return c.setCDAndBoot(vmid, slot, cd, boot, map[string]string{"memory": strconv.FormatInt(memMB, 10)})
}

// setCDAndBoot is SetCDAndBoot with more settings named in the same edit.
func (c *Client) setCDAndBoot(vmid, slot, cd, boot string, more map[string]string) error {
	if slot == "" {
		return errors.New("the VM has no CD drive")
	}
	cfg, err := c.config(vmid)
	if err != nil {
		return err
	}
	change := map[string]string{slot: cd, "boot": boot}
	for _, k := range editDefaults {
		if s, ok := scalar(cfg[k]); ok {
			change[k] = s
		}
	}
	for k, v := range more {
		change[k] = v
	}
	return c.edit(vmid, change)
}

// PowerOn starts a VM and waits until HCI says it runs (recorded calls).
func (c *Client) PowerOn(vmid string, timeout time.Duration) error {
	if s, _ := c.Status(vmid); s == "running" {
		return nil
	}
	if err := c.power(vmid, "start"); err != nil {
		return err
	}
	return c.waitStatus(vmid, "running", timeout)
}

// PowerOff stops a VM at once (no shutdown inside the guest) and waits until
// HCI says it is stopped (recorded calls). Only for a VM that runs the
// hcimig boot image, which keeps nothing on its disks.
func (c *Client) PowerOff(vmid string, timeout time.Duration) error {
	if s, _ := c.Status(vmid); s == "stopped" {
		return nil
	}
	if err := c.power(vmid, "stop"); err != nil {
		return err
	}
	return c.waitStatus(vmid, "stopped", timeout)
}

// BootImageOn makes sure the manager's boot image is on a datastore of this
// HCI, uploading it when HCI does not have it (the destination driver's own
// procedure), and returns the CD drive value that starts a VM from it.
// storage names the datastore by id or name ("" = the default choice).
func (c *Client) BootImageOn(storage string, progress func(sent, total int64)) (string, *ImageResult, error) {
	st, err := c.pickStorage(storage)
	if err != nil {
		return "", nil, err
	}
	d := &driver{p: map[string]string{}, c: c, tl: c.tr}
	return d.ensureImage(c, st, true, progress)
}

// ImageFile is the name of the boot image the manager hands out (for the
// record of what was left on a datastore), "" when it has none.
func ImageFile() string {
	site := dest.SiteImage()
	if site == nil {
		return ""
	}
	img, err := site()
	if err != nil {
		return ""
	}
	return img.Name
}

// URL is the address this client talks to.
func (c *Client) URL() string { return c.base }
