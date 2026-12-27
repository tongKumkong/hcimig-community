package hyperv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// branchHost is a host with one VM whose history has branches. Every write of
// the guest and every checkpoint is a node of a tree and the disks stand at one
// of them (head): a person who applies a checkpoint sends them back to its node.
// A change tracking id is known to a disk only below the node it was made at,
// and Hyper-V's answer names the writes on the way from there to what is read,
// no other: what was undone it does not know.
//
// Meanwhile the guest writes, people and a backup product take, apply and
// delete checkpoints, a merge may outlast the wait for it, and every call may
// fail or be carried out and its answer lost.
type branchHost struct {
	*rctFake
	big    sync.Mutex
	rnd    *rand.Rand
	bad    int // so many calls of a hundred go wrong
	node   int
	up     map[int]int
	head   int
	wrote  map[int]blockWrite
	born   map[string]int // reference point -> its node
	cpNode map[string]int
	frozen map[string]int // file -> the node it shows; the file a drive writes to shows head
	merges map[string]int // a file its child is merged into -> looks until that is done
	merged map[string]bool
	said   []string
}

type blockWrite struct {
	file  string // at the bottom of the disk's chain
	block int
}

const branchBlock, branchBlocks = 64 << 10, 6

func newBranchHost(t *testing.T, seed int64) *branchHost {
	b := &branchHost{rctFake: newRCTFake(t, "Running"), rnd: rand.New(rand.NewSource(seed)), up: map[int]int{}, wrote: map[int]blockWrite{},
		born: map[string]int{}, cpNode: map[string]int{}, frozen: map[string]int{}, merges: map[string]int{}, merged: map[string]bool{}}
	b.fakeHV.merged = b.merged
	return b
}

func (b *branchHost) chance(percent int) bool { return b.rnd.Intn(100) < percent }
func (b *branchHost) say(f string, a ...interface{}) {
	b.said = append(b.said, fmt.Sprintf("%3d ", b.head)+fmt.Sprintf(f, a...))
}

func (b *branchHost) next() int {
	b.node++
	b.up[b.node], b.head = b.head, b.node
	return b.node
}

// above: node n is on the way from the beginning to node to.
func (b *branchHost) above(n, to int) bool {
	for ; to != 0; to = b.up[to] {
		if to == n {
			return true
		}
	}
	return n == 0
}

// holds: which write each block of a disk holds at node n.
func (b *branchHost) holds(file string, n int) (out [branchBlocks]int) {
	for ; n != 0; n = b.up[n] {
		if w, ok := b.wrote[n]; ok && w.file == file && out[w.block] == 0 {
			out[w.block] = n
		}
	}
	return out
}

func (b *branchHost) shows(file string) int {
	if n, ok := b.frozen[file]; ok {
		return n
	}
	return b.head
}

func (b *branchHost) guestWrites() {
	d := b.fakeHV.drives[b.rnd.Intn(len(b.fakeHV.drives))]
	w := blockWrite{b.bottom(d["path"].(string)), b.rnd.Intn(branchBlocks)}
	b.wrote[b.next()] = w
	b.say("the guest writes block %d of %s", w.block, w.file)
}

// take: a checkpoint of any kind. Each drive goes on in a new file.
func (b *branchHost) take(name, kind, ids string) string {
	n := b.next()
	id := fmt.Sprintf("%s-0000-0000-0000-%012d", ids, n)
	b.cpNode[id] = n
	var at []interface{}
	for _, d := range b.fakeHV.drives {
		old := d["path"].(string)
		at = append(at, map[string]interface{}{"ct": d["ct"], "cn": d["cn"], "cl": d["cl"], "path": old})
		b.frozen[old] = n
		b.goOnIn(d, old)
	}
	b.fakeHV.checkpoints = append(b.fakeHV.checkpoints, map[string]interface{}{"id": id, "name": name, "type": kind, "drives": at})
	b.say("checkpoint %s %q", id, name)
	return id
}

