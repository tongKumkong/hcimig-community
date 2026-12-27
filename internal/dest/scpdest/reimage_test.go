package scpdest

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
)

// A cutover is given up after its new VM was switched to its own disk: the source
// starts again, and the new VM is restarted from the boot image. It must not come
// up as the migrated system beside its source.
func TestReimageAfterTheSwitchStartsTheImage(t *testing.T) {
	for _, virtio := range []bool{true, false} {
		d, f := newDriver(t, nil)
		spec := &dest.VMSpec{Name: "r", CPUs: 1, MemoryMB: 2048, Firmware: "uefi", DiskMB: []int64{2048}, DiskBus: "virtio", OS: "Microsoft Windows Server 2019 Standard", NICs: []dest.NICSpec{{Connect: true}}}
		vm, err := d.Create(spec)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.BootDisk(vm, dest.BootOptions{Virtio: virtio, OS: spec.OS}); err != nil {
			t.Fatal(err)
		}
		if err := d.Reimage(vm); err != nil {
			t.Fatal(err)
		}
		rec := f.Record(vm.ID)
		ap := rec["advance_param"].(map[string]interface{})
		if ap["boot_order"] != "cd" || cdsOf(rec)["ide2"] == "" || !onVirtIO(rec) || f.Server("r").Status != "running" {
			t.Errorf("virtio %v: started with boot order %v, CD drives %v, %v", virtio, ap["boot_order"], cdsOf(rec), ap)
		}
	}
}

