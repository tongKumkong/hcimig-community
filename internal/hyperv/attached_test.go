package hyperv

import (
	"encoding/json"
	"reflect"
	"testing"

	"hcimig/internal/inventory"
)

// What a VM has of its host: a port behind which a program waits, assigned cards,
// a part of a graphics card. An older host has no such commands and says nothing.
func TestAttached(t *testing.T) {
	for _, c := range []struct {
		json string
		want []inventory.Attached
	}{
		{`{}`, nil},
		{`{"host_devices":null}`, nil},
		{`{"host_devices":{"port":"COM 1","id":"\\\\.\\pipe\\scale"}}`, []inventory.Attached{{Kind: "port", Name: "COM 1", On: `\\.\pipe\scale`}}},
		{`{"host_devices":[{"id":"PCIP\\VEN_10DE&DEV_1EB8&SUBSYS_12A210DE&REV_A1\\4&37CB7C8E&0&0018"},{"id":"\\\\?\\PCI#VEN_10DE&DEV_2204&SUBSYS_0#4&1#{x}\\GPUPARAV","part":true},{"id":""}]}`,
			[]inventory.Attached{{Kind: "card", Name: "GPU partition (NVIDIA)"}, {Kind: "card", Name: "NVIDIA (10de:1eb8)"}, {Kind: "card", Name: "PCI device"}}},
	} {
		var v psVMInfo
		if err := json.Unmarshal([]byte(c.json), &v); err != nil {
			t.Fatal(c.json, err)
		}
		if m, _ := machine(&v); !reflect.DeepEqual(m.Attached, c.want) {
			t.Errorf("%s: %+v", c.json, m.Attached)
		}
	}
}
