package manager

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeNIC(t *testing.T, root, name, driver string) {
	t.Helper()
	d := filepath.Join(root, "sys", "class", "net", name, "device")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if driver != "" {
		if err := os.Symlink("../../../bus/pci/drivers/"+driver, filepath.Join(d, "driver")); err != nil {
			t.Fatal(err)
		}
	}
}

// The site manager on an RTL8139 card: the console says so; VirtIO and
// virtual interfaces say nothing.
func TestSlowNICNotice(t *testing.T) {
	root := t.TempDir()
	fakeNIC(t, root, "ens18", "8139cp")
	fakeNIC(t, root, "ens19", "virtio_net")
	fakeNIC(t, root, "docker0", "")
	got := slowNICs(root)
	if strings.Join(got, "|") != "ens18: RTL8139 (emulated, 100 Mbit)" {
		t.Fatalf("slow cards: %v", got)
	}
	n := nicNotice(got)
	if n == nil || !strings.Contains(n.Text, "change its network card to VirtIO on the platform") || n.TextTH == "" {
		t.Fatalf("notice: %+v", n)
	}
	if nicNotice(slowNICs(t.TempDir())) != nil {
		t.Fatal("a notice without slow cards")
	}
}
