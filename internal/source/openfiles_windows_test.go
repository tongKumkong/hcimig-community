package source

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// On a real Windows, as an administrator (go test -c, and started there): a file that is
// open for writing over a share is counted while it is open, one that is read is not. This
// machine reaches its own share, so the connection is taken for another machine's here.
func TestAFileOpenOverARealShare(t *testing.T) {
	const share = "hcimigopen"
	dir := t.TempDir()
	for _, n := range []string{"stock.dbf", "manual.pdf"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("net", "share", share+"="+dir).CombinedOutput(); err != nil {
		t.Skipf("no share can be made here: %s", out)
	}
	defer exec.Command("net", "share", share, "/delete", "/y").Run()
	host, _ := os.Hostname()
	count := func() OpenFiles {
		var files []openShared
		openOverShares(func(path, user string, may uint32) {
			if f := (openShared{path, user, may}); f.counts([]sharedFolder{{Name: share, Path: dir}}) {
				files = append(files, f)
			}
		})
		ss := shareSessions()
		for i := range ss {
			if !ss[i].own {
				t.Logf("another machine is connected too")
			}
			ss[i].own = false
		}
		return countOpen(files, ss)
	}
	r, err := os.Open(`\\` + host + `\` + share + `\manual.pdf`)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got := count(); got.Files != 0 {
		t.Errorf("a file that is only read: %+v", got)
	}
	w, err := os.OpenFile(`\\`+host+`\`+share+`\stock.dbf`, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := count(); got != (OpenFiles{1, 1}) {
		t.Errorf("a file that is written to: %+v", got)
	}
	w.Close()
	begun := time.Now()
	for count().Files != 0 && time.Since(begun) < 2*time.Minute {
		time.Sleep(time.Second)
	}
	t.Logf("closed: counted for %s more", time.Since(begun).Round(time.Second))
	if _, ok := OpenFilesNow(); !ok {
		t.Error("this machine shares a folder, and OpenFilesNow says it does not")
	}
}
