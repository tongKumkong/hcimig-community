package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/transfer"
)

// kernelRig: a running Linux with a kernel before 3.10, read by its own agent. copyWith: one
// copy; sess: the record its agent held for it ("": none). poll: the agent's word between
// copies, runs: the copy it says it runs. Its record is switched off at first, whatever the
// default is (TestTheRecordOfAnOldKernelIsOffByDefault).
type kernelRig struct {
	t   *testing.T
	m   *Manager
	j   *Job
	src *Node
}

func newKernelRig(t *testing.T, kernel string) *kernelRig {
	m, j, src, _ := momentRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Machine = &inventory.Machine{Platform: "linux", Kernel: kernel, Disks: src.Machine.Disks, NICs: src.Machine.NICs}
	src.JobID = j.ID
	m.Options.ChangeRecord = map[string]string{platform.LinuxOld: RecordOff}
	return &kernelRig{t, m, j, src}
}

func (r *kernelRig) settings(mode string) {
	r.t.Helper()
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	if err := r.m.setRecordModes(map[string]string{platform.LinuxOld: mode}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *kernelRig) begin() Command {
	r.t.Helper()
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.j.State = "synced"
	if err := r.m.startPass(r.j, false); err != nil {
		r.t.Fatal(err)
	}
	return lastOrder(r.src)
}

func (r *kernelRig) end(sess string) {
	r.t.Helper()
	size := r.src.Machine.Disks[0].Size
	res := &transfer.SendResult{Sent: []transfer.DiskRef{{Name: "sda", Size: size}}, Disks: []transfer.DiskStats{{Disk: 0, Size: size}},
		Memo: &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{""}, Sizes: []int64{size}, Changes: []string{""}}}
	said := &SourceMoment{}
	if sess == "" {
		said.Unrecorded = []string{"sda (" + platform.LinuxOldOff + ")"}
	} else {
		tok := fmt.Sprintf("linux-trace v1|boot=b|sess=%s|dev=8:0|cut=%d", sess, r.j.PassNo)
		res.Memo.Tokens[0], res.Memo.Changes[0] = tok, tok
	}
	if err := r.m.report(r.src.ID, r.src.Secret, &Report{Job: r.j.ID, Pass: r.j.PassNo, Done: true, Result: res, Moment: said}); err != nil {
		r.t.Fatal(err)
	}
}

