package hyperv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// rctFake adds resilient change tracking to fakeHV, answering the WMI
// scripts of rct.go in the shape Microsoft documents (not yet seen from a
// real host): recovery checkpoints, their conversion into reference points
// with one RCT id per disk, GetVirtualDiskChanges since such an id (paged
// when page > 0) and the destruction of reference points.
type rctFake struct {
	*fakeHV
	mu          sync.Mutex
	ops         []string
	seq         int
	rps         map[string]int // reference point -> seq at its creation
	writes      []rctWrite
	page        int64 // > 0: answer at most this many bytes per call
	fail        map[string]error
	badIDs      bool   // conversion gives ids no file accepts
	refused     string // != "": the checkpoint is taken without the guest's help, this is Hyper-V's reason
	asked       bool   // the last checkpoint was asked for with the guest's help first
	unsure      []string
	mergeFailed string // != "": Hyper-V's log says the background merge failed, in these words
	mergeScript string // the last question about a failed merge
	changes     func(r map[string]interface{})
	failPath    string // != "": GetVirtualDiskChanges fails for this file only
	n           int
	destroys    []string
	// names: the name each reference point carries (the checkpoint's);
	// vms: the VM of a reference point when not vmID.
	names map[string]string
	vms   map[string]string
	// questions: how often it was asked what was written.
	questions int
	// matches: how often it was asked which id belongs to which disk.
	matches int
	// undone: reference points of a branch the VM was set back from: the
	// disks do not know their ids.
	undone map[string]bool
}

// setBack: a person applies the checkpoint that was taken after write seq:
// what the guest wrote since is undone, and the disks go on from there.
func (r *rctFake) setBack(seq int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var kept []rctWrite
	for _, w := range r.writes {
		if w.seq <= seq {
			kept = append(kept, w)
		}
	}
	r.writes, r.undone = kept, map[string]bool{}
	for id, at := range r.rps {
		if at > seq {
			r.undone[id] = true
		}
	}
}

// knows: a disk whose bottom file is base accepts the change tracking id x
// ("rctX:Microsoft:rp-1:<base>"). r.mu held.
func (r *rctFake) knows(x, base string) bool {
	for id := range r.undone {
		if strings.HasPrefix(x, "rctX:"+id+":") {
			return false
		}
	}
	return strings.HasSuffix(x, ":"+base)
}

// bottom is the file at the bottom of the chain of p.
func (r *rctFake) bottom(p string) string {
	for i := 0; i < 64; i++ {
		up, ok := r.fakeHV.parentOf[p]
		if !ok {
			break
		}
		p = up
	}
	return p
}

// chain is p and the files below it.
func (r *rctFake) chain(p string) []string {
	r.fakeHV.mu.Lock()
	defer r.fakeHV.mu.Unlock()
	l := []string{p}
	for up, ok := r.fakeHV.parentOf[p]; ok && len(l) < 64; up, ok = r.fakeHV.parentOf[up] {
		l = append(l, up)
	}
	return l
}

type rctWrite struct {
	path     string
	off, len int64
	seq      int
}

func newRCTFake(t *testing.T, state string) *rctFake {
	f := newFake(t, 2, state)
	f.vm["version"] = "9.0"
	return &rctFake{fakeHV: f, rps: map[string]int{}, fail: map[string]error{}, names: map[string]string{}, vms: map[string]string{}}
}

// foreign puts a reference point of another product (or of a person) on
// the VM.
func (r *rctFake) foreign(id, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rps[id], r.names[id] = r.seq, name
}

// removeByHand destroys a reference point outside hcimig.
func (r *rctFake) removeByHand(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.rps, id)
}

// write records a write of the guest to the file path (the base file).
func (r *rctFake) write(path string, off, n int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	r.writes = append(r.writes, rctWrite{path, off, n, r.seq})
}

var (
	reElement = regexp.MustCompile(`\$snap\.ElementName = '([^']+)'`)
	reMSID    = regexp.MustCompile(`'Microsoft:([0-9a-fA-F-]+)'`)
	reIDs     = regexp.MustCompile(`\$ids = @\(([^)]*)\)`)
	rePaths   = regexp.MustCompile(`foreach\(\$p in @\(([^)]*)\)\)`)
	reWritten = regexp.MustCompile(`(?m)^\$disks \+= Get-Written '([^']*)' '([^']*)' '([^']*)' (\d+)$`)
	reRPID    = regexp.MustCompile(`InstanceID -eq '([^']*)'`)
	reAt      = regexp.MustCompile(`\$at\['([^']*)'\] = '([^']*)'`)
)

func (r *rctFake) opList() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.ops, " ")
}

