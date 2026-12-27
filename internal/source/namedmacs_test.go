package source

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// The disk of a router: its settings name its cards, several folders down. What the
// system wrote down as it ran, programs, and what a link leads to do not count.
func TestNamedMACs(t *testing.T) {
	root, else_ := t.TempDir(), t.TempDir()
	put := func(file, text string) {
		p := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const settings = "boot/1.4.0/rw/opt/vyatta/etc/config/config.boot"
	put(settings, "interfaces {\n ethernet eth0 {\n  hw-id 00:50:56:00:00:01\n }\n ethernet eth1 {\n  hw-id 00:50:56:00:00:02\n }\n}\n")
	put("boot/1.4.0/rw/var/log/messages", "eth9: 00:50:56:00:00:09\n")
	put("boot/1.4.0/rw/opt/start.LOG", "eth8: 00:50:56:00:00:08\n")
	put("boot/1.4.0/vmlinuz", "\x7fELF\x00\x00 00:50:56:00:00:07")
	put("big.txt", strings.Repeat(" ", settingsSize)+"00:50:56:00:00:06")
	os.WriteFile(filepath.Join(else_, "hosts"), []byte("00:50:56:00:00:05"), 0o644)
	if err := os.Symlink(else_, filepath.Join(root, "away")); err != nil {
		t.Skip(err)
	}
	want := []inventory.NamedMAC{{MAC: "00:50:56:00:00:01", File: "config.boot"}, {MAC: "00:50:56:00:00:02", File: "config.boot"}}
	if got := NamedMACs(root, time.Minute); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	// The end of its time, a disk full of files before the settings, no disk at all.
	if got := NamedMACs(root, -time.Second); got != nil {
		t.Errorf("no time left: %+v", got)
	}
	for i := 0; i < settingsFiles; i++ {
		put(fmt.Sprintf("data/%d.txt", i), "x")
	}
	if got := NamedMACs(root, time.Minute); got != nil {
		t.Errorf("more files than are read: %+v", got)
	}
	if got := NamedMACs(filepath.Join(root, "none"), time.Minute); got != nil {
		t.Errorf("no such folder: %+v", got)
	}
}