// A start that SCP did not answer for is carried out while the VM is restarted from
// the image, before it starts from that: the migrated system came up. It is not
// taken for the restarted VM, and it does not stay on when the restart fails.
func TestReimageWhileALateStartComes(t *testing.T) {
	quickLost(t)
	for _, c := range []struct{ what, answer string }{
		{"the image goes in", ""},
		{"the boot order is refused", "500:not allowed while the VM runs"},
	} {
		d, f := newDriver(t, nil)
		vm, err := d.Create(&dest.VMSpec{Name: "r", CPUs: 1, MemoryMB: 2048, Firmware: "uefi", DiskMB: []int64{2048}, DiskBus: "virtio", OS: "Debian GNU/Linux 12", NICs: []dest.NICSpec{{Connect: true}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.BootDisk(vm, dest.BootOptions{Virtio: true, OS: "Debian GNU/Linux 12"}); err != nil {
			t.Fatal(err)
		}
		before, came := len(f.Calls("")), false
		f.Lose = func(m, p string) string {
			if m != "PUT" || came {
				return ""
			}
			came = true
			f.StartNow("r")
			return c.answer
		}
		err = d.Reimage(vm)
		f.Lose = nil
		var orders []string
		for _, call := range f.Calls("")[before:] {
			switch p := strings.SplitN(call, "?", 2)[0]; {
			case strings.HasSuffix(p, "/start"):
				orders = append(orders, "start")
			case strings.HasSuffix(p, "/stop"):
				orders = append(orders, "stop")
			}
		}
		got, on := strings.Join(orders, " "), f.Server("r").Status
		switch {
		case c.answer == "" && (err != nil || got != "stop start" || on != "running"):
			t.Errorf("%s: %v; orders %q, the VM is %s", c.what, err, got, on)
		case c.answer != "" && (err == nil || !strings.Contains(err.Error(), "the VM is powered off and was not started") || got != "stop" || on != "stopped"):
			t.Errorf("%s: %v; orders %q, the VM is %s", c.what, err, got, on)
		}
	}
}

// The source's MAC address, which a cutover gave the new VM, goes when that is
// given up: the source is on the network with it, and the manager knows the new VM
// by its own. When SCP does not take that, the VM stays off.
func TestReimageGivesTheVMItsOwnAddressBack(t *testing.T) {
	quickLost(t)
	d, f := newDriver(t, nil)
	vm, err := d.Create(&dest.VMSpec{Name: "r", CPUs: 1, MemoryMB: 2048, Firmware: "uefi", DiskMB: []int64{2048}, DiskBus: "virtio", OS: "Debian GNU/Linux 12", NICs: []dest.NICSpec{{Connect: true}}})
	if err != nil {
		t.Fatal(err)
	}
	mac := func() string {
		return strings.ToLower(f.Record(vm.ID)["networks"].([]interface{})[0].(map[string]interface{})["mac_address"].(string))
	}
	if err := d.BootDisk(vm, dest.BootOptions{Start: true, Virtio: true, OS: "Debian GNU/Linux 12", MACs: []string{"00:50:56:aa:bb:cc"}}); err != nil {
		t.Fatal(err)
	}
	if mac() != "00:50:56:aa:bb:cc" {
		t.Fatalf("after the cutover: %s", mac())
	}
	f.Lose = func(m, p string) string {
		if m == "PUT" {
			return "403"
		}
		return ""
	}
	if err := d.Reimage(vm); err == nil || f.Server("r").Status != "stopped" {
		t.Errorf("refused: %v, the VM is %s", err, f.Server("r").Status)
	}
	f.Lose = nil
	if err := d.Reimage(vm); err != nil || mac() != strings.ToLower(vm.MACs[0]) || f.Server("r").Status != "running" {
		t.Errorf("%v: %s, made with %v, the VM is %s", err, mac(), vm.MACs, f.Server("r").Status)
	}
}

// A cutover gave the new VM the networks its system lives in, and it copies once more. The
// boot image has to reach the manager again, so the cards that got one there go back to the
// network for the copies, in one order with the MAC addresses. A card for which none was
// chosen stays where a person has put it since. So does a VM that is a tenant's by then: the
// networks for the copies are not the tenant's. When there is no such network any more, the VM
// is started where it is.
func TestReimagePutsTheCardsBackOnTheNetworkForTheCopies(t *testing.T) {
	quickLost(t)
	for _, tenant := range []string{"", scptest.Tenant1, "gone"} {
		d, f := newDriver(t, map[string]string{"networks": "\ncopy-two"})
		f.AddSwitch("dvs-two", "copy-two", scptest.AdminID, scptest.PoolA)
		f.AddSwitch("dvs-prod", "prod-net", scptest.AdminID, scptest.PoolA)
		vm, err := d.Create(&dest.VMSpec{Name: "r", CPUs: 1, MemoryMB: 2048, Firmware: "uefi", DiskMB: []int64{2048}, DiskBus: "virtio", OS: "Debian GNU/Linux 12",
			NICs: []dest.NICSpec{{Connect: true}, {Connect: true}, {Connect: true}}})
		if err != nil {
			t.Fatal(err)
		}
		on := func() string {
			var l []string
			for _, c := range f.Record(vm.ID)["networks"].([]interface{}) {
				cm := c.(map[string]interface{})
				l = append(l, fmt.Sprint(cm["device_id"], cm["subnet_id"], " ", cm["mac_address"] == strings.ToLower(vm.MACs[len(l)])))
			}
			return strings.Join(l, ", ")
		}
		made := on()
		if made != "dvs-admin true, dvs-two true, dvs-admin true" {
			t.Fatalf("made on %s", made)
		}
		// The cutover: cards 1 and 2 get their network, and card 1 the address of the source.
		prod := scp.Network{Kind: "classic", SwitchID: "dvs-prod", SwitchName: "prod-net"}
		d.AtSwitch("", []scp.Network{prod, prod})
		if err := d.BootDisk(vm, dest.BootOptions{Virtio: true, OS: "Debian GNU/Linux 12", MACs: []string{"00:50:56:aa:bb:cc"}}); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		s, err := d.server(ctx, vm)
		if err != nil {
			t.Fatal(err)
		}
		want := "dvs-admin true, dvs-two true, dvs-prod true"
		switch tenant {
		case "gone":
			d.p["network"], want = "gone-net", "dvs-prod true, dvs-prod true, dvs-prod true"
		case scptest.Tenant1:
			if err = d.c.Allocate(ctx, vm.ID, tenant); err != nil {
				t.Fatal(err)
			}
			prod = scp.Network{Kind: "vpc", VPCID: "vpc-1", SubnetID: "sub-1"}
			want = "<nil>sub-1 true, <nil>sub-1 true, <nil>sub-1 true"
		}
		for i := range s.Cards {
			s.Cards[i] = prod.Apply(s.Cards[i]) // the hand-over; card 3 by a person
		}
		if _, err := d.c.Place(ctx, vm.ID, "", s.Cards); err != nil {
			t.Fatal(err)
		}
		before := len(f.Calls("PUT "))
		d.ForCopies([]bool{true, true, false})
		if err := d.Reimage(vm); err != nil {
			t.Fatal(err)
		}
		if got := on(); got != want || f.Server("r").Status != "running" {
			t.Errorf("tenant %q: the image runs on %s, want %s", tenant, got, want)
		}
		if n := len(f.Calls("PUT ")) - before; n != 3 {
			t.Errorf("tenant %q: %d edits, want the cards, the boot order and the image", tenant, n)
		}
	}
}