func (r *rctFake) Run(ctx context.Context, op, script string) ([]byte, error) {
	r.mu.Lock()
	r.ops = append(r.ops, op)
	err := r.fail[op]
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	switch op {
	case "rct-checkpoint":
		name := reElement.FindStringSubmatch(script)[1]
		out, err := r.fakeHV.Run(ctx, "checkpoint", prelude+"Checkpoint-VM -SnapshotName '"+name+"'")
		if err != nil {
			return nil, err
		}
		var m map[string]interface{}
		json.Unmarshal(out, &m)
		m["checkpoint_type"] = "Recovery"
		m["consistency"] = "application"
		if strings.Contains(script, "$sd.GuestBackupType = 2") {
			m["guest_backup"] = "copy"
		}
		if r.asked = strings.Contains(script, "$sd.ConsistencyLevel = 1"); !r.asked {
			m["consistency"] = "crash"
		} else if r.refused != "" {
			m["consistency"], m["refused"] = "crash", r.refused
		}
		return json.Marshal(m)
	case "rct-convert":
		id := reMSID.FindStringSubmatch(script)[1]
		cpName := ""
		r.fakeHV.mu.Lock()
		for _, cp := range r.fakeHV.checkpoints {
			if cp["id"] == id {
				cpName, _ = cp["name"].(string)
			}
		}
		r.fakeHV.mu.Unlock()
		out, err := r.fakeHV.Run(ctx, "remove-checkpoint", prelude+"[string]$_.Id -eq '"+id+"'")
		if err != nil {
			return nil, err
		}
		if strings.Contains(string(out), `"missing":true`) {
			return []byte(`{"missing":true}`), nil
		}
		if len(r.unsure) > 0 {
			return json.Marshal(map[string]interface{}{"ref_point": "", "unsure": r.unsure})
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.n++
		rp := fmt.Sprintf("Microsoft:rp-%d", r.n)
		r.rps[rp] = r.seq
		r.names[rp] = cpName
		if strings.Contains(script, "GetVirtualDiskChanges") {
			// The conversion starts Hyper-V's merge: a question that opens
			// the disk files in the same script is what made it fail.
			r.fakeHV.t.Errorf("rct-convert asks about the disk files while the merge starts")
		}
		var ids []interface{}
		for _, d := range r.fakeHV.drives {
			p := d["path"].(string)
			if par, ok := r.fakeHV.parentOf[p]; ok {
				p = par
			}
			ids = append(ids, "rctX:"+rp+":"+r.bottom(p))
		}
		// The reference point's own list of drives, in the order of the ids.
		var dids []interface{}
		for i := range ids {
			dids = append(dids, fmt.Sprintf(`Microsoft:%s\CTRL\0\%d\L`, vmID, i))
		}
		return json.Marshal(map[string]interface{}{"ref_point": rp, "ids": ids, "drive_ids": dids})
	case "rct-match":
		r.fakeHV.mu.Lock()
		at := map[string]string{} // the file a drive writes to -> the bottom of its chain
		for _, d := range r.fakeHV.drives {
			at[strings.ToLower(d["path"].(string))] = r.bottom(d["path"].(string))
		}
		r.fakeHV.mu.Unlock()
		r.mu.Lock()
		defer r.mu.Unlock()
		r.matches++
		held := map[string]bool{} // files asked about that are under a checkpoint: by the drive's present file
		for _, m := range reAt.FindAllStringSubmatch(script, -1) {
			if at[m[2]] == "" {
				r.fakeHV.t.Errorf("rct-match names %s as a drive's present file, and no drive writes to it", m[2])
			}
			held[m[1]] = true
		}
		idList := strings.Split(reIDs.FindStringSubmatch(script)[1], ",")
		var disks []interface{}
		for _, q := range strings.Split(rePaths.FindStringSubmatch(script)[1], ",") {
			p := strings.Trim(q, "'")
			rct := ""
			for _, x := range idList {
				if x = strings.Trim(x, "'"); r.knows(x, r.bottom(p)) && !r.badIDs && !r.fakeHV.merged[p] {
					rct = x
				}
			}
			if at[strings.ToLower(p)] == "" && !held[strings.ToLower(p)] {
				r.fakeHV.t.Errorf("rct-match asks about %s, which is no drive's file, without saying which drive it belongs to", p)
			}
			disks = append(disks, map[string]interface{}{"path": p, "rct": rct, "matched": 1})
		}
		return json.Marshal(map[string]interface{}{"disks": disks})
	case "merge-failed":
		r.mu.Lock()
		defer r.mu.Unlock()
		r.mergeScript = script
		if r.mergeFailed != "" {
			return json.Marshal(map[string]interface{}{"failed": true, "text": r.mergeFailed})
		}
		return []byte(`{"failed":false,"text":""}`), nil
	case "rct-changes":
		r.mu.Lock()
		defer r.mu.Unlock()
		r.questions++
		return answerWritten(script, r.written)
	case "selfcheck":
		// The host check lists Hyper-V's reference points named hcimig-*.
		r.mu.Lock()
		defer r.mu.Unlock()
		if !strings.Contains(script, "Where-Object { [string]$_.ElementName -like 'hcimig-*' }") {
			return nil, errors.New("the self-check does not ask for reference points named hcimig-*")
		}
		var rps []interface{}
		for id, name := range r.names {
			if _, ok := r.rps[id]; ok && strings.HasPrefix(name, "hcimig-") {
				rps = append(rps, map[string]interface{}{"id": id, "name": name, "vm": strings.ToUpper(vmID), "vm_name": "erp-hv"})
			}
		}
		return json.Marshal(map[string]interface{}{"os": "Windows Server 2022", "ps_version": "5.1", "module": true, "elevated": true, "checkpoint_cmd": true, "vms": 1,
			"space": []interface{}{}, "refpoints": rps, "refpoints_asked": true, "checkpoints": r.fakeHV.ownCheckpoints()})
	case "rct-list":
		r.mu.Lock()
		defer r.mu.Unlock()
		want := ""
		if m := regexp.MustCompile(`VirtualSystemIdentifier='([^']+)'`).FindStringSubmatch(script); m != nil {
			want = m[1]
		}
		var rps []interface{}
		for id := range r.rps {
			vm := r.vms[id]
			if vm == "" {
				vm = vmID
			}
			if want != "" && !strings.EqualFold(want, vm) {
				continue
			}
			rps = append(rps, map[string]interface{}{"id": id, "name": r.names[id], "vm": strings.ToUpper(vm), "vm_name": "erp-hv"})
		}
		return json.Marshal(map[string]interface{}{"asked": true, "rps": rps})
	case "rct-destroy":
		id := reRPID.FindStringSubmatch(script)[1]
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, ok := r.rps[id]; !ok {
			return []byte(`{"destroyed":false,"missing":true}`), nil
		}
		delete(r.rps, id)
		r.destroys = append(r.destroys, id)
		return []byte(`{"destroyed":true,"missing":false}`), nil
	}
	return r.fakeHV.Run(ctx, op, script)
}

// answerWritten answers the script that asks what was written: of gives the answer
// for one disk.
func answerWritten(script string, of func(point, path, limit string, size int64) (map[string]interface{}, error)) ([]byte, error) {
	var disks []interface{}
	for _, m := range reWritten.FindAllStringSubmatch(script, -1) {
		size, _ := strconv.ParseInt(m[4], 10, 64)
		a, err := of(m[1], m[2], m[3], size)
		if err != nil {
			a = map[string]interface{}{"error": err.Error()}
		}
		disks = append(disks, a)
	}
	return json.Marshal(map[string]interface{}{"disks": disks})
}

// written: r.mu held.
func (r *rctFake) written(point, path, limit string, size int64) (map[string]interface{}, error) {
	since, ok := r.rps[point]
	if !ok {
		return map[string]interface{}{"gone": true}, nil
	}
	if !strings.Contains(limit, ":"+point+":") || !r.knows(limit, r.bottom(path)) || r.fakeHV.merged[path] {
		return nil, errors.New("GetVirtualDiskChanges failed with code 32768")
	}
	if r.failPath != "" && path == r.failPath {
		return nil, errors.New("GetVirtualDiskChanges failed with code 32775")
	}
	var offs, lens []string
	calls := 1
	if r.page > 0 {
		calls = int((size + r.page - 1) / r.page)
	}
	for _, w := range r.writes {
		if w.path == r.bottom(path) && w.seq > since {
			offs = append(offs, fmt.Sprint(w.off))
			lens = append(lens, fmt.Sprint(w.len))
		}
	}
	m := map[string]interface{}{"offsets": offs, "lengths": lens, "processed": fmt.Sprint(size), "calls": calls}
	if r.changes != nil {
		r.changes(m)
	}
	return m, nil
}

func rctClient(r *rctFake, dir string) *Client {
	c, _ := client(r.fakeHV, &opener{chain: r.chain})
	c.cfg.Runner = r
	c.cfg.LedgerDir = dir
	return c
}

// pass opens a session, asks each disk what changed since the tokens of
// the last pass, closes it and returns this pass's tokens.
func rctPass(t *testing.T, c *Client, last []string) ([]string, [][]transfer.Extent, []error) {
	t.Helper()
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	var toks []string
	var exts [][]transfer.Extent
	var errs []error
	for i, d := range s.Disks {
		ct := d.(transfer.ChangeTracker)
		toks = append(toks, ct.ChangeToken())
		if last != nil {
			e, err := ct.ChangedSince(last[i])
			exts, errs = append(exts, e), append(errs, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return toks, exts, errs
}

const bootBase = `D:\VMs\erp-hv\data-boot.vhdx`

func TestRCTRunningVMReadsOnlyWhatWasWritten(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	m, err := c.Inventory(context.Background(), vmID)
	if err != nil || m.Tracking == nil || !m.Tracking.Short || m.Tracking.Proven {
		t.Fatalf("tracking %+v %v", m.Tracking, err)
	}
	t1, _, _ := rctPass(t, c, nil)
	if len(t1) != 2 || !strings.HasPrefix(t1[0], "hvrct:") {
		t.Fatalf("tokens %v", t1)
	}
	if !strings.Contains(r.opList(), "rct-checkpoint") || strings.Contains(r.opList(), " checkpoint") || !strings.Contains(r.opList(), "rct-convert") {
		t.Fatalf("ops %s", r.opList())
	}
	for _, d := range r.drives {
		if strings.HasSuffix(d["path"].(string), ".avhdx") {
			t.Fatalf("not merged after the conversion: %v", d["path"])
		}
	}
	r.write(bootBase, 4096, 8192)
	r.write(bootBase, 1<<20, 512)
	t2, ext, errs := rctPass(t, c, t1)
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	if fmt.Sprint(ext[0]) != "[{4096 8192} {1048576 512}]" || len(ext[1]) != 0 {
		t.Fatalf("changes %v", ext)
	}
	// Third pass: only what was written after the second; the first
	// reference point is destroyed, two are kept.
	r.write(bootBase, 0, 512)
	_, ext, errs = rctPass(t, c, t2)
	if errs[0] != nil || fmt.Sprint(ext[0]) != "[{0 512}]" {
		t.Fatalf("changes %v %v", ext, errs)
	}
	if len(r.destroys) != 1 || r.destroys[0] != "Microsoft:rp-1" {
		t.Fatalf("destroyed %v", r.destroys)
	}
	rp, _ := c.RefPoints()
	if len(rp) != rctKeep {
		t.Fatalf("kept %v", rp)
	}
	// The token of a pass that is no longer kept: compare everything.
	if _, _, errs = rctPass(t, c, t1); errs[0] == nil || !strings.Contains(errs[0].Error(), "no reference point is on record") {
		t.Fatalf("old token: %v", errs)
	}
}

func TestRCTStoppedVMAlsoTracked(t *testing.T) {
	r := newRCTFake(t, "Off")
	c := rctClient(r, "")
	t1, _, _ := rctPass(t, c, nil)
	if t1[0] == "" || !strings.Contains(r.opList(), "rct-checkpoint") {
		t.Fatalf("tokens %v ops %s", t1, r.opList())
	}
	_, ext, errs := rctPass(t, c, t1)
	if errs[0] != nil || len(ext[0]) != 0 {
		t.Fatalf("nothing written: %v %v", ext, errs)
	}
}

func TestRCTOldConfigurationVersion(t *testing.T) {
	r := newRCTFake(t, "Running")
	r.vm["version"] = "5.0"
	c := rctClient(r, "")
	m, _ := c.Inventory(context.Background(), vmID)
	want := "this VM's configuration version is 5.0: every copy compares the whole disk; upgrade the configuration version"
	if m.Tracking.Short || !strings.Contains(m.Tracking.Why, want) || !strings.Contains(strings.Join(m.Notes, "\n"), want) {
		t.Fatalf("tracking %+v", m.Tracking)
	}
	t1, _, _ := rctPass(t, c, nil)
	if t1[0] != "" || strings.Contains(r.opList(), "rct-") {
		t.Fatalf("tokens %v ops %s", t1, r.opList())
	}
	// Off and without tracking: read directly, as before.
	r.state = "Off"
	rctPass(t, c, nil)
	if strings.Count(r.fakeHV.opList(), "checkpoint") != 2 { // the running pass's checkpoint and its removal
		t.Fatalf("ops %s", r.fakeHV.opList())
	}
}

func TestRCTAnyDoubtComparesEverything(t *testing.T) {
	cases := []struct {
		name string
		set  func(r *rctFake, c **Client, tok []string) []string
		want string
	}{
		{"record lost", func(r *rctFake, c **Client, tok []string) []string { *c = rctClient(r, ""); return tok }, "no reference point is on record"},
		{"call fails", func(r *rctFake, c **Client, tok []string) []string {
			r.fail["rct-changes"] = errors.New("GetVirtualDiskChanges failed with code 32775")
			return tok
		}, "32775"},
		{"short answer", func(r *rctFake, c **Client, tok []string) []string {
			r.changes = func(m map[string]interface{}) { m["processed"] = "4096" }
			return tok
		}, "answered for 4096"},
		{"outside the disk", func(r *rctFake, c **Client, tok []string) []string {
			r.changes = func(m map[string]interface{}) { m["offsets"], m["lengths"] = []string{"0"}, []string{"99999999999"} }
			return tok
		}, "outside the disk"},
		{"unpaired", func(r *rctFake, c **Client, tok []string) []string {
			r.changes = func(m map[string]interface{}) { m["offsets"], m["lengths"] = []string{"0"}, []string{} }
			return tok
		}, "offsets and"},
		{"size changed", func(r *rctFake, c **Client, tok []string) []string {
			l, _ := (*c).ledgerLoad(vmID, "job-a")
			e := l.Entries[0].Disks["SCSI 0:1"]
			e.Size++
			l.Entries[0].Disks["SCSI 0:1"] = e
			(*c).ledgerSave(l, ledgerName(vmID, "job-a"))
			return tok
		}, "bytes at the last pass"},
		{"another VM", func(r *rctFake, c **Client, tok []string) []string {
			return []string{strings.Replace(tok[0], vmID, "11111111-2222-3333-4444-555555555555", 1), tok[1]}
		}, "another VM"},
		{"no ids matched", nil, "no change tracking id"},
		{"reference point gone", func(r *rctFake, c **Client, tok []string) []string {
			r.rps = map[string]int{}
			return tok
		}, "is no longer on this host"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRCTFake(t, "Running")
			r.badIDs = tc.set == nil
			c := rctClient(r, "")
			tok, _, _ := rctPass(t, c, nil)
			r.write(bootBase, 0, 512)
			if tc.set != nil {
				tok = tc.set(r, &c, tok)
			}
			_, _, errs := rctPass(t, c, tok)
			if errs[0] == nil || !strings.Contains(errs[0].Error(), tc.want) {
				t.Fatalf("err %v, want %q", errs[0], tc.want)
			}
		})
	}
}

func TestRCTConversionFailsRemovesCheckpoint(t *testing.T) {
	r := newRCTFake(t, "Running")
	r.fail["rct-convert"] = errors.New("ConvertToReferencePoint failed with code 32768")
	c := rctClient(r, "")
	rctPass(t, c, nil)
	if len(r.checkpoints) != 0 || len(r.removed) != 1 {
		t.Fatalf("left %v, removed %v", r.checkpoints, r.removed)
	}
	if rp, _ := c.RefPoints(); len(rp) != 0 {
		t.Fatalf("kept %v", rp)
	}
}

func TestRCTLedgerSurvivesRestartAndDetachDropsAll(t *testing.T) {
	dir := t.TempDir()
	r := newRCTFake(t, "Running")
	c := rctClient(r, dir)
	t1, _, _ := rctPass(t, c, nil)
	r.write(bootBase, 512, 512)
	// The reader restarts: a new client finds the record on disk.
	c = rctClient(r, dir)
	_, ext, errs := rctPass(t, c, t1)
	if errs[0] != nil || fmt.Sprint(ext[0]) != "[{512 512}]" {
		t.Fatalf("after restart %v %v", ext, errs)
	}
	if fs, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(fs) != 1 {
		t.Fatalf("ledger files %v", fs)
	}
	// Detached (job deleted or taken over): the host agent drops them all.
	if err := c.RequestDrop(vmID); err != nil {
		t.Fatal(err)
	}
	// A reader still closing its pass removes its checkpoint instead.
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if left := c.DropPending(context.Background(), 0); left != 0 {
		t.Fatalf("left %d", left)
	}
	if len(r.rps) != 0 || len(r.checkpoints) != 0 {
		t.Fatalf("reference points %v checkpoints %v", r.rps, r.checkpoints)
	}
	if rp, _ := c.RefPoints(); len(rp) != 0 {
		t.Fatalf("still on record %v", rp)
	}
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Fatalf("files left %v", es)
	}
}

// After a cutover the job's own reference points are given back; another
// job's on the same VM stay (the lab: two stayed on the source VM).
func TestRCTDropJobLeavesOtherJobs(t *testing.T) {
	dir := t.TempDir()
	r := newRCTFake(t, "Running")
	c := rctClient(r, dir)
	rctPass(t, c, nil) // job-a
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-b"})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if rp, _ := c.RefPoints(); len(rp) != 2 {
		t.Fatalf("on record before: %v", rp)
	}
	if left := c.DropJob(context.Background(), vmID, "JOB-A"); left != 0 {
		t.Fatalf("left %d", left)
	}
	rp, _ := c.RefPoints()
	if len(rp) != 1 || rp[0].Job != "job-b" || len(r.rps) != 1 || len(r.destroys) != 1 {
		t.Fatalf("on record after: %v; on the host %v; destroyed %v", rp, r.rps, r.destroys)
	}
	if c.DropJob(context.Background(), vmID, "") != 0 || len(r.destroys) != 1 {
		t.Fatal("a drop without a job removed something")
	}
}

func TestRCTPagedAnswer(t *testing.T) {
	r := newRCTFake(t, "Running")
	r.page = 1 << 20
	c := rctClient(r, "")
	t1, _, _ := rctPass(t, c, nil)
	r.write(bootBase, 2<<20-512, 512)
	_, ext, errs := rctPass(t, c, t1)
	if errs[0] != nil || fmt.Sprint(ext[0]) != "[{2096640 512}]" {
		t.Fatalf("%v %v", ext, errs)
	}
}

// A guest without Hyper-V's backup service: Hyper-V refuses the checkpoint
// taken with the guest's help. The pass goes on with one taken without, and
// says so with Hyper-V's reason, as text (PowerShell hands it over as
// CLIXML when it is not a console).
func TestRCTCheckpointWithoutTheGuestsHelp(t *testing.T) {
	r := newRCTFake(t, "Running")
	r.refused = "#< CLIXML <Objs Version=\"1.1.0.1\" xmlns=\"http://schemas.microsoft.com/powershell/2004/04\"><S S=\"Error\">CreateSnapshot failed: Production checkpoints cannot be created for 'hv-deb-g1'. (32770)_x000D__x000A_</S><S S=\"Error\">At line:12 char:3_x000D__x000A_</S></Objs>"
	c := rctClient(r, "")
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(s.Notes, "\n")
	if !s.CrashConsistent || !strings.Contains(notes, "crash-consistent") || !strings.Contains(notes, "Production checkpoints cannot be created for 'hv-deb-g1'. (32770)") || !strings.Contains(notes, "hyperv-daemons") {
		t.Fatalf("crash %v, notes %s", s.CrashConsistent, notes)
	}
	if strings.Contains(notes, "CLIXML") || strings.Contains(notes, "_x000D_") || strings.Contains(notes, "At line:") {
		t.Fatalf("raw PowerShell text in the note: %s", notes)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// It is still kept as a reference point: the next pass reads what was written.
	if rp, _ := c.RefPoints(); len(rp) != 1 {
		t.Fatalf("reference points %v", rp)
	}
	// The usual case says nothing of it.
	r2 := newRCTFake(t, "Running")
	s2, err := rctClient(r2, "").Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil || s2.CrashConsistent || strings.Contains(strings.Join(s2.Notes, " "), "crash-consistent") {
		t.Fatalf("%v %v %v", err, s2.CrashConsistent, s2.Notes)
	}
	s2.Close()
}

// A Linux without Hyper-V's daemons cannot help with a checkpoint. It was asked all the
// same, and each time Hyper-V wrote two errors into its own log (18016 and 18012): four at
// every copy (the lab, Windows Server 2022, 2026-12-26). One that could not help is not
// asked again while its daemons do not run; for a final copy it always is.
func TestALinuxThatCannotHelpIsAskedOnce(t *testing.T) {
	const no = "CreateSnapshot failed: Production checkpoints cannot be created for 'hv-deb-g1'. (32770)"
	silent := []string{"OSPlatformId=129", "OSKernelVersion=331264"} // Hyper-V knows that without the guest
	daemons := append([]string{"OSName=AlmaLinux", "OSMajorVersion=9.4"}, silent...)
	r := newRCTFake(t, "Running")
	c := rctClient(r, t.TempDir())
	for i, st := range []struct {
		what    string
		final   bool
		refused string
		says    []string
		asked   bool
	}{
		{"the first copy", false, no, silent, true},
		{"the next copy", false, no, silent, false},
		{"one more", false, no, silent, false},
		{"a final copy", true, no, silent, true},
		{"the copy after a cutover that was given up", false, no, silent, false},
		{"its daemons run now", false, "", daemons, true},
		{"they do not run any more, and it had helped last", false, no, silent, true},
		{"and could not then", false, no, silent, false},
		{"the daemons run and it refuses", false, no, daemons, true},
		{"the same again", false, no, daemons, true},
		{"nothing is known of the guest", false, no, nil, true},
		{"the same again", false, no, nil, true},
		{"a Windows guest", false, no, append([]string{"OSPlatformId=2"}, server2022...), true},
		{"the same again", false, no, append([]string{"OSPlatformId=2"}, server2022...), true},
		{"a Windows guest whose services do not answer yet", false, no, []string{"OSPlatformId=2"}, true},
	} {
		r.refused, r.asked, r.fakeHV.guests = st.refused, false, nil
		if st.says != nil {
			r.fakeHV.guests = []interface{}{says(strings.ToUpper(vmID), st.says...)}
		}
		s, err := c.Open(context.Background(), vmID, Options{Job: "job-a", Final: st.final})
		if err != nil {
			t.Fatal(err)
		}
		notes := strings.Join(s.Notes, "\n")
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if r.asked != st.asked {
			t.Errorf("%d, %s: asked %v", i, st.what, r.asked)
			continue
		}
		if s.CrashConsistent != (st.refused != "") || s.CrashConsistent != strings.Contains(notes, "crash-consistent") {
			t.Errorf("%d, %s: crash-consistent %v:\n%s", i, st.what, s.CrashConsistent, notes)
		}
		// The record says Hyper-V's reason where it was asked, and why it was not where not.
		if strings.Contains(notes, "32770") != (st.asked && st.refused != "") || strings.Contains(notes, "was not asked again") == st.asked || strings.Contains(notes, "()") {
			t.Errorf("%d, %s: the record says\n%s", i, st.what, notes)
		}
		if s.CrashConsistent && !strings.Contains(notes, "hyperv-daemons") {
			t.Errorf("%d, %s: no word on what the guest needs:\n%s", i, st.what, notes)
		}
	}
}

// The scripts as a real host needs them (Windows Server 2022, 2026-12-06):
// the checkpoint is asked for a second time without the guest; the one-byte
// question that matches ids to files is asked by name and only 0 is a fit;
// the reference point is never chosen by its creation time.
func TestRCTScriptsAsTheHostNeedsThem(t *testing.T) {
	cp := scriptRCTCheckpoint(vmID, "hcimig-x", true)
	if strings.Count(cp, "$svc.CreateSnapshot(") != 3 || !strings.Contains(cp, "$sd.ConsistencyLevel = 2") || !strings.Contains(cp, "consistency=$consistency") {
		t.Fatalf("no second try without the guest:\n%s", cp)
	}
	// The guest is asked for a copy-type backup where Hyper-V has the
	// setting, first; refused, once more without it, then without the guest.
	iCopy, iNoCopy, iCrash := strings.Index(cp, "$sd.GuestBackupType = 2"), strings.Index(cp, "$sd.GuestBackupType = 0"), strings.Index(cp, "$sd.ConsistencyLevel = 2")
	if !strings.Contains(cp, "if($sd.PSObject.Properties['GuestBackupType'])") || iCopy < 0 || iNoCopy < iCopy || iCrash < iNoCopy || !strings.Contains(cp, "guest_backup=$backup; copy_refused=$copyRefused") || strings.Index(cp, "$sd.GuestBackupType = 2") > strings.Index(cp, "$svc.CreateSnapshot(") {
		t.Fatalf("no copy-type backup asked of the guest:\n%s", cp)
	}
	if strings.Count(cp, "{") != strings.Count(cp, "}") || strings.Count(cp, "(") != strings.Count(cp, ")") {
		t.Fatalf("unbalanced script:\n%s", cp)
	}
	cv := scriptRCTConvert(vmID, vmID, []string{`D:\a.vhdx`})
	// The conversion starts the merge: it asks nothing about the disk
	// files; the match is a script of its own, run after the merge.
	if strings.Contains(cv, "GetVirtualDiskChanges") {
		t.Fatalf("the conversion asks about the disk files:\n%s", cv)
	}
	mt := scriptRCTMatch(vmID, []string{`D:\a.vhdx`}, []string{"id-1", "id-2"}, []string{`Microsoft:V\C\0\0\L`, `Microsoft:V\C\0\1\L`}, nil)
	if strings.Contains(mt, "$ims.GetVirtualDiskChanges(") || !strings.Contains(mt, "$ims.InvokeMethod('GetVirtualDiskChanges', $in, $null)") || !strings.Contains(mt, "$in.LimitId = [string]$x") || !strings.Contains(mt, "[int]$q.ReturnValue -eq 0") || !strings.Contains(mt, "'id-1','id-2'") {
		t.Fatalf("ids are not matched by a call with named arguments:\n%s", mt)
	}
	// The id the reference point names for the file's drive is asked about
	// first and alone; every id is asked about only when that did not give
	// a fit (a question with another disk's id leaves Error events in
	// Hyper-V's own log). The answer 0 stays the only fit, and the script
	// changes nothing.
	for _, want := range []string{"Get-VM -Id '" + vmID + "'", "Get-VMHardDiskDrive -VM $vm", "$dids.Count -eq $ids.Count", "$tried = [string]$ids[$hit[0]]; if(Fits $p $tried){", "if($by -ne 'drive'){ foreach($x in $ids){ if([string]$x -ne $tried -and (Fits $p $x)){", `'Microsoft:V\C\0\0\L','Microsoft:V\C\0\1\L'`, "by=$by"} {
		if !strings.Contains(mt, want) {
			t.Fatalf("the match script lacks %q:\n%s", want, mt)
		}
	}
	if strings.Index(mt, "if(Fits $p $tried)") > strings.Index(mt, "foreach($x in $ids)") || strings.Count(mt, "foreach($x in $ids)") != 1 {
		t.Fatalf("every id is asked about before the drive's own:\n%s", mt)
	}
	for _, bad := range []string{"Set-VM", "Remove-", "Stop-VM", "Start-VM", "Checkpoint-VM", "DestroyReferencePoint", "ConvertToReferencePoint"} {
		if strings.Contains(mt, bad) {
			t.Fatalf("the match script changes something (%s):\n%s", bad, mt)
		}
	}
	if strings.Count(mt, "{") != strings.Count(mt, "}") || strings.Count(mt, "(") != strings.Count(mt, ")") {
		t.Fatalf("unbalanced script:\n%s", mt)
	}
	mf := scriptMergeFailed(vmID, 90)
	if !strings.Contains(mf, "Id=19070,19080,19090,19100") || !strings.Contains(mf, "Sort-Object TimeCreated -Descending") || !strings.Contains(mf, "$ev[0].Id -eq 19100") || !strings.Contains(mf, "Microsoft-Windows-Hyper-V-VMMS-Admin") || !strings.Contains(mf, "$_.Properties[1].Value -ieq '"+vmID+"'") || !strings.Contains(mf, "AddSeconds(-90)") {
		t.Fatalf("the merge question:\n%s", mf)
	}
	if strings.Contains(cv, "Sort-Object CreationTime") || !strings.Contains(cv, "InstanceID -eq 'Microsoft:"+vmID+"'") || !strings.Contains(cv, "$before -notcontains") {
		t.Fatalf("the reference point is chosen by time:\n%s", cv)
	}
}

// Hyper-V converted the checkpoint but which reference point is ours cannot
// be told: nothing goes on record and none is destroyed.
func TestRCTUnsureReferencePointIsNotRecorded(t *testing.T) {
	r := newRCTFake(t, "Running")
	r.unsure = []string{"Microsoft:AAA", "Microsoft:BBB"}
	c := rctClient(r, "")
	rctPass(t, c, nil)
	if rp, _ := c.RefPoints(); len(rp) != 0 {
		t.Fatalf("on record: %v", rp)
	}
	if len(r.destroys) != 0 {
		t.Fatalf("destroyed %v", r.destroys)
	}
}

// Hyper-V's background merge of the checkpoint's file failed (the lab,
// releases 92 and 94: "the file is being used by another process"): Hyper-V
// does not try again by itself, and the copy pass waited the whole merge
// timeout for it, twice half an hour. The pass now asks Hyper-V's log, says
// what it says, does not wait, and does not ask about the disk files: the
// ids stay on record, and the next copy asks which disk each belongs to.
func TestRCTFailedMergeIsNotWaitedFor(t *testing.T) {
	r := newRCTFake(t, "Running")
	r.fakeHV.mergePolls, r.fakeHV.atRest = 1<<30, true // never merged
	r.mergeFailed = "'erp-hv' background disk merge failed to complete: The process cannot access the file because it is being used by another process. (0x80070020). (Virtual machine ID " + vmID + ")"
	oa, oe := mergeAskAfter, mergeAskEvery
	mergeAskAfter, mergeAskEvery = 20*time.Millisecond, 20*time.Millisecond
	defer func() { mergeAskAfter, mergeAskEvery = oa, oe }()
	c := rctClient(r, "")
	c.cfg.MergeTimeout = time.Minute
	var said bytes.Buffer
	c.cfg.Trace = trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: &said})
	t0 := time.Now()
	toks, _, _ := rctPass(t, c, nil)
	if d := time.Since(t0); d > 10*time.Second {
		t.Fatalf("the pass waited %s for a merge that had failed", d)
	}
	ops := r.opList()
	if !strings.Contains(ops, "merge-failed") || strings.Contains(ops, "rct-match") {
		t.Fatalf("ops: %s", ops)
	}
	// The log is asked about the time since this pass sent its own
	// operation, not about a minute before it: an older failure, made good
	// since, was quoted as this pass's (the lab, 2026-12-07).
	m := regexp.MustCompile(`AddSeconds\(-(\d+)\)`).FindStringSubmatch(r.mergeScript)
	if n, _ := strconv.Atoi(strings.Join(m[1:], "")); m == nil || n > 15 {
		t.Fatalf("the merge question looks back too far:\n%s", r.mergeScript)
	}
	if !strings.Contains(said.String(), "could not merge") || strings.Contains(said.String(), "could not be matched") {
		t.Fatalf("the record of the pass:\n%s", said.String())
	}
	// The next copy asks which id belongs to which disk and then what
	// changed: it does not compare the disks whole.
	r.write(bootBase, 4096, 512)
	_, ext, errs := rctPass(t, c, toks)
	if errs[0] != nil || errs[1] != nil || fmt.Sprint(ext[0]) != "[{4096 512}]" {
		t.Fatalf("the copy after a failed merge: %v %v", ext, errs)
	}
}

