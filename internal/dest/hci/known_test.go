package hci

import (
	"net/url"
	"strings"
	"testing"

	"hcimig/internal/dest"
)

// The source is off while a new VM is switched to its own disk. Everything this switch gives
// the VM is one change, and nothing is looked at twice that nobody has changed.
func TestTheSwitchIsOneChangeAndLooksTwice(t *testing.T) {
	quick(t)
	const os, id, mac, copyMAC = "Windows Server 2019 Standard", "7aa01942-eefe-09d5-5fb8-4b7e5c2d92c5", "00:50:56:AA:BB:01", "FE:FC:FE:00:00:99"
	site := func() (*lostSite, dest.BootOptions, func(string) string) {
		s := newLostSite(t, os)
		cfg := s.f.vms[s.vm.ID]
		cfg["uuid"] = "11111111-2222-4333-8444-555555555555"
		cfg["net1"] = "virtio=" + copyMAC + ",bridge=DefaultEdge,connect=on"
		s.vm.CopyMAC = copyMAC
		return s, dest.BootOptions{Start: true, OS: os, Virtio: true, CPUs: 1, MACs: []string{mac}, UUID: id, DiskSerials: []string{"S1", "S2"}},
			func(k string) string { v, _ := cfg[k].(string); return v }
	}
	looks := func(s *lostSite) (n int) {
		for _, c := range s.f.calls {
			if c == "GET /vapi/extjs/cluster/vm/"+s.vm.ID+"/config" {
				n++
			}
		}
		return n
	}
	right := func(s *lostSite, has func(string) string) bool {
		return strings.Contains(has("net0"), "="+mac+",") && serialOf(has("ide0")) == "S1" && serialOf(has("ide1")) == "S2" && has("net1") == "" && s.vm.CopyMAC == "" &&
			s.f.realBus[s.vm.ID] == "yes" && s.f.running[s.vm.ID] && strings.Join(s.vm.DiskSerials, " ") == "S1 S2" &&
			strings.Contains(s.rec.String(), "given the source's MAC addresses (card 1: "+mac+" instead of ") && strings.Contains(s.rec.String(), "the network card for the copy ("+copyMAC+") was taken out")
	}

	s, o, has := site()
	if err := s.d.BootDisk(s.vm, o); err != nil || !right(s, has) || has("uuid") != id || s.vm.GivenUUID != id {
		t.Fatalf("%v\n%+v\n%v\n%s", err, s.vm, s.f.vms[s.vm.ID], s.rec)
	}
	if n := looks(s); len(s.f.edits) != 1 || n != 2 {
		t.Errorf("%d changes and %d looks", len(s.f.edits), n)
	}

	// With nothing but the disk to switch it is the same.
	s, _, _ = site()
	delete(s.f.vms[s.vm.ID], "net1")
	s.vm.CopyMAC = ""
	if err := s.d.BootDisk(s.vm, dest.BootOptions{Start: true, OS: os, Virtio: true, CPUs: 1}); err != nil || s.f.realBus[s.vm.ID] != "yes" || looks(s) != 2 || len(s.f.edits) != 1 {
		t.Errorf("%v, %d changes and %d looks", err, len(s.f.edits), looks(s))
	}

	// HCI refuses one of them: it takes the others by themselves.
	s, o, has = site()
	s.f.failEdit = func(f url.Values) string {
		if f.Get("uuid") == id {
			return "The UUID exists"
		}
		return ""
	}
	if err := s.d.BootDisk(s.vm, o); err != nil || !right(s, has) || has("uuid") == id || s.vm.GivenUUID != "" || !strings.Contains(s.vm.UUIDNote, "The UUID exists") {
		t.Fatalf("%v\n%+v\n%v\n%s", err, s.vm, s.f.vms[s.vm.ID], s.rec)
	}
	if want := "in one with the rest (the source's MAC addresses, its hardware id, its disks' serial numbers, without the network card for the copy): "; !strings.Contains(s.rec.String(), want) {
		t.Errorf("%s", s.rec)
	}
}

// Somebody changes the VM between the look and the change: HCI refuses that, and the change
// is made from what is there now.
func TestAChangeFromSettingsThatSomebodyChangedSince(t *testing.T) {
	quick(t)
	s := newLostSite(t, "Debian GNU/Linux 12")
	cfg := s.f.vms[s.vm.ID]
	cfg["digest"] = "d1"
	c := s.c.Remembering(s.vm.ID)
	if _, err := c.config(s.vm.ID); err != nil {
		t.Fatal(err)
	}
	cfg["digest"], cfg["memory"] = "d2", "4096"
	s.f.failEdit = func(f url.Values) string {
		if f.Get("digest") != "d2" {
			return "The configuration was changed by somebody else"
		}
		return ""
	}
	if err := c.edit(s.vm.ID, map[string]string{"cores": "2"}); err != nil {
		t.Fatal(err)
	}
	if m, _ := scalar(cfg["memory"]); m != "4096" {
		t.Errorf("their change is gone: %v", cfg)
	}
	// Refused for another reason it is asked once, as before.
	s.f.edits = nil
	s.f.failEdit = func(url.Values) string { return "no" }
	if err := c.edit(s.vm.ID, map[string]string{"cores": "4"}); !refused(err) || len(s.f.edits) > 1 {
		t.Errorf("%v, %d changes", err, len(s.f.edits))
	}
	// What a copy of the settings is changed to stays with that copy.
	a, _ := c.config(s.vm.ID)
	a["name"] = "x"
	if b, _ := c.config(s.vm.ID); b["name"] == "x" {
		t.Error("the settings that are kept were changed")
	}
}

