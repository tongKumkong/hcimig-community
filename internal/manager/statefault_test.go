package manager

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// badDisk: from now on the job files cannot be written (as on a full disk);
// the returned function puts that right.
func badDisk(t *testing.T, m *Manager) func() {
	t.Helper()
	was := saveRetry
	saveRetry = 20 * time.Millisecond
	t.Cleanup(func() { saveRetry = was })
	m.Flush()
	jobs := filepath.Join(m.cfg.DataDir, stateDir, "jobs")
	if err := os.Rename(jobs, jobs+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jobs, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		os.Remove(jobs)
		if err := os.Rename(jobs+".away", jobs); err != nil {
			t.Error(err)
		}
	}
}

func noticeIDs(m *Manager) string {
	s := ""
	for _, n := range m.notices() {
		if s += n.ID + " "; n.Text == "" || n.TextTH == "" {
			s += "(no words) "
		}
	}
	return s
}

// The data disk is full when a cutover starts. The order to shut the source
// down does not go out: a manager started again now would not know of it.
// When there is room again it goes out by itself.
func TestAnOrderForGoodWaitsForAFullDisk(t *testing.T) {
	m, j, src, _ := retryRig(t)
	var told []string
	m.ntf.mu.Lock()
	m.ntf.running = true
	m.ntf.mu.Unlock()
	pollAs(t, m, src, "", nil)
	repair := badDisk(t, m)
	m.mu.Lock()
	m.enqueue(src, Command{Cmd: CmdInventoryNow})
	m.mu.Unlock()
	startFor(t, m, j, true)
	m.mu.Lock()
	m.enqueue(src, Command{Cmd: CmdInventoryNow})
	m.mu.Unlock()
	// What was ordered before it goes out; it does not, nor what follows.
	first := pollAs(t, m, src, "", nil)
	if kinds(first) != "inventory-now " {
		t.Fatalf("the node was given %q", kinds(first))
	}
	if q := pollAs(t, m, src, first[0].Order, nil); len(q) != 0 {
		t.Fatalf("the state is not on disk and the node was given %q", kinds(q))
	}
	m.mu.Lock()
	on := m.onDisk()
	m.mu.Unlock()
	if on {
		t.Error("what could not be written counts as written")
	}
	if err := m.Flush(); err == nil || !strings.Contains(err.Error(), "cannot write its state") {
		t.Errorf("who waits for the disk is told %v", err)
	}
	if got := noticeIDs(m); got != "state-not-written " {
		t.Errorf("the pages say %q", got)
	}
	// A poll that waits gets the order as soon as it is on disk.
	got := make(chan string, 1)
	go func() {
		q, _ := m.pollCtx(ctxT(t), src.ID, src.Secret, nodeWord{Order: &first[0].Order}, 5*time.Second)
		got <- kinds(q)
	}()
	time.Sleep(50 * time.Millisecond)
	repair()
	select {
	case q := <-got:
		if q != "sync inventory-now " {
			t.Errorf("with room again the node was given %q", q)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("with room again the order did not go out by itself")
	}
	if got := noticeIDs(m); got != "" {
		t.Errorf("the pages still say %q", got)
	}
	m.ntf.mu.Lock()
	for _, ev := range m.ntf.queue {
		told = append(told, ev.Kind)
	}
	m.ntf.mu.Unlock()
	if strings.Join(told, " ") != "manager.state-not-written manager.state-written" {
		t.Errorf("told: %v", told)
	}
}

// Whatever takes a source off waits for the disk, not only its shutdown.
func TestEveryOrderToGoOffIsForGood(t *testing.T) {
	j := &Job{ID: "j"}
	for _, c := range []Command{{Cmd: "shutdown-source"}, {Cmd: "disconnect-source"}, {Cmd: "uninstall", Shutdown: true}, {Cmd: "uninstall", Disconnect: true}} {
		if c.Job = j.ID; !offOrder(j, &c) || !lasting(c) {
			t.Errorf("%+v: an order to go off %v, waits for the disk %v", c, offOrder(j, &c), lasting(c))
		}
	}
}

// The same for a node from before orders had marks: nothing of the queue is
// lost, and nothing overtakes.
func TestAnOlderNodeWaitsForAFullDiskToo(t *testing.T) {
	m, j, src, _ := retryRig(t)
	repair := badDisk(t, m)
	startFor(t, m, j, true)
	m.mu.Lock()
	m.enqueue(src, Command{Cmd: CmdInventoryNow})
	m.mu.Unlock()
	if q, err := m.poll(src.ID, src.Secret, nil, time.Millisecond); err != nil || len(q) != 0 {
		t.Fatalf("got %q, %v", kinds(q), err)
	}
	repair()
	if q, err := m.poll(src.ID, src.Secret, nil, 5*time.Second); err != nil || kinds(q) != "sync inventory-now " {
		t.Errorf("then %q, %v", kinds(q), err)
	}
}

// A new VM is not started when that cannot be written down first; an error
// says why, after a time.
func TestANewVMIsNotStartedUnwritten(t *testing.T) {
	m, j, _, _ := retryRig(t)
	was := startWait
	startWait = 60 * time.Millisecond
	t.Cleanup(func() { startWait = was })
	repair := badDisk(t, m)
	if err := m.orderStart(j); err == nil || !strings.Contains(err.Error(), "the new VM is not started") {
		t.Errorf("the order to start it: %v", err)
	}
	startWait = 5 * time.Second
	time.AfterFunc(50*time.Millisecond, repair)
	if err := m.orderStart(j); err != nil {
		t.Errorf("there is room again: %v", err)
	}
}

// A disk that does not answer: nobody waits for ever.
func TestAWriteThatHangsIsNotWaitedForForEver(t *testing.T) {
	m, _ := testManager(t)
	m.Flush()
	was := flushLimit
	flushLimit = 50 * time.Millisecond
	defer func() { flushLimit = was }()
	m.logMu.Lock() // the write stops here
	m.mu.Lock()
	m.save()
	m.mu.Unlock()
	t0 := time.Now()
	err := m.flushWait(m.gen)
	m.logMu.Unlock()
	if err == nil || !errors.Is(err, errStateSlow) || time.Since(t0) > 2*time.Second {
		t.Errorf("after %s: %v", time.Since(t0), err)
	}
}

func TestLittleRoomOnTheDataDiskIsSaid(t *testing.T) {
	m, _ := testManager(t)
	was := freeRoom
	defer func() { freeRoom = was }()
	now := time.Now()
	size := int64(100 << 30)
	look := func(free int64) string {
		freeRoom = func(string) (int64, int64, error) { return free, size, nil }
		now = now.Add(2 * roomEvery)
		m.mu.Lock()
		m.roomTick(now)
		m.mu.Unlock()
		for i := 0; m.roomAsking.Load() && i < 1000; i++ {
			time.Sleep(time.Millisecond)
		}
		return noticeIDs(m)
	}
	for _, c := range []struct {
		free int64
		want string
	}{{40 << 30, ""}, {300 << 20, "data-disk-low "}, {1200 << 20, "data-disk-low "}, {2 << 30, ""}, {1200 << 20, ""}} {
		if got := look(c.free); got != c.want {
			t.Errorf("%d MiB free: %q, want %q", c.free>>20, got, c.want)
		}
	}
	if free, size, err := freeRoomOf(t.TempDir()); err != nil || free <= 0 || size < free {
		t.Errorf("the free room of this disk: %d of %d, %v", free, size, err)
	}
	// A data disk of 1 GB, the size the console once named: half of it free is
	// no lack of room (the owner's console, 2026-12-25), a sixth is.
	size = 950 << 20
	for _, c := range []struct {
		free int64
		want string
	}{{544 << 20, ""}, {200 << 20, ""}, {150 << 20, "data-disk-low "}, {250 << 20, "data-disk-low "}, {300 << 20, ""}} {
		if got := look(c.free); got != c.want {
			t.Errorf("%d of %d MiB free: %q, want %q", c.free>>20, size>>20, got, c.want)
		}
	}
}

// The notice says what a person can do where this manager runs: nobody can
// delete a file in the manager's own VM.
func TestWhatToDoAboutLittleRoom(t *testing.T) {
	m, _ := testManager(t)
	was := freeRoom
	defer func() { freeRoom = was }()
	freeRoom = func(string) (int64, int64, error) { return 150 << 20, 950 << 20, nil }
	mode := filepath.Join(t.TempDir(), "mode.manager")
	m.netst.env = &netEnv{modeFile: mode}
	now := time.Now()
	said := func() Notice {
		now = now.Add(2 * roomEvery)
		m.mu.Lock()
		m.roomTick(now)
		m.mu.Unlock()
		for i := 0; m.roomAsking.Load() && i < 1000; i++ {
			time.Sleep(time.Millisecond)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, n := range m.stateNotices() {
			if n.ID == "data-disk-low" {
				return n
			}
		}
		return Notice{}
	}
	has := func(what string, n Notice, en, th string) {
		t.Helper()
		if !strings.Contains(n.Text, en) || !strings.Contains(n.TextTH, th) || !strings.Contains(n.Text, "150") || !strings.Contains(n.TextTH, "150") {
			t.Errorf("%s: %q / %q", what, n.Text, n.TextTH)
		}
	}
	has("on a computer", said(), "Delete files on that disk", "ให้ลบไฟล์")
	if err := os.WriteFile(mode, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	has("its own VM", said(), "set its data disk to 5 GB or more", "5 GB")
	m.cfg.DataInMemory = true
	has("no data disk", said(), "add an empty disk of 5 GB", "5 GB")
	for _, c := range [][2]int64{{950 << 20, 5}, {5 << 30, 10}, {20 << 30, 40}, {0, 5}} {
		if got := largerDisk(c[0]); got != c[1] {
			t.Errorf("a disk of %d MiB: %d GB, want %d", c[0]>>20, got, c[1])
		}
	}
}

// The logs give way to the machines' state on a disk that is short of room, and
// stay under their cap everywhere else.
func TestHowMuchTheLogsMayTake(t *testing.T) {
	const mb = 1 << 20
	for _, c := range []struct {
		what                   string
		cap, total, free, size int64
		err                    error
		want                   int64
	}{
		{"a large disk", defaultLogCap, 300 * mb, 30 << 30, 40 << 30, nil, defaultLogCap},
		{"a disk of 1 GB, nobody set a cap", defaultLogCap, 300 * mb, 544 * mb, 950 * mb, nil, 950 * mb / 5 * 2},
		{"a disk of 1 GB, a cap somebody set", 600 * mb, 300 * mb, 544 * mb, 950 * mb, nil, 600 * mb},
		{"short of room: down by what is missing", defaultLogCap, 300 * mb, 150 * mb, 950 * mb, nil, 300*mb - (950*mb/5*3/2 - 150*mb)},
		{"short of room and few logs: the least stays", defaultLogCap, 70 * mb, 10 * mb, 950 * mb, nil, logsLeast},
		{"a very small disk: down by what is missing", defaultLogCap, 50 * mb, 1 * mb, 100 * mb, nil, 50*mb - (100*mb/5*3/2 - 1*mb)},
		{"a very small disk, few logs: a tenth stays", defaultLogCap, 20 * mb, 1 * mb, 100 * mb, nil, 10 * mb},
		{"a cap under the least", 20 * mb, 70 * mb, 10 * mb, 950 * mb, nil, 20 * mb},
		{"not known", defaultLogCap, 300 * mb, 0, 0, errors.New("no answer"), defaultLogCap},
	} {
		s := &logStore{cap: c.cap, room: func(string) (int64, int64, error) { return c.free, c.size, c.err }}
		if got := s.limit(c.total); got != c.want {
			t.Errorf("%s: %d MiB, want %d", c.what, got/mb, c.want/mb)
		}
	}
}

func TestDiagnosticsNameTheRoomOnTheDataDisk(t *testing.T) {
	m, _ := testManager(t)
	was := freeRoom
	defer func() { freeRoom = was }()
	for _, c := range []struct {
		err  error
		want string
	}{{nil, `{"free_bytes":157286400,"in_memory":false,"size_bytes":996147200}`}, {errors.New("input/output error"), `{"error":"input/output error","in_memory":false}`}} {
		freeRoom = func(string) (int64, int64, error) { return 150 << 20, 950 << 20, c.err }
		tmp := t.TempDir()
		if _, err := m.prepareManagerBundle(tmp); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(tmp, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		var st struct {
			Disk json.RawMessage `json:"data_disk"`
		}
		json.Unmarshal(b, &st)
		var got bytes.Buffer
		json.Compact(&got, st.Disk)
		if got.String() != c.want {
			t.Errorf("the diagnostics say of the data disk %s, want %s", got.String(), c.want)
		}
	}
}

// A data disk that was made larger on the platform while the manager runs is
// written down when it is taken into use.
func TestALargerDataDiskIsWrittenDown(t *testing.T) {
	m, _ := testManager(t)
	was := freeRoom
	defer func() { freeRoom = was }()
	looks := 0
	freeRoom = func(string) (int64, int64, error) {
		if looks++; looks == 1 {
			return 700 << 20, 5 << 30, nil
		}
		return 3700 << 20, 8 << 30, nil
	}
	m.mu.Lock()
	m.roomTick(time.Now())
	m.mu.Unlock()
	for i := 0; m.roomAsking.Load() && i < 1000; i++ {
		time.Sleep(time.Millisecond)
	}
	if got := eventMsg(m, "state.room"); !strings.Contains(got, "was made larger") || !strings.Contains(got, "3.6 GiB of 8.0 GiB are free") {
		t.Errorf("written down: %q", got)
	}
	if ids := noticeIDs(m); ids != "" {
		t.Errorf("notices: %q", ids)
	}
}
