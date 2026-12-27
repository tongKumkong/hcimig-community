package source

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// On a real Windows, as an administrator (go test -c, and started there): a program that
// is open over a share is seen, with what it says of itself. The share is on this machine
// and is reached by its name, which goes through the same service as from a PC.
func TestAProgramOpenOverARealShare(t *testing.T) {
	const share = "hcimigtest"
	dir := t.TempDir()
	b, err := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), "System32", "notepad.exe"))
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "Express.exe")
	if err := os.WriteFile(exe, b, 0755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("net", "share", share+"="+dir).CombinedOutput(); err != nil {
		t.Skipf("no share can be made here: %s", out)
	}
	defer exec.Command("net", "share", share, "/delete", "/y").Run()
	host, _ := os.Hostname()
	for i := 0; i < 2; i++ {
		f, err := os.Open(`\\` + host + `\` + share + `\Express.exe`)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
	}
	n, all, begun := 0, 0, time.Now()
	pathsOverShares(func(p string) {
		all++
		if strings.EqualFold(p, exe) {
			n++
		} else if all < 5 {
			t.Logf("also open: %s", p)
		}
	})
	t.Logf("%d open files read in %s", all, time.Since(begun))
	if n != 2 {
		t.Errorf("%s is open twice over the share, seen %d times", exe, n)
	}
	product, maker := versionOf(exe)
	if product == "" || !strings.Contains(maker, "Microsoft") {
		t.Errorf("it says of itself: %q by %q", product, maker)
	}
	if p, m := versionOf(filepath.Join(dir, "none.exe")); p != "" || m != "" {
		t.Errorf("of a file that is not there: %q %q", p, m)
	}
	var h programsHere
	got := h.take(programLook{now: time.Now, shares: localShares, open: pathsOverShares, says: versionOf, onDisks: func(d string) bool { return len(folderDisks(d)) > 0 }})
	found := false
	for _, a := range got {
		t.Logf("named: %s", a)
		found = found || strings.Contains(a.On, "share "+share)
	}
	if !found {
		t.Errorf("not named: %v; shares: %v", got, localShares())
	}
}
