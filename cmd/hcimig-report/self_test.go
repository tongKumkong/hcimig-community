package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io/ioutil"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A Windows without PowerShell: the program writes the report and sends it.
func TestSelfReport(t *testing.T) {
	var g got
	s, fp := manager(t, 200, &g, tls.VersionTLS12)
	d := t.TempDir()
	f := selfFiles{dir: d, log: filepath.Join(d, "log"), result: filepath.Join(d, "result")}
	put := func(p, b string) {
		if err := ioutil.WriteFile(p, []byte(b), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(d, "report.conf"), "job=j1\r\ntoken=c0de\r\nurl="+s.URL+"\r\nfp="+fp+"\r\nlimit=5\r\nretry=10 30\r\n")
	put(f.log, strings.Repeat("old\r\n", 70)+"the installer reports a failure: \"x\" \xff\r\n")
	put(f.result, "\x02") // all Vista got from the platform's installer
	say := func(args ...string) report {
		t.Helper()
		var out bytes.Buffer
		if rc := selfReport(args, f, map[string]string{"system": "windows"}, &out, func(time.Duration) { t.Error("waited") }); rc != sent {
			t.Fatalf("%v: %d %s", args, rc, out.String())
		}
		if !strings.Contains(out.String(), "hcimig: report '"+args[0]+"': sent to ") || strings.Contains(out.String(), "c0de") {
			t.Errorf("said: %q", out.String())
		}
		var r report
		if err := json.Unmarshal([]byte(g.body), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := say("start", "0", "na", "na", "2"); r.Job != "j1" || *r.Try != 0 || r.Exit != nil || r.Wrapper != "start of Windows 2" || r.Tool != "hcimig" || r.Seconds != nil {
		t.Errorf("start: %+v", r)
	}
	say("try", "1")
	r := say("gave-up", "5", "0", "vendor-result-file")
	if *r.Try != 5 || *r.Exit != 0 || r.Stage != "vendor-result-file" || r.Seconds == nil || *r.Seconds > 5 {
		t.Errorf("gave-up: %+v", r)
	}
	if n := strings.Count(r.Text, "\n"); n != 59 || !strings.Contains(r.Text, `reports a failure: "x"`) || strings.Contains(r.Text, "InstallResult") {
		t.Errorf("text (%d line ends): %q", n, r.Text)
	}
	put(f.result, "Failed to install FastIO disk driver\r\n")
	if r := say("failed", "1", "0"); !strings.HasSuffix(r.Text, "InstallResult:\nFailed to install FastIO disk driver") {
		t.Errorf("failed: %q", r.Text)
	}
}

func TestSelfReportNobodyThere(t *testing.T) {
	d := t.TempDir()
	if err := ioutil.WriteFile(filepath.Join(d, "report.conf"), []byte("job=j\ntoken=x\nurl=https://127.0.0.1:1\nfp=00\nlimit=1\nretry=10 30\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var waits []time.Duration
	var out bytes.Buffer
	if rc := selfReport([]string{"ok", "1", "0", "na"}, selfFiles{dir: d}, nil, &out, func(w time.Duration) { waits = append(waits, w) }); rc != notSent || len(waits) != 2 || waits[1] != 30*time.Second {
		t.Errorf("%d %v %s", rc, waits, out.String())
	}
}

func TestRegFacts(t *testing.T) {
	e := map[string]string{}
	regFacts("\r\nHKEY_LOCAL_MACHINE\\SOFTWARE\r\n    ProductName    REG_SZ    Windows Vista (TM) Business\r\n    CurrentBuildNumber    REG_SZ    6002\r\n    EditionID    REG_SZ    Business\r\n    InstallDate    REG_DWORD    0x1\r\n", e)
	if e["os_name"] != "Windows Vista (TM) Business" || e["build"] != "6002" || e["edition"] != "Business" || len(e) != 3 {
		t.Errorf("%v", e)
	}
}
