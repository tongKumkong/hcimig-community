package manager

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// backDriver is a destination hcimig operates whose restart of a new VM can
// be looked into, or fail.
type backDriver struct {
	*groupDriver
	during func() error
}

func (d *backDriver) Reimage(vm *dest.VM) error {
	d.note("reimage " + vm.Name)
	if d.during != nil {
		return d.during()
	}
	return nil
}

const backMAC = "00:50:56:11:22:33"

// backWorld: a copied machine on such a destination. Its new VM reported from
// 192.0.2.5 and is silent since 100 seconds. claim: a machine that reports as
// a new VM from an address, with a key (the current one when "") and network
// cards (the new VM's when none is named).
type backWorld struct {
	*testing.T
	m   *Manager
	url string
	drv *backDriver
	j   *Job
	rcv *Node
}

func newBackWorld(t *testing.T) *backWorld {
	t.Helper()
	w := &backWorld{T: t, drv: &backDriver{groupDriver: &groupDriver{startErr: map[string]error{}, power: map[string]string{}}}}
	dest.Register("back-test", func(map[string]string) (dest.Driver, error) { return w.drv, nil })
	m, srv := testManager(t)
	w.m, w.url = m, srv.URL
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "back-test"}
	m.Nodes["src"] = &Node{ID: "src", Kind: "agent", Name: "db01", Secret: "s", LastSeen: time.Now(), Machine: &inventory.Machine{Hostname: "db01"}, wake: make(chan struct{}, 1)}
	w.rcv = &Node{ID: "rcv", Kind: "receiver", Name: "newvm", Secret: "old", Remote: "192.0.2.5", IPs: []string{"192.0.2.5"}, MACs: []string{backMAC}, JobID: "j", Run: "run-1",
		LastSeen: time.Now().Add(-100 * time.Second), wake: make(chan struct{}, 1)}
	m.Nodes["rcv"] = w.rcv
	w.j = &Job{ID: "j", Name: "db01", SourceNode: "src", Receiver: "rcv", State: "synced", Destination: "d", Path: "auto", Token: "tok", ImageGen: m.receiverKey().Gen, PassNo: 1,
		VM: &dest.VM{ID: "vm-1", Name: "db01", MACs: []string{backMAC}}, Spec: &dest.VMSpec{Name: "db01"},
		Passes: []Pass{{OK: true, Start: time.Now().Add(-time.Hour), Seconds: 100}}}
	m.Jobs["j"] = w.j
	m.track(w.j)
	return w
}

func (w *backWorld) claim(from, key string, macs ...string) (*Node, error) {
	return claimNewVM(w.m, from, key, macs...)
}

func claimNewVM(m *Manager, from, key string, macs ...string) (*Node, error) {
	if key == "" {
		key = rkey(m)
	}
	if len(macs) == 0 {
		macs = []string{backMAC}
	}
	return m.registerWith(&RegisterReq{Kind: "receiver", Name: "newvm", MACs: macs, IPs: []string{from}}, from, key, false)
}

func (w *backWorld) act(action string) (int, string) {
	w.Helper()
	code, b := apiPost(w.T, w.m, w.url+"/api/jobs/j/"+action, "")
	return code, string(b)
}

// see reads the job with the lock held.
func (w *backWorld) see(fn func(j *Job)) { w.m.mu.Lock(); defer w.m.mu.Unlock(); fn(w.j) }

// is fails unless the new VM is bound as the node it was, from to, with what
// was copied.
func (w *backWorld) is(n *Node, err error, to string) {
	w.Helper()
	if err != nil {
		w.Fatalf("the new VM at %s was refused: %v", to, err)
	}
	w.see(func(j *Job) {
		if n.ID != "rcv" || j.Receiver != "rcv" || n.JobID != "j" || !n.online() || n.Remote != to {
			w.Fatalf("taken as %s from %s, the job's new VM is %s", n.ID, n.Remote, j.Receiver)
		}
		if j.Claimed != nil || j.NewVMBack != nil || len(j.Passes) == 0 || j.State != "synced" {
			w.Fatalf("claim %+v, expected back %+v, %d copies, %s", j.Claimed, j.NewVMBack, len(j.Passes), j.State)
		}
		if a := j.NewVMAddr; a == nil || a.From != "192.0.2.5" || a.To != to {
			w.Fatalf("the change of address is not on the job: %+v", a)
		}
		if !loggedIn(j, "has another address now: "+to+", before 192.0.2.5") {
			w.Fatalf("not in the record:\n%s", logOf(j))
		}
	})
}

