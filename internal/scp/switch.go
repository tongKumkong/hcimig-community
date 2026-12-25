package scp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// HCIName is the VM's name on the HCI cluster. Seen on SCP 6.12 only: a VM
// made through SCP (CreateServer) is called "<name>_acmp-<last 4 hex
// digits of its SCP id>" on HCI, while SCP shows the plain name; a VM made
// on HCI (hcimig's usual route) keeps its name in both. SCP's record does
// not say which route made a VM, so the caller says it.
func (s Server) HCIName(madeThroughSCP bool) string {
	if !madeThroughSCP {
		return s.Name
	}
	hexID := strings.ToLower(strings.ReplaceAll(s.ID, "-", ""))
	if len(hexID) < 4 {
		return s.Name
	}
	return s.Name + "_acmp-" + hexID[len(hexID)-4:]
}

// SwitchOptions tune SwitchToDisk.
type SwitchOptions struct {
	// KeepIDE leaves the disks on IDE (no use_virtio, no use_vblk), for a
	// guest without VirtIO drivers.
	KeepIDE bool
	// Display: the display adapter ("" = as it is, but Cirrus on UEFI);
	// DisplaySet: a person chose it, so it also replaces one set in SCP.
	Display    string
	DisplaySet bool

	cdFirst bool // SwitchToCD
}

// SwitchToCD takes the boot order of SwitchToDisk back, for a stopped VM that is
// to start from the boot image again: the same edit with the CD drive first and
// the disks on VirtIO. It empties the drives too: the image goes in after it
// (SetCDImage).
func (c *Client) SwitchToCD(ctx context.Context, serverID string) (string, error) {
	return c.SwitchToDisk(ctx, serverID, SwitchOptions{cdFirst: true})
}

// SwitchToDisk makes a stopped VM made through SCP boot from its own disk,
// as it was run on SCP 6.12: one PUT /janus/20210725/servers/{id} with
//   - disks: each disk exactly as GET /janus/20220725/servers/{id} returns
//     it, minus "storage_name" (refused as an extra argument), with
//     use_virtio 1. Everything else is kept: without storage_policy SCP
//     re-rated the disk into another storage class and failed on that
//     class's quota; with is_old_disk 1 it demands storage_file.
//   - cdroms: each drive by id alone, which empties it.
//   - advance_param: boot disk first, boot_disk the first disk, use_vblk 1
//     (use_virtio on the disk alone left HCI's use_vblk "no"); for a UEFI
//     VM with the Cirrus display adapter, graphic_type "std" (see
//     switchBody).
//
// On HCI the VM then matches one hcimig cut over itself (boot "cd",
// bootdisk ide0, ide2 none, use_vblk yes). Returns SCP's task text, which
// lists every change. Refuses a VM that is not stopped.
func (c *Client) SwitchToDisk(ctx context.Context, serverID string, opt SwitchOptions) (string, error) {
	if serverID == "" {
		return "", errors.New("scp: SwitchToDisk needs the VM id")
	}
	// Read the record loosely: fields this package does not know must go
	// back to SCP unchanged.
	var raw map[string]json.RawMessage
	if err := c.call(ctx, http.MethodGet, "/janus/20220725/servers/"+url.PathEscape(serverID), nil, nil, &raw); err != nil {
		return "", err
	}
	var st struct {
		Name       str `json:"name"`
		Status     str `json:"status"`
		PowerState str `json:"power_state"`
	}
	b, _ := json.Marshal(raw)
	json.Unmarshal(b, &st)
	if st.Status != "stopped" && st.PowerState != "off" {
		return "", fmt.Errorf("VM %q is %s: shut it down before its boot order is changed", string(st.Name), orText(string(st.Status), string(st.PowerState)))
	}
	body, err := switchBody(raw, opt)
	if err != nil {
		return "", fmt.Errorf("VM %q: %v", string(st.Name), err)
	}
	before := biosType(raw)
	var desc string
	for try := 1; ; try++ {
		desc, err = c.runOnce(ctx, http.MethodPut, "/janus/20210725/servers/"+url.PathEscape(serverID), body, &proof{still: c.editStill(), look: func(ctx context.Context) (bool, string, error) {
			return c.switchShown(ctx, serverID, opt)
		}})
		if !Unanswered(err) {
			break
		}
		// SCP did not answer, or no longer shows the task it started. The
		// VM's own record says whether the edit was made: it is watched for
		// as long as the task was asked for, and the edit (the same one, so
		// nothing is changed twice) is sent once more when it does not show.
		lost := &TaskLostError{ID: "(no id)", Err: err}
		errors.As(err, &lost)
		seen, what, rerr := c.switchSeen(ctx, serverID, opt)
		if seen {
			desc, err = fmt.Sprintf("SCP could not show the record of its own task %s, and the VM's record shows the change (%s).", lost.ID, what), nil
			c.tr.Event(trace.Warn, "api.scp", fmt.Sprintf("SCP lost the record of task %s (%v); the VM's record shows the edit was made (%s): carried on", lost.ID, lost.Err, what),
				trace.F{"task": lost.ID, "server": serverID, "try": try})
			break
		}
		if rerr != nil {
			what = "its record could not be read: " + rerr.Error()
		}
		if try >= 2 {
			err = fmt.Errorf("%w. The VM's record does not show the change after two tries (%s): look at the VM in SCP before trying again", err, what)
			break
		}
		c.tr.Event(trace.Warn, "api.scp", fmt.Sprintf("SCP lost the record of task %s (%v) and the VM's record does not show the edit (%s): sent once more", lost.ID, lost.Err, what),
			trace.F{"task": lost.ID, "server": serverID, "try": try})
	}
	if err != nil || before == "" {
		// The record names no firmware: whether this edit keeps a UEFI VM
		// UEFI is not known (on HCI an edit without uefi_bios made the VM
		// BIOS without a word). Not run on SCP: the HCI route is the one
		// offered, and there the HCI driver reads the firmware back.
		return desc, err
	}
	// Read back: the firmware must be what it was (round 11, K).
	var after map[string]json.RawMessage
	if err := c.call(ctx, http.MethodGet, "/janus/20220725/servers/"+url.PathEscape(serverID), nil, nil, &after); err != nil {
		return desc, fmt.Errorf("VM %q: its boot order was changed, but its firmware could not be read back (%v): check on SCP that it is still %s before starting it", string(st.Name), err, before)
	}
	if now := biosType(after); !strings.EqualFold(now, before) {
		return desc, fmt.Errorf("VM %q: the change of its boot order changed its firmware from %s to %s: set it back to %s on SCP before starting it", string(st.Name), before, orText(now, "none"), before)
	}
	if recordTPM(raw["advance_param"]) == "2.0" && recordTPM(after["advance_param"]) == "none" {
		c.tr.Event(trace.Warn, "api.scp", fmt.Sprintf("VM %q: its record said it has a TPM before its boot order was changed and says it has none after it: switch its TPM 2.0 on again on SCP before starting it", string(st.Name)),
			trace.F{"server": serverID})
	}
	return desc, nil
}

