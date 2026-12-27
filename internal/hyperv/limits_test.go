package hyperv

import (
	"context"
	"reflect"
	"testing"

	"hcimig/internal/inventory"
)

// What somebody set on a VM is read with it; what Hyper-V sets by itself is nothing.
func TestLimitsOfAVM(t *testing.T) {
	f := newFake(t, 2, "Off")
	f.vm["cpu_max"], f.vm["cpu_min"], f.vm["cpu_weight"] = 100, 0, 100
	look := func() []inventory.Limit {
		t.Helper()
		cl, _ := client(f, &opener{})
		m, err := cl.Inventory(context.Background(), vmID)
		if err != nil {
			t.Fatal(err)
		}
		return m.Limits
	}
	if l := look(); l != nil {
		t.Errorf("a VM as Hyper-V makes it: %+v", l)
	}
	f.vm["cpu_max"], f.vm["cpu_min"], f.vm["cpu_weight"] = 50, 10, 200
	f.drives[1]["iops_max"], f.drives[1]["iops_min"] = 500, 100
	f.vm["nics"].([]interface{})[0].(map[string]interface{})["bps_max"] = int64(100_500_000)
	want := []inventory.Limit{
		{Of: "cpu", Max: 50, Min: 10, Unit: "%", Shares: "200"},
		{Of: "disk", Name: "Hard disk SCSI 0:1", Max: 500, Min: 100, Unit: "IOPS"},
		{Of: "card", Name: "Network Adapter", Max: 101, Unit: "Mbit/s"},
	}
	if l := look(); !reflect.DeepEqual(l, want) {
		t.Errorf("got  %+v\nwant %+v", l, want)
	}
}