// The ids are asked about after the merge, in a call of their own.
func TestRCTIDsAreMatchedAfterTheMerge(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	toks, _, _ := rctPass(t, c, nil)
	ops := " " + r.opList() + " "
	i, j := strings.Index(ops, " rct-convert "), strings.Index(ops, " rct-match ")
	if i < 0 || j < i || !strings.Contains(ops[i:j], " status ") {
		t.Fatalf("ops: %s", ops)
	}
	for _, tk := range toks {
		if tk == "" {
			t.Fatalf("tokens: %q", toks)
		}
	}
}

func TestPSErrorReadsCLIXML(t *testing.T) {
	in := "#< CLIXML\r\n<Objs Version=\"1.1.0.1\"><S S=\"Error\">Get-VM : Hyper-V was unable to find a virtual machine with name \"a&amp;b\"._x000D__x000A_</S><S S=\"Error\">At line:1 char:1_x000D__x000A_</S><S S=\"Error\">+ Get-VM x_x000D__x000A_</S><S S=\"Error\">    + CategoryInfo          : InvalidArgument_x000D__x000A_</S></Objs>"
	got := psError(in)
	if got != `Get-VM : Hyper-V was unable to find a virtual machine with name "a&b".` {
		t.Fatalf("%q", got)
	}
	if psError("plain text\n") != "plain text" {
		t.Fatal(psError("plain text\n"))
	}
}