// The lab, 2026-12-25: hcimig restarted a new VM, DHCP gave it another
// address, and it was refused for good as a second machine. It is taken like
// a first report, whether it was silent before or reported until then; a
// network card more does not matter.
func TestNewVMRestartedByHcimigIsTakenAtAnotherAddress(t *testing.T) {
	for _, last := range []time.Duration{100 * time.Second, 2 * time.Second} {
		w := newBackWorld(t)
		w.see(func(*Job) { w.rcv.LastSeen = time.Now().Add(-last) })
		var early error
		w.drv.during = func() error { _, early = w.claim("192.0.2.77", ""); return nil }
		if code, b := w.act("reimage"); code != 200 {
			t.Fatalf("reimage: %d %s", code, b)
		}
		if early == nil || !strings.Contains(early.Error(), "being restarted now") {
			t.Fatalf("a claim while the platform restarts the VM: %v", early)
		}
		w.see(func(j *Job) {
			if j.Claimed != nil || j.NewVMBack == nil || j.RecordLost == nil || !j.RecordLost.Reimage {
				t.Fatalf("after the restart: claim %+v, expected back %+v, record %+v", j.Claimed, j.NewVMBack, j.RecordLost)
			}
		})
		n, err := w.claim("192.0.2.77", "", "00:50:56:99:99:99", backMAC)
		w.is(n, err, "192.0.2.77")
	}
}

// Another key or other network cards are never the new VM, also while it is
// expected back; and an address that changed is asked about again when
// something else restarted the VM later.
func TestNewVMExpectedBackAdmitsNobodyElse(t *testing.T) {
	w := newBackWorld(t)
	if code, b := w.act("reimage"); code != 200 {
		t.Fatalf("reimage: %d %s", code, b)
	}
	if _, err := w.claim("192.0.2.77", "not-the-key"); err == nil {
		t.Fatal("a wrong key was taken")
	}
	if _, err := w.claim("192.0.2.77", "", "00:50:56:99:99:99"); err == nil {
		t.Fatal("other network cards were taken")
	}
	w.see(func(j *Job) {
		if j.NewVMBack == nil || j.Claimed != nil {
			t.Fatalf("a stranger changed the job: expected back %+v, claim %+v", j.NewVMBack, j.Claimed)
		}
	})
	n, err := w.claim("192.0.2.77", "")
	w.is(n, err, "192.0.2.77")
	w.see(func(*Job) { w.rcv.LastSeen = time.Now().Add(-100 * time.Second) })
	if _, err := w.claim("192.0.2.78", ""); err == nil {
		t.Fatal("restarted by something else, it was taken without a person")
	}
}

// The manager is stopped after the restart, or in the middle of it: the one
// that comes next still knows that hcimig restarted the VM.
func TestNewVMExpectedBackOutlivesTheManager(t *testing.T) {
	for _, middle := range []bool{false, true} {
		w := newBackWorld(t)
		left := t.TempDir()
		keep := func() error { return os.CopyFS(left, os.DirFS(w.m.cfg.DataDir)) }
		if middle {
			w.see(func(*Job) { w.rcv.LastSeen = time.Now() })
			w.drv.during = keep
		}
		if code, b := w.act("reimage"); code != 200 {
			t.Fatalf("reimage: %d %s", code, b)
		}
		if !middle {
			if err := errors.Join(w.m.Flush(), keep()); err != nil {
				t.Fatal(err)
			}
		}
		m, err := New(Config{DataDir: left, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: filepath.Join(left, "dist"), LogOut: io.Discard})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		w.m = m
		w.see(func(*Job) { w.j, w.rcv = m.Jobs["j"], m.Nodes["rcv"] })
		if middle {
			// It reported once more before it was switched off.
			w.see(func(j *Job) { w.rcv.LastSeen = j.NewVMBack.At.Add(time.Second) })
			if _, err := w.claim("192.0.2.77", ""); err == nil || !strings.Contains(err.Error(), "Trying again by itself") {
				t.Fatalf("a moment after its last report: %v", err)
			}
			w.see(func(j *Job) {
				if j.Claimed != nil {
					t.Fatalf("taken for a second machine: %+v", j.Claimed)
				}
				w.rcv.LastSeen = time.Now().Add(-100 * time.Second)
			})
		}
		n, err := w.claim("192.0.2.77", "")
		w.is(n, err, "192.0.2.77")
	}
}

