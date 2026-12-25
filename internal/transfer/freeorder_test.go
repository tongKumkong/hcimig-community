package transfer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// workFS is a file system at work on a disk in memory, with the kernel's record of
// its writes and its map of what is free, as the Linux agent has them (localDisk).
// It takes places into use with a write and without one (a preallocated file: void
// until it is written), gives them up, and tells the disk so (a discard), which then
// reads otherwise there without a write. What was deleted stays on the disk.
type workFS struct {
	*memSource
	r     *rand.Rand
	fs    sync.Mutex
	use   []bool // by place
	void  []bool
	begun []bool // written to or discarded since the last step
	gone  []bool // by block: reads otherwise than what was copied, and no write was missed
	saved map[time.Time]*workFS
	n     int64
	last  int
}

const (
	workPlace  = 4 << 10
	workBlock  = 256 << 10
	workBlocks = 40
	workPer    = workBlock / workPlace
	workPlaces = workBlocks * workPer
)

func newWorkFS(r *rand.Rand) *workFS {
	w := &workFS{memSource: &memSource{data: make([]byte, workBlocks*workBlock)}, r: r, use: make([]bool, workPlaces), void: make([]bool, workPlaces),
		begun: make([]bool, workPlaces), gone: make([]bool, workBlocks), saved: map[time.Time]*workFS{}}
	r.Read(w.data) // an earlier life of the disk
	for i := 0; i < 60; i++ {
		w.work()
	}
	return w
}

// work is one thing that a program or the file system does.
func (w *workFS) work() {
	w.fs.Lock()
	defer w.fs.Unlock()
	from := w.r.Intn(workPlaces)
	if w.r.Intn(2) == 0 {
		from = w.last // the same place again: many a file lives for a moment only
	}
	w.last = from
	end := from + 1 + w.r.Intn(1<<uint(w.r.Intn(10)))
	if end > workPlaces {
		end = workPlaces
	}
	what, wrote := w.r.Intn(9), 0
	for i := from; i < end; i++ {
		b := i / workPer
		if i%workPer == 0 {
			wrote = 0
		}
		switch {
		case what < 3 && !w.use[i], what == 3 && w.use[i]: // a new file, or one written to again
			w.n++
			p := bytes.Repeat([]byte(fmt.Sprintf("%08d", w.n)), workPlace/8)
			if w.use[i] && !w.void[i] {
				p = p[:512]
			}
			w.write(int64(i)*workPlace, p)
			w.use[i], w.void[i], w.begun[i] = true, false, true
			if wrote++; wrote == workPer {
				w.gone[b] = false // all of it is copied again
			}
		case what == 4 && !w.use[i]:
			w.use[i], w.void[i] = true, true
		case what == 5, what == 6:
			w.use[i], w.void[i] = false, false
		case what == 7, what == 8 && !w.use[i]: // deleted and discarded at once, or fstrim
			w.use[i], w.void[i] = false, false
			w.mu.Lock()
			w.r.Read(w.data[i*workPlace:][:w.r.Intn(2)*workPlace])
			w.mu.Unlock()
			w.gone[b], w.begun[i] = true, true
		}
	}
}

// blocks lists those of which this holds.
func (w *workFS) blocks(of func(b int) bool) (l []Extent) {
	w.fs.Lock()
	defer w.fs.Unlock()
	for b := 0; b < workBlocks; b++ {
		if of(b) {
			l = append(l, Extent{int64(b) * workBlock, workBlock})
		}
	}
	return l
}

// workView is the disk as one copy opens it.
type workView struct {
	*sinceView
	w                   *workFS
	onlyWhole, answered bool
	named               []Extent
	left                int
}

func (v *workView) ChangedSince(token string) ([]Extent, error) {
	l, err := v.memView.ChangedSince(token)
	v.answered, v.named = err == nil, l
	return l, err
}

