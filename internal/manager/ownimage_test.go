package manager

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// handVM is a migration to a destination a person makes the new VM on, and
// that new VM with its network card.
type handVM struct {
	t   *testing.T
	m   *Manager
	url string
	j   *Job
	req RegisterReq
}

func newHandVM(t *testing.T) *handVM {
	t.Helper()
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hand"] = &Destination{Name: "hand", Driver: "manual"}
	mapNode(m, "s1", "erp", &Origin{Site: "local", Connection: "vc"})
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Destination: "hand"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	j.State, j.VM, j.Spec = "provisioned", &dest.VM{ID: "manual"}, &dest.VMSpec{DiskMB: []int64{50000}}
	return &handVM{t: t, m: m, url: srv.URL, j: j,
		req: RegisterReq{Kind: "receiver", Name: "hand-vm", MACs: []string{"00:50:56:00:00:08"}, DiskMB: []int64{50000}, DiskData: []bool{false}}}
}

// image is the code of a boot image downloaded for the migration now.
func (h *handVM) image() string { h.t.Helper(); return jobImage(h.t, h.m, h.j) }

func jobImage(t *testing.T, m *Manager, j *Job) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	code, jc, err := m.makeCodeLocked("receiver", "test", int(jobCodeLife/time.Hour), 1, true)
	if err != nil {
		t.Fatal(err)
	}
	jc.Job = j.ID
	return code
}

func (h *handVM) start(code, remote string, req RegisterReq) (*Node, error) {
	return h.m.registerWith(&req, remote, code, false)
}

// copied: the new VM runs from image code, and what a copy left is on it.
func (h *handVM) copied(code string) *Node {
	h.t.Helper()
	n, err := h.start(code, "192.0.2.9", h.req)
	if err != nil {
		h.t.Fatal(err)
	}
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if h.j.Receiver != n.ID {
		h.t.Fatal("the image did not bind the new VM")
	}
	h.j.State, h.j.Detail = "synced", ""
	h.j.PassNo, h.j.Passes = 1, []Pass{{OK: true}}
	h.req.DiskData = []bool{true}
	return n
}

func (h *handVM) silent(n *Node, since time.Duration) {
	h.m.mu.Lock()
	n.LastSeen = time.Now().Add(-since)
	h.m.mu.Unlock()
}

// said: the lines of the migration's record with text, and its detail.
func (h *handVM) said(text string) (lines int, detail string) {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	for _, l := range h.j.Log {
		if strings.Contains(l, text) {
			lines++
		}
	}
	return lines, h.j.Detail
}

// The new VM is started again: from an image downloaded since (what the page
// asks for after an update of the manager; refused for good on the lab,
// 2026-12-25), from one downloaded while it still ran, and from the image it
// had. It goes on as the new VM each time, and what was copied stays.
func TestHandMadeNewVMStartedAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		early, fresh bool
	}{
		"an image downloaded since":              {fresh: true},
		"an image downloaded while it still ran": {early: true, fresh: true},
		"the image it had":                       {},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHandVM(t)
			first := h.image()
			n := h.copied(first)
			secret, token := n.Secret, h.j.Token
			next := first
			if tc.early {
				next = h.image()
			}
			h.silent(n, 5*time.Minute)
			if tc.fresh && !tc.early {
				next = h.image()
			}
			again, err := h.start(next, "192.0.2.23", h.req)
			if err != nil {
				t.Fatal(err)
			}
			h.m.mu.Lock()
			defer h.m.mu.Unlock()
			if again != n || h.j.Receiver != n.ID || h.j.State != "synced" || len(h.j.Passes) != 1 {
				t.Fatalf("not the same new VM with its copies: %s, bound %s, %s, %d copies", again.ID, h.j.Receiver, h.j.State, len(h.j.Passes))
			}
			if n.Secret == secret || h.m.secretOK(n, secret) {
				t.Fatal("the secret of its earlier start is still good")
			}
			if h.j.RecordLost == nil {
				t.Fatal("the next copy would go by a record that is gone")
			}
			if a := h.j.NewVMAddr; a == nil || a.From != "192.0.2.9" || a.To != "192.0.2.23" {
				t.Fatalf("the change of address is not on the job: %+v", a)
			}
			if (h.j.Token != token) != tc.fresh {
				t.Fatalf("the job's token was renewed: %v", h.j.Token != token)
			}
		})
	}
}