// The record says what kind of backup the guest was asked for, and that a
// Windows guest's applications see each copy as a backup.
func TestRCTGuestBackupTypeInTheRecord(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	c.cfg.OpenDisk = (&opener{system: "windows"}).open
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(s.Notes, "\n")
	s.Close()
	// V6, the lab 2026-12-11: said as it is, not as avoided.
	if !strings.Contains(notes, "backup of the type copy, and the host took it") || !strings.Contains(notes, "SQL Server records the copy as copy-only") ||
		!strings.Contains(notes, "Active Directory records a backup all the same") || !strings.Contains(notes, "resets its warning") {
		t.Fatalf("notes: %s", notes)
	}
	for _, c := range []struct {
		r    psCheckpointResult
		want string
	}{
		{psCheckpointResult{CopyRefused: "Invalid parameter (32773)"}, "refused a backup of the type copy in the guest (Invalid parameter (32773))"},
		{psCheckpointResult{}, "no setting for the guest's backup type"},
	} {
		if n := guestBackupNote(c.r, "windows"); !strings.Contains(n, c.want) {
			t.Fatalf("%q lacks %q", n, c.want)
		}
	}
	// A crash-consistent checkpoint says nothing of a backup in the guest.
	r2 := newRCTFake(t, "Running")
	r2.refused = "Production checkpoints cannot be created (32770)"
	s2, err := rctClient(r2, "").Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	n2 := strings.Join(s2.Notes, "\n")
	s2.Close()
	if strings.Contains(n2, "backup of the type") {
		t.Fatalf("crash notes speak of a guest backup: %s", n2)
	}
}

