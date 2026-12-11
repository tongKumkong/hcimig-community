package source

import (
	"os"
	"path/filepath"
	"testing"
)

// What a Linux kernel shows of a TPM under /sys/class: the version file,
// the older kernels' signs, no device, no class at all.
func TestTPMFromSys(t *testing.T) {
	mk := func(files map[string]string) string {
		root := t.TempDir()
		for p, body := range files {
			full := filepath.Join(root, p)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if body == "/" {
				os.MkdirAll(full, 0o755)
				continue
			}
			if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(root, "tpm")
	}
	for _, c := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"2.0", map[string]string{"tpm/tpm0/tpm_version_major": "2\n"}, "2.0"},
		{"1.2", map[string]string{"tpm/tpm0/tpm_version_major": "1\n"}, "1.2"},
		{"old kernel, 1.2", map[string]string{"tpm/tpm0/caps": "Manufacturer: 0x0\n"}, "1.2"},
		{"old kernel, 2.0", map[string]string{"tpm/tpm0/dev": "10:224\n", "tpmrm/tpmrm0/dev": "253:65536\n"}, "2.0"},
		{"old kernel, says nothing", map[string]string{"tpm/tpm0/dev": "10:224\n"}, ""},
		{"no device", map[string]string{"tpm": "/"}, "none"},
		{"no class", map[string]string{"other": "/"}, ""},
	} {
		if got := tpmFromSys(mk(c.files)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	for v, want := range map[uint32]string{1: "1.2", 2: "2.0", 0: "", 3: ""} {
		if got := tpmVersionWord(v); got != want {
			t.Errorf("tpmVersion %d: %q, want %q", v, got, want)
		}
	}
}
