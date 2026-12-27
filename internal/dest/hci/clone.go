package hci

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// CloneForTest makes a copy of the new VM for a test start
// (dest.TestCloner), with the call HCI's console makes for "Clone" (lab,
// HCI 6.12.0, 2026-12-06, read from the console and then run from the VM's
// own settings):
//
//	GET  /vapi/json/cluster/vm/generate_vmid          -> the clone's id
//	POST /vapi/json/vapimain/vm/derive_clone  (JSON)   -> a task
//
// clone_param names the VM, the clone (name, id, one copy, clone_type
// "fast": the console's "Instant Full Clone", a VM of its own that does not
// share the original's disk), the datastore and storage policy, and each
// card's network with a new MAC address (map_edit). edit_param is the VM's
// settings as an edit sends them, under the new name: HCI demands memory
// and cfgstorage by name and answered a shorter set with "Internal error".
//
// Seen there: a RUNNING VM is cloned and keeps running; the clone is
// powered off, has its own uuid and MAC, the same CD image, and for a 20 GB
// disk was ready within a minute. The firmware is sent (uefi_bios) and
// read back, as after every edit.
func (d *driver) CloneForTest(vm *dest.VM, name string) (*dest.VM, error) {
	c, err := d.patient()
	if err != nil {
		return nil, err
	}
	sp := d.tl.Step("test.clone", trace.F{"vmid": vm.ID, "name": name})
	cfg, err := c.config(vm.ID)
	if err != nil {
		return nil, sp.End(fmt.Errorf("reading the new VM's settings: %v", err))
	}
	var idr struct {
		ID interface{} `json:"vmid"`
	}
	if err := c.call("GET", "/vapi/json/cluster/vm/generate_vmid", nil, &idr); err != nil {
		return nil, sp.End(fmt.Errorf("asking HCI for the clone's id: %v", err))
	}
	newID, _ := scalar(idr.ID)
	if newID == "" {
		return nil, sp.End(errors.New("HCI gave no id for the clone"))
	}
	body, macs, err := cloneBody(c, cfg, vm.ID, newID, name)
	if err != nil {
		return nil, sp.End(err)
	}
	out := &dest.VM{ID: newID, Name: name, MACs: macs, Cores: vm.Cores, Sockets: vm.Sockets}
	for try := 1; ; try++ {
		var upid string
		if err = c.callJSON("POST", "/vapi/json/vapimain/vm/derive_clone", body, &upid); refused(err) && try == 1 {
			return nil, sp.End(fmt.Errorf("HCI did not take the clone: %v", err))
		}
		if err == nil {
			err = c.task(upid, 2*time.Hour)
		}
		if err == nil || refused(err) && try == 1 {
			break
		}
		// Unanswered: HCI gave the clone's id before, so it is looked for
		// under it, and asked for under it once more when it is not there:
		// there is never a second one.
		if err = c.lostCreation(out, make([]int64, diskCount(cfg)), func() {}, err); err == nil || try == 3 {
			break
		}
		if no, _ := c.gone(newID); !no {
			break
		}
	}
	if err != nil {
		return nil, sp.End(fmt.Errorf("cloning: %w", err))
	}
	after, err := c.config(newID)
	if err != nil {
		return nil, sp.End(fmt.Errorf("the clone was asked for, but HCI does not show it (%v): look for a VM named %q on HCI", err, name))
	}
	if after.UEFI() != cfg.UEFI() {
		// Set right by an edit that carries it (edit reads it back).
		v := "0"
		if cfg.UEFI() {
			v = "1"
		}
		if err := c.edit(newID, map[string]string{"uefi_bios": v}); err != nil {
			c.Recycle(newID)
			return nil, sp.End(fmt.Errorf("the clone did not get the new VM's firmware: %v (the clone was moved to HCI's Recycle Bin)", err))
		}
	}
	// The addresses HCI really gave: the manager knows the clone by them. The card for the
	// copy is where the new VM has its own.
	extra := copySlot(cfg, vm)
	if got := cardMACs(after); len(got) > 0 {
		out.MACs = nil
		for _, k := range netSlots(after) {
			if mac := cardMAC(after[k].(string)); k == extra {
				out.CopyMAC = mac
			} else {
				out.MACs = append(out.MACs, mac)
			}
		}
	}
	sp.EndMsg(nil, fmt.Sprintf("VM %s cloned as %q (VM %s) for a test start; the original is unchanged", vm.ID, name, newID))
	return out, nil
}

// cardMACs: the MAC addresses of a VM's cards, in card order, lower case.
func cardMACs(cfg Config) []string {
	var keys []string
	for k, v := range cfg {
		if _, ok := v.(string); ok && isSlot(k, "net") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		s := cfg[k].(string)
		if i := strings.Index(s, "="); i >= 0 {
			out = append(out, strings.ToLower(strings.SplitN(s[i+1:], ",", 2)[0]))
		}
	}
	return out
}

// cardKeep are the parts of a card's setting the clone call takes (the
// console leaves out what HCI adds when it reports a card, iface_id).
var cardKeep = []string{"peer_device_id", "bridgename", "peer_vlan_group_id", "peer_device_type", "connect", "host_tso",
	"dhcp_reply_flag", "dhcp6_reply_flag", "qos_enable", "ingress_kbps", "egress_kbps", "nic_num_queues"}

