package hci

import (
	"net/url"
	"strings"
	"testing"

	"hcimig/internal/dest"
)

// HCI gives the new VM the hardware id of its source while it is off, at the switch to its
// own disk. Restarted from the boot image it has its own again: the source is on. A
// refusal stops nothing and is said.
func TestTheNewVMGetsTheHardwareIDAtTheSwitchAndGivesItBack(t *testing.T) {
	quick(t)
	const os, id = "Debian GNU/Linux 12", "7aa01942-eefe-09d5-5fb8-4b7e5c2d92c5"
	s := newLostSite(t, os)
	s.f.isos, s.d.p["iso"] = []string{"custom.iso"}, "custom.iso"
	has := func() string {
		s.f.mu.Lock()
		defer s.f.mu.Unlock()
		v, _ := s.f.vms[s.vm.ID]["uuid"].(string)
		return v
	}
	s.f.vms[s.vm.ID]["uuid"] = "11111111-2222-4333-8444-555555555555"
	own := has()
	o := dest.BootOptions{Start: true, OS: os, Virtio: true, CPUs: 1}
	if err := s.d.BootDisk(s.vm, o); err != nil || has() != own || s.vm.GivenUUID != "" || s.vm.OwnUUID != "" {
		t.Fatalf("not asked for: %v, it has %s, %+v", err, has(), s.vm)
	}
	o.UUID = id
	for i := 0; i < 2; i++ { // a cutover that is tried again changes nothing more
		if err := s.d.BootDisk(s.vm, o); err != nil || has() != id || s.vm.GivenUUID != id || s.vm.OwnUUID != own || s.vm.UUIDNote != "" || !s.f.running[s.vm.ID] {
			t.Fatalf("%v, it has %s, %+v", err, has(), s.vm)
		}
	}
	if v := s.f.vms[s.vm.ID]["use_vblk"]; v != "yes" {
		t.Errorf("its disk went to %v", v)
	}
	// Tried again with a source that stays on: not one id for two running machines. HCI may
	// refuse that too; then the VM is known to have it still.
	o.UUID = ""
	s.f.failEdit = func(f url.Values) string {
		if f.Get("uuid") == own {
			return "The task was refused"
		}
		return ""
	}
	if err := s.d.BootDisk(s.vm, o); err != nil || has() != id || s.vm.GivenUUID != id || s.vm.UUIDNote != "" {
		t.Fatalf("its own is refused: %v, it has %s, %+v", err, has(), s.vm)
	}
	s.f.failEdit = nil
	if err := s.d.BootDisk(s.vm, o); err != nil || has() != own || s.vm.GivenUUID != "" {
		t.Fatalf("with the source on: %v, it has %s, %+v", err, has(), s.vm)
	}
	o.UUID = id
	if err := s.d.BootDisk(s.vm, o); err != nil || has() != id || s.vm.GivenUUID != id || s.vm.OwnUUID != own {
		t.Fatalf("and again with it off: %v, it has %s, %+v", err, has(), s.vm)
	}
	if err := s.d.Reimage(s.vm); err != nil || has() != own || s.vm.GivenUUID != "" {
		t.Fatalf("on the boot image again: %v, it has %s, %+v", err, has(), s.vm)
	}
	for name, no := range map[string]func(url.Values) string{
		"refused": func(f url.Values) string {
			if f.Get("uuid") == id {
				return "The UUID exists"
			}
			return ""
		},
		"not taken": func(f url.Values) string {
			if f.Get("uuid") == id {
				f.Set("uuid", own)
			}
			return ""
		},
	} {
		s.f.failEdit = no
		if err := s.d.BootDisk(s.vm, o); err != nil || has() != own || s.vm.GivenUUID != "" || !strings.HasPrefix(s.vm.UUIDNote, "HCI did not give the new VM the hardware id of its source (") || !s.f.running[s.vm.ID] {
			t.Errorf("%s: %v, it has %s, %+v", name, err, has(), s.vm)
		}
	}
	if !s.d.GivesHardwareID() {
		t.Error("HCI gives it at the switch")
	}
}

