package source

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstalledMemMB(t *testing.T) {
	dir := t.TempDir()
	if got := installedMemMB(dir); got != 0 {
		t.Fatalf("no blocks shown: got %d, want 0", got)
	}
	os.WriteFile(filepath.Join(dir, "block_size_bytes"), []byte("8000000\n"), 0o644) // 128 MiB, in hex
	for i, online := range []string{"1", "1", "0", "1"} {
		d := filepath.Join(dir, "memory"+string(rune('0'+i)))
		os.Mkdir(d, 0o755)
		os.WriteFile(filepath.Join(d, "online"), []byte(online+"\n"), 0o644)
	}
	os.Mkdir(filepath.Join(dir, "power"), 0o755)
	if got := installedMemMB(dir); got != 3*128 {
		t.Fatalf("three blocks of 128 MiB online: got %d MB, want %d", got, 3*128)
	}
}
