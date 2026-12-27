package hci

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"hcimig/internal/dest"
)

// lookSite is an HCI with a new VM that is cut over and runs from its own disk.
func lookSite(t *testing.T, os string, virtio bool) *lostSite {
	t.Helper()
	quick(t)
	s := newLostSite(t, os)
	s.f.isos, s.d.p["iso"] = []string{"hcimig-site-0123456789.iso"}, "hcimig-site-0123456789.iso"
	if err := s.d.BootDisk(s.vm, dest.BootOptions{Start: true, OS: os, Virtio: virtio, CPUs: 1}); err != nil {
		t.Fatal(err)
	}
	s.f.calls, s.f.edits, s.f.starts = nil, nil, 0
	return s
}

func (s *lostSite) has(k string) string {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	v, _ := s.f.vms[s.vm.ID][k].(string)
	return v
}

func (s *lostSite) on() bool { s.f.mu.Lock(); defer s.f.mu.Unlock(); return s.f.running[s.vm.ID] }

func (s *lostSite) count(call string) (n int) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	for _, c := range s.f.calls {
		if strings.HasSuffix(c, call) {
			n++
		}
	}
	return n
}

// kept: what a look never changes.
func (s *lostSite) kept() string {
	var out []string
	for _, k := range []string{"ostype", "cores", "sockets", "graphic_type", "net0", "ide0", "ide1", "uefi_bios", "memory", "boot", "ide2"} {
		out = append(out, k+"="+s.has(k))
	}
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return strings.Join(append(out, "bus="+s.f.realBus[s.vm.ID]), " ")
}

const winVirtio = "Windows Server 2019"

// A look and its end: the VM starts from the image, and then has everything that it had.
// A Windows without HCI's tools keeps its VirtIO disks although HCI shows them as "no".
func TestLookIntoAVM(t *testing.T) {
	for _, c := range []struct {
		name, os string
		virtio   bool
		mod      func(s *lostSite)
		off      bool
		bus      string // the disks are on VirtIO in truth
	}{
		{"a Windows without tools", winVirtio, true, nil, false, "yes"},
		{"a Windows on IDE", winVirtio, false, nil, false, "no"},
		{"a Linux", "Debian GNU/Linux 12", true, nil, false, "yes"},
		{"another image in the drive", "Debian GNU/Linux 12", true, func(s *lostSite) { s.f.vms[s.vm.ID]["ide2"] = "store-1:iso/tools.iso,media=cdrom" }, false, "yes"},
		{"it is off", winVirtio, true, func(s *lostSite) { delete(s.f.running, s.vm.ID) }, true, "yes"},
		{"little memory", "Debian GNU/Linux 12", true, func(s *lostSite) { s.f.vms[s.vm.ID]["memory"] = "1024" }, false, "yes"},
		{"a person put its disks on IDE", winVirtio, true, func(s *lostSite) { s.f.realBus[s.vm.ID] = "no" }, false, "no"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := lookSite(t, c.os, c.virtio)
			if c.mod != nil {
				c.mod(s)
			}
			before := s.kept()
			was, err := s.d.LookReady(s.vm, dest.LookWas{OS: c.os, Virtio: c.virtio})
			if err != nil || was.On == c.off || was.Drive != "ide2" || len(was.MACs) != 1 {
				t.Fatalf("what it has: %+v %v", was, err)
			}
			if len(s.f.edits) != 0 || s.count("/status/stop")+s.count("/status/start") != 0 {
				t.Fatalf("the VM was changed before the look: %v", s.f.calls)
			}
			if err := s.d.LookStart(s.vm, was); err != nil {
				t.Fatal(err)
			}
			if !s.on() || !strings.Contains(s.has("ide2"), "hcimig-site-0123456789.iso") || s.has("boot") != "dc" || s.f.realBus[s.vm.ID] != c.bus {
				t.Fatalf("on the image: running %v, %s", s.on(), s.kept())
			}
			if m := s.has("memory"); c.name == "little memory" && m != "2048" || c.name != "little memory" && m != "2048" && m != "4096" {
				t.Fatalf("its memory: %s", m)
			}
			own, err := s.d.LookEnd(s.vm, was, dest.LookBack{Start: was.On})
			if err != nil || own || s.on() == c.off {
				t.Fatalf("the end: %v %v, running %v", own, err, s.on())
			}
			if got := s.kept(); got != before {
				t.Fatalf("the VM is not what it was:\n was %s\n is  %s", before, got)
			}
		})
	}
}