// goOnIn: drive d writes to a new file on top of file.
func (b *branchHost) goOnIn(d map[string]interface{}, file string) {
	b.nextID++
	nw := strings.SplitN(strings.TrimSuffix(b.bottom(file), ".vhdx"), "_", 2)[0] + fmt.Sprintf("_%d.avhdx", b.nextID)
	b.parentOf[nw] = file
	d["path"], d["parent"] = nw, file
}

// away takes a checkpoint off the list; its files are merged after a while.
func (b *branchHost) away(id string) (name string, ok bool) {
	l := b.fakeHV.checkpoints
	for i, cp := range l {
		if cp["id"] != id {
			continue
		}
		b.fakeHV.checkpoints = append(append([]map[string]interface{}{}, l[:i]...), l[i+1:]...)
		looks := []int{0, 1, 3, 1000}[b.rnd.Intn(4)]
		for _, d := range cp["drives"].([]interface{}) {
			b.merges[d.(map[string]interface{})["path"].(string)] = looks
		}
		return cp["name"].(string), true
	}
	return "", false
}

// lookAtMerges is time going by for the merges.
func (b *branchHost) lookAtMerges(all bool) {
	for again := true; again; {
		again = false
		for file, n := range b.merges {
			if n > 0 && !all {
				b.merges[file] = n - 1
				continue
			}
			delete(b.merges, file)
			b.merge(file)
			again = all
			break
		}
	}
}

// merge puts what lies on file into it. With two on it (a branch) Hyper-V
// leaves them as they are.
func (b *branchHost) merge(file string) {
	var on []string
	for y, p := range b.parentOf {
		if p == file {
			on = append(on, y)
		}
	}
	if len(on) != 1 {
		return
	}
	y := on[0]
	for z, p := range b.parentOf {
		if p == y {
			b.parentOf[z] = file
		}
	}
	delete(b.parentOf, y)
	if n, ok := b.merges[y]; ok {
		delete(b.merges, y)
		b.merges[file] = n
	}
	for _, cp := range b.fakeHV.checkpoints {
		for _, d := range cp["drives"].([]interface{}) {
			if m := d.(map[string]interface{}); m["path"] == y {
				m["path"] = file
			}
		}
	}
	for _, d := range b.fakeHV.drives {
		if d["path"] == y {
			d["path"] = file
		}
		if p := b.parentOf[d["path"].(string)]; p != "" {
			d["parent"] = p
		} else {
			delete(d, "parent")
		}
	}
	if n, ok := b.frozen[y]; ok {
		b.frozen[file] = n
		delete(b.frozen, y)
	} else {
		delete(b.frozen, file)
	}
	b.merged[y] = true
	b.say("%s is merged into %s", y, file)
}

func (b *branchHost) listed(own bool) (out []map[string]interface{}) {
	for _, cp := range b.fakeHV.checkpoints {
		if strings.HasPrefix(cp["name"].(string), CheckpointPrefix) == own {
			out = append(out, cp)
		}
	}
	return out
}

// goBack: a person applies a checkpoint. What the drives write to now is
// thrown away unless another checkpoint holds it.
func (b *branchHost) goBack(cp map[string]interface{}) {
	for i, x := range cp["drives"].([]interface{}) {
		d := b.fakeHV.drives[i]
		now := d["path"].(string)
		if _, held := b.frozen[now]; !held {
			delete(b.parentOf, now)
			b.merged[now] = true
		}
		b.goOnIn(d, x.(map[string]interface{})["path"].(string))
	}
	b.head = b.cpNode[cp["id"].(string)]
	b.say("a person applies %q: the disks are back at %d", cp["name"], b.head)
}

// others is what happens around a copy: writes, and checkpoints that are not
// hcimig's.
func (b *branchHost) others() {
	if b.state == "Running" && b.chance(40) {
		b.guestWrites()
	}
	people := b.listed(false)
	switch {
	case b.chance(3) && len(people) < 3:
		b.take("before the update", "Standard", "cccccccc")
	case b.chance(2) && len(people) < 3:
		b.take("backup product", "Recovery", "bbbbbbbb")
	case b.chance(4) && len(people) > 0:
		cp := people[b.rnd.Intn(len(people))]
		b.say("%q (%s) is deleted", cp["name"], cp["id"])
		b.away(cp["id"].(string))
	}
}