// cloneBody builds the clone call from the VM's settings. macs: the new
// addresses asked from HCI for the clone's cards.
func cloneBody(c *Client, cfg Config, vmid, newID, name string) (map[string]interface{}, []string, error) {
	ep := map[string]interface{}{}
	for _, k := range editKeys {
		if k == "digest" {
			continue // the original's; the console does not send it here
		}
		switch cfg[k].(type) {
		case string, float64, bool:
			ep[k] = cfg[k]
		}
	}
	ep["name"] = name
	ep["uefi_bios"] = 0
	if cfg.UEFI() {
		ep["uefi_bios"] = 1
	}
	policyID := ""
	if sp, ok := cfg["storage_policy"].(map[string]interface{}); ok {
		policyID, _ = sp["id"].(string)
	}
	if policyID != "" {
		ep["storage_policy"] = policyID
	}
	storage, _ := cfg["cfgstorage"].(string)
	if storage == "" {
		return nil, nil, errors.New("the new VM's settings do not name its datastore (cfgstorage): cannot clone it")
	}
	dp := map[string]string{}
	var dpl []map[string]string
	var netKeys, slotKeys []string
	for k, v := range cfg {
		if _, ok := v.(string); !ok {
			continue
		}
		switch {
		case isSlot(k, "ide") || isSlot(k, "scsi") || isSlot(k, "virtio") || isSlot(k, "sata"):
			slotKeys = append(slotKeys, k)
		case isSlot(k, "net"):
			netKeys = append(netKeys, k)
		}
	}
	sort.Strings(slotKeys)
	sort.Strings(netKeys)
	for _, k := range slotKeys {
		s := cfg[k].(string)
		parts := strings.Split(s, ",")
		keep := parts[:1]
		for _, p := range parts[1:] {
			if kv := strings.SplitN(p, "=", 2); diskSubKeys[kv[0]] {
				keep = append(keep, p)
			}
		}
		ep[k] = strings.Join(keep, ",")
		if !strings.Contains(s, "media=cdrom") && policyID != "" {
			dp[k] = policyID
			dpl = append(dpl, map[string]string{"ds": k, "policy_id": policyID})
		}
	}
	b, _ := json.Marshal(dp)
	ep["disk_policies"] = string(b)
	if df, ok := cfg["disks_filename"].(map[string]interface{}); ok && len(df) > 0 {
		b, _ := json.Marshal(df)
		ep["disks_filename"] = string(b)
	}
	for k, v := range map[string]interface{}{"set_net": "0", "splash_time": 0, "keyboard": "global", "osname": nil, "set_hostname": 0} {
		ep[k] = v
	}
	var macs []string
	if len(netKeys) > 0 {
		var err error
		if macs, err = c.macs(len(netKeys)); err != nil {
			return nil, nil, fmt.Errorf("generating MAC addresses for the clone: %v", err)
		}
	}
	nets := []map[string]interface{}{}
	cards := map[string]string{}
	var lower []string
	for i, k := range netKeys {
		s := cfg[k].(string)
		eq := strings.Index(s, "=")
		if eq < 0 {
			return nil, nil, fmt.Errorf("the new VM's card %s has a setting this version does not know: cannot clone it", k)
		}
		model := s[:eq]
		kv := map[string]string{}
		for _, p := range strings.Split(s[eq+1:], ",")[1:] {
			if j := strings.Index(p, "="); j > 0 {
				kv[p[:j]] = p[j+1:]
			}
		}
		link := map[string]interface{}{"peer_device_id": kv["peer_device_id"], "peer_device_type": kv["peer_device_type"]}
		if g := kv["peer_vlan_group_id"]; g != "" {
			link["peer_vlan_group_id"] = g
		}
		nets = append(nets, map[string]interface{}{"interface_id": k, "interface_type": model, "link_info": link})
		mac := strings.ToUpper(macs[i])
		lower = append(lower, strings.ToLower(mac))
		tail := []string{}
		for _, x := range cardKeep {
			if v, ok := kv[x]; ok {
				tail = append(tail, x+"="+v)
			}
		}
		cards["ip_"+k] = model + "=" + mac + ",ip=,mask=,gateway=,dns1=,dns2="
		cards["ip6_"+k] = model + "=" + mac + ",ipv6=,prefixlen=,gateway=,dns1=,dns2="
		cards[k] = model + "=" + mac + "," + strings.Join(tail, ",")
	}
	var vmNum interface{} = vmid
	var n json.Number = json.Number(vmid)
	if _, err := n.Int64(); err == nil {
		vmNum = n
	}
	cp := map[string]interface{}{
		"vmid": vmNum, "clonename": name, "clone_amount": 1, "clone_type": "fast", "clone_share_disk": 0,
		"disable_net": 0, "ha_enable": 0, "logo": 0, "net_config": nets, "start": 0,
		"storage": storage, "disk_policies": dpl, "storage_policy": policyID,
		"targetnode": "cluster", "vmtype": "vm", "idnews": []string{newID}, "map_edit": map[string]interface{}{newID: cards},
	}
	if dpl == nil {
		cp["disk_policies"] = []map[string]string{}
	}
	return map[string]interface{}{"clone_param": cp, "edit_param": ep}, lower, nil
}
