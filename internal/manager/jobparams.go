package manager

// A job's params: the few settings a caller may give one machine. They are
// laid over the destination's settings when its driver is built, so a key
// outside this list could change where the manager signs in (connection,
// url, thumbprint, user_env, ...) or what it boots (iso): those belong to
// the destination and only an admin changes them there.

import (
	"fmt"
	"sort"
	"strings"
)

// jobParamKeys are the keys the manager and the drivers read from a job's
// params (manager.go, forecast.go, trust.go, jobsettings.go; hci and scp
// drivers for the placement keys). targetParams sets storage and networks.
var jobParamKeys = map[string]bool{
	"virtio": true, "disk_bus": true, "nic_model": true, "guest_tools": true, "restore_ip": true,
	"change_record": true, "catch_up": true, "shutdown_order": true,
	"storage": true, "storage_policy": true, "network": true, "networks": true, "preallocate": true, "cpu": true,
	"drop_dead_shadow_storage": true, "adapt": true, "firmware": true, "nutanix_pd": true,
}

// jobFixKeys are the switches of the adaptation a job may turn: each one
// leaves a part of it out ("0") or asks for it ("1"). They go to the new
// VM's adaptation with the cutover as they are (finalize.sh, opt). The
// docs have named them since the adaptation got them; from the release
// that listed a job's settings (jobParamKeys) to this one the manager
// refused them, because they were missing here.
var jobFixKeys = map[string]bool{
	"fix_linux": true, "fix_windows": true, "fix_names": true, "fix_uefi": true, "fix_rebuild_ramdisk": true, "fix_linkdelay": true,
	"fix_disks_online": true,
}

// checkJobParams refuses a key a job may not set, with what to do instead.
func checkJobParams(p map[string]string) error {
	var keys []string
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if jobFixKeys[k] {
			if p[k] != "0" && p[k] != "1" {
				return fmt.Errorf("a job's setting %q is 0 (leave this part of the adaptation out) or 1, not %q", k, p[k])
			}
			continue
		}
		if k == "drop_dead_shadow_storage" && p[k] != "off" && p[k] != "on" {
			return fmt.Errorf("a job's setting %q is off (the unread stores of the source's shadow copies stay on the new VM as files of zeros) or on (the default: they are deleted at the first start when Windows lists no shadow copy), not %q", k, p[k])
		}
		if k == "adapt" && p[k] != "off" && p[k] != "on" {
			return fmt.Errorf("a job's setting %q is off (the copied system is left as it is on the destination: no driver, ramdisk, name, network or tools change) or on (it is adapted, also on a destination that is a physical machine), not %q; without it the system is adapted, except on a destination that is a physical machine", k, p[k])
		}
		if k == "nutanix_pd" && p[k] != "auto" && p[k] != "existing" && p[k] != "off" {
			return fmt.Errorf("a job's setting %q is auto (the default, a Nutanix VM: changes are tracked through a protection domain hcimig adds on the cluster for a VM in none, and removes when the migration ends; a VM already in one compares the whole disk), existing (as auto, and a VM already in a protection domain gets hcimig's own local snapshots in that domain) or off (no protection domain: every copy compares the whole disk), not %q", k, p[k])
		}
		if k == "firmware" && p[k] != "bios" && p[k] != "uefi" {
			return fmt.Errorf("a job's setting %q is bios or uefi (for a source that is a disk image file, where the firmware is only read off the partition table), not %q", k, p[k])
		}
		if k == "nic_model" && p[k] != "virtio" && p[k] != "e1000" && p[k] != "rtl8139" {
			return fmt.Errorf("a job's setting %q is virtio, e1000 or rtl8139 (the model of the new VM's network cards, while it copies and after the cutover), not %q; without it the cards are VirtIO while the VM copies and, after the cutover, VirtIO when the migrated system carries the driver, else e1000", k, p[k])
		}
		if jobParamKeys[k] {
			continue
		}
		switch k {
		case "connection", "url", "thumbprint", "user", "pass", "user_env", "pass_env", "iso", "iso_unlisted",
			"pool", "pool_name", "group", "group_name", "image", "image_name":
			return fmt.Errorf("a job may not set %q: it is a setting of the destination; change it on the destination (admin) or pick another destination", k)
		}
		if strings.HasPrefix(k, "_") {
			return fmt.Errorf("a job may not set %q: keys starting with _ are the manager's own", k)
		}
		return fmt.Errorf("a job has no setting %q; the settings a job may have are %s", k, strings.Join(jobParamList(), ", "))
	}
	return nil
}

func jobParamList() []string {
	var out []string
	for k := range jobParamKeys {
		out = append(out, k)
	}
	for k := range jobFixKeys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
