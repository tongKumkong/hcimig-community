package scpdest

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/scp/scptest"
)

const (
	lookWin = "Microsoft Windows Server 2019 Standard"
	lookDeb = "Debian GNU/Linux 12"
)

// lookRig is an SCP with a new VM that is cut over and runs from its own disk.
func lookRig(t *testing.T, os string, virtio bool) (*Driver, *scptest.Fake, *dest.VM) {
	t.Helper()
	quickLost(t)
	d, f := newDriver(t, nil)
	vm, err := d.Create(&dest.VMSpec{Name: "r", CPUs: 1, MemoryMB: 2048, Firmware: "uefi", DiskMB: []int64{2048}, DiskBus: "virtio", OS: os, NICs: []dest.NICSpec{{Connect: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.BootDisk(vm, dest.BootOptions{Start: true, Virtio: virtio, OS: os, MACs: []string{"00:50:56:aa:bb:cc"}}); err != nil {
		t.Fatal(err)
	}
	return d, f, vm
}

// kept: what a look gives back.
func kept(f *scptest.Fake, id string) string {
	rec := f.Record(id)
	b, _ := json.Marshal([]interface{}{rec["advance_param"], rec["disks"], rec["os_type"], rec["networks"], rec["cores"], cdsOf(rec)["ide2"]})
	return string(b)
}

func stops(f *scptest.Fake, before int) (n int) {
	for _, c := range f.Calls("")[before:] {
		if strings.HasSuffix(strings.SplitN(c, "?", 2)[0], "/stop") {
			n++
		}
	}
	return n
}

// A look and its end: the VM starts from the image with the network card that it has, and
// then has its own disk, its guest type and everything else that it had.
func TestLookIntoAVM(t *testing.T) {
	for _, c := range []struct {
		name, os string
		virtio   bool
		off      bool
	}{
		{"a Windows", lookWin, true, false},
		{"a Windows on IDE", lookWin, false, false},
		{"a Linux", lookDeb, true, false},
		{"it is off", lookDeb, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, f, vm := lookRig(t, c.os, c.virtio)
			if c.off {
				if err := d.Stop(vm); err != nil {
					t.Fatal(err)
				}
			}
			before, calls := kept(f, vm.ID), len(f.Calls("PUT"))+len(f.Calls("POST"))
			was, err := d.LookReady(vm, dest.LookWas{OS: c.os, Virtio: c.virtio})
			if err != nil || was.On == c.off || was.Virtio != c.virtio || len(was.MACs) != 1 || was.MACs[0] != "00:50:56:aa:bb:cc" {
				t.Fatalf("what it has: %+v %v", was, err)
			}
			if n := len(f.Calls("PUT")) + len(f.Calls("POST")); n != calls {
				t.Fatalf("the VM was changed before the look: %v", f.Calls("")[calls:])
			}
			if err := d.LookStart(vm, was); err != nil {
				t.Fatal(err)
			}
			rec := f.Record(vm.ID)
			ap := rec["advance_param"].(map[string]interface{})
			if ap["boot_order"] != "cd" || !strings.Contains(cdsOf(rec)["ide2"], "hcimig") || !onVirtIO(rec) || f.Server("r").Status != "running" || f.Server("r").MAC != "00:50:56:aa:bb:cc" {
				t.Fatalf("on the image: %v, drives %v, %s with %s", ap, cdsOf(rec), f.Server("r").Status, f.Server("r").MAC)
			}
			own, err := d.LookEnd(vm, was, dest.LookBack{Start: was.On})
			if err != nil || own || (f.Server("r").Status == "running") == c.off {
				t.Fatalf("the end: %v %v, the VM is %s", own, err, f.Server("r").Status)
			}
			if got := kept(f, vm.ID); got != before {
				t.Fatalf("the VM is not what it was:\n was %s\n is  %s", before, got)
			}
		})
	}
}

// What the disks are on is what SCP says of the disk. The VM's use_vblk is 0 for a Windows on
// VirtIO as well: a look that went by it put a system that ran on VirtIO back on IDE.
func TestLookKnowsWhatTheDisksAreOn(t *testing.T) {
	for _, c := range []struct {
		name, os string
		says     interface{} // use_virtio of the disk; nil: nothing
		tools    int
		want     bool
	}{
		{"a Windows with the tools", lookWin, 1, 1, true},
		{"one without them", lookWin, 1, 0, true},
		{"a Windows that somebody put on IDE", lookWin, 0, 1, false},
		{"one without the tools", lookWin, 0, 0, false},
		{"a Linux that somebody put on IDE", lookDeb, 0, 0, false},
		{"SCP does not say it", lookWin, nil, 0, true},
	} {
		d, f, vm := lookRig(t, c.os, true)
		disk := map[string]interface{}{"id": "ide0", "size_mb": 2048}
		if c.says != nil {
			disk["use_virtio"] = c.says
		}
		f.SetField(vm.ID, "disks", []interface{}{disk})
		f.SetField(vm.ID, "advance_param", map[string]interface{}{"boot_order": "dc", "use_vblk": 0})
		f.SetTools(vm.ID, c.tools)
		if was, err := d.LookReady(vm, dest.LookWas{OS: c.os, Virtio: true}); err != nil || was.Virtio != c.want || was.Unsure {
			t.Errorf("%s: %+v %v", c.name, was, err)
		}
	}
}

// A VM that runs its own system is never powered off; one whose image was heard is.
func TestLookEndOfAVMThatRunsItsOwnSystem(t *testing.T) {
	for _, c := range []struct {
		name string
		mod  func(f *scptest.Fake, id string)
		end  dest.LookBack
		own  bool
	}{
		{"its own system reported", nil, dest.LookBack{Start: true, Runs: true}, true},
		{"its tools came up", func(f *scptest.Fake, id string) { f.SetTools(id, 1) }, dest.LookBack{Start: true}, true},
		{"somebody took the image out", func(f *scptest.Fake, id string) {
			f.SetField(id, "cdroms", []interface{}{map[string]interface{}{"id": "ide2", "image_id": "", "location": ""}})
		}, dest.LookBack{Start: true}, true},
		{"the image was heard", nil, dest.LookBack{Start: true, Image: true}, false},
		{"the image was never heard", nil, dest.LookBack{Start: true}, false},
	} {
		d, f, vm := lookRig(t, lookWin, true)
		was, err := d.LookReady(vm, dest.LookWas{OS: lookWin, Virtio: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.LookStart(vm, was); err != nil {
			t.Fatal(err)
		}
		if c.mod != nil {
			c.mod(f, vm.ID)
		}
		before := len(f.Calls(""))
		own, err := d.LookEnd(vm, was, c.end)
		if err != nil || own != c.own || f.Server("r").Status != "running" || (stops(f, before) == 0) != c.own {
			t.Errorf("%s: own %v, %v, the VM is %s, powered off %d times", c.name, own, err, f.Server("r").Status, stops(f, before))
		}
		if in := cdsOf(f.Record(vm.ID))["ide2"]; strings.Contains(in, "hcimig") {
			t.Errorf("%s: its next start is from the image (%s)", c.name, in)
		}
	}
}

// Whatever call SCP refuses or does not answer: the end of the look, called until it says
// that it is done, leaves a VM that runs from its own disk as it was.
func TestLookEndsWhateverFails(t *testing.T) {
	for _, how := range []string{"403", "500:busy", "done-cut", "cut"} {
		for from := 0; from < 6; from++ {
			if from == 2 && (how == "cut" || how == "500:busy") {
				continue // the client watches the record for 5 s for this edit (its own tests)
			}
			d, f, vm := lookRig(t, lookWin, true)
			outageWait = 200 * time.Millisecond
			before := kept(f, vm.ID)
			was, err := d.LookReady(vm, dest.LookWas{OS: lookWin, Virtio: true})
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			f.Lose = func(m, _ string) string {
				if m == "GET" {
					return ""
				}
				if n++; n > from && n <= from+2 {
					return how
				}
				return ""
			}
			started := d.LookStart(vm, was)
			f.Lose = nil
			own, err := false, errors.New("not tried")
			for i := 0; i < 3 && err != nil; i++ {
				own, err = d.LookEnd(vm, was, dest.LookBack{Start: true})
			}
			if err != nil || f.Server("r").Status != "running" || kept(f, vm.ID) != before {
				t.Errorf("%s from order %d on (the start said %v): %v %v, the VM is %s\n was %s\n is  %s", how, from, started, own, err, f.Server("r").Status, before, kept(f, vm.ID))
			}
		}
	}
}

func TestLookIntoAVMThatIsGone(t *testing.T) {
	d, _, vm := lookRig(t, lookDeb, true)
	was, _ := d.LookReady(vm, dest.LookWas{OS: lookDeb, Virtio: true})
	gone := &dest.VM{ID: "00000000-0000-0000-0000-000000000099"}
	_, e1 := d.LookReady(gone, was)
	e2 := d.LookStart(gone, was)
	_, e3 := d.LookEnd(gone, was, dest.LookBack{Start: true})
	for i, err := range []error{e1, e2, e3} {
		if !errors.Is(err, dest.ErrVMGone) {
			t.Errorf("call %d: %v", i+1, err)
		}
	}
}
