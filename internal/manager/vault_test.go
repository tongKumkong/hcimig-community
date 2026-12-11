package manager

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

func managerAt(t *testing.T, dir string, inMemory bool) *Manager {
	t.Helper()
	m, err := New(Config{DataDir: dir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard, DataInMemory: inMemory})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

func dirHolds(t *testing.T, dir, needle string) []string {
	t.Helper()
	var hits []string
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(needle)) {
			hits = append(hits, filepath.Base(p))
		}
		return nil
	})
	return hits
}

// Platform sign-ins come back after a restart of the manager; the password
// is in no file in clear; switching the feature off erases what was kept.
func TestSigninsSurviveRestart(t *testing.T) {
	const pw = "Vc3nter-Pass-7f3a91"
	dir := t.TempDir()
	m := managerAt(t, dir, false)
	m.addConnection(&Connection{Name: "vc1", Kind: "vsphere", URL: "https://vc1.example", User: "administrator@vsphere.local", password: pw})
	m.addConnection(&Connection{Name: "hci1", Kind: "hci", URL: "https://hci1.example", User: "admin", password: pw + "-hci"})
	if hits := dirHolds(t, dir, pw); len(hits) > 0 {
		t.Fatalf("the password is readable in %v", hits)
	}
	for _, f := range []string{"signins.json", "signins.key"} {
		fi, err := os.Stat(filepath.Join(dir, f))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s has mode %v, want 0600", f, fi.Mode().Perm())
		}
	}
	if b := stateBytes(t, dir); bytes.Contains(b, []byte("signins")) && bytes.Contains(b, []byte("box")) {
		t.Fatal("state.json carries the kept sign-ins")
	}

	// Restart.
	m2 := managerAt(t, dir, false)
	if got := m2.Conns["vc1"].password; got != pw {
		t.Fatalf("vc1 after restart: password not restored")
	}
	if got := m2.Conns["hci1"].password; got != pw+"-hci" {
		t.Fatalf("hci1 after restart: password not restored")
	}
	if v := m2.connView(); len(v) != 2 || v[0]["unlocked"] != true || v[1]["unlocked"] != true {
		t.Fatalf("connections not shown as signed in after the restart: %v", v)
	}

	// A connection whose address changed on disk does not get the old
	// password (it would be sent to another server).
	m2.mu.Lock()
	m2.Conns["vc1"].URL = "https://other.example"
	m2.save()
	m2.mu.Unlock()
	m3 := managerAt(t, dir, false)
	if m3.Conns["vc1"].password != "" {
		t.Fatal("a kept password was given to a connection with another address")
	}
	if m3.Conns["hci1"].password == "" {
		t.Fatal("the untouched connection lost its sign-in")
	}

	// Removing a connection removes its kept sign-in; a damaged or foreign
	// key file means "ask again", never a crash.
	m3.mu.Lock()
	delete(m3.Conns, "vc1")
	m3.vaultSave()
	m3.mu.Unlock()
	if b, _ := os.ReadFile(filepath.Join(dir, "signins.json")); bytes.Contains(b, []byte("vc1")) {
		t.Fatal("the removed connection is still in the kept sign-ins")
	}
	os.WriteFile(filepath.Join(dir, "signins.key"), bytes.Repeat([]byte{7}, 32), 0o600)
	m4 := managerAt(t, dir, false)
	if m4.Conns["hci1"].password != "" {
		t.Fatal("a sign-in opened with a foreign key")
	}

	// Switched off: nothing is kept, and what was kept is erased.
	m4.addConnection(&Connection{Name: "hci1", Kind: "hci", URL: "https://hci1.example", User: "admin", password: pw})
	if _, err := os.Stat(filepath.Join(dir, "signins.json")); err != nil {
		t.Fatal("signing in again did not keep the sign-in")
	}
	m4.mu.Lock()
	m4.Options.ForgetSignins = true
	m4.save()
	m4.vaultSave()
	m4.mu.Unlock()
	for _, f := range []string{"signins.json", "signins.key"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Fatalf("%s is still there after the switch was turned off", f)
		}
	}
	if m4.Conns["hci1"].password != pw {
		t.Fatal("switching off must not sign the running manager out")
	}
	if m5 := managerAt(t, dir, false); m5.Conns["hci1"].password != "" {
		t.Fatal("a sign-in survived although keeping them is switched off")
	}
}

// A manager whose data lives in memory writes no sign-ins at all.
func TestSigninsNotWrittenWithoutDataDisk(t *testing.T) {
	dir := t.TempDir()
	m := managerAt(t, dir, true)
	m.addConnection(&Connection{Name: "vc1", Kind: "vsphere", URL: "https://vc1.example", User: "u", password: "Secret-Pass-112233"})
	for _, f := range []string{"signins.json", "signins.key"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Fatalf("%s written although the data is in memory only", f)
		}
	}
	m.mu.Lock()
	ov := m.optionsView()
	m.mu.Unlock()
	if ov["keep_signins"] != true || ov["signins_kept"] != false || ov["persistent"] != false {
		t.Fatalf("options view: %v", ov)
	}
}