func (b *branchHost) Run(ctx context.Context, op, script string) ([]byte, error) {
	b.big.Lock()
	defer b.big.Unlock()
	b.others()
	if b.chance(b.bad) {
		b.say("%s fails", op)
		return nil, errors.New("model: it failed")
	}
	out, err := b.do(ctx, op, script)
	if err != nil {
		b.say("%s: %v", op, err)
	} else if b.chance(b.bad) {
		b.say("%s is carried out, its answer lost", op)
		return nil, errors.New("model: the answer was lost")
	}
	return out, err
}

func (b *branchHost) do(ctx context.Context, op, script string) ([]byte, error) {
	switch op {
	case "rct-checkpoint":
		id := b.take(reElement.FindStringSubmatch(script)[1], "Recovery", "aaaaaaaa")
		l := b.fakeHV.checkpoints
		return json.Marshal(map[string]interface{}{"checkpoint_id": id, "checkpoint_type": "Recovery", "consistency": "application", "found": []interface{}{l[len(l)-1]}, "drives": b.fakeHV.drives})
	case "rct-convert":
		id := reMSID.FindStringSubmatch(script)[1]
		name, ok := b.away(id)
		if !ok {
			return []byte(`{"missing":true}`), nil
		}
		b.n++
		rp := fmt.Sprintf("Microsoft:rp-%d", b.n)
		b.rps[rp], b.names[rp], b.born[rp] = b.cpNode[id], name, b.cpNode[id]
		var ids, drives []interface{}
		for i, d := range b.fakeHV.drives {
			ids = append(ids, "rctX:"+rp+":"+b.bottom(d["path"].(string)))
			drives = append(drives, fmt.Sprintf(`Microsoft:%s\CTRL\0\%d\L`, vmID, i))
		}
		b.say("%s becomes %s", id, rp)
		return json.Marshal(map[string]interface{}{"ref_point": rp, "ids": ids, "drive_ids": drives})
	case "remove-checkpoint":
		id := reCpID.FindStringSubmatch(script)[1]
		_, ok := b.away(id)
		b.say("%s is removed: %v", id, ok)
		return json.Marshal(map[string]interface{}{"removed": ok, "missing": !ok})
	case "status", "status-disks":
		b.lookAtMerges(false)
	case "rct-match":
		var disks []interface{}
		for _, q := range strings.Split(rePaths.FindStringSubmatch(script)[1], ",") {
			p, rct := strings.Trim(q, "'"), ""
			for _, x := range strings.Split(reIDs.FindStringSubmatch(script)[1], ",") {
				x = strings.Trim(x, "'")
				if rp, file := idOf(x); !b.merged[p] && file == b.bottom(p) && b.above(b.born[rp], b.shows(p)) && !b.chance(b.bad) {
					rct = x
				}
			}
			disks = append(disks, map[string]interface{}{"path": p, "rct": rct, "matched": 1})
		}
		b.say("rct-match: %v", disks)
		return json.Marshal(map[string]interface{}{"disks": disks})
	case "rct-changes":
		return answerWritten(script, b.written)
	}
	return b.rctFake.Run(ctx, op, script)
}

func (b *branchHost) written(point, path, limit string, size int64) (map[string]interface{}, error) {
	rp, file := idOf(limit)
	if _, there := b.rps[point]; !there {
		b.say("%s: %s is gone", path, point)
		return map[string]interface{}{"gone": true}, nil
	}
	n := b.shows(path)
	if rp != point || b.merged[path] || file != b.bottom(path) || !b.above(b.born[rp], n) {
		return nil, errors.New("GetVirtualDiskChanges failed with code 32768")
	}
	offs, lens := []string{}, []string{}
	for ; n != b.born[rp]; n = b.up[n] {
		if w, ok := b.wrote[n]; ok && w.file == file {
			offs, lens = append(offs, strconv.Itoa(w.block*branchBlock)), append(lens, strconv.Itoa(branchBlock))
		}
	}
	b.say("%s: written since %s: %v", path, rp, offs)
	return map[string]interface{}{"offsets": offs, "lengths": lens, "processed": strconv.FormatInt(size, 10), "calls": 1}, nil
}