// While the new VM still reports, a second machine with an image of its
// migration is refused, and told what to do. The migration says so once it
// is sure that these are two, once for all tries, and until that one is
// gone. A quick restart of the new VM is not worth a word.
func TestSecondMachineWithTheImage(t *testing.T) {
	h := newHandVM(t)
	n := h.copied(h.image())
	next := h.image()
	try := func() string {
		t.Helper()
		_, err := h.start(next, "192.0.2.10", h.req)
		if err == nil {
			t.Fatal("taken while the new VM still reports")
		}
		return err.Error()
	}
	if e := try(); !strings.Contains(e, "hand-vm (192.0.2.9)") || !strings.Contains(e, "If two machines run, switch off the one") {
		t.Fatal(e)
	}
	if lines, detail := h.said("is not taken as its new VM"); lines != 0 || detail != "" {
		t.Fatalf("a restart of the new VM is said as a problem: %d lines, %q", lines, detail)
	}
	h.m.mu.Lock()
	n.askedAt = time.Now().Add(time.Second)
	h.m.mu.Unlock()
	for i := 0; i < 7; i++ {
		try()
	}
	lines, detail := h.said("(192.0.2.10) is not taken as its new VM")
	if lines != 1 || strings.Count(detail, "is not taken as its new VM") != 1 {
		t.Fatalf("%d lines, detail %q", lines, detail)
	}
	h.m.mu.Lock()
	h.j.NewVMRefused.At = time.Now().Add(-refusedFor - time.Second)
	h.m.refusedTick()
	h.m.mu.Unlock()
	if _, detail := h.said(""); detail != "" || h.j.NewVMRefused != nil {
		t.Fatalf("still said of a machine that is gone: %q", detail)
	}
	try()
	h.silent(n, 2*time.Minute)
	if _, err := h.start(next, "192.0.2.10", h.req); err != nil {
		t.Fatal(err)
	}
	if _, detail := h.said(""); detail != "" || h.j.NewVMRefused != nil {
		t.Fatalf("still said of a machine that is the new VM now: %q", detail)
	}
}

