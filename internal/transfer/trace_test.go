package transfer

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// collector plays the manager for a shipper.
type collector struct {
	mu   sync.Mutex
	evs  []trace.Event
	at   []time.Time
	high uint64
	hang bool
}

func (c *collector) send(ctx context.Context, body []byte) (uint64, error) {
	if c.hang {
		<-ctx.Done()
		return 0, ctx.Err()
	}
	var b trace.Batch
	json.Unmarshal(body, &b)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, raw := range b.Events {
		var e trace.Event
		json.Unmarshal(raw, &e)
		if e.Seq > c.high {
			c.high = e.Seq
			c.evs = append(c.evs, e)
			c.at = append(c.at, time.Now())
		}
	}
	return c.high, nil
}

func tracedPass(t *testing.T, r *Receiver, rl *trace.Logger, srcs []string, o SendOptions) (*SendResult, time.Time) {
	t.Helper()
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var rerr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer rcv.Close()
		_, rerr = r.ServeLogged(rcv, rl)
	}()
	var disks []SourceDisk
	m := &inventory.Machine{Hostname: "test", Platform: "image", OS: "test", Firmware: "bios"}
	for i, p := range srcs {
		d, err := OpenImage(p, i)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		disks = append(disks, d)
	}
	res, err := Send(snd, m, disks, o)
	returned := time.Now()
	snd.Close()
	wg.Wait()
	if err != nil || rerr != nil {
		t.Fatalf("send %v, receive %v", err, rerr)
	}
	return res, returned
}

// The receiver ships its log (finalize included) before it tells the sender
// that the final pass is done: after that the manager switches the VM to its
// own disk and the receiver's memory is gone.
func TestFlushBeforeFinalDone(t *testing.T) {
	dir := t.TempDir()
	s0 := mkImage(t, dir, "s0.img", 3<<20, 7)
	t0, _ := OpenImageTarget(filepath.Join(dir, "t0.img"), 4<<20)
	defer t0.Close()
	col := &collector{}
	rl := trace.New(trace.Options{Role: "receiver", Stderr: io.Discard})
	sh := trace.NewShipper(rl, col.send)
	var flushed time.Time
	r := &Receiver{Disks: []TargetDisk{t0},
		FinalizeT: func(tl *trace.Logger, m *inventory.Machine, tg []TargetInfo, o map[string]string) (string, error) {
			s := tl.Step("finalize.initramfs", nil)
			s.End(nil)
			return "ok", nil
		},
		BeforeDone: func(tl *trace.Logger) {
			sp := tl.Step("log.flush", nil)
			sp.End(sh.Flush(5 * time.Second))
			sh.Flush(time.Second)
			flushed = time.Now()
		}}
	res, returned := tracedPass(t, r, rl.With("job1", 3), []string{s0}, SendOptions{BlockSize: 64 << 10, Final: true, Trace: trace.New(trace.Options{Stderr: io.Discard})})
	if !res.FinalizeOK {
		t.Fatal("finalize failed")
	}
	if flushed.IsZero() || !flushed.Before(returned) {
		t.Fatal("the log was not flushed before the sender learned the pass was done")
	}
	col.mu.Lock()
	defer col.mu.Unlock()
	steps := map[string]string{}
	for i, e := range col.evs {
		if e.Ph != "" {
			steps[e.Step] = e.Ph
		}
		if !col.at[i].Before(returned) {
			t.Errorf("event %s/%s reached the manager after the pass was reported done", e.Step, e.Ph)
		}
		if e.Job != "job1" || e.Pass != 3 {
			t.Errorf("event not bound to the job and pass: %+v", e)
		}
	}
	for _, want := range []string{"disk.open", "disk.hash", "disk.write", "finalize.initramfs", "finalize"} {
		if steps[want] != trace.PhOK {
			t.Errorf("step %s: %q (all: %v)", want, steps[want], steps)
		}
	}
	if steps["log.flush"] == "" {
		t.Error("log.flush step missing")
	}
}

// A manager that hangs never slows the copy down: logging only appends to
// memory, shipping runs in its own goroutine.
func TestCopyUnaffectedByHangingManager(t *testing.T) {
	dir := t.TempDir()
	const size = 48 << 20
	s0 := mkImage(t, dir, "s0.img", size, 11)
	run := func(withTrace bool) time.Duration {
		t0, _ := OpenImageTarget(filepath.Join(dir, "t.img"), size)
		defer t0.Close()
		t0.F.Truncate(0)
		t0.F.Truncate(size)
		r := &Receiver{Disks: []TargetDisk{t0}}
		o := SendOptions{BlockSize: 256 << 10, Workers: 4}
		var rl *trace.Logger
		stop := make(chan struct{})
		defer close(stop)
		if withTrace {
			col := &collector{hang: true}
			sl := trace.New(trace.Options{Stderr: io.Discard, MaxEvents: 2000})
			rl = trace.New(trace.Options{Stderr: io.Discard, MaxEvents: 2000})
			for _, l := range []*trace.Logger{sl, rl} {
				sh := trace.NewShipper(l, col.send)
				sh.Interval = time.Millisecond
				go sh.Run(stop)
			}
			o.Trace = sl
			// Plus a flood of events while the copy runs.
			go func() {
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					sl.Warnf("noise %d", i)
					if i%1000 == 0 {
						time.Sleep(time.Millisecond)
					}
				}
			}()
		}
		start := time.Now()
		tracedPass(t, r, rl, []string{s0}, o)
		return time.Since(start)
	}
	run(false) // warm the page cache
	base := run(false)
	traced := run(true)
	t.Logf("copy without tracing %s, with a hanging manager %s", base, traced)
	if traced > 3*base+2*time.Second {
		t.Fatalf("copy took %s with a hanging manager, %s without", traced, base)
	}
}