// The disks get the serial numbers of the source's disks at the same switch, whether the
// source is off or not, and HCI's own again on the boot image. Nothing else of a disk's
// line changes, and a refusal stops nothing.
func TestTheDisksGetTheSerialNumbersOfTheSourceAtTheSwitch(t *testing.T) {
	quick(t)
	const os = "Debian GNU/Linux 12"
	s := newLostSite(t, os)
	s.f.isos, s.d.p["iso"] = []string{"custom.iso"}, "custom.iso"
	line := func(slot string) string {
		s.f.mu.Lock()
		defer s.f.mu.Unlock()
		v, _ := s.f.vms[s.vm.ID][slot].(string)
		return v
	}
	s.f.vms[s.vm.ID]["ide1"] = strings.Replace(line("ide0"), "disk-1", "disk-2", 1)
	was := []string{line("ide0"), line("ide1")}
	o := dest.BootOptions{Start: true, OS: os, Virtio: true, CPUs: 1, DiskSerials: []string{"WD-WCC4E0123456", ""}}
	for i := 0; i < 2; i++ {
		if err := s.d.BootDisk(s.vm, o); err != nil || serialOf(line("ide0")) != "WD-WCC4E0123456" || serialOf(line("ide1")) != "" ||
			len(s.vm.DiskSerials) != 2 || s.vm.DiskSerials[0] != "WD-WCC4E0123456" || s.vm.DiskSerials[1] != "" || !s.f.running[s.vm.ID] {
			t.Fatalf("%v, its disks: %s; %s; %+v", err, line("ide0"), line("ide1"), s.vm)
		}
	}
	if got := strings.Replace(line("ide0"), ",serial=WD-WCC4E0123456", "", 1); got != was[0] || line("ide1") != was[1] {
		t.Errorf("something else changed:\n%s\n%s\nit was\n%s\n%s", got, line("ide1"), was[0], was[1])
	}
	if v := s.f.vms[s.vm.ID]["use_vblk"]; v != "yes" {
		t.Errorf("its disk went to %v", v)
	}
	if err := s.d.Reimage(s.vm); err != nil || serialOf(line("ide0")) != "" || s.vm.DiskSerials != nil {
		t.Fatalf("on the boot image again: %v, %s, %+v", err, line("ide0"), s.vm)
	}
	for name, no := range map[string]func(url.Values) string{
		"refused": func(f url.Values) string {
			if strings.Contains(f.Get("ide0"), "serial=") {
				return "Parameter verification failed"
			}
			return ""
		},
		"not taken": func(f url.Values) string {
			f.Set("ide0", strings.Replace(f.Get("ide0"), ",serial=WD-WCC4E0123456", "", 1))
			return ""
		},
	} {
		s.f.failEdit = no
		if err := s.d.BootDisk(s.vm, o); err != nil || serialOf(line("ide0")) != "" || s.vm.DiskSerials != nil || !s.f.running[s.vm.ID] {
			t.Errorf("%s: %v, %s, %+v", name, err, line("ide0"), s.vm)
		}
	}
}

func TestTheSerialNumberInTheLineOfADisk(t *testing.T) {
	const told = ",id=0a1b,path=/disks/x.qcow2,serial=not-a-setting,size=1073741824"
	for line, want := range map[string]string{
		"":                                       "",
		"none,media=cdrom":                       "",
		"store:disk.qcow2,format=qcow2" + told:   "",
		"store:disk.qcow2,serial=A1,cache=none":  "A1",
		"store:disk.qcow2,cache=none,serial=A.2": "A.2",
	} {
		if got := serialOf(line); got != want {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
	cfg := Config{"ide0": "store:d1.qcow2,format=qcow2,serial=OLD,aio=native,cache_size=256" + told, "ide1": "store:d2.qcow2,serial=SAME", "ide2": "none,media=cdrom"}
	got := serialLines(cfg, []string{"NEW", "SAME", "NONE"}) // there is no third disk
	if len(got) != 1 || got["ide0"] != "store:d1.qcow2,format=qcow2,aio=native,cache_size=256,size=1073741824,serial=NEW" {
		t.Errorf("%v", got)
	}
	if got = serialLines(cfg, make([]string, 2)); len(got) != 2 || strings.Contains(got["ide0"]+got["ide1"], "serial=") {
		t.Errorf("without: %v", got)
	}
}
