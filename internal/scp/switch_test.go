package scp

import (
	"context"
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
	said := ""
	_, err := c.SwitchToDisk(Telling(ctx(t), func(m string) { said += m }), acmpID, SwitchOptions{})
	if err != nil {
		t.Fatalf("an edit that was made: %v", err)
	}
	if !strings.Contains(said, "could not show the record of its own task") || !strings.Contains(said, `boot order "dc"`) || !strings.Contains(said, "no CD drive holds an image") {
		t.Fatalf("text %q", said)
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
	desc, err := c.SwitchToDisk(ctx(t), acmpID, SwitchOptions{})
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
		{`{"cdroms":[{"id":"ide2"}],"advance_param":{"boot_order":"dc","use_vblk":1},"disks":[{"id":"ide0","use_virtio":"1"}]}`, true, "no CD drive holds an image"},
		{`{"cdroms":[{"id":"ide2"}],"advance_param":{"boot_order":"dc","use_vblk":0},"disks":[{"id":"ide0","use_virtio":1}]}`, true, "no CD drive holds an image"}, // a Windows
		{`{"cdroms":[{"id":"ide2"}],"advance_param":{"boot_order":"dc","use_vblk":1},"disks":[{"id":"ide0","use_virtio":0}]}`, false, "the disks still on their old bus"},
		{`{"cdroms":[{"id":"ide2"}],"advance_param":{"boot_order":"dc"},"disks":[{"id":"ide0","use_virtio":1},{"id":"ide1","use_virtio":0}]}`, false, "the disks still on their old bus"},
		{`{"cdroms":[{"id":"ide2"}],"advance_param":{"boot_order":"dc"}}`, true, `boot order "dc", no CD drive holds an image`},
		{`{"cdroms":[{"id":"ide2","image_id":"","location":""}]}`, true, "no CD drive holds an image"},
		{`{"cdroms":[{"id":"ide2","location":"store:iso/hcimig-site.iso"},{"id":"ide3"}],"advance_param":{"boot_order":"dc"}}`, false, "an image still in ide2"},
		{`{"cdroms":[{"id":"ide2"}],"advance_param":{"boot_order":"cd"}}`, false, `boot order "cd"`},
	} {
		var raw map[string]json.RawMessage
		json.Unmarshal([]byte(c.rec), &raw)
		ok, what := switchedIn(raw, SwitchOptions{})
		if ok != c.ok || !strings.Contains(what, c.want) {
			t.Errorf("%s: %v %q", c.rec, ok, what)
		}
	}
}

// A task that stays as it is: what SCP shows of the thing itself ends the wait,
// two looks in a row; a task that failed counts at once; and the words say how
// long it was really waited for.
func TestFollowLooksAtTheThingItself(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	f.mu.Lock()
	f.tasks["stays"], f.tasks["fails"] = &fakeTask{status: "waiting"}, &fakeTask{status: "failure", desc: "no room on any node"}
	f.mu.Unlock()
	ts := taskStill
	taskStill = 20 * time.Millisecond
	defer func() { taskStill = ts }()
	for _, k := range []struct {
		looks string // y: shown, n: not, e: not read; the last one repeats
		want  int
	}{{"yy", 2}, {"nyny", 5}, {"yey", 4}, {"nnyy", 4}} {
		n := 0
		_, err := c.follow(ctx(t), "stays", &proof{look: func(context.Context) (bool, string, error) {
			i := n
			if n++; i >= len(k.looks) {
				i = len(k.looks) - 1
			}
			if k.looks[i] == 'e' {
				return false, "", errors.New("not read")
			}
			return k.looks[i] == 'y', "a look", nil
		}})
		if err != nil || n != k.want {
			t.Errorf("%s: %v after %d looks, want %d", k.looks, err, n, k.want)
		}
	}
	looked := false
	yes := &proof{look: func(context.Context) (bool, string, error) { looked = true; return true, "", nil }}
	var failed *TaskError
	if _, err := c.follow(ctx(t), "fails", yes); !errors.As(err, &failed) || looked {
		t.Errorf("a failed task: %v, looked %v", err, looked)
	}

	var said []string
	no := &proof{look: func(context.Context) (bool, string, error) { return false, "SCP shows the VM as running", nil }}
	short, cancel := context.WithTimeout(Telling(ctx(t), func(m string) { said = append(said, m) }), 200*time.Millisecond)
	defer cancel()
	_, err := c.follow(short, "stays", no)
	if err == nil || !strings.Contains(err.Error(), `still says "waiting" after 0s (SCP shows the VM as running)`) {
		t.Errorf("the words of the limit: %v", err)
	}
	if len(said) < 2 || len(said) > 4 || !strings.Contains(said[0], `has said "waiting" for`) || !strings.Contains(said[0], "SCP shows the VM as running") {
		t.Errorf("said while waiting: %q", said)
	}
	var still *TaskStillError
	if _, err := c.follow(Optional(ctx(t), 30*time.Millisecond), "stays", no); !errors.As(err, &still) || Unanswered(err) {
		t.Errorf("an order that can be done without: %v", err)
	}
}

// The task of a VM with large disks has more time than others.
func TestATaskOfLargeDisksHasMoreTime(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	c.taskTimeout = 30 * time.Millisecond
	set := func(status string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.tasks["disks"] = &fakeTask{status: status}
	}
	set("doing")
	if _, err := c.Wait(ctx(t), "disks"); err == nil || !strings.Contains(err.Error(), "still says") {
		t.Fatalf("without more time: %v", err)
	}
	time.AfterFunc(5*c.taskTimeout, func() { set("finish") })
	if _, err := c.Wait(Longer(ctx(t), time.Minute), "disks"); err != nil {
		t.Errorf("with more time: %v", err)
	}
}

// An order that can be done without, at an SCP so slow that one look takes longer
// than its task is waited for: a look that shows the order carried out is followed
// by the second one. Only a look that does not show it ends the wait.
func TestFollowDoesNotEndOnALookThatShowsIt(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	f.mu.Lock()
	f.tasks["stays"] = &fakeTask{status: "waiting"}
	f.mu.Unlock()
	const wait = 500 * time.Millisecond
	for looks, done := range map[string]bool{"nyy": true, "nyn": false, "nn": false} {
		n := 0
		_, err := c.follow(Optional(ctx(t), wait), "stays", &proof{look: func(context.Context) (bool, string, error) {
			n++
			if n == 2 {
				time.Sleep(wait + wait/10)
			}
			return n <= len(looks) && looks[n-1] == 'y', "a look", nil
		}})
		var still *TaskStillError
		if n != len(looks) || done && err != nil || !done && !errors.As(err, &still) {
			t.Errorf("%s: %v after %d looks", looks, err, n)
		}
	}
}