// The new VM still reports with the identity it had: it was not restarted,
// and the machine at the other address is a second one, as before. It is not
// taken as the same VM, on nobody's word.
func TestNewVMThatStillReportsIsNotReplaced(t *testing.T) {
	w := newBackWorld(t)
	if code, b := w.act("reimage"); code != 200 {
		t.Fatalf("reimage: %d %s", code, b)
	}
	if _, err := w.m.poll("rcv", "old", nil, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if _, err := w.claim("192.0.2.77", ""); err == nil {
		t.Fatal("a second machine took the place of a new VM that reports")
	}
	w.see(func(j *Job) {
		if j.NewVMBack != nil || j.Claimed == nil || !loggedIn(j, "Two machines say that they are the new VM") {
			t.Fatalf("expected back %+v, claim %+v:\n%s", j.NewVMBack, j.Claimed, logOf(j))
		}
		if r := w.m.jobRow(j, w.m.rowContext()); r.Cause != "vm-claimed:192.0.2.77" {
			t.Fatalf("cause %q", r.Cause)
		}
	})
	if code, b := w.act("claim-take"); code != 400 || !strings.Contains(b, "still reports") {
		t.Fatalf("claim-take while two machines report: %d %s", code, b)
	}
	// Restarted now, the machine known to be another is still not taken; the
	// new VM is, wherever it comes from.
	if code, b := w.act("reimage"); code != 200 {
		t.Fatalf("reimage: %d %s", code, b)
	}
	if _, err := w.claim("192.0.2.77", ""); err == nil {
		t.Fatal("the restart of the new VM let the other machine in")
	}
	if n, err := w.claim("192.0.2.80", ""); err != nil || n.ID != "rcv" {
		t.Fatalf("the restarted new VM: %v", err)
	}
	if code, b := w.act("claim-keep"); code != 200 {
		t.Fatalf("keep: %d %s", code, b)
	}
}

// Something else restarted the new VM and its address changed: a person is
// asked, is told what to compare, and takes it. "Keep the first" is no way
// out: that one is silent.
func TestNewVMAtAnotherAddressIsTakenOnAPersonsWord(t *testing.T) {
	w := newBackWorld(t)
	for i := 0; i < 3; i++ {
		if _, err := w.claim("192.0.2.77", ""); err == nil || !strings.Contains(err.Error(), "a person is asked") {
			t.Fatalf("claim %d: %v", i, err)
		}
	}
	w.see(func(j *Job) {
		if r := w.m.jobRow(j, w.m.rowContext()); j.Claimed == nil || r.Cause != "vm-new-address:192.0.2.77" || r.Turn != "you" {
			t.Fatalf("claim %+v, cause %q, turn %q", j.Claimed, r.Cause, r.Turn)
		} else if kind, _ := notifyKind(r); kind != "machine.waiting" {
			t.Fatalf("a person is told of it as %q", kind)
		}
		if n := strings.Count(logOf(j), "claimed to be the new VM"); n != 1 {
			t.Fatalf("the same claim is in the record %d times:\n%s", n, logOf(j))
		}
		if err := w.m.startPass(j, false); err == nil || !strings.Contains(err.Error(), "192.0.2.5") || !strings.Contains(err.Error(), "192.0.2.77") || strings.Contains(err.Error(), "Two machines") {
			t.Fatalf("a copy: %v", err)
		}
	})
	if code, b := w.act("claim-keep"); code != 400 || !strings.Contains(b, "no running new VM to keep") {
		t.Fatalf("claim-keep with a silent new VM: %d %s", code, b)
	}
	if code, b := w.act("claim-take"); code != 200 {
		t.Fatalf("claim-take: %d %s", code, b)
	}
	// The word is for that address: another one is asked about again.
	if _, err := w.claim("192.0.2.78", ""); err == nil {
		t.Fatal("a machine at another address than the person compared was taken")
	}
	if _, err := w.claim("192.0.2.77", ""); err == nil {
		t.Fatal("the word outlived the claim from another address")
	}
	if code, b := w.act("claim-take"); code != 200 {
		t.Fatalf("claim-take again: %d %s", code, b)
	}
	if _, err := w.claim("192.0.2.77", "not-the-key"); err == nil {
		t.Fatal("a wrong key was taken")
	}
	n, err := w.claim("192.0.2.77", "")
	w.is(n, err, "192.0.2.77")
	if code, b := w.act("claim-take"); code != 400 || !strings.Contains(b, "no other machine claims") {
		t.Fatalf("claim-take without a claim: %d %s", code, b)
	}
}

// Restarted by hcimig after such a claim, it needs no person any more; when
// the platform did not restart it, one is still asked.
func TestRestartAnswersTheClaimOfASilentNewVM(t *testing.T) {
	w := newBackWorld(t)
	if _, err := w.claim("192.0.2.77", ""); err == nil {
		t.Fatal("taken without a person")
	}
	w.drv.during = func() error { return errors.New("the platform refused") }
	if code, _ := w.act("reimage"); code != 400 {
		t.Fatalf("a refused restart: %d", code)
	}
	if _, err := w.claim("192.0.2.77", ""); err == nil {
		t.Fatal("taken although the platform did not restart it")
	}
	w.drv.during = nil
	if code, b := w.act("reimage"); code != 200 {
		t.Fatalf("reimage: %d %s", code, b)
	}
	n, err := w.claim("192.0.2.77", "")
	w.is(n, err, "192.0.2.77")
}

// A claim guesses nothing: it is not counted against its address, where a
// lockout kept a new VM away for up to a quarter of an hour after a person
// had let it in, and other machines behind that address with it.
func TestClaimsDoNotLockAnAddressOut(t *testing.T) {
	w := newBackWorld(t)
	for i := 0; i < 12; i++ {
		code, b := nodeCall(t, w.url, "/api/node/register", "", "", rkey(w.m), `{"kind":"receiver","name":"newvm","macs":["`+backMAC+`"]}`)
		if code != 401 {
			t.Fatalf("claim %d: %d %s", i, code, b)
		}
		w.see(func(*Job) { w.rcv.Remote = "192.0.2.5" })
	}
	w.see(func(j *Job) {
		if j.Claimed == nil {
			t.Fatal("not asked about")
		}
	})
}

// The report says the change in one line, in both languages.
func TestReportSaysThatTheNewVMsAddressChanged(t *testing.T) {
	m := reportManager(t)
	m.mu.Lock()
	m.Jobs["j1"].NewVMAddr = &NewVMAddr{At: time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC), From: "192.0.2.5", To: "192.0.2.77"}
	m.mu.Unlock()
	for lang, want := range map[string]string{"en": "192.0.2.77, before 192.0.2.5", "th": "192.0.2.77 เดิม 192.0.2.5"} {
		if page := reportPageOf(t, m, "job=j1&lang="+lang); !strings.Contains(page, want) {
			t.Errorf("%s: %q is not in the report", lang, want)
		}
	}
}

// The page asks whether the machine that claims to be the silent new VM is that
// VM. A person starts it from the image downloaded for the migration instead:
// that answers it, whatever address it has then.
func TestTheDownloadedImageAnswersTheClaim(t *testing.T) {
	for _, to := range []string{"192.0.2.77", "192.0.2.78"} {
		t.Run(to, func(t *testing.T) {
			w := newBackWorld(t)
			if _, err := w.claim("192.0.2.77", ""); err == nil {
				t.Fatal("taken without a person's word")
			}
			w.see(func(j *Job) {
				if j.Claimed == nil {
					t.Fatal("nobody is asked")
				}
			})
			n, err := w.claim(to, jobImage(t, w.m, w.j))
			w.is(n, err, to)
		})
	}
}