// N3, the lab 2026-12-11 (release 142): a Debian guest was told at every
// copy that SQL Server and Active Directory record a backup. What is said
// follows the system the disks show; not known, one neutral clause.
func TestGuestBackupNoteFollowsTheGuestSystem(t *testing.T) {
	notes := func(system string) string {
		r := newRCTFake(t, "Running")
		c := rctClient(r, "")
		c.cfg.OpenDisk = (&opener{system: system}).open
		s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		return strings.Join(s.Notes, "\n")
	}
	lin := notes("linux")
	if !strings.Contains(lin, "the guest's backup daemon (hv_vss_daemon) froze its file systems for the checkpoint") ||
		strings.Contains(lin, "SQL Server") || strings.Contains(lin, "Active Directory") || strings.Contains(lin, "domain controller") {
		t.Fatalf("Linux guest: %s", lin)
	}
	unknown := notes("")
	if !strings.Contains(unknown, "a Windows guest's applications take it for a backup (Active Directory and SQL Server record one), a Linux guest's file systems are only frozen for it") ||
		strings.Contains(unknown, "domain controller") || strings.Contains(unknown, "copy-only") {
		t.Fatalf("guest not known: %s", unknown)
	}
	if w := notes("windows"); !strings.Contains(w, "keep your own backups of a domain controller going") {
		t.Fatalf("Windows guest: %s", w)
	}
}

