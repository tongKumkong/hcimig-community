package manager

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/proto"
)

func bcConfig(t *testing.T, dir string) Config {
	return Config{DataDir: dir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard}
}

// bcStart starts a manager on dir as the command does, and returns the
// fingerprint of the certificate it serves.
func bcStart(t *testing.T, dir string) (*Manager, string) {
	t.Helper()
	m, err := New(bcConfig(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m, m.fp
}

func bcRestore(t *testing.T, m *Manager, body []byte) (int, map[string]interface{}) {
	t.Helper()
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	code, rb := apiPost(t, m, srv.URL+"/api/restore", string(body))
	var out map[string]interface{}
	json.Unmarshal(rb, &out)
	return code, out
}

// Every agent trusts the manager's certificate and no other. A backup did
// not carry it, so all of them refused a manager restored on a new VM.
func TestRestoredManagerShowsTheCertificateItsAgentsTrust(t *testing.T) {
	dir1, dir2 := t.TempDir(), t.TempDir()
	m1, fp1 := bcStart(t, dir1)
	srv := httptest.NewServer(m1.Handler())
	code, file := apiDo(t, m1, "GET", srv.URL+"/api/backup", "")
	srv.Close()
	id1 := m1.ID
	m1.Close()
	if code != 200 {
		t.Fatalf("backup: %d", code)
	}

	m2, fp2 := bcStart(t, dir2)
	if fp2 == fp1 {
		t.Fatal("two managers with one certificate before the restore")
	}
	code, out := bcRestore(t, m2, file)
	if code != 200 || out["certificate"] != true || out["note"] != nil {
		t.Fatalf("restore: %d %v", code, out)
	}
	m2.Close()
	m3, fp3 := bcStart(t, dir2)
	id3 := m3.ID
	m3.Close()
	if id3 != id1 || fp3 != fp1 {
		t.Fatalf("restored: id %s (want %s), certificate %.12s (want %.12s)", id3, id1, fp3, fp1)
	}
	// What it replaced is kept, and the key stays closed to others.
	if kept, _ := filepath.Glob(filepath.Join(dir2, "manager.*.before-restore-*")); len(kept) != 2 {
		t.Fatalf("the replaced certificate: %v", kept)
	}
	if _, key := proto.CertFiles(dir2); true {
		if fi, err := os.Stat(key); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("the restored key: %v %v", fi, err)
		}
	}

	// The same file on the manager it came from changes no certificate.
	m4, _ := bcStart(t, dir1)
	if code, out := bcRestore(t, m4, file); code != 200 || out["note"] != nil {
		t.Fatalf("restore on the same manager: %d %v", code, out)
	}
	m4.Close()
	m5, fp5 := bcStart(t, dir1)
	m5.Close()
	if kept, _ := filepath.Glob(filepath.Join(dir1, "manager.*.before-restore-*")); fp5 != fp1 || len(kept) != 0 {
		t.Fatalf("the same manager: certificate %.12s (want %.12s), put aside %v", fp5, fp1, kept)
	}
}

// A file of an earlier release has no certificate: it is restored, the
// manager keeps its own, and the answer says what that means.
func TestRestoreOfABackupWithoutTheCertificate(t *testing.T) {
	m1, _ := bcStart(t, t.TempDir())
	srv := httptest.NewServer(m1.Handler())
	_, file := apiDo(t, m1, "GET", srv.URL+"/api/backup", "")
	srv.Close()
	m1.Close()
	var b map[string]json.RawMessage
	if err := json.Unmarshal(file, &b); err != nil || b["certificate"] == nil {
		t.Fatalf("the backup has no certificate: %v", err)
	}
	whole := b["certificate"]
	delete(b, "certificate")
	older, _ := json.Marshal(b)

	dir2 := t.TempDir()
	m2, fp2 := bcStart(t, dir2)
	code, out := bcRestore(t, m2, older)
	note, _ := out["note"].(string)
	if code != 200 || out["certificate"] != false || !strings.Contains(note, "manager.crt and manager.key") {
		t.Fatalf("restore: %d %v", code, out)
	}
	m2.Close()
	m3, fp3 := bcStart(t, dir2)
	if fp3 != fp2 {
		t.Fatalf("the manager lost its own certificate: %.12s, was %.12s", fp3, fp2)
	}

	// A certificate with another one's key: nothing of the file is taken.
	other, _, err := proto.LoadOrCreateCert(t.TempDir())
	if err != nil || len(other.Certificate) == 0 {
		t.Fatal(err)
	}
	var c BackupCert
	json.Unmarshal(whole, &c)
	otherDir := t.TempDir()
	proto.LoadOrCreateCert(otherDir)
	_, kf := proto.CertFiles(otherDir)
	kb, _ := os.ReadFile(kf)
	c.Key = string(kb)
	b["certificate"], _ = json.Marshal(c)
	mixed, _ := json.Marshal(b)
	code, out = bcRestore(t, m3, mixed)
	m3.Close()
	if _, err := os.Stat(filepath.Join(dir2, "restore-pending.json")); code != 400 || !os.IsNotExist(err) {
		t.Fatalf("a certificate with another key: %d %v, staged: %v", code, out, err == nil)
	}
	// The same file put there by hand is not applied at the start either.
	os.WriteFile(filepath.Join(dir2, "restore-pending.json"), mixed, 0o600)
	m4, fp4 := bcStart(t, dir2)
	m4.Close()
	if refused, _ := filepath.Glob(filepath.Join(dir2, "restore-refused-*")); fp4 != fp2 || len(refused) != 1 {
		t.Fatalf("staged by hand: certificate %.12s (want %.12s), refused %v", fp4, fp2, refused)
	}
}

// A damaged certificate was replaced without a word, and every agent then
// refused the manager. The old files are kept and the start says so; files
// the system does not let the manager read end the start instead.
func TestDamagedCertificateIsKeptAndTold(t *testing.T) {
	dir := t.TempDir()
	m1, fp1 := bcStart(t, dir)
	m1.Close()
	cf, kf := proto.CertFiles(dir)
	if err := os.WriteFile(kf, nil, 0o600); err != nil { // cut to nothing by a power loss
		t.Fatal(err)
	}
	m2, fp2 := bcStart(t, dir)
	m2.mu.Lock()
	note := m2.unreadableNote()
	m2.mu.Unlock()
	m2.Close()
	kept, _ := filepath.Glob(filepath.Join(dir, "manager.*.unreadable-*"))
	if fp2 == fp1 || len(kept) != 2 || !strings.Contains(note, "certificate") {
		t.Fatalf("a damaged key: kept %v, note %q", kept, note)
	}
	m3, fp3 := bcStart(t, dir)
	n3 := m3.unreadableNote()
	m3.Close()
	if fp3 != fp2 || n3 != "" {
		t.Fatalf("the next start: certificate %.12s (want %.12s), note %q", fp3, fp2, n3)
	}

	// Not readable at all (here a folder in its place): no new certificate.
	os.Remove(cf)
	if err := os.Mkdir(cf, 0o700); err != nil {
		t.Fatal(err)
	}
	m4, err := New(bcConfig(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer m4.Close()
	if err := m4.Prepare(); err == nil || !strings.Contains(err.Error(), "certificate cannot be read") {
		t.Fatalf("a certificate that cannot be read: %v", err)
	}
}