// A machine with another network card, while the new VM is silent.
func TestAnotherMachineWithTheImage(t *testing.T) {
	other := RegisterReq{Kind: "receiver", Name: "hand-vm-2", MACs: []string{"00:50:56:00:00:77"}, DiskMB: []int64{50000}, DiskData: []bool{false}}
	full := other
	full.DiskData = []bool{true}
	small := other
	small.DiskMB = []int64{40000}
	for name, tc := range map[string]struct {
		req   RegisterReq
		image string // when it was downloaded
		state string
		final bool   // a final copy ended well, and the new VM is not started yet
		why   string // "": it is taken
	}{
		"empty disks, a new image":              {req: other, image: "since"},
		"an image from before":                  {req: other, image: "before", why: "older than that"},
		"the new VM's own image":                {req: other, image: "its own", why: "older than that"},
		"disks with data":                       {req: full, image: "since", why: "its disks hold data"},
		"disks too small":                       {req: small, image: "since", why: "too small"},
		"while a copy to the earlier one hangs": {req: other, image: "since", state: "syncing", why: "is not over"},
		"after the final copy to the earlier":   {req: other, image: "since", state: "failed", final: true, why: "is not over"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHandVM(t)
			first := h.image()
			n := h.copied(first)
			before := h.image()
			h.m.mu.Lock()
			h.m.findCode(before).Created = time.Now().Add(-time.Hour)
			if tc.state != "" {
				h.j.State = tc.state
			}
			if tc.final {
				h.j.Passes = append(h.j.Passes, Pass{OK: true, Final: true})
			}
			token := h.j.Token
			h.m.mu.Unlock()
			h.silent(n, 5*time.Minute)
			code := map[string]string{"since": h.image(), "before": before, "its own": first}[tc.image]
			got, err := h.start(code, "192.0.2.77", tc.req)
			if tc.why != "" {
				if err == nil || !strings.Contains(err.Error(), tc.why) {
					t.Fatalf("got %v, want a refusal with %q", err, tc.why)
				}
				if lines, _ := h.said(tc.why); lines != 1 {
					t.Fatalf("the migration says it %d times", lines)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			h.m.mu.Lock()
			defer h.m.mu.Unlock()
			if h.j.Receiver != got.ID || got.Name != "hand-vm-2" || h.j.Token == token || h.j.RecordLost == nil {
				t.Fatalf("bound %s (%s), record lost %v", h.j.Receiver, got.Name, h.j.RecordLost)
			}
		})
	}
}

// Images that admit nothing: of another migration, used by another machine,
// too old, or brought to another network after its use.
func TestImageThatDoesNotFit(t *testing.T) {
	h := newHandVM(t)
	first := h.image()
	n := h.copied(first)
	h.silent(n, 5*time.Minute)
	h.m.mu.Lock()
	mapNode(h.m, "s2", "crm", &Origin{Site: "local", Connection: "vc"})
	h.m.mu.Unlock()
	j2, err := h.m.CreateJob(&Job{SourceNode: "s2", Destination: "hand"})
	if err != nil {
		t.Fatal(err)
	}
	foreign, used, old := h.image(), h.image(), h.image()
	h.m.mu.Lock()
	h.m.findCode(foreign).Job = j2.ID
	h.m.findCode(used).Uses = 1
	h.m.findCode(old).Expires = time.Now().Add(-time.Minute)
	h.m.mu.Unlock()
	for _, tc := range []struct{ code, remote, why string }{
		{used, "192.0.2.9", "used before, by another machine"},
		{old, "192.0.2.9", "too old"},
		{first, "198.51.100.9", "used there already"},
	} {
		if _, err := h.start(tc.code, tc.remote, h.req); err == nil || !strings.Contains(err.Error(), tc.why) || !strings.Contains(err.Error(), freshImage) {
			t.Fatalf("got %v, want a refusal with %q and the way out", err, tc.why)
		}
	}
	h.start(foreign, "192.0.2.9", h.req)
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if h.j.Receiver != n.ID || n.LastSeen.After(time.Now().Add(-4*time.Minute)) {
		t.Fatal("another migration's image took this one's new VM")
	}
}

// Over HTTP, as the image does it: first the question what this machine is,
// then the enrolment. The code it was started with before answers both.
func TestOwnImageOverHTTP(t *testing.T) {
	h := newHandVM(t)
	code := h.image()
	n := h.copied(code)
	mac := h.req.MACs[0]
	role := func() (int, string) {
		return nodeCall(t, h.url, "/api/node/role", "", "", code, `{"macs":["`+mac+`"]}`)
	}
	reg := func() (int, string) {
		return nodeCall(t, h.url, "/api/node/register", "", "", code, `{"kind":"receiver","name":"hand-vm","macs":["`+mac+`"],"disk_mb":[50000],"disk_data":[true]}`)
	}
	if c, s := role(); c != http.StatusOK || !strings.Contains(s, `"receiver"`) {
		t.Fatalf("the question: %d %s", c, s)
	}
	// Refused while its earlier start still counts as reporting: more often
	// than wrong credentials may be tried, and with the reason each time.
	for i := 0; i < 8; i++ {
		if c, s := reg(); c != http.StatusTooManyRequests || !strings.Contains(s, "90 seconds after its last report") || strings.Contains(s, "too many failed attempts") {
			t.Fatalf("try %d: %d %s", i+1, c, s)
		}
	}
	h.m.mu.Lock()
	n.LastSeen, n.Remote = time.Now().Add(-2*time.Minute), "127.0.0.1"
	h.m.mu.Unlock()
	if c, s := reg(); c != http.StatusOK {
		t.Fatalf("%d %s", c, s)
	}
	h.m.mu.Lock()
	h.j.State = "done"
	h.m.mu.Unlock()
	if c, s := role(); c != http.StatusOK || !strings.Contains(s, `"hold"`) || !strings.Contains(s, "start the VM from its own disk") {
		t.Fatalf("a finished migration: %d %s", c, s)
	}
}

// The reason of a refusal stays in the answer when the address is locked out
// for a while, on both listeners. Who comes from that address with another
// credential does not hear it.
func TestLockedOutStillSaysWhy(t *testing.T) {
	w := newWANRig(t)
	try := func(base, cred string) (int, string) {
		code, _, s := w.do(t, base, "POST", "/api/node/register", map[string]string{"X-Hcimig-Enroll": cred}, []byte(`{"kind":"receiver","name":"x"}`))
		return code, s
	}
	const why = "wrong enrollment secret or join code"
	for i := 0; i < 9; i++ {
		c, s := try("https://"+w.pub, "not-a-code")
		if !strings.Contains(s, why) || (c == http.StatusTooManyRequests) != (i >= w.m.guard.pol.FreeFails) {
			t.Fatalf("public address, try %d: %d %s", i+1, c, s)
		}
	}
	if c, s := try("https://"+w.pub, "not-a-code-either"); c != http.StatusTooManyRequests || strings.Contains(s, why) {
		t.Fatalf("another credential: %d %s", c, s)
	}
	if c, s := try(w.admin, "not-a-code"); c != http.StatusTooManyRequests || !strings.Contains(s, why) {
		t.Fatalf("the manager's own address: %d %s", c, s)
	}
}