// The diagnostics bundle never carries the kept sign-ins or their key.
func TestBundleHasNoSignins(t *testing.T) {
	const pw = "Bundle-Pass-55aa66bb"
	dir := t.TempDir()
	m := managerAt(t, dir, false)
	m.addConnection(&Connection{Name: "vc1", Kind: "vsphere", URL: "https://vc1.example", User: "u", password: pw})
	key, _ := os.ReadFile(filepath.Join(dir, "signins.key"))
	box, _ := os.ReadFile(filepath.Join(dir, "signins.json"))
	tmp := t.TempDir()
	snap, err := m.snapshot("")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.prepareBundle(tmp, "", snap); err != nil {
		t.Fatal(err)
	}
	if hits := dirHolds(t, tmp, pw); len(hits) > 0 {
		t.Fatalf("the password is in the bundle: %v", hits)
	}
	if hits := dirHolds(t, tmp, string(key)); len(hits) > 0 {
		t.Fatalf("the key is in the bundle: %v", hits)
	}
	i := bytes.Index(box, []byte(`"box": "`))
	if i < 0 {
		t.Fatal("no box in signins.json")
	}
	sealed := string(box[i+8 : i+8+24])
	if hits := dirHolds(t, tmp, sealed); len(hits) > 0 {
		t.Fatalf("the sealed sign-in is in the bundle: %v", hits)
	}
}

// The VMs the manager reads itself are remembered across a restart.
func TestLocalVMsRemembered(t *testing.T) {
	dir := t.TempDir()
	m := managerAt(t, dir, false)
	c := &Connection{Name: "vc1", Kind: "vsphere", URL: "https://vc1.example", User: "u", password: "Local-Pass-998877"}
	m.addConnection(c)
	m.rememberLocal(c, "vm-1", "web01")
	m.rememberLocal(c, "vm-1", "web01") // twice is once
	m.rememberLocal(c, "vm-2", "db01")
	m2 := managerAt(t, dir, false)
	if l := m2.Conns["vc1"].Local; len(l) != 2 || l[0].VM != "vm-1" || l[1].Name != "db01" {
		t.Fatalf("after restart: %+v", l)
	}
	// Signing in again keeps the list.
	m2.addConnection(&Connection{Name: "vc1", Kind: "vsphere", URL: "https://vc1.example", User: "u", password: "Local-Pass-998877"})
	if len(m2.Conns["vc1"].Local) != 2 {
		t.Fatal("signing in again lost the list of VMs")
	}
	if !m2.forgetLocal(m2.Conns["vc1"], "vm-1") || m2.forgetLocal(m2.Conns["vc1"], "vm-1") {
		t.Fatal("forgetLocal: first call true, second false expected")
	}
	if l := managerAt(t, dir, false).Conns["vc1"].Local; len(l) != 1 || l[0].VM != "vm-2" {
		t.Fatalf("after detach and restart: %+v", l)
	}
}

// A copy pass that a restart of the manager interrupted continues by
// itself; a cutover does not.
func TestPassInterruptedByRestartContinues(t *testing.T) {
	dir := t.TempDir()
	m := managerAt(t, dir, false)
	src := agentWithFiles(t, m, "src-r1", "52:54:00:00:0b:01", nil)
	j1, _ := readyJob(t, m, src, &Job{Name: "r1"})
	src2 := agentWithFiles(t, m, "src-r2", "52:54:00:00:0b:02", nil)
	j2, _ := readyJob(t, m, src2, &Job{Name: "r2"})
	m.mu.Lock()
	m.Jobs[j1.ID].State = "syncing"
	m.Jobs[j2.ID].State = "cutover"
	m.save()
	m.mu.Unlock()

	m2 := managerAt(t, dir, false)
	a, b := m2.Jobs[j1.ID], m2.Jobs[j2.ID]
	if a.State != "failed" || a.RetryAt == nil || a.RetryFinal || !strings.Contains(a.Detail, "continues by itself") {
		t.Fatalf("interrupted copy: state %s retry %v detail %q", a.State, a.RetryAt, a.Detail)
	}
	if d := time.Until(*a.RetryAt); d < 30*time.Second || d > restartResumeAfter+time.Second {
		t.Fatalf("continues in %s", d)
	}
	if b.State != "failed" || b.RetryAt != nil || !strings.Contains(b.Detail, "run it again") {
		t.Fatalf("interrupted cutover must wait for a person: state %s retry %v detail %q", b.State, b.RetryAt, b.Detail)
	}
}

