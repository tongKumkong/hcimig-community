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

	"hcimig/internal/askonce"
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
		return nil, fmt.Errorf("listing the VMs of this HCI: %w", err)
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
	// BusUnknown: an edit may move disks of this VM from VirtIO to IDE. It is a
	// Windows without HCI's tools, and HCI does not tell what its disks are on
	// (disksOn), or some are on VirtIO and some on IDE (BusBoth). An edit gives
	// them all the same, and HCI refuses VirtIO for a disk on IDE until its tools
	// are in the system (the lab, 2026-12-07; see BootDisk).
	BusUnknown, BusBoth bool
	// Settings: every setting the edit call sends back, as HCI reported it
	// (Snapshot). Compared after a change to see whether anything else is
	// different (Differences).
	Settings map[string]string
}

// VMGone: HCI's answer to a question about a VM it does not have (deleted,
// or in its Recycle Bin): "VM (<id>) does not exist." (read on the lab HCI).
func VMGone(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "does not exist")
}

// VMInfo reads a VM's configuration and power state (recorded calls).
func (c *Client) VMInfo(vmid string) (*SourceVM, error) {
	v, err := c.VMSettings(vmid)
	if err != nil {
		return nil, err
	}
	if v.Power, err = c.Status(vmid); err != nil {
		return nil, fmt.Errorf("reading the power state of VM %s: %v", vmid, err)
	}
	return v, nil
}

// VMSettings is VMInfo without the power state; it asks HCI nothing when this client knows
// the configuration (Remembering).
func (c *Client) VMSettings(vmid string) (*SourceVM, error) {
	cfg, err := c.config(vmid)
	if err != nil {
		return nil, fmt.Errorf("reading the configuration of VM %s: %v", vmid, err)
	}
	return sourceVMFrom(vmid, cfg), nil
}

// What the disks of a VM are on (disksOn).
const (
	onVirtIO = "virtio"
	onIDE    = "ide"
	onBoth   = "both"
)

// disksOn: what the VM's disks are on, "" where HCI does not tell. Its "Support VirtIO"
// (use_vblk) tells it, but for a Windows without HCI's tools it reads "no" whatever they are
// on. The settings also list the disks on VirtIO by their slots, as
// "high_performance_disks: ide0,ide1"; the list was compared with the running VMs of the lab
// (HCI 6.12, 2026-12-27). An HCI without that list says nothing of such a Windows.
func (cfg Config) disksOn() string {
	disks, on := 0, 0
	list, listed := cfg["high_performance_disks"]
	fast := slotNames(list)
	for k, v := range cfg {
		s, _ := v.(string)
		if !isSlot(k, "ide") && !isSlot(k, "scsi") && !isSlot(k, "virtio") && !isSlot(k, "sata") || s == "" || strings.HasPrefix(s, "none") || strings.Contains(s, "media=cdrom") {
			continue
		}
		if disks++; fast[k] {
			on++
		}
	}
	shown, told := scalar(cfg["use_vblk"])
	gt, _ := scalar(cfg["ostype"])
	switch {
	case listed && disks > 0 && on == disks:
		return onVirtIO
	case listed && on > 0:
		return onBoth
	case shown == "yes":
		return onVirtIO
	case listed || !told || !strings.HasPrefix(gt, "w") || toolsIn(cfg):
		return onIDE
	}
	return ""
}

// DisksOn is what the disks were on by a Snapshot: "virtio", "ide", "both", "" = not told.
func DisksOn(settings map[string]string) string {
	cfg := make(Config, len(settings))
	for k, v := range settings {
		cfg[k] = v
	}
	return cfg.disksOn()
}

// slotNames takes a list of slots in any of the forms in which HCI gives lists.
func slotNames(v interface{}) map[string]bool {
	out := map[string]bool{}
	add := func(s string) {
		for _, k := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' }) {
			out[k] = true
		}
	}
	switch x := v.(type) {
	case string:
		add(x)
	case []interface{}:
		for _, e := range x {
			if s, ok := e.(string); ok {
				add(s)
			}
		}
	case map[string]interface{}:
		for k, e := range x {
			if s, _ := scalar(e); s != "" && s != "0" && s != "no" {
				out[k] = true
			}
		}
	}
	return out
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
	on := cfg.disksOn()
	v.BusBoth = on == onBoth && strings.HasPrefix(v.OSType, "w") && !toolsIn(cfg)
	v.BusUnknown = on == "" || v.BusBoth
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
	if list, ok := cfg["high_performance_disks"]; ok { // not sent back, but it shows that a disk was moved
		var on []string
		for k := range slotNames(list) {
			on = append(on, k)
		}
		sort.Strings(on)
		out["high_performance_disks"] = strings.Join(on, ",")
	}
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

// lineOwn: the parts of a disk's or a card's line in which HCI says what it
// knows itself: where the disk lies, its state, since when it is there, the
// card's port. Nobody sets them there, and they change by themselves.
var lineOwn = map[string]bool{"id": true, "type": true, "path": true, "storage_id": true, "storagename": true, "name": true, "state": true,
	"ownership": true, "create_time": true, "volume_type": true, "iface_id": true, "peer_device_type": true}