// The lab, 2026-12-26: the source was shut down for its final copy, and the
// record of that copy said that the guest's backup daemon had frozen its file
// systems, on a guest that has no such daemon. Of a VM that does not run,
// nothing is said of a guest that helped, refused or recorded a backup, and
// only a saved one is like a machine that lost power.
func TestNoGuestIsNamedForTheCheckpointOfAVMThatDoesNotRun(t *testing.T) {
	for _, state := range []string{"Off", "Saved"} {
		for _, system := range []string{"linux", "windows", ""} {
			for _, refused := range []string{"", "Production checkpoints cannot be created (32770)"} {
				r := newRCTFake(t, state)
				r.refused = refused
				c := rctClient(r, "")
				c.cfg.OpenDisk = (&opener{system: system}).open
				s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
				if err != nil {
					t.Fatal(err)
				}
				notes := strings.Join(s.Notes, "\n")
				for _, no := range []string{"guest is asked", "guest's help", "froze", "backup service", "backup daemon", "Active Directory", "SQL Server", "crash-consistent"} {
					if strings.Contains(notes, no) {
						t.Errorf("%s, system %q, refused %q: the notes say %q:\n%s", state, system, refused, no, notes)
					}
				}
				if !strings.Contains(notes, "VM is "+strings.ToLower(state)) || !strings.Contains(notes, `recovery checkpoint "hcimig-job-a-`) || !strings.Contains(notes, "the next copy reads only what was written") {
					t.Errorf("%s: what was done is missing:\n%s", state, notes)
				}
				if strings.Contains(notes, "lost power") != (state == "Saved") || s.CrashConsistent || s.Consistency != "" {
					t.Errorf("%s: crash %v, consistency %q:\n%s", state, s.CrashConsistent, s.Consistency, notes)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

// H4, the lab 2026-12-11: every refused try of a copy turned its
// checkpoint into a reference point ("the next copy reads only what is
// written from now on"), two are kept per job, and the last good copy's
// point was destroyed: the next good copy compared 48 GiB whole. A copy
// that copied nothing now removes its checkpoint; the last good one's
// point stays and the next copy reads what was written since it.
func TestRCTCopyOfNothingKeepsTheLastGoodPoint(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	var said bytes.Buffer
	c.cfg.Trace = trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: &said})
	t1, _, _ := rctPass(t, c, nil)
	for i := 0; i < 3; i++ { // three refused tries
		s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
		if err != nil {
			t.Fatal(err)
		}
		s.NothingCopied()
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Count(r.opList(), "rct-convert") != 1 || len(r.destroys) != 0 {
		t.Fatalf("a copy of nothing became a reference point: ops %s, destroyed %v", r.opList(), r.destroys)
	}
	if !strings.Contains(said.String(), "this copy did not finish and leaves nothing for the next one to go on from (refused, the VM could not be read, or it ended before it had compared a whole block): its checkpoint is removed, not kept as a reference point") || strings.Contains(said.String(), "copied nothing") {
		t.Fatalf("record:\n%s", said.String())
	}
	r.write(bootBase, 4096, 512)
	_, ext, errs := rctPass(t, c, t1)
	if errs[0] != nil || errs[1] != nil || fmt.Sprint(ext[0]) != "[{4096 512}]" {
		t.Fatalf("the next good copy after the refused ones: %v %v", ext, errs)
	}
}

// H2, the lab 2026-12-11: a disk taken out of the VM while hcimig's
// checkpoint held it never comes back to its slot; the merge wait looked
// for it for half an hour (MergeTimeout) and its .avhdx stayed on the host
// unnamed. Now only the disks still attached are waited for, and the one
// that left is named with the file left.
func TestRCTDiskRemovedDuringThePass(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	c.cfg.MergeTimeout = time.Minute
	var said bytes.Buffer
	c.cfg.Trace = trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: &said})
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	// The disk at SCSI 0:1 is taken out of the VM; its differencing file stays.
	r.fakeHV.mu.Lock()
	var left string
	var kept []map[string]interface{}
	for _, d := range r.fakeHV.drives {
		if d["cl"] == 1 {
			left = d["path"].(string)
			continue
		}
		kept = append(kept, d)
	}
	r.fakeHV.drives = kept
	r.fakeHV.mu.Unlock()
	s.NothingCopied() // the copy was refused: the disk set changed
	t0 := time.Now()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 10*time.Second {
		t.Fatalf("waited %s for a disk that left the VM", d)
	}
	if !strings.HasSuffix(left, ".avhdx") || !strings.Contains(said.String(), "disk SCSI 0:1 ("+bootBase+") is no longer attached") ||
		!strings.Contains(said.String(), "Left on the host: "+left+"; it belongs to a disk no longer attached; delete it when you are sure") {
		t.Fatalf("left %s; record:\n%s", left, said.String())
	}
	for _, d := range r.fakeHV.drives {
		if strings.HasSuffix(d["path"].(string), ".avhdx") {
			t.Fatalf("the disk still attached was not merged: %v", d["path"])
		}
	}
}

// V5a, the lab 2026-12-11: the record said "Left on the host: ...avhdx"
// for a file Hyper-V had merged when the disk was taken out. The file is
// looked for before it is named.
func TestRCTDiskRemovedAndMergedByHyperV(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	c.cfg.MergeTimeout = time.Minute
	var said bytes.Buffer
	c.cfg.Trace = trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: &said})
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	r.fakeHV.mu.Lock()
	var left string
	var kept []map[string]interface{}
	for _, d := range r.fakeHV.drives {
		if d["cl"] == 1 {
			left = d["path"].(string)
			continue
		}
		kept = append(kept, d)
	}
	r.fakeHV.drives = kept
	r.fakeHV.merged = map[string]bool{left: true} // merged at the detach
	r.fakeHV.mu.Unlock()
	s.NothingCopied()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(said.String(), "Left on the host") || !strings.Contains(said.String(), "Its differencing file "+left+" is not on the host any more: merged by Hyper-V when the disk was taken out") {
		t.Fatalf("record:\n%s", said.String())
	}
}

// A VM that is off is read through a checkpoint as well. Started while its
// FINAL copy is read, it writes on beside the new VM: that copy is not one
// to cut over from. For any other copy it does no harm.
func TestRCTStoppedVMStartedDuringTheFinalCopy(t *testing.T) {
	for _, final := range []bool{true, false} {
		r := newRCTFake(t, "Off")
		c := rctClient(r, "")
		s, err := c.Open(context.Background(), vmID, Options{Job: "j", Final: final})
		if err != nil {
			t.Fatal(err)
		}
		r.mu.Lock()
		r.state = "Running"
		r.mu.Unlock()
		if err := s.Close(); errors.Is(err, ErrStartedDuringRead) != final {
			t.Fatalf("final %v: %v", final, err)
		}
	}
}

// Only a disk that is read by Hyper-V's record can say that the record leaves
// out blocks of zeros.
func TestZerosAreLeftOutByARecordOnly(t *testing.T) {
	if !(&Disk{change: "token"}).LeavesOutZeros() || (&Disk{}).LeavesOutZeros() {
		t.Error("not told by whether the disk has a change token")
	}
}