// The source does not need the manager to copy. A copy that ran on while
// the manager restarted is taken up again at the source's next report, and
// the automatic try it refuses is withdrawn (the lab, release 145's start:
// both stayed "failed" while they copied, and the copy's end was not taken).
func TestCopyThatRanThroughARestartIsTakenBack(t *testing.T) {
	for _, tryFirst := range []bool{false, true} {
		dir := t.TempDir()
		m := managerAt(t, dir, false)
		src := agentWithFiles(t, m, "src-r3", "52:54:00:00:0b:03", nil)
		j0, _ := readyJob(t, m, src, &Job{Name: "r3"})
		m.mu.Lock()
		if err := m.startPass(m.Jobs[j0.ID], false); err != nil {
			t.Fatal(err)
		}
		m.save()
		m.mu.Unlock()

		m2 := managerAt(t, dir, false)
		j, n := m2.Jobs[j0.ID], m2.Nodes[src.ID]
		if j.State != "failed" || j.RetryAt == nil || j.LostPass != 1 || j.PassNo != 1 {
			t.Fatalf("after the restart: state %q, retry planned %v, lost pass %d, pass %d", j.State, j.RetryAt != nil, j.LostPass, j.PassNo)
		}
		if tryFirst {
			m2.mu.Lock()
			n.LastSeen = time.Now()
			at := time.Now().Add(-time.Second)
			j.RetryAt = &at
			m2.mu.Unlock()
			m2.schedulerTick()
			m2.mu.Lock()
			if j.State != "syncing" || j.PassNo != 2 {
				t.Fatalf("after the automatic try: state %q (%s), pass %d", j.State, j.Detail, j.PassNo)
			}
			m2.mu.Unlock()
			if err := m2.report(n.ID, n.Secret, &Report{Job: j.ID, Pass: 2, Done: true, Error: SourceBusy + ": that copy runs since 07:12:56 UTC (21m25s)"}); err != nil {
				t.Fatal(err)
			}
		} else if err := m2.report(n.ID, n.Secret, &Report{Job: j.ID, Pass: 1, Progress: &transfer.Progress{}}); err != nil {
			t.Fatal(err)
		}
		m2.mu.Lock()
		if j.State != "syncing" || j.PassNo != 1 || len(j.Passes) != 1 || j.RetryAt != nil {
			t.Fatalf("try first %v: the copy that ran on is not taken back: state %q (%s), pass %d, %d pass records, retry planned %v", tryFirst, j.State, j.Detail, j.PassNo, len(j.Passes), j.RetryAt != nil)
		}
		m2.mu.Unlock()
		if err := m2.report(n.ID, n.Secret, &Report{Job: j.ID, Pass: 1, Done: true, Result: &transfer.SendResult{}}); err != nil {
			t.Fatal(err)
		}
		m2.mu.Lock()
		if j.State != "synced" || !j.Passes[0].OK || j.LostPass != 0 {
			t.Fatalf("try first %v: the end of the copy is not taken: state %q (%s), pass %+v", tryFirst, j.State, j.Detail, j.Passes[0])
		}
		m2.mu.Unlock()
	}
}

// forgetSignins switches keeping sign-ins off, as the Settings switch does:
// after the next restart the manager has no platform passwords.
func forgetSignins(m *Manager) {
	m.mu.Lock()
	m.Options.ForgetSignins = true
	m.save()
	m.vaultSave()
	m.mu.Unlock()
}

// The manager-wide diagnostics file carries the end of the kept system log
// (masked) and nothing of the kept sign-ins.
func TestManagerBundleSystemLogAndNoSignins(t *testing.T) {
	const pw = "MgrBundle-Pass-1029aa"
	dir := t.TempDir()
	m := managerAt(t, dir, false)
	m.addConnection(&Connection{Name: "vc1", Kind: "vsphere", URL: "https://vc1.example", User: "u", password: pw})
	key, _ := os.ReadFile(filepath.Join(dir, "signins.key"))
	sl := filepath.Join(dir, "system-log")
	os.MkdirAll(sl, 0o700)
	os.WriteFile(filepath.Join(sl, "system.log.1"), []byte("older line\n"), 0o600)
	os.WriteFile(filepath.Join(sl, "system.log"), []byte("2026-12-02T01:00:00 kernel: e1000 link up\n2026-12-02T01:00:01 login with "+pw+"\n"), 0o600)
	tmp := t.TempDir()
	order, err := m.prepareManagerBundle(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(order, " "), "system.log") {
		t.Fatalf("system.log not in the bundle: %v", order)
	}
	b, _ := os.ReadFile(filepath.Join(tmp, "system.log"))
	if !bytes.Contains(b, []byte("e1000 link up")) || !bytes.HasPrefix(b, []byte("older line\n")) {
		t.Fatalf("system.log in the bundle: %q", b)
	}
	if hits := dirHolds(t, tmp, pw); len(hits) > 0 {
		t.Fatalf("a password is in the bundle: %v", hits)
	}
	if hits := dirHolds(t, tmp, string(key)); len(hits) > 0 {
		t.Fatalf("the sign-in key is in the bundle: %v", hits)
	}
	// Only the end of a long log is taken, cut at a line start.
	long := bytes.Repeat([]byte("0123456789abcdef0123456789abcde\n"), 4096) // 128 KiB
	os.WriteFile(filepath.Join(sl, "system.log"), long, 0o600)
	tail := systemLogTail(sl, 1000)
	if len(tail) == 0 || len(tail) > 1000 || !bytes.HasPrefix(tail, []byte("0123456789abcdef")) {
		t.Fatalf("tail: %d bytes, starts %q", len(tail), tail[:20])
	}
	if systemLogTail(filepath.Join(dir, "nothing-here"), 1000) != nil {
		t.Fatal("no log must give nothing")
	}
}
