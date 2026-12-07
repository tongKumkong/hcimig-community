package scp

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// SCP's boot-order letters are the reverse of HCI's: pinned here.
func TestBootOrderLetters(t *testing.T) {
	if bootOrder(true) != "cd" || bootOrder(false) != "dc" {
		t.Fatalf("CD first %q, disk first %q", bootOrder(true), bootOrder(false))
	}
	b, err := ServerSpec{Name: "x", PoolID: poolA, StorageTagID: tagFast, Cores: 1, MemoryMB: 1, Disks: []DiskSpec{{SizeMB: 2048}}, ImageID: "i", DiskFirst: true}.createBody()
	if err != nil || b["advance_param"].(map[string]interface{})["boot_order"] != "dc" {
		t.Fatalf("disk first: %v %v", b, err)
	}
}

const acmpID = "0000beef-0000-4000-8000-00000000ab12"

func TestSwitchToDisk(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	desc, err := c.SwitchToDisk(cx, acmpID, SwitchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(desc, `Boot order: "dc"`) {
		t.Fatalf("task text %q", desc)
	}
	var sent struct {
		Disks  []map[string]interface{} `json:"disks"`
		CDROMs []map[string]interface{} `json:"cdroms"`
		Adv    map[string]interface{}   `json:"advance_param"`
	}
	json.Unmarshal(f.bodies["PUT /janus/20210725/servers/"+acmpID], &sent)
	d := sent.Disks[0]
	if _, has := d["storage_name"]; has {
		t.Fatal("storage_name was sent")
	}
	if d["use_virtio"] != 1.0 || d["storage_policy"] != "policy-3x" || d["storage_file"] == nil || d["storage_id"] != "store-1" ||
		d["is_old_disk"] != 1.0 || d["size_mb"] != 20480.0 || d["preallocate"] != "off" {
		t.Fatalf("disk %v", d)
	}
	if ff, _ := d["future_field"].(map[string]interface{}); ff["kept"] != true {
		t.Fatalf("an unknown field was lost: %v", d)
	}
	if len(sent.CDROMs) != 1 || len(sent.CDROMs[0]) != 1 || sent.CDROMs[0]["id"] != "ide2" {
		t.Fatalf("cdroms %v", sent.CDROMs)
	}
	if sent.Adv["boot_order"] != "dc" || sent.Adv["boot_disk"] != "ide0" || sent.Adv["use_vblk"] != 1.0 || len(sent.Adv) != 3 {
		t.Fatalf("advance_param %v", sent.Adv)
	}
	if f.server(acmpID)["_cdrom"] != "" {
		t.Fatal("the drive was not emptied")
	}

	// A guest without VirtIO drivers stays on IDE.
	if _, err := c.SwitchToDisk(cx, acmpID, SwitchOptions{KeepIDE: true}); err != nil {
		t.Fatal(err)
	}
	sent.Disks, sent.Adv = nil, nil
	json.Unmarshal(f.bodies["PUT /janus/20210725/servers/"+acmpID], &sent)
	// Said explicitly: a VM made with VirtIO disks (the SCP route) goes back to IDE.
	if sent.Adv["use_vblk"] != 0.0 || sent.Adv["boot_order"] != "dc" {
		t.Fatalf("IDE advance_param %v", sent.Adv)
	}
	for _, d := range sent.Disks {
		if d["use_virtio"] != 0.0 {
			t.Fatalf("IDE disk %v", d)
		}
	}

	// A running VM is refused before anything is sent.
	f.mu.Lock()
	f.server(acmpID)["status"], f.server(acmpID)["power_state"] = "running", "on"
	f.mu.Unlock()
	puts := len(f.callsMatching("PUT "))
	if _, err := c.SwitchToDisk(cx, acmpID, SwitchOptions{}); err == nil || !strings.Contains(err.Error(), "is running: shut it down") {
		t.Fatalf("running: %v", err)
	}
	if len(f.callsMatching("PUT ")) != puts {
		t.Fatal("an edit was sent for a running VM")
	}
}

// K: the firmware a UEFI VM has goes back in the edit and is read back.
func TestSwitchToDiskKeepsUEFI(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	f.mu.Lock()
	f.server(acmpID)["advance_param"] = map[string]interface{}{"bios": map[string]interface{}{"bios_type": "UEFI"}, "boot_order": "cd"}
	f.mu.Unlock()
	if _, err := c.SwitchToDisk(cx, acmpID, SwitchOptions{}); err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Adv map[string]interface{} `json:"advance_param"`
	}
	json.Unmarshal(f.bodies["PUT /janus/20210725/servers/"+acmpID], &sent)
	if b, _ := sent.Adv["bios"].(map[string]interface{}); b["bios_type"] != "UEFI" {
		t.Fatalf("the firmware was not sent back: %v", sent.Adv)
	}
	if _, has := sent.Adv["graphic_type"]; has {
		t.Fatalf("a record that names no display adapter: none is sent: %v", sent.Adv)
	}
	// An SCP that drops it anyway: refused before anyone starts the VM.
	b := switchBodyHook
	switchBodyHook = func(m map[string]interface{}) { delete(m["advance_param"].(map[string]interface{}), "bios") }
	defer func() { switchBodyHook = b }()
	f.mu.Lock()
	f.server(acmpID)["advance_param"] = map[string]interface{}{"bios": map[string]interface{}{"bios_type": "UEFI"}}
	f.mu.Unlock()
	if _, err := c.SwitchToDisk(cx, acmpID, SwitchOptions{}); err == nil || !strings.Contains(err.Error(), "changed its firmware from UEFI") {
		t.Fatalf("dropped firmware: %v", err)
	}
}

