package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The command line names the systems as the console's cards do.
func TestCtlSystemsAreTheConsolesCards(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "manager", "web", "i18n.js"))
	if err != nil {
		t.Fatal(err)
	}
	text := func(key string) string { // the English texts come first in the file
		m := regexp.MustCompile(`'` + regexp.QuoteMeta(key) + `': '([^']*)'`).FindStringSubmatch(string(b))
		if m == nil {
			t.Fatalf("no %s in the console's texts", key)
		}
		return m[1]
	}
	n := 0
	for key, s := range systems {
		kind, which := key, "now"
		if i := strings.Index(key, "_"); i > 0 {
			kind, which = key[:i], key[i+1:]
		}
		var list []string
		for _, l := range strings.Split(text("sys."+kind+"."+which+".list"), "|") {
			if l != "Migrated without a command" && l != "Its VMs are added one by one" { // said in the line below
				list = append(list, l)
			}
		}
		if name := text("sys." + kind + "." + which); s[0] != name || s[1] != strings.Join(list, "; ") {
			t.Errorf("%s: %q (%s), the card says %q (%s)", key, s[0], s[1], name, strings.Join(list, "; "))
		}
		n++
	}
	if n != 9 {
		t.Errorf("%d systems, want 9", n)
	}
}

// Every command stands under the systems it is for; systems without one are
// named with the way that works. A manager of an earlier release has one
// command for each kind.
func TestCtlEnrollNamesTheSystem(t *testing.T) {
	answer := `{"linux":"LINUX-NOW","linux_old":"LINUX-OLD","windows":"WINDOWS-NOW","windows_old":"WINDOWS-OLD","install_code":{"expires":"2026-12-26T09:00:00Z"},"iso":"https://m/iso"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/wan/codes" {
			w.Write([]byte(`{"id":"c7","max_uses":1,"expires":"2026-12-26T09:00:00Z","linux":"FAR-NOW","linux_old":"FAR-OLD","collector":"COLLECT"}`))
			return
		}
		w.Write([]byte(answer))
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		return stdoutOf(t, func() { ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok}, args...)) })
	}
	inOrder := func(name, out string, want ...string) {
		t.Helper()
		rest := out
		for _, w := range want {
			i := strings.Index(rest, w)
			if i < 0 {
				t.Errorf("%s: no %q (in this order) in:\n%s", name, w, out)
				return
			}
			rest = rest[i+len(w):]
		}
	}
	inOrder("enroll", run("enroll"), "Run the line under the machine's system",
		"Current Linux (RHEL, Rocky", ":\n  LINUX-NOW\n", "Older Linux (RHEL, CentOS, Oracle 6 and 7", ":\n  LINUX-OLD\n", "Very old Linux", "no command",
		"Current Windows (", ":\n  WINDOWS-NOW\n", "Older Windows (", ":\n  WINDOWS-OLD\n", "Very old Windows", "no command", "work until 2026-12-26", "https://m/iso")
	inOrder("a far site", run("wan", "join-code", "--for", "linux"), "Join code c7 (good for 1 use(s)", "Current Linux (", ":\n  FAR-NOW\n", "Older Linux (", ":\n  FAR-OLD\n", "Very old Linux")
	inOrder("a collector", run("wan", "join-code", "--for", "collector"), "Run this on the remote machine:\n\n  COLLECT\n")
	answer = `{"linux":"LINUX-NOW","windows":"WINDOWS-NOW","install_code":{"expires":"x"},"iso":"i"}`
	if out := run("enroll"); !strings.Contains(out, "LINUX-NOW") || strings.Contains(out, "Older") || strings.Contains(out, "<nil>") {
		t.Errorf("a manager of an earlier release:\n%s", out)
	}
}
