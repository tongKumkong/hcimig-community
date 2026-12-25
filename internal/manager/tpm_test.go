package manager

import (
	"encoding/json"
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// The new VM gets a TPM 2.0 when the source has a TPM (2.0 or 1.2); the
// job's setting tpm says otherwise for one machine; a source without one,
// or that cannot say, gets none and nothing is said.
func TestNewVMTPMFollowsTheSourceAndTheSetting(t *testing.T) {
	m, _ := testManager(t)
	for i, c := range []struct {
		src, param string
		want       bool
		line       string
	}{
		{"2.0", "", true, "a TPM 2.0 of its own because the source has one"},
		{"1.2", "", true, "the source's is a TPM 1.2; HCI and SCP offer 2.0 only"},
		{"none", "", false, ""},
		{"", "", false, ""},
		{"2.0", "off", false, "gets no TPM although the source has one"},
		{"none", "on", true, "because this machine's setting asks for it"},
		{"", "on", true, "because this machine's setting asks for it"},
	} {
		mac := "00:11:22:33:44:" + string(rune('a'+i)) + "0"
		n := addAgent(t, m, "tpm"+string(rune('a'+i)), mac)
		m.mu.Lock()
		n.Machine.TPM = c.src
		m.mu.Unlock()
		var params map[string]string
		if c.param != "" {
			params = map[string]string{"tpm": c.param}
		}
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Params: params})
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		got, log := j.Spec.TPM, strings.Join(j.Log, "\n")
		m.mu.Unlock()
		if got != c.want {
			t.Errorf("source %q, setting %q: spec TPM %v, want %v", c.src, c.param, got, c.want)
		}
		if c.line == "" && strings.Contains(log, "TPM") {
			t.Errorf("source %q, setting %q: a TPM line where none belongs:\n%s", c.src, c.param, log)
		}
		if c.line != "" && (!strings.Contains(log, "preflight: ") || !strings.Contains(log, c.line)) {
			t.Errorf("source %q, setting %q: the record lacks %q:\n%s", c.src, c.param, c.line, log)
		}
		if c.want && !strings.Contains(log, "It is a new, empty TPM") {
			t.Errorf("source %q, setting %q: what the TPM means is not said:\n%s", c.src, c.param, log)
		}
		// The spec as it is kept: a VM without a TPM is described as before.
		b, _ := json.Marshal(j.Spec)
		if strings.Contains(string(b), `"tpm"`) != c.want {
			t.Errorf("source %q, setting %q: spec %s", c.src, c.param, b)
		}
	}
	if err := checkJobParams(map[string]string{"tpm": "yes"}); err == nil {
		t.Fatal("tpm=yes accepted")
	}
}

// The setting can change until the new VM is made: the description of the
// new VM follows it; once made, it is refused with what to do instead.
func TestTPMSetting(t *testing.T) {
	m, _ := testManager(t)
	n := addAgent(t, m, "win11", "00:11:22:33:44:01")
	m.mu.Lock()
	n.Machine.TPM = "2.0"
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: n.ID})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !j.Spec.TPM || tpmMode(j) != "source" {
		t.Fatalf("set up: TPM %v, mode %s", j.Spec.TPM, tpmMode(j))
	}
	for _, c := range []struct {
		v    string
		want bool
	}{{"off", false}, {"on", true}, {"source", true}} {
		if err := m.setSettings(j, `{"tpm": "`+c.v+`"}`); err != nil {
			t.Fatalf("%s: %v", c.v, err)
		}
		if j.Spec.TPM != c.want || tpmMode(j) != c.v || (c.v == "source") != (j.Params["tpm"] == "") {
			t.Fatalf("%s: TPM %v, params %v", c.v, j.Spec.TPM, j.Params)
		}
	}
	if err := m.setSettings(j, `{"tpm": "maybe"}`); err == nil {
		t.Fatal("tpm=maybe accepted")
	}
	j.VM = &dest.VM{ID: "1"}
	if err := m.setSettings(j, `{"tpm": "off"}`); err == nil || !strings.Contains(err.Error(), "already made") || !j.Spec.TPM {
		t.Fatalf("after the VM is made: %v, TPM %v", err, j.Spec.TPM)
	}
	// Unchanged is not a change, also once the VM is made.
	if err := m.setSettings(j, `{"tpm": "source"}`); err != nil {
		t.Fatalf("as it is: %v", err)
	}
}

// What a PC kept in its TPM is more than BitLocker's key: its people cannot sign
// in to Microsoft 365. Said of a PC however it is read, and of no server.
func TestTPMOfAPC(t *testing.T) {
	for _, c := range []struct {
		platform, os string
		tpm, said    bool
	}{
		{"windows", "Windows 11 Pro", true, true},
		{"windows", "Windows 11 Pro", false, true},
		{"vmware", "Microsoft Windows 10 (64-bit)", true, true},
		{"windows", "Windows Server 2022 Standard", true, false},
		{"linux", "Ubuntu 24.04", true, false},
	} {
		l := tpmLine(&Job{Spec: &dest.VMSpec{TPM: c.tpm}, Params: map[string]string{}}, &inventory.Machine{Platform: c.platform, OS: c.os, TPM: "2.0"})
		if l == "" || strings.Contains(l, "dsregcmd /forcerecovery") != c.said {
			t.Errorf("%+v: %s", c, l)
		}
	}
}
