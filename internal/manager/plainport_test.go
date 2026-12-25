package manager

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/proto"
)

// The admin port as Run opens it: TLS for everything, and without TLS the
// agent's program file and nothing else.
func TestPlainPortServesOnlyTheAgentProgram(t *testing.T) {
	m, _ := testManager(t)
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	body := []byte("the windows build")
	if err := os.WriteFile(filepath.Join(m.cfg.DistDir, "hcimig-windows-amd64-legacy.exe"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsSide, plainSide := splitPort(ln, 300*time.Millisecond)
	srv := &http.Server{Handler: m.Handler(), TLSConfig: proto.ServerTLS(*m.cert)}
	go srv.Serve(tls.NewListener(tlsSide, srv.TLSConfig))
	plainDone := make(chan error, 1)
	go func() { plainDone <- m.plainServer(300*time.Millisecond, nil).Serve(plainSide) }()
	addr := ln.Addr().String()

	get := func(method, url string) (int, string) {
		t.Helper()
		// (Not packed: with race the packing of the page takes longer than that.)
		hc := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true, DisableCompression: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		req, _ := http.NewRequest(method, url, nil)
		req.Header.Set("X-Hcimig", "1")
		r, err := hc.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, url, err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	q := "/dl/auto?os=windows&arch=AMD64&ver=6.1.7601.65536"
	for _, scheme := range []string{"https://", "http://"} {
		if code, b := get("GET", scheme+addr+q); code != 200 || b != string(body) {
			t.Fatalf("%s: %d %q", scheme, code, b)
		}
	}
	for _, p := range []string{"/", "/api/state", "/api/signin", "/api/node/register", "/api/node/role", "/dl/site.iso", "/dl/hcimig-windows-amd64-legacy.exe", "/dl/auto/", "//dl/auto", "/dl/../dl/auto"} {
		if code, b := get("GET", "http://"+addr+p); code != 400 || !strings.Contains(b, "https://") {
			t.Errorf("without TLS %s: %d %q", p, code, b)
		}
	}
	if code, _ := get("POST", "http://"+addr+q); code != 400 {
		t.Errorf("POST without TLS: %d", code)
	}
	// A caller that says nothing does not stay, and does not hold up others.
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if code, _ := get("GET", "https://"+addr+"/"); code >= 500 {
		t.Fatal(code)
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("a silent caller: %v", err)
	}
	// Closing one server closes the port for both.
	srv.Close()
	select {
	case <-plainDone:
	case <-time.After(5 * time.Second):
		t.Error("the plain server is still there after the port was closed")
	}
}

// The public port: the same file, under that port's own limits.
func TestPublicPortPlainDownloadKeepsItsLimits(t *testing.T) {
	w := newWANRig(t)
	resp, err := http.Get("http://" + w.pub + "/dl/auto?os=linux&arch=x86_64&kernel=5.10.0")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "binary hcimig-linux-amd64" {
		t.Fatalf("%d %q", resp.StatusCode, b)
	}
	for _, p := range []string{"/api/node/register", "/dl/hcimig-linux-amd64", "/"} {
		r, err := http.Get("http://" + w.pub + p)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 400 {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
	}
	// Its connections are counted and given back like any other.
	waitFor(t, "connections given back", func() bool {
		w.m.pubMu.Lock()
		defer w.m.pubMu.Unlock()
		w.m.pub.ln.mu.Lock()
		defer w.m.pub.ln.mu.Unlock()
		return w.m.pub.ln.unauth == 0 && len(w.m.pub.ln.perIP) == 0
	})
}

// The install commands where HTTPS does not work at all: plain HTTP, the
// file run only when it is one of this manager's builds, the join code
// never in an address.
func TestInstallCommandFallsBackToPlainHTTP(t *testing.T) {
	m, _ := testManager(t)
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	good := []byte("the real hcimig build\n")
	for _, f := range []string{"hcimig-linux-amd64", "hcimig-windows-amd64-legacy.exe"} {
		if err := os.WriteFile(filepath.Join(m.cfg.DistDir, f), good, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m.mu.Lock()
	cmds := m.enrollCommands(false, "JOIN-CODE")
	m.mu.Unlock()
	sum := sha256.Sum256(good)
	hash := strings.ToUpper(hex.EncodeToString(sum[:]))
	for _, k := range []string{"windows_old", "hyperv_old"} {
		win := cmds[k]
		check, run := strings.Index(win, "@('"+hash+"') -notcontains"), strings.Index(win, "HCIMIG_ENROLL")
		plain := strings.Index(win, fmt.Sprintf("DownloadFile(\"http://%s:%d$q\"", m.advertise(), m.cfg.HTTPPort))
		if plain < 0 || check < plain || run < check || strings.Contains(win, "\n") {
			t.Errorf("%s: plain download at %d, check at %d, run at %d: %s", k, plain, check, run, win)
		}
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh here")
	}
	bin := t.TempDir()
	// Neither program gets through over HTTPS.
	fake := `#!/bin/sh
case "$1" in --help) echo usage; exit 0;; esac
for a; do case "$a" in https://*) exit 35;; http://*) echo "$a" >> urls;; esac; done
while [ $# -gt 0 ]; do case "$1" in -o|-O) out=$2; shift;; esac; shift; done
printf '%s\n' "$FAKE_BODY" > "$out"
`
	for name, body := range map[string]string{"curl": fake, "wget": fake, "id": "#!/bin/sh\necho 0\n", "env": "#!/bin/sh\necho ran > ran\n",
		"uname": "#!/bin/sh\ncase \"$1\" in -m) echo x86_64;; *) echo 3.0.101-63-default;; esac\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		body string
		ran  bool
	}{{"the real hcimig build", true}, {"somebody else's program", false}} {
		dir := t.TempDir()
		cmd := exec.Command("sh", "-c", cmds["linux_old"])
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "FAKE_BODY="+c.body)
		out, _ := cmd.CombinedOutput()
		_, err := os.Stat(filepath.Join(dir, "ran"))
		if (err == nil) != c.ran {
			t.Errorf("%q: run %v, want %v: %s", c.body, err == nil, c.ran, out)
		}
		urls := readFileString(filepath.Join(dir, "urls"))
		if !strings.Contains(urls, "/dl/auto?os=linux&arch=x86_64&kernel=3.0.101") || strings.Contains(urls, "JOIN-CODE") {
			t.Errorf("asked over plain HTTP: %q", urls)
		}
	}
}

// The short commands: the manager's key is pinned in each, the Linux one is
// run here with a curl that refuses anything else, as root and with sudo.
func TestShortInstallCommands(t *testing.T) {
	m, _ := testManager(t)
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	exe := []byte("the windows program")
	if err := os.WriteFile(filepath.Join(m.cfg.DistDir, "hcimig-windows-amd64.exe"), exe, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(exe)
	m.mu.Lock()
	cmds := m.enrollCommands(false, "JOIN-CODE")
	far := m.enrollCommands(true, "JOIN-CODE")
	spki, fp := m.spki, strings.ToUpper(m.fp)
	m.mu.Unlock()
	for where, c := range map[string]map[string]string{"here": cmds, "another site": far} {
		if !strings.Contains(c["linux"], "k='sha256//"+spki+"'; ") || strings.Count(c["linux"], `--pinnedpubkey "$k"`) != 2 {
			t.Errorf("%s, linux: the key is not pinned: %s", where, c["linux"])
		}
		for _, k := range []string{"windows", "hyperv"} {
			if n := len(c[k]); n > 900 {
				t.Errorf("%s, %s: %d characters: %s", where, k, n, c[k])
			}
			// Run on a Windows it is not for (7 to 8.1, Server 2008 R2 to
			// 2012 R2, 32-bit) it says so and does nothing else: before, it
			// asked for an open port there (the owner, 2026-12-25: people
			// copy what is shown and are stuck at the error).
			guard, rest, ok := strings.Cut(c[k], "}else{")
			if !ok || !strings.HasPrefix(guard, `if(!$env:ProgramW6432 -or "$(cmd /c ver)" -match ' 6\.'){'hcimig: `) || !strings.Contains(guard, "Choose this Windows on the page") || !strings.HasSuffix(rest, "}") {
				t.Errorf("%s, %s: no word for a Windows it is not for: %s", where, k, c[k])
			}
			c[k] = strings.TrimSuffix(rest, "}")
			// No file came: said with the port to open, before anything
			// speaks of the file.
			came, run := strings.Index(c[k], "Test-Path $f"), strings.Index(c[k], "JOIN-CODE")
			// A file left by an interrupted attempt is not taken for it.
			if old, get := strings.Index(c[k], "del $f"), strings.Index(c[k], "/dl/auto?"); old < 0 || get < old || came < get {
				t.Errorf("%s, %s: a file left behind could be run: %s", where, k, c[k])
			}
			if run < came || !strings.Contains(c[k], "{'hcimig: no program came from ") || !strings.Contains(c[k], ". Open TCP ") {
				t.Errorf("%s, %s: a closed port is not named: %s", where, k, c[k])
			}
			if where == "here" {
				// Plain HTTP: run only inside the check of the file.
				check := strings.Index(c[k], "elseif((Get-FileHash $f).Hash -eq '"+strings.ToUpper(hex.EncodeToString(sum[:]))+"'){")
				if check < came || run < check || strings.Index(c[k], "}else{") < run {
					t.Errorf("%s: run without the check of the file: %s", k, c[k])
				}
				// What PowerShell refuses where programs are controlled.
				for _, no := range []string{"New-Object", "[", "::", ")."} {
					if strings.Contains(strings.Replace(c[k], "(Get-FileHash $f).Hash", "", 1), no) {
						t.Errorf("%s: %q does not run in Constrained Language Mode: %s", k, no, c[k])
					}
				}
			} else if !strings.Contains(c[k], "Callback={'"+fp+"' -contains") || strings.Contains(c[k], "http://") {
				t.Errorf("%s, %s: the certificate is not pinned: %s", where, k, c[k])
			}
		}
	}
	// The file the Windows line asks for is the one whose sum it carries
	// (the lab, 2026-12-15: "ver=10" was served the build for older Windows).
	if err := os.WriteFile(filepath.Join(m.cfg.DistDir, "hcimig-windows-amd64-legacy.exe"), []byte("for older Windows"), 0o644); err != nil {
		t.Fatal(err)
	}
	for where, c := range map[string]string{"here": cmds["windows"], "another site": far["windows"]} {
		i := strings.Index(c, "/dl/auto?")
		w := httptest.NewRecorder()
		m.hAutoDownload(w, httptest.NewRequest("GET", c[i:i+strings.Index(c[i:], "'")], nil))
		if w.Code != 200 || w.Body.String() != string(exe) {
			t.Errorf("%s: %s gets %d %q", where, c[i:i+40], w.Code, w.Body.String())
		}
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh here")
	}
	for _, sudo := range []bool{true, false} {
		bin, dir := t.TempDir(), t.TempDir()
		files := map[string]string{
			"curl":  "#!/bin/sh\necho \"$*\" > curl-args\nwhile [ $# -gt 0 ]; do case \"$1\" in -o) out=$2; shift;; esac; shift; done\nprintf '#!/bin/sh\\necho \"$HCIMIG_ENROLL $*\" > ran\\n' > \"$out\"\n",
			"uname": "#!/bin/sh\ncase \"$1\" in -m) echo x86_64;; *) echo 5.14.0;; esac\n",
		}
		if sudo {
			files["sudo"] = "#!/bin/sh\necho yes > used-sudo\nexec \"$@\"\n"
		}
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, p := range []string{"env", "chmod", "rm"} {
			if real, err := exec.LookPath(p); err == nil {
				os.Symlink(real, filepath.Join(bin, p))
			}
		}
		sh, _ := exec.LookPath("sh")
		os.Symlink(sh, filepath.Join(bin, "sh"))
		cmd := exec.Command(sh, "-c", cmds["linux"])
		cmd.Dir, cmd.Env = dir, []string{"PATH=" + bin}
		out, _ := cmd.CombinedOutput()
		if got := readFileString(filepath.Join(dir, "ran")); !strings.HasPrefix(got, "JOIN-CODE agent --manager https://") {
			t.Errorf("sudo %v: ran %q: %s", sudo, got, out)
		}
		if a := readFileString(filepath.Join(dir, "curl-args")); !strings.Contains(a, "os=linux&arch=x86_64&kernel=5.14.0") || strings.Contains(a, "JOIN-CODE") {
			t.Errorf("sudo %v: curl was given %q", sudo, a)
		}
		if _, err := os.Stat(filepath.Join(dir, "used-sudo")); (err == nil) != sudo {
			t.Errorf("sudo there: %v, used: %v", sudo, err == nil)
		}
		if _, err := os.Stat(filepath.Join(dir, "hcimig-agent")); err == nil {
			t.Error("the downloaded file stayed")
		}
	}
	// An older Linux: its curl and wget do not know the option that pins the
	// key. Nothing is run, and the line says which command to take.
	bin, dir := t.TempDir(), t.TempDir()
	for name, body := range map[string]string{"curl": "#!/bin/sh\necho 'curl: option --pinnedpubkey: is unknown' >&2\nexit 2\n", "wget": "#!/bin/sh\necho 'wget: unrecognized option' >&2\nexit 2\n",
		"uname": "#!/bin/sh\ncase \"$1\" in -m) echo x86_64;; *) echo 3.10.0-1160.el7;; esac\n", "sudo": "#!/bin/sh\necho yes > used-sudo\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("sh", "-c", cmds["linux"])
	cmd.Dir, cmd.Env = dir, []string{"PATH=" + bin + ":" + os.Getenv("PATH")}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "An older Linux? Choose it on the page") || !strings.Contains(string(out), fmt.Sprintf("Open TCP %d from here to %s", m.cfg.HTTPPort, m.advertise())) {
		t.Errorf("an older Linux: %v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "used-sudo")); err == nil {
		t.Error("something was run although nothing came")
	}
}