func (v *workView) FreeAreas() []Extent {
	if v.onlyWhole && v.answered {
		return nil
	}
	l := v.w.blocks(func(b int) bool {
		free := true
		for _, u := range v.w.use[b*workPer:][:workPer] {
			free = free && !u
		}
		for _, e := range v.named {
			free = free && !overlaps([]Extent{e}, int64(b)*workBlock, workBlock)
		}
		v.w.gone[b] = v.w.gone[b] || free
		return free
	})
	v.left += len(l)
	return l
}

func (v *workView) LiveAreas() []Extent {
	return v.w.blocks(func(b int) bool { return v.w.gone[b] })
}

func (v *workView) WrittenSinceCut() ([]Extent, error) {
	l, err := (&duringView{memView: v.memView}).WrittenSinceCut()
	return append(l, v.LiveAreas()...), err
}

// Settler.
type workSettler struct {
	v    *workView
	from int64
}

func (s *workSettler) Flush(time.Duration) bool         { return true }
func (s *workSettler) Still() bool                      { return false }
func (s *workSettler) Room() int64                      { return 64 << 20 }
func (s *workSettler) Wait(time.Duration) (bool, error) { return false, nil }
func (s *workSettler) WillPause() bool                  { return false }
func (s *workSettler) Pause() error                     { return nil }
func (s *workSettler) Resume(bool)                      {}
func (s *workSettler) WillStop() bool                   { return false }
func (s *workSettler) Stop() error                      { return nil }
func (s *workSettler) Stopped() bool                    { return false }
func (s *workSettler) FlushDisks() error                { return nil }
func (s *workSettler) Step(first bool) (time.Time, []StepAreas, error) {
	w := s.v.w
	if rand.Intn(3) > 0 {
		w.work()
	}
	if first {
		s.from = s.v.memView.cut
	}
	w.fs.Lock()
	defer w.fs.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	var a StepAreas
	for i, was := range w.begun {
		if w.begun[i] = false; was {
			a.Begun = append(a.Begun, Extent{int64(i) * workPlace, workPlace})
		}
	}
	w.gen++
	for _, e := range w.log {
		if e.gen >= s.from && e.gen < w.gen {
			a.Written = append(a.Written, Extent{e.off, e.len})
		}
	}
	a.Begun = append(a.Begun, a.Written...)
	s.from = w.gen
	at := time.Now()
	w.saved[at] = &workFS{memSource: &memSource{data: append([]byte(nil), w.data...)}, use: append([]bool(nil), w.use...), void: append([]bool(nil), w.void...)}
	return at, []StepAreas{a}, nil
}

