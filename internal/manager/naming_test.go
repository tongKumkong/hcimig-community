package manager

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// V4c, V4d, the lab 2026-12-11: the report called a disk that was added
// to the source later "Not copied, as chosen", and disks_left_out of the
// hand-off was worked out from the source's disks at the time of asking:
// a disk removed after the cutover was gone from it. The disks are kept
// as they were when the final copy started, and a disk added later is
// said as such.
func TestDisksAsAtTheCutover(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("g7", "esx01")
	src := m.Nodes[j.SourceNode]
	src.Machine.Disks = []inventory.Disk{{Name: "Hard disk 1", Size: 60 << 30}, {Name: "Hard disk 2", Size: 1 << 30}, {Name: "Hard disk 3", Size: 2 << 30}}
	j.Disks = []string{"Hard disk 1"}
	j.DisksLeft = []transfer.DiskRef{{Name: "Hard disk 2", Size: 1 << 30}} // not chosen at set-up
	// A copy finds Hard disk 3, added since.
	m.noteDisksLeft(j, &transfer.SendResult{Left: []transfer.DiskRef{{Name: "Hard disk 2", Size: 1 << 30}, {Name: "Hard disk 3", Size: 2 << 30}}})
	j.State = "synced"
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	if j.DisksCut == nil || len(j.DisksCut.Copied) != 1 || len(j.DisksCut.Left) != 2 {
		t.Fatalf("kept at the cutover: %+v", j.DisksCut)
	}
	// After the cutover the source loses Hard disk 3.
	j.State = "done"
	src.Machine.Disks = src.Machine.Disks[:2]
	h := m.handoffOf(j)
	var left []string
	for _, d := range h.LeftOut {
		left = append(left, d.Name+map[bool]string{true: " later", false: ""}[d.Later])
	}
	if strings.Join(left, ",") != "Hard disk 2,Hard disk 3 later" || len(h.Disks) != 1 {
		t.Fatalf("hand-off: disks %+v left %v", h.Disks, left)
	}
	if got, want := diskRowsOf(m.reportOf(j)), "Hard disk 1, 60.0 GiB: Yes; Hard disk 2, 1.0 GiB: Not copied, as chosen; Hard disk 3, 2.0 GiB: Not copied: added to the source after this machine was set up"; got != want {
		t.Fatalf("report: %s, want %s", got, want)
	}
	// A job cut over before the disks were kept: what it left out is still
	// named after the source lost the disk.
	j.DisksCut = nil
	h = m.handoffOf(j)
	if len(h.LeftOut) != 2 || h.LeftOut[1].Name != "Hard disk 3" {
		t.Fatalf("without the record of the cutover: %+v", h.LeftOut)
	}
}

// diskRowsOf: the disks as the report's page and its Excel file name them.
func diskRowsOf(r *reportMachine) string {
	w := reportWords["en"]
	p := &reportPage{reportView: reportViewOf(r, w), W: w}
	reportCtx{w: w, z: time.UTC}.fromTo(p)
	var rows []string
	for _, d := range p.DiskRows {
		rows = append(rows, fmt.Sprintf("%s, %s: %s", d.Name, transfer.Human(d.Bytes), d.Word))
	}
	return strings.Join(rows, "; ")
}