// settingWords: what the consoles of HCI and SCP call a setting whose own
// name says little.
var settingWords = map[string]string{"aio": "async I/O mode", "forecast": "read cache", "storage_policy_id": "storage policy", "bridgename": "network",
	"use_vblk": "Support VirtIO", "high_performance_disks": "disks on VirtIO", "ostype": "guest type", "graphic_type": "display adapter", "cfgstorage": "datastore", "tpm_enabled": "TPM 2.0"}

func settingWord(k string) string {
	if w := settingWords[k]; w != "" {
		return w
	}
	return strings.ReplaceAll(k, "_", " ")
}

// lineParts takes a disk's or a card's line apart: its first part (a disk's
// file, a card's model and MAC address), and the others by name, with the
// names in their order.
func lineParts(s string) (first string, names []string, part map[string]string) {
	parts := strings.Split(s, ",")
	part = map[string]string{}
	for _, p := range parts[1:] {
		if kv := strings.SplitN(p, "=", 2); len(kv) == 2 {
			names, part[kv[0]] = append(names, kv[0]), kv[1]
		}
	}
	return parts[0], names, part
}

// Differences says in words which settings differ between two snapshots,
// except the keys named in skip: "boot: dc -> cd", "disk ide0: async I/O mode
// native -> not set". What was not there before and is there now is HCI's:
// it writes out what it leaves at the default when it saves a VM.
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
		b, a := before[k], after[k]
		if sk[k] || b == a {
			continue
		}
		if isSlot(k, "ide") || isSlot(k, "scsi") || isSlot(k, "virtio") || isSlot(k, "sata") || isSlot(k, "net") {
			if d := lineDifferences(k, b, a); d != "" {
				out = append(out, d)
			}
			continue
		}
		if b == "" {
			continue
		}
		if a == "" {
			a = "not set"
		}
		out = append(out, fmt.Sprintf("%s: %s -> %s", settingWord(k), b, a))
	}
	sort.Strings(out)
	return out
}

// lineDifferences compares the line of a disk, a CD drive or a card before
// and after, part by part; "" when nothing differs that somebody set.
func lineDifferences(slot, before, after string) string {
	kind := "disk"
	switch {
	case isSlot(slot, "net"):
		kind = "network card"
	case strings.Contains(before+after, "media=cdrom"):
		kind = "CD drive"
	}
	bFirst, names, b := lineParts(before)
	aFirst, _, a := lineParts(after)
	var out []string
	differ := func(what, was, is string) { out = append(out, fmt.Sprintf("%s %s -> %s", what, was, is)) }
	if kind == "network card" && before != "" && after != "" {
		card := func(s string) (model, mac string) {
			kv := strings.SplitN(s+"=", "=", 3)
			return kv[0], kv[1]
		}
		bModel, bMAC := card(bFirst)
		aModel, aMAC := card(aFirst)
		if bModel != aModel {
			differ("model", bModel, aModel)
		}
		if !strings.EqualFold(bMAC, aMAC) {
			differ("MAC address", bMAC, aMAC)
		}
	} else {
		// A disk is known by its id: its file is another one after each
		// snapshot that is made in HCI.
		same := bFirst == aFirst
		if b["id"] != "" && a["id"] != "" {
			same = b["id"] == a["id"]
		}
		if !same {
			there := func(s string) string {
				if s == "" {
					return "not there"
				}
				return s
			}
			return fmt.Sprintf("%s %s: %s -> %s", kind, slot, there(bFirst), there(aFirst))
		}
		if kind == "CD drive" {
			return ""
		}
	}
	for _, n := range names {
		was, is := b[n], a[n]
		if n == "size" && is != "" {
			gb := func(line string) string { return fmt.Sprintf("%g GB", float64(sizeOf(line))/(1<<30)) }
			was, is = gb(before), gb(after) // "40G" and "42949672960" are one size
		}
		if lineOwn[n] || was == is {
			continue
		}
		if is == "" {
			is = "not set"
		}
		differ(settingWord(n), was, is)
	}
	if len(out) == 0 {
		return ""
	}
	return fmt.Sprintf("%s %s: %s", kind, slot, strings.Join(out, ", "))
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
	return c.turn(vmid, "start", "running", "stopped", timeout)
}

// PowerOff stops a VM at once (no shutdown inside the guest) and waits until
// HCI says it is stopped (recorded calls). Only for a VM that runs the
// hcimig boot image, which keeps nothing on its disks.
func (c *Client) PowerOff(vmid string, timeout time.Duration) error {
	return c.turn(vmid, "stop", "stopped", "running", timeout)
}

// BootImageOn makes sure the manager's boot image is on a datastore of this
// HCI, uploading it when HCI does not have it (the destination driver's own
// procedure), and returns the CD drive value that starts a VM from it.
// storage names the datastore by id or name ("" = the default choice).
func (c *Client) BootImageOn(storage string, progress func(sent, total int64)) (string, *ImageResult, error) {
	// The next VM of an order for many is off and waits for this: the lists serve all of them.
	c, began := c.sharing(askonce.Lists), time.Now()
	st, err := c.pickStorage(storage)
	if err != nil && !silent(err) && c.oldLists("", began) {
		st, err = c.pickStorage(storage)
	}
	if err != nil {
		return "", nil, err
	}
	d := &driver{p: map[string]string{}, c: c, tl: c.tr}
	ref, res, err := d.ensureImage(c, st, true, progress)
	if err != nil {
		c.oldLists(pathImages, time.Now())
	}
	return ref, res, err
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