// A machine at work is copied again and again: by the record or whole, broken off
// and tried again, with the memo or the new VM's word lost in between, and at the
// end up to one moment. What is free is left out wherever the Linux agent leaves it
// out. At that moment every block of every file has to be right, and the record,
// which misses nothing, is never called wrong.
func TestWhatIsFreeInAnyOrderOfCopies(t *testing.T) {
	runs, seed := 3, time.Now().UnixNano() // HCIMIG_RUNS: more of them
	if n, _ := strconv.Atoi(os.Getenv("HCIMIG_RUNS")); n > 0 {
		runs = n
	}
	if n, _ := strconv.ParseInt(os.Getenv("HCIMIG_SEED"), 10, 64); n != 0 {
		seed = n
	}
	left, broke, exact := 0, 0, 0
	for run := 0; run < runs; run++ {
		r := rand.New(rand.NewSource(seed + int64(run)))
		w := newWorkFS(rand.New(rand.NewSource(seed - int64(run))))
		tg := &memTarget{name: "/dev/vda", data: make([]byte, len(w.data))}
		newVM := func() *Receiver {
			return &Receiver{Disks: []TargetDisk{tg}, Workers: 2, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
		}
		rcv := newVM()
		var memo *PassMemo
		said, saying := "", sync.Mutex{}
		say := func(f string, a ...interface{}) {
			saying.Lock()
			defer saying.Unlock()
			said += fmt.Sprintf(f, a...) + "\n"
		}
		// pass is one try of a copy.
		pass := func(v *workView, o SendOptions) (*SendResult, error) {
			o.BlockSize, o.Workers, o.Logf = workBlock, 1+r.Intn(3), say
			o.Trace = trace.New(trace.Options{Stderr: io.Discard})
			snd, c, err := pair(t, "secret", "secret")
			if err != nil {
				t.Fatal(err)
			}
			v.mu.Lock()
			v.reads, v.cut = 0, func() { snd.Close() }
			v.mu.Unlock()
			done := make(chan struct{})
			go func() { defer close(done); defer c.Close(); rcv.Serve(c) }()
			res, err := Send(snd, &inventory.Machine{Hostname: "free", OS: "test", Firmware: "bios"}, []SourceDisk{v}, o)
			snd.Close()
			<-done
			return res, err
		}
		copies := 2 + r.Intn(5)
		for k := 1; k <= copies; k++ {
			o := SendOptions{Last: memo, Seen: NewSeen(), Final: k == copies}
			o.Audit, o.Rehash = r.Intn(5) == 0, r.Intn(6) == 0
			o.NoRecord = !o.Final && r.Intn(6) == 0
			for i := r.Intn(30); i > 0; i-- {
				w.work()
			}
			live := func() {
				if rand.Intn(6) == 0 {
					w.work()
				}
			}
			v := &workView{sinceView: &sinceView{memView: w.open("disk0", 0, live, "free")}, w: w, onlyWhole: o.Final && !o.Audit}
			if o.Final {
				o.Settle = &workSettler{v: v}
			}
			say("-- copy %d of %d: final %v, audit %v, every block %v, no record %v, memo %v", k, copies, o.Final, o.Audit, o.Rehash, o.NoRecord, memo != nil)
			var res *SendResult
			err := errors.New("not tried")
			for try := 0; try < 5 && err != nil; try++ {
				if v.cutAt, v.closed = 0, r.Intn(2) == 0; r.Intn(3) == 0 && try < 4 {
					v.cutAt = 1 + r.Intn(workBlocks*3/2)
				}
				if res, err = pass(v, o); err != nil {
					broke++
					say("-- it broke")
					if r.Intn(8) == 0 {
						rcv = newVM()
					}
					if !o.Final && r.Intn(3) == 0 {
						break // given up
					}
				}
			}
			left += v.left
			if err != nil {
				if o.Final {
					t.Fatalf("seed %d run %d: the final copy: %v\n%s", seed, run, err, said)
				}
				continue
			}
			if res.ReportWrong || res.Disks[0].RecordMissed > 0 {
				t.Errorf("seed %d run %d copy %d: the record is called wrong\n%s", seed, run, k, said)
			}
			if !o.Final {
				b, _ := json.Marshal(res.Memo)
				memo = &PassMemo{}
				json.Unmarshal(b, memo)
				if r.Intn(8) == 0 {
					memo = nil
				}
				continue
			}
			if res.Moment == nil || !res.Moment.Exact {
				continue // nothing to hold it against
			}
			exact++
			then := w.saved[res.Moment.At]
			got := tg.snapshot()
			for i := range then.use {
				if at := i * workPlace; then.use[i] && !then.void[i] && !bytes.Equal(got[at:at+workPlace], then.data[at:at+workPlace]) {
					t.Fatalf("seed %d run %d: place %d of a file arrived as %q, and was %q\n%s", seed, run, i, got[at:at+16], then.data[at:at+16], said)
				}
			}
		}
	}
	t.Logf("seed %d: %d runs, %d of them up to one moment, %d blocks left out, %d tries broke", seed, runs, exact, left, broke)
	if left < runs || exact < runs/2 || runs > 50 && broke < runs/5 {
		t.Error("nothing was tested")
	}
}