// The archive of an older version has the disks that were left out as lines of text,
// beside the hand-off record: it is read whole, and the report names them.
func TestAnOlderArchiveNamesTheDisksLeftOut(t *testing.T) {
	m, _ := testManager(t)
	old := `[{"id":"old1","name":"erp","state":"done","report":{"ID":"old1","Name":"erp","State":"done","Done":true,"Disks":["sda 60.0 GiB"],
		"LeftOut":["sdb 1.0 GiB","sdc 2.0 GiB"],"LeftLater":{"sdc 2.0 GiB":true},"Tools":"running",
		"Handoff":{"disks":[{"name":"sda","bytes":64424509440}],"disks_left_out":[{"name":"sdb","bytes":1073741824},{"name":"sdc","bytes":2147483648,"added_later":true}]}}}]`
	if err := os.WriteFile(m.archivePath(), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadArchive()
	if err := json.Unmarshal([]byte(old), &[]*ArchivedJob{}); err != nil || len(m.archive) != 1 || m.archive[0].Report == nil || m.archive[0].Report.Tools != "running" {
		t.Fatalf("%v: %+v", err, m.archive)
	}
	if got, want := diskRowsOf(m.archive[0].Report), "sda, 60.0 GiB: Yes; sdb, 1.0 GiB: Not copied, as chosen; sdc, 2.0 GiB: Not copied: added to the source after this machine was set up"; got != want {
		t.Fatalf("%s, want %s", got, want)
	}
}

// V4a: the cutover's adaptation names the system, as a look at the copied
// disks does (the lab: the report still said "Windows Server 2016 or later"
// after the adaptation found Windows Server 2022 Standard).
func TestAdaptationNamesTheSystem(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("g1", "esx01")
	src := m.Nodes[j.SourceNode]
	src.Machine.OS = "Microsoft Windows Server 2016 or later (64-bit)"
	j.Passes = []Pass{{OK: true}, {OK: true, Final: true, Finalize: "[finalize] RESULT os=windows|Windows Server 2022 Standard|10.0.20348|ServerStandard"}}
	if os := adaptedOS(j); os != "Windows Server 2022 Standard" {
		t.Fatalf("adapted: %q", os)
	}
	if r := m.reportOf(j); r.OS != "Windows Server 2022 Standard" {
		t.Fatalf("report: %q", r.OS)
	}
	m.osFromAdapt(j, src, adaptOf(&j.Passes[1]))
	if src.Machine.OS != "Windows Server 2022 Standard" || src.Machine.PlatformOS != "Microsoft Windows Server 2016 or later (64-bit)" {
		t.Fatalf("the source is named by it: %q (platform %q)", src.Machine.OS, src.Machine.PlatformOS)
	}
}

// V4b, the lab 2026-12-11: a paused machine still said "waits its turn
// ... place 1 of 1".
func TestPausedJobLeavesTheLine(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	a, b := w.job("a", "esx01"), w.job("b", "esx01")
	m.mu.Lock()
	w.start(a)
	w.start(b)
	m.queueTick()
	if !strings.HasPrefix(b.Detail, "waits its turn") {
		m.mu.Unlock()
		t.Fatalf("b waits: %q", b.Detail)
	}
	m.mu.Unlock()
	if err := m.Action("b", "pause", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.Contains(b.Detail, "waits its turn") || b.QueuedAt != nil || !b.Paused {
		t.Fatalf("paused: %q queued %v", b.Detail, b.QueuedAt)
	}
}

// V5d, the lab 2026-12-11: after the disk set fitted again the job said
// only "failed / source.disk-set" until the next good copy. As soon as the
// reader's description shows the earlier set, its line says so.
func TestDiskSetFitsAgainIsSaid(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	j := w.job("hv14", "hv01")
	src := m.Nodes[j.SourceNode]
	src.Secret, src.JobID = "s", j.ID
	two := []inventory.Disk{{Name: "Hard disk 1", Size: 40 << 30}, {Name: "Hard disk 2", Size: 8 << 30}}
	src.Machine.Disks = append(append([]inventory.Disk{}, two...), inventory.Disk{Name: "Hard disk 3", Size: 1 << 30})
	j.SrcDisks = transfer.DiskRefs(two)
	j.State, j.FailedStep, j.Detail = "failed", "source.disk-set", "the source's disks are not the ones the earlier copies read"
	mc := *src.Machine
	mc.Disks = two
	m.mu.Unlock()
	m.noteMachine(src.ID, "s", &mc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if !strings.HasPrefix(j.Detail, "copy again: the disks fit now") || j.State != "failed" {
		t.Fatalf("%s %q", j.State, j.Detail)
	}
}

// N1, the lab 2026-12-11 (release 142): the extra disk was added and
// removed between two of the reader's looks, so the record never had it;
// the look after the removal carried the same disks as the record ("no
// change") and the job was never told. Every description that arrives for
// a job refused for its disks is checked.
func TestDiskSetFitsAgainOnAnUnchangedLook(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	j := w.job("hv15", "hv01")
	src := m.Nodes[j.SourceNode]
	src.Secret, src.JobID = "s", j.ID
	two := []inventory.Disk{{Name: "Hard disk 1", Size: 40 << 30}, {Name: "Hard disk 2", Size: 8 << 30}}
	src.Machine.Disks = append([]inventory.Disk{}, two...)
	j.SrcDisks = transfer.DiskRefs(two)
	j.State, j.FailedStep, j.Detail = "failed", "source.disk-set", "the source's disks are not the ones the earlier copies read"
	mc := *src.Machine
	mc.Disks = append([]inventory.Disk{}, two...)
	logs := len(j.Log)
	m.mu.Unlock()
	m.noteMachine(src.ID, "s", &mc)
	m.mu.Lock()
	if !strings.HasPrefix(j.Detail, "copy again: the disks fit now") || j.State != "failed" {
		m.mu.Unlock()
		t.Fatalf("%s %q", j.State, j.Detail)
	}
	said := len(j.Log)
	if said == logs {
		t.Error("nothing in the record")
	}
	m.mu.Unlock()
	// The next look, the same again: said once, not at every look.
	m.noteMachine(src.ID, "s", &mc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(j.Log) != said {
		t.Errorf("said again: %v", j.Log[said:])
	}
}

// N3 (cosmetic), the lab 2026-12-11: a 64 MiB disk whose check blocks were
// all of its blocks was "0 B written ... reading only that" for the reader
// and "had no record and was compared in full" in the pass's line.
func TestSmallDiskReadByItsRecord(t *testing.T) {
	for name, c := range map[string]struct {
		d    transfer.DiskStats
		want bool
	}{
		"small, nothing written, every block a check block": {transfer.DiskStats{Blocks: 16, Sampled: 16}, true},
		"small, some written, the rest checked":             {transfer.DiskStats{Blocks: 16, Written: 2, Sampled: 14}, true},
		"large, by its record":                              {transfer.DiskStats{Blocks: 4096, Written: 3, Sampled: 16, NotRead: 4077}, true},
		"no record: compared in full":                       {transfer.DiskStats{Blocks: 4096}, false},
		"record proven wrong: compared in full":             {transfer.DiskStats{Blocks: 16, Sampled: 16, Audited: true, RecordMissed: 1}, false},
	} {
		if got := readByRecord(c.d); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
