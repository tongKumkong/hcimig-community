package hyperv

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const hvJob = `Msvm_ConcreteJob.InstanceID="0A1B2C3D-0000-0000-0000-000000000007"`

// slowGuest: the guest is slow to flush. The call that asks for the
// checkpoint runs out of its time, Hyper-V goes on and makes it later, with
// the name Hyper-V gives it.
type slowGuest struct {
	*rctFake
	looks   int  // so often it is not made yet
	forgets bool // Hyper-V does not know its job any more
	never   bool // the job fails in the end
	asked   bool
	made    string
}

func (g *slowGuest) make() {
	out, err := g.rctFake.fakeHV.Run(context.Background(), "checkpoint", prelude+"Checkpoint-VM -SnapshotName 'erp-hv - Backup'")
	if err != nil {
		g.fakeHV.t.Error(err)
	}
	var m struct {
		ID string `json:"checkpoint_id"`
	}
	json.Unmarshal(out, &m)
	g.made = m.ID
	cps := g.rctFake.fakeHV.checkpoints
	cps[len(cps)-1]["created"] = time.Now().UTC().Format(time.RFC3339Nano)
}

func (g *slowGuest) Run(ctx context.Context, op, script string) ([]byte, error) {
	if op == "rct-checkpoint" && !g.asked {
		g.asked = true
		<-ctx.Done()
		return []byte("hcimig-job " + hvJob + "\r\n"), ctx.Err()
	}
	if op == "checkpoint-job" {
		if !strings.Contains(script, `0A1B2C3D-0000-0000-0000-000000000007`) {
			g.fakeHV.t.Errorf("asked about another job:\n%s", script)
		}
		switch {
		case g.forgets:
			return []byte(`{"known":false}`), nil
		case g.looks > 0:
			g.looks--
			return []byte(`{"known":true,"state":4,"made":[]}`), nil
		case g.never:
			return []byte(`{"known":true,"state":10,"made":[]}`), nil
		case g.made == "":
			g.make()
		}
		return json.Marshal(map[string]interface{}{"known": true, "state": 7, "made": []string{vmID, g.made}})
	}
	if op == "status" && g.asked && g.forgets && g.made == "" && !g.never {
		if g.looks > 0 {
			g.looks--
			g.fakeHV.busy = []string{"2", "32768"}
		} else {
			g.fakeHV.busy = nil
			g.make()
		}
	}
	return g.rctFake.Run(ctx, op, script)
}

func (g *slowGuest) client(dir string) *Client {
	c := rctClient(g.rctFake, dir)
	c.cfg.Runner, c.cfg.CallTimeout, c.cfg.MergeTimeout = g, 5*time.Millisecond, 2*time.Second
	return c
}

func records(t *testing.T, dir string) int {
	m, err := filepath.Glob(filepath.Join(dir, "*.checkpoint"))
	if err != nil {
		t.Fatal(err)
	}
	return len(m)
}

// The guest was slow to flush: the call ran out of its time, the copy failed,
// and the record said "was never created; nothing to remove". Hyper-V made the
// checkpoint a little later, without hcimig's name, and it stayed for good.
// Hyper-V's own job says which checkpoint it was: that one is removed, and a
// backup's made in the same minutes is not touched.
func TestCheckpointMadeAfterTheCallWasGivenUp(t *testing.T) {
	dir := t.TempDir()
	g := &slowGuest{rctFake: newRCTFake(t, "Running"), looks: 3}
	c := g.client(dir)
	said := listen(c)
	backup := made("nightly", "Recovery", 0)
	g.fakeHV.checkpoints = append(g.fakeHV.checkpoints, made("before the update", "Standard", 48*time.Hour))
	g.onOp = func(op string) {
		if op == "checkpoint" { // a backup product, in the same moment
			g.fakeHV.mu.Lock()
			g.fakeHV.checkpoints = append(g.fakeHV.checkpoints, backup)
			g.fakeHV.mu.Unlock()
		}
	}
	_, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err == nil || !strings.Contains(err.Error(), "did not answer within") {
		t.Fatalf("open: %v", err)
	}
	if g.made == "" || len(g.fakeHV.removed) != 1 || g.fakeHV.removed[0] != g.made || len(g.fakeHV.checkpoints) != 2 {
		t.Fatalf("made %q, removed %v, still there %v\n%s", g.made, g.fakeHV.removed, g.fakeHV.checkpoints, said.String())
	}
	if strings.Contains(said.String(), "never created") || !strings.Contains(said.String(), "Hyper-V is still making the checkpoint") || records(t, dir) != 0 {
		t.Fatalf("%d record(s) left:\n%s", records(t, dir), said.String())
	}
}

// Hyper-V makes none in the end: nothing is left and nothing is on record.
func TestCheckpointNotMadeAfterTheCallWasGivenUp(t *testing.T) {
	for _, forgets := range []bool{false, true} {
		dir := t.TempDir()
		g := &slowGuest{rctFake: newRCTFake(t, "Running"), never: true, forgets: forgets}
		c := g.client(dir)
		said := listen(c)
		if _, err := c.Open(context.Background(), vmID, Options{Job: "job-a"}); err == nil {
			t.Fatal("opened")
		}
		if len(g.fakeHV.removed) != 0 || records(t, dir) != 0 || !strings.Contains(said.String(), "was never created; nothing to remove") {
			t.Fatalf("removed %v, %d record(s):\n%s", g.fakeHV.removed, records(t, dir), said.String())
		}
	}
}