// Every look at the VM's power takes HCI 2 s, with the source off. A VM whose boot image has
// just reported in is told to stop at once, and one that was seen to be off is started at
// once. When HCI refuses because the VM is so already, by somebody else, that is no error.
func TestThePowerIsNotAskedForWhenItIsKnown(t *testing.T) {
	quick(t)
	const os = "Windows Server 2019 Standard"
	site := func() (*lostSite, func(string)) {
		s := newLostSite(t, os)
		c, err := sharedClient(s.c.base, "admin", probePass, "", s.c.tr)
		if err != nil {
			t.Fatal(err)
		}
		s.d.c, s.f.calls = c, nil
		return s, func(want string) { // the orders and looks, in turn
			var out []string
			for _, c := range s.f.calls {
				for _, k := range []string{"vm_status", "status/stop", "status/start"} {
					if strings.HasSuffix(c, "/"+k) {
						out = append(out, strings.TrimPrefix(k, "status/"))
					}
				}
			}
			s.f.calls = nil
			if got := strings.Join(out, " "); got != want {
				t.Errorf("HCI was asked %q, want %q", got, want)
			}
		}
	}
	s, asked := site()
	if err := s.d.BootDisk(s.vm, dest.BootOptions{Runs: true, OS: os, Virtio: true, CPUs: 1}); err != nil {
		t.Fatal(err)
	}
	asked("stop vm_status")
	if err := s.d.Start(s.vm); err != nil || !s.f.running[s.vm.ID] {
		t.Fatalf("the start: %v", err)
	}
	asked("start vm_status")
	if err := s.d.Start(s.vm); err != nil || s.f.starts != 1 {
		t.Errorf("a second start: %v, %d orders", err, s.f.starts)
	}
	asked("vm_status")

	// Not known to run: looked at first, and not told to stop when it is off.
	s, asked = site()
	delete(s.f.running, s.vm.ID)
	if err := s.d.BootDisk(s.vm, dest.BootOptions{OS: os, Virtio: true, CPUs: 1}); err != nil {
		t.Fatal(err)
	}
	asked("vm_status")

	// Somebody was quicker, and HCI refuses.
	s, asked = site()
	delete(s.f.running, s.vm.ID)
	s.f.failStop = "the VM is not running"
	if err := s.d.BootDisk(s.vm, dest.BootOptions{Runs: true, OS: os, Virtio: true, CPUs: 1}); err != nil {
		t.Fatalf("it was off already: %v", err)
	}
	asked("stop vm_status")
	s.d.c.sawPower(s.vm.ID, "stopped", "")
	s.f.running, s.f.failStart = map[string]bool{s.vm.ID: true}, "the VM is running"
	if err := s.d.Start(s.vm); err != nil {
		t.Errorf("it was started already: %v", err)
	}
	asked("start vm_status")
	delete(s.f.running, s.vm.ID)
	if err := s.d.Start(s.vm); err == nil {
		t.Error("HCI refused the start of a VM that is off, and nothing was said")
	}
}

// What a release of HCI names of a VM that hcimig does not know stands in the record, by
// name and once, not the values.
func TestSettingsThatHcimigDoesNotKnowAreNamedOnce(t *testing.T) {
	quick(t)
	s := newLostSite(t, "Windows Server 2019 Standard")
	settingsTold.Delete(s.c.base)
	s.f.vms[s.vm.ID]["high_performance_disks"] = "ide0,ide4"
	s.f.vms[s.vm.ID]["zz_new"] = "a-value"
	for i := 0; i < 3; i++ {
		if _, err := s.c.configNow(s.vm.ID); err != nil {
			t.Fatal(err)
		}
	}
	l := s.rec.String()
	if n := strings.Count(l, "names settings of a VM that hcimig does not send back: "); n != 1 || !strings.Contains(l, "high_performance_disks") || !strings.Contains(l, "zz_new") ||
		strings.Contains(l, "a-value") || strings.Contains(l, "cfgstorage") {
		t.Fatalf("%d times: %s", n, l)
	}
}
