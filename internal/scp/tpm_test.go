package scp

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"hcimig/internal/trace"
)

// E: a VM read from SCP says whether it has a TPM from its record's
// advance_param.tpm (seen on SCP 6.12: 1 with a TPM, 0 without), or
// tpm_enabled in the same block as a second name; a number, a bool or a
// string. A record without either says nothing: not known. Stand-in
// records; as a source read not yet run on a real SCP.
func TestSourceTPMFromTheRecord(t *testing.T) {
	cases := map[string]string{
		`{"id":"a","advance_param":{"tpm":1}}`:           "2.0",
		`{"id":"a","advance_param":{"tpm":0}}`:           "none",
		`{"id":"a","advance_param":{"tpm":true}}`:        "2.0",
		`{"id":"a","advance_param":{"tpm":false}}`:       "none",
		`{"id":"a","advance_param":{"tpm":"1"}}`:         "2.0",
		`{"id":"a","advance_param":{"tpm":"0"}}`:         "none",
		`{"id":"a","advance_param":{"tpm_enabled":1}}`:   "2.0",
		`{"id":"a","advance_param":{"tpm_enabled":"0"}}`: "none",
		`{"id":"a","advance_param":{"boot_order":"dc"}}`: "",
		`{"id":"a"}`: "",
		`{"id":"a","advance_param":{"tpm":null}}`:        "",
		`{"id":"a","advance_param":{"tpm":"2"}}`:         "",
		`{"id":"a","tpm":1,"tpm_enabled":1}`:             "",
		`{"id":"a","advanced_option":{"tpm_enabled":1}}`: "",
	}
	for rec, want := range cases {
		var r serverRow
		if err := json.Unmarshal([]byte(rec), &r); err != nil {
			t.Fatalf("%s: %v", rec, err)
		}
		if got := r.server().TPM; got != want {
			t.Errorf("%s: TPM %q, want %q", rec, got, want)
		}
	}
}

// E2: the switch to its own disk sends no TPM field (SCP keeps the TPM by
// itself, seen on SCP 6.12); when the record after the edit has lost it,
// one warning says so.
func TestSwitchKeepsTheTPMWithoutSendingIt(t *testing.T) {
	for _, lost := range []bool{false, true} {
		f := newFakeSCP(t)
		f.tpmLost = lost
		var warns []string
		cfg := f.config()
		cfg.Trace = trace.New(trace.Options{Stderr: io.Discard, Sink: func(e *trace.Event) {
			if e.Level == trace.Warn {
				warns = append(warns, e.Msg)
			}
		}})
		c, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		cx := ctx(t)
		f.server(acmpID)["advance_param"] = map[string]interface{}{"bios": map[string]interface{}{"bios_type": "UEFI"}, "boot_order": "cd", "tpm": 1}
		if _, err := c.SwitchToDisk(cx, acmpID, SwitchOptions{}); err != nil {
			t.Fatal(err)
		}
		var sent struct {
			Adv map[string]interface{} `json:"advance_param"`
		}
		json.Unmarshal(f.bodies["PUT /janus/20210725/servers/"+acmpID], &sent)
		if _, has := sent.Adv["tpm"]; has {
			t.Fatalf("a TPM field was sent: %v", sent.Adv)
		}
		if _, has := sent.Adv["tpm_enabled"]; has {
			t.Fatalf("a TPM field was sent: %v", sent.Adv)
		}
		warned := false
		for _, m := range warns {
			if strings.Contains(m, "says it has none after it") {
				warned = true
			}
		}
		if warned != lost {
			t.Errorf("lost %v: warned %v", lost, warned)
		}
	}
}