// A VM that runs its own system is never powered off; one whose image was heard is, also
// when somebody emptied its drive.
func TestLookEndOfAVMThatRunsItsOwnSystem(t *testing.T) {
	for _, c := range []struct {
		name string
		mod  func(s *lostSite)
		end  dest.LookBack
		own  bool
	}{
		{"its own system reported", nil, dest.LookBack{Start: true, Runs: true}, true},
		{"its tools came up", func(s *lostSite) { s.f.vms[s.vm.ID]["vtool_installed"] = "1" }, dest.LookBack{Start: true}, true},
		{"somebody took the image out and started it", func(s *lostSite) { s.f.vms[s.vm.ID]["ide2"] = emptyCD }, dest.LookBack{Start: true}, true},
		{"somebody let it start from its disk", func(s *lostSite) { s.f.vms[s.vm.ID]["boot"] = "cd" }, dest.LookBack{Start: true}, true},
		{"the image runs, and its drive is empty", func(s *lostSite) { s.f.vms[s.vm.ID]["ide2"] = emptyCD }, dest.LookBack{Start: true, Image: true}, false},
		{"the image was never heard", nil, dest.LookBack{Start: true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := lookSite(t, winVirtio, true)
			was, err := s.d.LookReady(s.vm, dest.LookWas{OS: winVirtio, Virtio: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.d.LookStart(s.vm, was); err != nil {
				t.Fatal(err)
			}
			if c.mod != nil {
				c.mod(s)
			}
			s.f.calls = nil
			own, err := s.d.LookEnd(s.vm, was, c.end)
			if err != nil || own != c.own || !s.on() {
				t.Fatalf("own %v, %v, running %v", own, err, s.on())
			}
			if stops := s.count("/status/stop"); (stops == 0) != c.own {
				t.Fatalf("powered off %d times", stops)
			}
			if strings.Contains(s.has("ide2"), "hcimig-") || s.has("boot") != "cd" || s.f.realBus[s.vm.ID] != "yes" {
				t.Fatalf("its next start: %s", s.kept())
			}
		})
	}
}

// Whatever call fails, or is carried out without an answer: the end of the look, called
// until it says that it is done, leaves a VM that runs from its own disk as it was.
func TestLookEndsWhateverFails(t *testing.T) {
	probe := lookSite(t, winVirtio, true)
	was, _ := probe.d.LookReady(probe.vm, dest.LookWas{OS: winVirtio, Virtio: true})
	if err := probe.d.LookStart(probe.vm, was); err != nil {
		t.Fatal(err)
	}
	calls := len(probe.f.calls)
	for _, how := range []string{"denied", "cut", "done-cut", "done-502"} {
		for from := 0; from < calls; from += 3 {
			s := lookSite(t, winVirtio, true)
			before := s.kept()
			was, err := s.d.LookReady(s.vm, dest.LookWas{OS: winVirtio, Virtio: true})
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			s.f.lose = func(_, _ string) string {
				if n++; n > from && n <= from+4 {
					return how
				}
				return ""
			}
			started := s.d.LookStart(s.vm, was)
			s.f.lose = nil
			own, err := false, errors.New("not tried")
			for i := 0; i < 3 && err != nil; i++ {
				own, err = s.d.LookEnd(s.vm, was, dest.LookBack{Start: true})
			}
			if err != nil || !s.on() || s.kept() != before {
				t.Fatalf("%s from call %d on (the start said %v): %v %v, running %v\n was %s\n is  %s", how, from, started, own, err, s.on(), before, s.kept())
			}
		}
	}
}

// What was in the drive is gone from HCI: the drive stays empty, and the VM starts. An
// image that stays in the drive although HCI took the change: not started, said, tried
// again. A VM that was deleted: said as such by every call.
func TestLookEndWhenHCIRefuses(t *testing.T) {
	s := lookSite(t, "Debian GNU/Linux 12", true)
	s.f.vms[s.vm.ID]["ide2"] = "store-1:iso/gone.iso,media=cdrom"
	was, err := s.d.LookReady(s.vm, dest.LookWas{Virtio: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.d.LookStart(s.vm, was); err != nil {
		t.Fatal(err)
	}
	s.f.failEdit = func(f url.Values) string {
		if strings.Contains(f.Get("ide2"), "gone.iso") {
			return "The ISO file does not exist"
		}
		return ""
	}
	if _, err := s.d.LookEnd(s.vm, was, dest.LookBack{Start: true}); err != nil || !s.on() || s.has("ide2") != emptyCD {
		t.Fatalf("%v, running %v, %s", err, s.on(), s.kept())
	}
	s.f.failEdit = nil

	if err := s.d.LookStart(s.vm, was); err != nil {
		t.Fatal(err)
	}
	s.f.stickyCD = 1
	if _, err := s.d.LookEnd(s.vm, was, dest.LookBack{Start: true}); err == nil || !strings.Contains(err.Error(), "still in the VM's CD drive") || s.on() {
		t.Fatalf("an image that stays: %v, running %v", err, s.on())
	}
	if _, err := s.d.LookEnd(s.vm, was, dest.LookBack{Start: true}); err != nil || !s.on() {
		t.Fatalf("the second time: %v, running %v", err, s.on())
	}

	delete(s.f.vms, s.vm.ID)
	_, e1 := s.d.LookReady(s.vm, was)
	e2 := s.d.LookStart(s.vm, was)
	_, e3 := s.d.LookEnd(s.vm, was, dest.LookBack{Start: true})
	for i, err := range []error{e1, e2, e3} {
		if !errors.Is(err, dest.ErrVMGone) {
			t.Errorf("call %d of a VM that was deleted: %v", i+1, err)
		}
	}
}