// switchSeen reads the VM's record until it shows the edit of SwitchToDisk
// (no CD drive holds an image; the boot order, where the record names
// one, is disk first) or taskUnread has passed. what: the state last read,
// in words.
func (c *Client) switchSeen(ctx context.Context, serverID string, opt SwitchOptions) (seen bool, what string, err error) {
	deadline := time.Now().Add(c.taskUnread())
	for {
		if seen, what, err = c.switchShown(ctx, serverID, opt); seen {
			return true, what, nil
		}
		if time.Now().After(deadline) {
			return false, what, err
		}
		if serr := sleep(ctx, c.pollEvery); serr != nil {
			return false, what, serr
		}
	}
}

// switchShown reads the VM's record once for the edit of SwitchToDisk.
func (c *Client) switchShown(ctx context.Context, serverID string, opt SwitchOptions) (seen bool, what string, err error) {
	var raw map[string]json.RawMessage
	if err := c.call(ctx, http.MethodGet, "/janus/20220725/servers/"+url.PathEscape(serverID), nil, nil, &raw); err != nil {
		return false, "", err
	}
	seen, what = switchedIn(raw, opt)
	return seen, what, nil
}

// switchedIn: does a server record show the edit of SwitchToDisk? A field that
// the record does not have says nothing.
func switchedIn(raw map[string]json.RawMessage, opt SwitchOptions) (bool, string) {
	var drives []struct {
		ID       str `json:"id"`
		ImageID  str `json:"image_id"`
		Location str `json:"location"`
	}
	json.Unmarshal(raw["cdroms"], &drives)
	var adv struct {
		Order str             `json:"boot_order"`
		VBlk  json.RawMessage `json:"use_vblk"`
	}
	json.Unmarshal(raw["advance_param"], &adv)
	var disks []struct {
		VirtIO json.RawMessage `json:"use_virtio"`
	}
	json.Unmarshal(raw["disks"], &disks)
	bus := len(adv.VBlk) == 0 || truthy(adv.VBlk) != opt.KeepIDE
	for _, d := range disks {
		bus = bus && (len(d.VirtIO) == 0 || truthy(d.VirtIO) != opt.KeepIDE)
	}
	var full []string
	for _, d := range drives {
		if d.ImageID != "" || d.Location != "" {
			full = append(full, string(d.ID))
		}
	}
	var parts []string
	if adv.Order != "" {
		parts = append(parts, fmt.Sprintf("boot order %q", string(adv.Order)))
	}
	if len(full) == 0 {
		parts = append(parts, "no CD drive holds an image")
	} else {
		parts = append(parts, "an image still in "+strings.Join(full, ", "))
	}
	if !bus {
		parts = append(parts, "the disks still on their old bus")
	}
	ok := len(full) == 0 && bus && (adv.Order == "" || string(adv.Order) == bootOrder(opt.cdFirst))
	return ok, strings.Join(parts, ", ")
}