// poll returns whether the answer has the order to end the record.
func (r *kernelRig) poll(sess, runs string) (ended bool) {
	r.t.Helper()
	var w nodeWord
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{"order":"","record":%q,"runs":{"job":%q,"pass":1}}`, sess, runs)), &w); err != nil {
		r.t.Fatal(err)
	}
	cmds, err := r.m.pollCtx(ctxT(r.t), r.src.ID, r.src.Secret, w, time.Millisecond)
	if err != nil {
		r.t.Fatal(err)
	}
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.src.given = nil // it took them
	for _, c := range cmds {
		ended = ended || c.Cmd == CmdRecordOff
	}
	return ended
}

func (r *kernelRig) hold() string { r.m.mu.Lock(); defer r.m.mu.Unlock(); return r.m.cutoverHold(r.j) }

// Until it has run on real systems a person has to want it (recordDefault).
func TestTheRecordOfAnOldKernelIsOffByDefault(t *testing.T) {
	r := newKernelRig(t, "2.6.32-754.el6.x86_64")
	r.settings("default")
	v := r.m.recordModesView()[platform.LinuxOld]
	if v.Mode != RecordOff || v.Default != RecordOff || v.Set || len(v.Mechs) != 1 || v.Mechs[0].Proven {
		t.Fatalf("the settings say %+v", v)
	}
	if c := r.begin(); c.PerfEvents {
		t.Fatalf("a copy: %+v", c)
	}
}

// Off: the agent of a Linux with a kernel before 3.10 is not allowed to record anything,
// and says so with each copy; its cutover asks first. On: it is, and the cutover does not.
func TestAnOldKernelIsRecordedOnlyWhenSwitchedOn(t *testing.T) {
	r := newKernelRig(t, "2.6.32-754.el6.x86_64")
	if c := r.begin(); c.PerfEvents || c.Last != nil || !c.NoRecord {
		t.Fatalf("switched off: %+v", c)
	}
	r.end("")
	if n := r.j.OneMoment; n == nil || !n.Off || n.Why != "the writes to its disks are not recorded: "+platform.LinuxOldOff || r.hold() == "" {
		t.Fatalf("a cutover is not held: %+v", n)
	}
	// Switched on: the reason is gone, and a cutover makes the copy that begins the record first.
	r.settings(RecordTrusted)
	r.m.mu.Lock()
	first, _ := r.m.compareFirst(r.j)
	r.m.mu.Unlock()
	if r.j.OneMoment != nil || r.hold() != "" || !first {
		t.Fatalf("switched on: %+v, %q, a copy first: %v", r.j.OneMoment, r.hold(), first)
	}
	if c := r.begin(); !c.PerfEvents || c.NoRecord {
		t.Fatalf("switched on: %+v", c)
	}
	r.end("ab12")
	if c := r.begin(); !c.PerfEvents || c.Last == nil || c.Sample != 0 {
		t.Fatalf("the copy after it: %+v", c)
	}
	r.end("ab12")
	if r.hold() != "" || r.poll("ab12", "") || r.poll("ab12", "") {
		t.Fatalf("recorded: %q", r.hold())
	}
	// This machine alone, over the settings.
	r.m.mu.Lock()
	err := r.m.setJobRecordMode(r.j, RecordOff)
	r.m.mu.Unlock()
	if c := r.begin(); err != nil || c.PerfEvents {
		t.Fatalf("this machine alone: %v, %+v", err, c)
	}
}

// Newer kernels, and one that cannot be read, are what they were.
func TestOnlyAnOldKernelHasThatSetting(t *testing.T) {
	for kernel, kind := range map[string]string{"3.10.0-1160.el7.x86_64": "linux", "": "linux", "3.0.101-108.129-default": platform.LinuxOld} {
		r := newKernelRig(t, kernel)
		c := r.begin()
		if got := recordKind(r.src); got != kind || c.PerfEvents || c.NoRecord != (kind == platform.LinuxOld) {
			t.Errorf("%q: %s, %+v", kernel, got, c)
		}
	}
	if k := recordKind(&Node{Machine: &inventory.Machine{Platform: "linux", Kernel: "2.6.32", BootImage: true}}); k != "image" {
		t.Errorf("the boot image: %s", k)
	}
}

// Switched off while the agent keeps a record: it is told to end it, at once or after the
// copy that runs, and a cutover is held from that moment on.
func TestTheRecordOfAnOldKernelIsSwitchedOff(t *testing.T) {
	r := newKernelRig(t, "2.6.32-754.el6.x86_64")
	r.settings(RecordChecked)
	r.begin()
	r.end("ab12")
	r.poll("ab12", "")
	r.settings(RecordOff)
	if n := r.j.OneMoment; n == nil || !n.Off || r.hold() == "" {
		t.Fatalf("a cutover would find out at its end: %+v", n)
	}
	if !r.poll("ab12", "") || r.poll("", "") || r.poll("", "") {
		t.Fatal("the agent is told once, as long as it keeps one")
	}
	// On again before any copy: that record is gone, and the manager knows.
	r.settings(RecordChecked)
	if r.j.OneMoment != nil || r.j.RecordLost == nil || r.j.Memo != nil {
		t.Fatalf("on again: %+v, lost %+v", r.j.OneMoment, r.j.RecordLost)
	}

	// During a copy: that one keeps it. The cutover that waits for the copy does not go on.
	r.begin()
	r.m.mu.Lock()
	r.j.ThenCutover = true
	r.m.mu.Unlock()
	r.settings(RecordOff)
	if r.poll("cd34", r.j.ID) {
		t.Fatal("a copy loses the record it goes by")
	}
	r.end("cd34")
	if r.j.State == "cutover" || r.hold() == "" {
		t.Fatalf("the final copy began without a record: %s", r.j.State)
	}
	if r.poll("cd34", r.j.ID) || !r.poll("cd34", "") {
		t.Fatal("told once the agent runs nothing")
	}
	// Its migration was removed: nobody needs the record.
	r.settings(RecordTrusted)
	if r.poll("cd34", "") {
		t.Fatal("switched on, and told to end it")
	}
	r.m.mu.Lock()
	delete(r.m.Jobs, r.j.ID)
	r.src.JobID = ""
	r.m.mu.Unlock()
	if !r.poll("cd34", "") {
		t.Fatal("a machine without a migration goes on recording")
	}
}

// The list says of a machine without a migration what its copies will read.
func TestTheListKnowsAnOldKernelWithoutARecord(t *testing.T) {
	r := newKernelRig(t, "2.6.32-754.el6.x86_64")
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	if s := r.m.sourceRow(r.src, r.m.rowContext()).ShortCutover; s == nil || s.Short || !strings.Contains(s.Why, "switched off") {
		t.Errorf("off: %+v", s)
	}
	r.m.Options.ChangeRecord = map[string]string{platform.LinuxOld: RecordTrusted}
	if s := r.m.sourceRow(r.src, r.m.rowContext()).ShortCutover; s == nil || !s.Short || !strings.Contains(s.How, "perf events") {
		t.Errorf("on: %+v", s)
	}
}

// The reason is the kernel's most of the time, and a machine can have many disks.
func TestAReasonForSeveralDisksIsSaidOnce(t *testing.T) {
	for want, disks := range map[string][]string{
		"sda (no event)": {"sda (no event)"},
		"sda, sdb, sdc (no event); md0 (it is new)": {"sda (no event)", "sdb (no event)", "sdc (no event)", "md0 (it is new)"},
		"sda; sdb": {"sda", "sdb"},
	} {
		if got := saidOnce(disks); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