// idOf: the reference point and the disk of a change tracking id
// ("rctX:Microsoft:rp-1:D:\VMs\...").
func idOf(x string) (rp, file string) {
	p := strings.SplitN(x, ":", 4)
	return p[1] + ":" + p[2], p[3]
}

// branchCopy is a copy the new VM holds, whole or in part.
type branchCopy struct {
	node int
	toks map[string]string // by the file at the bottom of the disk
}

// branchCount is how often an answer was taken and how often a disk was compared
// whole, after a good copy and after one that stopped.
type branchCount struct{ short, whole, on, off, bad int }

// Whatever happens to a VM and to hcimig between two copies and during them:
// when Hyper-V's answer is taken for what was written since a copy, it names
// every place the disk differs in from that copy. And nothing stays on the host.
//
// HCIMIG_BRANCH_SEEDS: so many made-up histories, a second each, from number
// HCIMIG_BRANCH_FIRST on. (Number 4 goes wrong when an older copy's reference
// point is asked about a VM that was set back to a checkpoint in between.)
func TestNoOrderOfEventsLeavesAWriteOut(t *testing.T) {
	askSoon(t)
	seeds, first := int64(6), int64(1)
	if v, err := strconv.ParseInt(os.Getenv("HCIMIG_BRANCH_SEEDS"), 10, 64); err == nil {
		seeds = v
	}
	if v, err := strconv.ParseInt(os.Getenv("HCIMIG_BRANCH_FIRST"), 10, 64); err == nil {
		first = v
	}
	var n branchCount
	for seed := first; seed < first+seeds; seed++ {
		t.Run(strconv.FormatInt(seed, 10), func(t *testing.T) { branchRun(t, seed, &n) })
	}
	t.Logf("after a good copy %d answers were taken and %d disks compared whole; after one that stopped %d and %d", n.short, n.whole, n.on, n.off)
	if n.short < n.whole/4 || n.on == 0 {
		t.Errorf("the model hardly ever gets an answer: it proves nothing")
	}
}