// A UEFI VM made with the Cirrus display adapter gets Standard VGA in the
// edit that switches it to its own disk (the lab, 2026-12-07: a migrated
// Debian 12 on a VM made through SCP stayed in its boot loader with Cirrus
// and got past it with "std"). A BIOS VM keeps Cirrus; an adapter somebody
// chose is left alone.
func TestSwitchBodyDisplayAdapter(t *testing.T) {
	disks := json.RawMessage(`[{"id":"ide0","size_mb":10240,"storage_file":"f","storage_policy":"p"}]`)
	for _, c := range []struct {
		bios, graphic string
		want          interface{}
	}{{"UEFI", "cirrus", "std"}, {"uefi", "CIRRUS", "std"}, {"UEFI", "std", nil}, {"UEFI", "qxl", nil}, {"UEFI", "", nil},
		{"SeaBIOS", "cirrus", nil}, {"", "cirrus", nil}} {
		adv := map[string]interface{}{"graphic_type": c.graphic}
		if c.bios != "" {
			adv["bios"] = map[string]interface{}{"bios_type": c.bios}
		}
		b, _ := json.Marshal(adv)
		body, err := switchBody(map[string]json.RawMessage{"disks": disks, "advance_param": b}, SwitchOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got := body["advance_param"].(map[string]interface{})["graphic_type"]
		if got != c.want {
			t.Errorf("firmware %q with display %q: graphic_type sent = %v, want %v", c.bios, c.graphic, got, c.want)
		}
	}
}

func TestSwitchBodyWithoutDrivesOrDisks(t *testing.T) {
	raw := map[string]json.RawMessage{"disks": json.RawMessage(`[{"id":"ide1","size_mb":10240,"storage_file":"f","storage_policy":"p"}]`)}
	b, err := switchBody(raw, SwitchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cd := b["cdroms"].([]map[string]string); len(cd) != 1 || cd[0]["id"] != "ide2" {
		t.Fatalf("cdroms %v", cd)
	}
	if b["advance_param"].(map[string]interface{})["boot_disk"] != "ide1" {
		t.Fatalf("boot disk %v", b)
	}
	if _, err := switchBody(map[string]json.RawMessage{}, SwitchOptions{}); err == nil {
		t.Fatal("no disks accepted")
	}
}

func TestHCIName(t *testing.T) {
	s := Server{ID: acmpID, Name: "web-01"}
	if got := s.HCIName(true); got != "web-01_acmp-ab12" {
		t.Fatal(got)
	}
	if got := s.HCIName(false); got != "web-01" {
		t.Fatal(got)
	}
}

// SCP 6.12.0 on the lab (2026-12-05) answered "task log not found" for the
// task of the edit that switches a VM to its disk, for longer than a task
// is asked for. The VM's own record then says whether the edit was made.
func TestSwitchToDiskWhenSCPLosesItsTask(t *testing.T) {
	taskUnreadForTest, transientUnit = 60*time.Millisecond, 5*time.Millisecond
	defer func() { taskUnreadForTest, transientUnit = 0, time.Second }()

	// The edit was made, only its task cannot be read: carried on, said.
	f := newFakeSCP(t)
	c := f.client(t)
	f.mu.Lock()
	f.loseEdits = 1
	f.mu.Unlock()
	desc, err := c.SwitchToDisk(ctx(t), acmpID, SwitchOptions{})
	if err != nil {
		t.Fatalf("an edit that was made: %v", err)
	}
	if !strings.Contains(desc, "could not show the record of its own task") || !strings.Contains(desc, `boot order "dc"`) || !strings.Contains(desc, "no CD drive holds an image") {
		t.Fatalf("text %q", desc)
	}
	if n := len(f.callsMatching("PUT /janus/20210725/servers/" + acmpID)); n != 1 {
		t.Fatalf("%d edits sent, want 1: an edit the record shows is not sent again", n)
	}

	// The edit was not made the first time: sent once more, and that one counts.
	f = newFakeSCP(t)
	c = f.client(t)
	f.mu.Lock()
	f.dropEdits = 1
	f.mu.Unlock()
	desc, err = c.SwitchToDisk(ctx(t), acmpID, SwitchOptions{})
	if err != nil || !strings.Contains(desc, `Boot order: "dc"`) {
		t.Fatalf("second try: %q, %v", desc, err)
	}
	if n := len(f.callsMatching("PUT /janus/20210725/servers/" + acmpID)); n != 2 {
		t.Fatalf("%d edits sent, want 2", n)
	}
	if f.server(acmpID)["_cdrom"] != "" {
		t.Fatal("the drive was not emptied")
	}

	// Never made: an error that says what the VM's record shows, after two tries and no more.
	f = newFakeSCP(t)
	c = f.client(t)
	f.mu.Lock()
	f.dropEdits = 5
	f.mu.Unlock()
	_, err = c.SwitchToDisk(ctx(t), acmpID, SwitchOptions{})
	var lost *TaskLostError
	if err == nil || !errors.As(err, &lost) && !strings.Contains(err.Error(), "following SCP task") {
		t.Fatalf("never made: %v", err)
	}
	if !strings.Contains(err.Error(), "does not show the change after two tries") || !strings.Contains(err.Error(), "an image still in ide2") {
		t.Fatalf("error text: %v", err)
	}
	if n := len(f.callsMatching("PUT /janus/20210725/servers/" + acmpID)); n != 2 {
		t.Fatalf("%d edits sent, want 2", n)
	}
}

func TestSwitchedIn(t *testing.T) {
	for _, c := range []struct {
		rec  string
		ok   bool
		want string
	}{
		{`{"cdroms":[{"id":"ide2"}],"advance_param":{"boot_order":"dc"}}`, true, `boot order "dc", no CD drive holds an image`},
		{`{"cdroms":[{"id":"ide2","image_id":"","location":""}]}`, true, "no CD drive holds an image"},
		{`{"cdroms":[{"id":"ide2","location":"store:iso/hcimig-site.iso"},{"id":"ide3"}],"advance_param":{"boot_order":"dc"}}`, false, "an image still in ide2"},
		{`{"cdroms":[{"id":"ide2"}],"advance_param":{"boot_order":"cd"}}`, false, `boot order "cd"`},
	} {
		var raw map[string]json.RawMessage
		json.Unmarshal([]byte(c.rec), &raw)
		ok, what := switchedIn(raw)
		if ok != c.ok || !strings.Contains(what, c.want) {
			t.Errorf("%s: %v %q", c.rec, ok, what)
		}
	}
}