// biosType: advance_param.bios.bios_type of a server record ("" when the
// record does not say).
func biosType(raw map[string]json.RawMessage) string {
	var adv struct {
		BIOS struct {
			Type string `json:"bios_type"`
		} `json:"bios"`
	}
	json.Unmarshal(raw["advance_param"], &adv)
	return adv.BIOS.Type
}

// The display adapters of a VM as SCP's server record and edit name them
// (advance_param.graphic_type).
const (
	displayCirrus = "cirrus"
	displayStd    = "std"
)

// switchBody builds the edit of SwitchToDisk from the record as read.
func switchBody(raw map[string]json.RawMessage, opt SwitchOptions) (map[string]interface{}, error) {
	var disks []map[string]json.RawMessage
	if err := json.Unmarshal(raw["disks"], &disks); err != nil || len(disks) == 0 {
		return nil, errors.New("SCP lists no disk for it: there is nothing to boot from")
	}
	var first string
	out := make([]map[string]json.RawMessage, 0, len(disks))
	for _, d := range disks {
		delete(d, "storage_name")
		if opt.KeepIDE {
			d["use_virtio"] = json.RawMessage("0") // a disk made VirtIO goes back to IDE
		} else {
			d["use_virtio"] = json.RawMessage("1")
		}
		if _, ok := d["is_old_disk"]; !ok {
			d["is_old_disk"] = json.RawMessage("1") // the document asks it for a disk that exists
		}
		var id string
		json.Unmarshal(d["id"], &id)
		if id == "" {
			return nil, errors.New("a disk has no id in SCP's record")
		}
		if first == "" {
			first = id
		}
		out = append(out, d)
	}
	// Each CD drive by id alone empties it. With no drive listed, the one
	// SCP makes (ide2).
	var drives []struct {
		ID string `json:"id"`
	}
	json.Unmarshal(raw["cdroms"], &drives)
	cdroms := []map[string]string{}
	for _, d := range drives {
		if d.ID != "" {
			cdroms = append(cdroms, map[string]string{"id": d.ID})
		}
	}
	if len(cdroms) == 0 {
		cdroms = append(cdroms, map[string]string{"id": cdromID})
	}
	adv := map[string]interface{}{"boot_order": bootOrder(opt.cdFirst), "boot_disk": first}
	// The firmware goes back as it was read: an edit of advance_param
	// without it may make a UEFI VM BIOS (as HCI's edit does).
	var was map[string]json.RawMessage
	if json.Unmarshal(raw["advance_param"], &was) == nil && len(was["bios"]) > 0 {
		adv["bios"] = was["bios"]
	}
	// No TPM field is sent: SCP keeps a VM's TPM through this edit (seen
	// on SCP 6.12, a stopped VM with advance_param.tpm 1). Which name the
	// edit would take is not known. SwitchToDisk says when the record read
	// back shows it lost.
	// A UEFI VM with the Cirrus display adapter gets Standard VGA. With
	// Cirrus the platform's UEFI firmware leaves a system no usable memory
	// below 1 MB: a migrated Debian 12 stayed in its boot loader ("cannot
	// allocate real mode pages"), on HCI 2026-12-06 and on a VM made
	// through SCP 2026-12-07; that VM got past it with this value and
	// nothing else changed (SCP's task: Graphics Card "Cirrus GPU" ->
	// "standard VGA GPU"). An adapter somebody chose (neither of the two)
	// is left alone, and so is a record that names none.
	if strings.EqualFold(biosType(raw), "UEFI") {
		var g string
		json.Unmarshal(was["graphic_type"], &g)
		if strings.EqualFold(g, displayCirrus) {
			adv["graphic_type"] = displayStd
		}
	}
	if opt.Display != "" {
		var g string
		json.Unmarshal(was["graphic_type"], &g)
		if opt.DisplaySet || g == "" || strings.EqualFold(g, displayCirrus) || strings.EqualFold(g, displayStd) {
			adv["graphic_type"] = opt.Display
		}
	}
	if opt.KeepIDE {
		adv["use_vblk"] = 0
	} else {
		adv["use_vblk"] = 1
	}
	body := map[string]interface{}{"disks": out, "cdroms": cdroms, "advance_param": adv}
	if switchBodyHook != nil {
		switchBodyHook(body)
	}
	return body, nil
}

// switchBodyHook: tests only (an SCP that drops a field).
var switchBodyHook func(map[string]interface{})