func TestReadErrorOffsetsRecorded(t *testing.T) {
	dir := t.TempDir()
	s0 := mkImage(t, dir, "s0.img", 2<<20, 3)
	d, _ := OpenImage(s0, 0)
	defer d.Close()
	bad := &badDisk{FileDisk: d, badAt: 1<<20 + 8192}
	t0, _ := OpenImageTarget(filepath.Join(dir, "t0.img"), 2<<20)
	defer t0.Close()
	r := &Receiver{Disks: []TargetDisk{t0}}
	snd, rcv, _ := pair(t, "secret", "secret")
	go func() { defer rcv.Close(); r.Serve(rcv) }()
	sl := trace.New(trace.Options{Stderr: io.Discard})
	_, err := Send(snd, &inventory.Machine{Hostname: "x"}, []SourceDisk{bad}, SendOptions{BlockSize: 64 << 10, Trace: sl})
	snd.Close()
	if err != nil {
		t.Fatal(err)
	}
	var end *trace.Event
	warned := false
	for _, e := range sl.Recent(100) {
		e := e
		if e.Step == "disk.send" && e.Ph == trace.PhOK {
			end = &e
		}
		if e.Step == "disk.send" && e.Level == trace.Warn && strings.Contains(e.Msg, "unreadable") {
			warned = true
		}
	}
	if end == nil || end.F["read_errors"] != float64(1) || !warned {
		t.Fatalf("read error not traced: %+v", end)
	}
	offs, _ := end.F["first_read_error_offsets"].([]interface{})
	if len(offs) != 1 || offs[0] != float64(1<<20+8192) {
		t.Errorf("offsets: %v", end.F["first_read_error_offsets"])
	}
}

type badDisk struct {
	*FileDisk
	badAt int64
}

func (b *badDisk) ReadAt(p []byte, off int64) (int, error) {
	if off <= b.badAt && b.badAt < off+int64(len(p)) {
		return 0, io.ErrUnexpectedEOF
	}
	return b.FileDisk.ReadAt(p, off)
}

type slowDisk struct {
	*FileDisk
	reads int32
}

func (s *slowDisk) ReadAt(p []byte, off int64) (int, error) {
	atomic.AddInt32(&s.reads, 1)
	time.Sleep(20 * time.Millisecond)
	return s.FileDisk.ReadAt(p, off)
}

// A person stops a copy: the new VM closes the connection (MarkDropped,
// as receiver.Server.Drop does) and the source knows of the stop
// (SendOptions.Stopped). Both ends record their step as stopped, and
// neither records a failure or a line at error level (the lab, 2026-12-05:
// disk.write, disk.hash and disk.send failed in the record of every stop).
func TestStoppedCopyIsNotRecordedAsFailed(t *testing.T) {
	dir := t.TempDir()
	s0 := mkImage(t, dir, "s0.img", 16<<20, 7)
	fd, err := OpenImage(s0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	slow := &slowDisk{FileDisk: fd}
	t0, _ := OpenImageTarget(filepath.Join(dir, "t0.img"), 16<<20)
	defer t0.Close()
	r := &Receiver{Disks: []TargetDisk{t0}}
	snd, rcv, _ := pair(t, "secret", "secret")
	rl := trace.New(trace.Options{Role: "receiver", Stderr: io.Discard})
	done := make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); r.ServeLogged(rcv, rl) }()
	var stopped int32
	go func() {
		for atomic.LoadInt32(&slow.reads) < 8 {
			time.Sleep(5 * time.Millisecond)
		}
		atomic.StoreInt32(&stopped, 1)
		r.MarkDropped(rcv)
		rcv.Close()
	}()
	sl := trace.New(trace.Options{Stderr: io.Discard})
	_, err = Send(snd, &inventory.Machine{Hostname: "x"}, []SourceDisk{slow}, SendOptions{BlockSize: 64 << 10, Workers: 1, Trace: sl,
		Stopped: func() bool { return atomic.LoadInt32(&stopped) != 0 }})
	snd.Close()
	<-done
	if err == nil {
		t.Fatal("the stopped copy ended without an error to its caller")
	}
	for name, l := range map[string]*trace.Logger{"source": sl, "new VM": rl} {
		ended := false
		for _, e := range l.Recent(200) {
			if e.Ph == trace.PhFail || e.Level == trace.Error {
				t.Errorf("%s: %s recorded as %s / %s: %s %s", name, e.Step, e.Ph, e.Level, e.Msg, e.Err)
			}
			if (e.Step == "disk.send" || e.Step == "disk.write") && e.Ph == trace.PhSkip {
				ended = true
			}
		}
		if !ended {
			t.Errorf("%s: its copy step did not end as stopped", name)
		}
	}
}
