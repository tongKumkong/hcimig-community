package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/manager"
)

// A: the host service's update in its order, and what each failure leaves:
// the readers stop only after the download and the manager's "go"; a
// failure after that starts them again and is said once; the program is
// replaced and the service restarted only at the end.
func TestHostUpdateOrderAndFailures(t *testing.T) {
	dir := t.TempDir()
	type world struct {
		steps   []string
		goOn    bool
		left    int
		repErr  error
		fetchEr error
	}
	mk := func(w *world) *hostUpdater {
		return &hostUpdater{
			fetch: func(want string) (string, error) {
				w.steps = append(w.steps, "fetch")
				if w.fetchEr != nil {
					return "", w.fetchEr
				}
				p := filepath.Join(dir, "hcimig.exe.new")
				os.WriteFile(p, []byte("new"), 0o644)
				return p, nil
			},
			ask: func(want string) (bool, string, error) {
				w.steps = append(w.steps, "ask")
				return w.goOn, "a copy of web01 runs through it", nil
			},
			stop:    func() int { w.steps = append(w.steps, "stop"); return w.left },
			resume:  func() { w.steps = append(w.steps, "resume") },
			replace: func(string) error { w.steps = append(w.steps, "replace"); return w.repErr },
			restart: func() { w.steps = append(w.steps, "restart") },
			failed:  func(string, error) { w.steps = append(w.steps, "failed") },
			exit:    func() { w.steps = append(w.steps, "exit") },
		}
	}
	cases := []struct {
		name string
		w    world
		want []string
	}{
		{"updated", world{goOn: true}, []string{"fetch", "ask", "stop", "replace", "restart", "exit"}},
		{"put off", world{goOn: false}, []string{"fetch", "ask"}},
		{"download failed", world{fetchEr: errors.New("download: 404")}, []string{"fetch", "failed"}},
		{"readers did not stop", world{goOn: true, left: 1}, []string{"fetch", "ask", "stop", "resume", "failed"}},
		{"not put in place", world{goOn: true, repErr: errors.New("access denied")}, []string{"fetch", "ask", "stop", "replace", "resume", "failed"}},
	}
	for _, c := range cases {
		w := c.w
		mk(&w).run("2026.12.11.0900")
		if !reflect.DeepEqual(w.steps, c.want) {
			t.Errorf("%s: %v, want %v", c.name, w.steps, c.want)
		}
		if c.name != "updated" {
			if _, err := os.Stat(filepath.Join(dir, "hcimig.exe.new")); err == nil {
				t.Errorf("%s: the download is left behind", c.name)
			}
		}
	}
}

// The download is checked against the checksum the manager sends with it.
func TestFetchBuildChecksDownload(t *testing.T) {
	sum := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(manager.BuildSumHeader, sum)
		w.Write([]byte("not the program"))
	}))
	defer srv.Close()
	c := &mgrClient{base: srv.URL, hc: srv.Client()}
	prog := filepath.Join(t.TempDir(), "hcimig.exe")
	sum = strings.Repeat("0", 64)
	if _, err := fetchBuild(c, prog, "2026.12.11.0900", "10.0.20348"); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("a download that does not match: %v", err)
	}
	if _, err := os.Stat(prog + ".new"); err == nil {
		t.Fatal("the bad download is left behind")
	}
}
