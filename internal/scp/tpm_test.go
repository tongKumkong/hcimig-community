package scp

import (
	"encoding/json"
	"reflect"
	"testing"
)

// A VM asked with a TPM is made with advanced_option.tpm_enabled 1; any
// other is made with the body it had before (tpm_enabled 0). Nothing else
// differs.
func TestConfigTPM(t *testing.T) {
	body := func(tpm bool) map[string]interface{} {
		s := ConfigSpec{Name: "mig_w11", PoolID: "pool", DatastoreID: "ds", Cores: 2, MemoryMB: 4096, DiskMB: []int64{1024}, UEFI: true, TPM: tpm,
			Cards: []ConfigCard{{SwitchID: "edge-1"}}}
		b, err := s.configBody()
		if err != nil {
			t.Fatal(err)
		}
		// Through JSON, as it is sent; the VM's random UUID left out.
		raw, _ := json.Marshal(b)
		var out map[string]interface{}
		json.Unmarshal(raw, &out)
		delete(out["advanced_option"].(map[string]interface{}), "uuid")
		return out
	}
	on, off := body(true), body(false)
	if v := on["advanced_option"].(map[string]interface{})["tpm_enabled"]; v != float64(1) {
		t.Fatalf("with a TPM: tpm_enabled %v", v)
	}
	if v := off["advanced_option"].(map[string]interface{})["tpm_enabled"]; v != float64(0) {
		t.Fatalf("without: tpm_enabled %v", v)
	}
	on["advanced_option"].(map[string]interface{})["tpm_enabled"] = float64(0)
	if !reflect.DeepEqual(on, off) {
		t.Fatalf("a TPM changed more than tpm_enabled:\n%v\n%v", on, off)
	}
}

// The switch to the VM's own disk sends tpm_enabled back only for a VM
// whose record shows it on: the edit of any other VM is as before.
func TestSwitchKeepsTPM(t *testing.T) {
	for _, c := range []struct {
		adv  string
		want interface{}
	}{
		{`{"bios":{"bios_type":"UEFI"},"tpm_enabled":1}`, 1},
		{`{"bios":{"bios_type":"UEFI"},"tpm_enabled":0}`, nil},
		{`{"bios":{"bios_type":"UEFI"}}`, nil},
	} {
		raw := map[string]json.RawMessage{
			"disks":         json.RawMessage(`[{"id":"ide0","size_mb":1024}]`),
			"advance_param": json.RawMessage(c.adv),
		}
		b, err := switchBody(raw, SwitchOptions{})
		if err != nil {
			t.Fatal(err)
		}
		adv := b["advance_param"].(map[string]interface{})
		if got, has := adv["tpm_enabled"]; got != c.want || has != (c.want != nil) {
			t.Errorf("%s: tpm_enabled %v (sent: %v)", c.adv, got, has)
		}
	}
}