// Hyper-V no longer says what its job made: the new checkpoint can be a backup
// product's, so it is not removed. It is said, at this copy and at every one
// after it, until somebody has removed it.
func TestCheckpointThatMayBeHcimigsIsSaidNotRemoved(t *testing.T) {
	dir := t.TempDir()
	g := &slowGuest{rctFake: newRCTFake(t, "Running"), looks: 2, forgets: true}
	c := g.client(dir)
	said := listen(c)
	_, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	const line = `Get-VMSnapshot -VMName 'erp-hv' -Name 'erp-hv - Backup' | Remove-VMSnapshot`
	if err == nil || len(g.fakeHV.removed) != 0 || len(g.fakeHV.checkpoints) != 1 || records(t, dir) != 1 ||
		!strings.Contains(said.String(), "is probably hcimig's") || !strings.Contains(said.String(), line) {
		t.Fatalf("%v; removed %v, there %v, %d record(s)\n%s", err, g.fakeHV.removed, g.fakeHV.checkpoints, records(t, dir), said.String())
	}
	// The next copy runs beside it, by a reader that was started again. (Two
	// copies of a job never begin in one second, as they do here.)
	a := c.askedAll(vmID)[0]
	c.askedForget(a)
	a.Name = "hcimig-job-a-20261224T010203Z"
	c.askedSave(a)
	c = rctClient(g.rctFake, dir)
	said = listen(c)
	if _, _, errs := rctPass(t, c, nil); len(errs) != 0 {
		t.Fatal(errs)
	}
	if len(g.fakeHV.checkpoints) != 1 || records(t, dir) != 1 || !strings.Contains(said.String(), line) {
		t.Fatalf("there %v, %d record(s)\n%s", g.fakeHV.checkpoints, records(t, dir), said.String())
	}
	// Somebody removed it.
	g.rctFake.allMerged()
	said.Reset()
	rctPass(t, c, nil)
	if records(t, dir) != 0 || strings.Contains(said.String(), "probably hcimig's") {
		t.Fatalf("%d record(s)\n%s", records(t, dir), said.String())
	}
}

// The reader ended (a power cut) after Hyper-V had given the checkpoint's id
// and before it had hcimig's name: the next copy of the job knows it by the id
// and removes it. Another job's copy leaves it alone.
func TestUnnamedCheckpointOfAReaderThatEnded(t *testing.T) {
	dir := t.TempDir()
	r := newRCTFake(t, "Running")
	c := rctClient(r, dir)
	r.fakeHV.checkpoints = append(r.fakeHV.checkpoints, made("erp-hv - Backup", "Recovery", time.Minute))
	id := r.fakeHV.checkpoints[0]["id"].(string)
	a := askedCheckpoint{VM: vmID, VMName: "erp-hv", Job: "job-a", Name: "hcimig-job-a-20261224T010203Z", Asked: time.Now().UTC().Add(-time.Minute), ID: id}
	if err := c.askedSave(a); err != nil {
		t.Fatal(err)
	}
	open := func(job string) {
		t.Helper()
		s, err := rctClient(r, dir).Open(context.Background(), vmID, Options{Job: job})
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	open("job-b")
	if len(r.fakeHV.checkpoints) != 1 || records(t, dir) != 1 {
		t.Fatalf("another job's copy: there %v, %d record(s)", r.fakeHV.checkpoints, records(t, dir))
	}
	open("job-a")
	if len(r.fakeHV.checkpoints) != 0 || r.fakeHV.removed[len(r.fakeHV.removed)-2] != id || records(t, dir) != 0 {
		t.Fatalf("the job's next copy: there %v, removed %v, %d record(s)", r.fakeHV.checkpoints, r.fakeHV.removed, records(t, dir))
	}
}

// Two new checkpoints and no word from Hyper-V which one is hcimig's: the
// newest by time was taken, which can be a backup product's.
func TestCheckpointHyperVDoesNotNameIsNotGuessed(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := New(Config{Runner: RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		if op == "rct-checkpoint" {
			r.fakeHV.checkpoints = append(r.fakeHV.checkpoints, made("one", "Recovery", 0), made("two", "Recovery", 0))
			return []byte(`{"unsure":["cccccccc-0000-0000-0000-000000000009","cccccccc-0000-0000-0000-00000000000a"]}`), nil
		}
		return r.Run(ctx, op, script)
	}), OpenDisk: (&opener{}).open, PollEvery: time.Millisecond, LedgerDir: t.TempDir()})
	said := listen(c)
	_, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err == nil || !strings.Contains(err.Error(), "did not say which of 2 new ones it is") || len(r.fakeHV.removed) != 0 || !strings.Contains(said.String(), "-Name 'two' | Remove-VMSnapshot") {
		t.Fatalf("%v; removed %v\n%s", err, r.fakeHV.removed, said.String())
	}
	sc := scriptRCTCheckpoint(vmID, "hcimig-x", true)
	if strings.Contains(sc, "Sort-Object") || strings.Count(sc, "\n  Say-Job $r")+strings.Count(sc, "\nSay-Job $r") != 3 || !strings.Contains(sc, "$had -notcontains") {
		t.Fatalf("the script:\n%s", sc)
	}
}

// A folder that cannot be written costs the record, not the copy.
func TestCheckpointWithoutARecord(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRCTFake(t, "Running")
	c := rctClient(r, f)
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	s.NothingCopied()
	if err := s.Close(); err != nil || len(r.fakeHV.checkpoints) != 0 {
		t.Fatalf("%v, there %v", err, r.fakeHV.checkpoints)
	}
}
