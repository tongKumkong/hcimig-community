package vmware

import (
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// What a provider set on a VM is read with it; what vSphere sets by itself is nothing.
func TestLimitsOfAVM(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	m, err := connect(t, f).Inventory("vm-1")
	if err != nil {
		t.Fatal(err)
	}
	if m.Limits != nil {
		t.Errorf("a VM as vSphere makes it: %+v", m.Limits)
	}
	vm.alloc = map[string]string{
		"config.cpuAllocation":    "<reservation>16000</reservation><limit>2000</limit><shares><shares>8000</shares><level>high</level></shares>",
		"config.memoryAllocation": "<reservation>512</reservation><limit>-1</limit><shares><shares>40960</shares><level>normal</level></shares>",
	}
	vm.diskMore = "<storageIOAllocation><limit>500</limit><shares><shares>1500</shares><level>custom</level></shares><reservation>0</reservation></storageIOAllocation>"
	vm.nics = strings.Replace(vm.nics, "<deviceInfo>", "<resourceAllocation><reservation>0</reservation><share><shares>50</shares><level>normal</level></share><limit>100</limit></resourceAllocation><deviceInfo>", 1)
	if m, err = connect(t, f).Inventory("vm-1"); err != nil {
		t.Fatal(err)
	}
	want := []inventory.Limit{
		{Of: "cpu", Max: 2000, Min: 16000, Unit: "MHz", Shares: "high"},
		{Of: "memory", Min: 512, Unit: "MB"},
	}
	for _, d := range m.Disks {
		want = append(want, inventory.Limit{Of: "disk", Name: d.Name, Max: 500, Unit: "IOPS", Shares: "1500"})
	}
	want = append(want, inventory.Limit{Of: "card", Name: "Network adapter 2", Max: 100, Unit: "Mbit/s"})
	if !reflect.DeepEqual(m.Limits, want) {
		t.Errorf("got  %+v\nwant %+v", m.Limits, want)
	}
}