func branchRun(t *testing.T, seed int64, n *branchCount) {
	b := newBranchHost(t, seed)
	b.bad = int(seed) % 3 * 4
	fatal := func(f string, a ...interface{}) {
		t.Helper()
		if n.bad++; n.bad == 1 { // the whole history of the first one only
			f += "\n" + strings.ReplaceAll(strings.Join(b.said, "\n"), "%", "%%")
		}
		t.Fatalf(f, a...)
	}
	dir := t.TempDir()
	start := func() *Client {
		c := rctClient(b.rctFake, dir)
		c.cfg.Runner, c.cfg.MergeTimeout = b, 8*time.Millisecond
		return c
	}
	c := start()
	good, stopped := map[string]*branchCopy{}, map[string]*branchCopy{}
	check := func(s *Session, d *Disk, was, is *branchCopy, ext []transfer.Extent, what string) {
		file := d.base()
		old, now := b.holds(file, was.node), b.holds(file, is.node)
		for i := range now {
			in := false
			for _, e := range ext {
				in = in || int64(i*branchBlock) >= e.Offset && int64((i+1)*branchBlock) <= e.Offset+e.Length
			}
			if old[i] != now[i] && !in {
				l, _ := c.ledgerLoad(vmID, s.job)
				rec, _ := json.Marshal(l)
				fatal("%s: block %d of %s held write %d at the %s copy (node %d) and holds %d at this one (node %d); the answer leaves it out: %v\nrecord: %s",
					s.job, i, file, old[i], what, was.node, now[i], is.node, ext, rec)
			}
		}
	}
	for turn := 0; turn < 40; turn++ {
		b.big.Lock()
		for i := b.rnd.Intn(4); i > 0; i-- {
			b.others()
		}
		if b.chance(50) {
			b.lookAtMerges(true)
		}
		if l := b.listed(false); b.chance(15) && len(l) > 0 && len(b.merges) == 0 {
			if cp := l[b.rnd.Intn(len(l))]; cp["type"] == "Standard" {
				b.goBack(cp)
			}
		}
		if b.chance(15) {
			b.state = map[string]string{"Running": "Off", "Off": "Running"}[b.state]
			b.say("the VM is %s now", b.state)
		}
		if b.chance(4) {
			for id := range b.rps {
				delete(b.rps, id)
				b.say("a person destroys %s", id)
				break
			}
		}
		again, lost, drop, tidy := b.chance(15), b.chance(2), b.chance(3), b.chance(10)
		job := []string{"job-a", "job-a", "job-a", "job-b"}[b.rnd.Intn(4)]
		final, end := b.chance(10), b.rnd.Intn(100)
		b.big.Unlock()
		if again {
			c.endLater(vmID)
			c = start()
		}
		if lost {
			files, _ := filepath.Glob(filepath.Join(dir, "*"))
			for _, f := range files {
				os.RemoveAll(f)
			}
		}
		if drop {
			c.DropJob(context.Background(), vmID, job)
			delete(good, job)
			delete(stopped, job)
		}
		if tidy {
			c.DropLeftOvers(context.Background(), c.tl(), vmID, job)
		}

		s, err := c.Open(context.Background(), vmID, Options{Job: job, Final: final})
		if err != nil {
			continue
		}
		b.big.Lock()
		is := &branchCopy{node: b.cpNode[s.CheckpointID], toks: map[string]string{}}
		b.say("copy of %s from %s (final %v)", job, s.CheckpointID, final)
		b.big.Unlock()
		for _, sd := range s.Disks {
			d := sd.(*Disk)
			is.toks[d.base()] = d.ChangeToken()
			if was := stopped[job]; was != nil {
				if ext, err := d.AskChangedSince(was.toks[d.base()]); err == nil {
					n.on++
					check(s, d, was, is, ext, "stopped")
				} else {
					n.off++
				}
			}
			if was := good[job]; was != nil {
				if ext, err := d.ChangedSince(was.toks[d.base()]); err == nil {
					n.short++
					check(s, d, was, is, ext, "good")
				} else {
					n.whole++
				}
			}
		}
		switch {
		case end < 60:
			if err := s.Close(); !errors.Is(err, ErrStartedDuringRead) {
				good[job] = is
				delete(stopped, job)
			}
		case end < 80:
			var reach []transfer.DiskReach
			for _, d := range s.disks {
				reach = append(reach, transfer.DiskReach{Name: "Hard disk " + d.slot, UpTo: branchBlock, Kept: 1})
			}
			s.KeepUnfinished("broken off", reach)
			s.Close()
			stopped[job] = is
		case end < 90:
			s.NothingCopied()
			s.Close()
		default: // hcimig dies
			if s.kept != nil {
				s.kept()
			}
			stopped[job] = is
			c = start()
		}
	}

	// The jobs are over and nothing goes wrong any more: a last copy, the record
	// given back, and nothing of hcimig's is on the host.
	c.endLater(vmID)
	b.big.Lock()
	b.bad = 0
	b.big.Unlock()
	for _, job := range []string{"job-a", "job-b"} {
		s, err := c.Open(context.Background(), vmID, Options{Job: job})
		if err != nil {
			fatal("%s: %v", job, err)
		}
		if err := s.Close(); err != nil {
			fatal("%s: %v", job, err)
		}
		c.DropJob(context.Background(), vmID, job)
		c.DropLeftOvers(context.Background(), c.tl(), vmID, job)
	}
	var left []string
	for id := range b.rps {
		left = append(left, id+" "+b.names[id])
	}
	if len(left) > 0 || len(b.listed(true)) > 0 {
		fatal("left on the host: %v, checkpoints %v", left, b.listed(true))
	}
}
