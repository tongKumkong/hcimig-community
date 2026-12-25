package trace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func quiet(o Options) *Logger {
	if o.Stderr == nil {
		o.Stderr = io.Discard
	}
	return New(o)
}

func decode(t *testing.T, lines [][]byte) []Event {
	t.Helper()
	var out []Event
	for _, l := range lines {
		var e Event
		if err := json.Unmarshal(l, &e); err != nil {
			t.Fatalf("bad line %q: %v", l, err)
		}
		out = append(out, e)
	}
	return out
}

func TestRedaction(t *testing.T) {
	Secret("s3cr3t-admin-token-0123456789abcdef", "enroll-secret-xyz-987654", "Hunter2Password!")
	cases := []struct{ in, mustNot string }{
		{"GET /x?token=abcdef123456&y=1", "abcdef123456"},
		{"hcimig agent --token deadbeefcafe --target x", "deadbeefcafe"},
		{"hcimig agent --enroll=feedfacefeed", "feedfacefeed"},
		{"sudo HCIMIG_TOKEN=0011223344556677 ./hcimig", "0011223344556677"},
		{"set HCIMIG_ENROLL=aabbccddeeff00&& hcimig.exe", "aabbccddeeff00"},
		{"login failed: password=letmein123 rejected", "letmein123"},
		{`{"user":"root","password":"pa55word-json"}`, "pa55word-json"},
		{"Authorization: Bearer tok-abc-123456789", "tok-abc-123456789"},
		{"Authorization: Basic dXNlcjpwYXNzd29yZA==", "dXNlcjpwYXNzd29yZA=="},
		{"Cookie: LoginAuthCookie=PVE:admin:5F00AA::sig; other=1", "PVE:admin:5F00AA::sig"},
		{"Set-Cookie: vmware_soap_session=\"52a1-55ff-0000\"; Path=/", "52a1-55ff-0000"},
		{"CSRFPreventionToken: 5F3A1B2C:abcdefABCDEF1234", "5F3A1B2C:abcdefABCDEF1234"},
		{`{"CSRFPreventionToken":"5F3A:csrfvalue77","ticket":"PVE:root@pam:5F3A::ticketsig99"}`, "ticketsig99"},
		{`{"CSRFPreventionToken":"5F3A:csrfvalue77"}`, "csrfvalue77"},
		{"vmware_soap_session=cafe-babe-0001 expired", "cafe-babe-0001"},
		{"X-Hcimig-Node: abc:node-secret-zzz", "node-secret-zzz"},
		{"cookie hcimig_admin=admincookievalue1", "admincookievalue1"},
		{"<Login><userName>root</userName><password>soap-pass-1</password></Login>", "soap-pass-1"},
		{"VSPHERE_PASS='vs-pass-777' ./hcimig", "vs-pass-777"},
		// Registered literal secrets, wherever they appear.
		{"handshake: s3cr3t-admin-token-0123456789abcdef did not match", "s3cr3t-admin-token-0123456789abcdef"},
		{"curl ... enroll-secret-xyz-987654 ...", "enroll-secret-xyz-987654"},
	}
	for _, c := range cases {
		out := Redact(c.in)
		if strings.Contains(out, c.mustNot) {
			t.Errorf("Redact(%q) = %q still contains %q", c.in, out, c.mustNot)
		}
		if !strings.Contains(out, Mask) {
			t.Errorf("Redact(%q) = %q has no mask", c.in, out)
		}
	}
	// A registered secret inside a wrapped error from a library.
	inner := errors.New("tls: handshake with Hunter2Password! failed")
	wrapped := fmt.Errorf("vSphere login: %w", inner)
	l := quiet(Options{})
	sp := l.Step("connect", F{"password": "Hunter2Password!", "url_path": "/sdk", "note": "using Hunter2Password!"})
	sp.End(wrapped)
	for _, e := range l.Recent(10) {
		b, _ := json.Marshal(e)
		if bytes.Contains(b, []byte("Hunter2Password!")) {
			t.Errorf("secret in event: %s", b)
		}
		if _, ok := e.F["password"]; ok {
			t.Errorf("secret-looking field kept: %s", b)
		}
	}
	// Ordinary text is left alone.
	for _, s := range []string{"disk 0 (sda, 20.0 GiB) -> /dev/sda", "enrolled with the manager as \"web01\" (abc)", "UPID:node1:0001:create:vm-100"} {
		if Redact(s) != s {
			t.Errorf("Redact changed harmless text %q -> %q", s, Redact(s))
		}
	}
	// Field keys.
	f := RedactFields(F{"Authorization": "x", "csrf_token": "y", "LoginAuthCookie": "z", "ticket": "t", "vmid": "100", "name": "web01"})
	if len(f) != 2 || f["vmid"] != "100" {
		t.Errorf("fields: %v", f)
	}
	if j := RedactJSON([]byte(`{"token":"aaaaaaaaaa","secret":"bbbbbbbbbb","nested":{"pass_env":"X","name":"n"}}`)); bytes.Contains(j, []byte("aaaaaaaaaa")) || bytes.Contains(j, []byte("bbbbbbbbbb")) || !bytes.Contains(j, []byte(`"n"`)) {
		t.Errorf("RedactJSON: %s", j)
	}
}

func TestSpanOutcome(t *testing.T) {
	var buf bytes.Buffer
	l := New(Options{Node: "n1", Role: "source", Stderr: &buf}).With("job1", 3)
	s := l.Step("disk.send", F{"disk": 0})
	time.Sleep(20 * time.Millisecond)
	s.Set("sent_bytes", int64(42))
	s.End(nil)
	s.End(errors.New("ignored second end"))
	f := l.Step("finalize", nil)
	f.End(errors.New("dracut failed"))
	k := l.Step("source.freeze", nil)
	k.Skip("image files are not frozen")
	ev := l.Recent(100)
	if len(ev) != 6 {
		t.Fatalf("want 6 events, got %d: %+v", len(ev), ev)
	}
	if ev[0].Ph != PhStart || ev[0].Level != Debug || ev[0].Job != "job1" || ev[0].Pass != 3 || ev[0].Role != "source" || ev[0].Node != "n1" {
		t.Errorf("start event: %+v", ev[0])
	}
	if ev[1].Ph != PhOK || ev[1].DurMS < 15 || ev[1].F["sent_bytes"] != float64(42) {
		t.Errorf("end event: %+v", ev[1])
	}
	if ev[3].Ph != PhFail || ev[3].Level != Error || ev[3].Err != "dracut failed" {
		t.Errorf("fail event: %+v", ev[3])
	}
	if ev[5].Ph != PhSkip {
		t.Errorf("skip event: %+v", ev[5])
	}
	for i := 1; i < len(ev); i++ {
		if ev[i].Seq != ev[i-1].Seq+1 {
			t.Errorf("seq not monotonic: %d then %d", ev[i-1].Seq, ev[i].Seq)
		}
	}
	// The human mirror keeps the old look and hides debug.
	out := buf.String()
	if strings.Contains(out, "started") || !strings.Contains(out, "disk.send done in") || !strings.Contains(out, "finalize FAILED after") || !strings.Contains(out, ": dracut failed") {
		t.Errorf("stderr mirror:\n%s", out)
	}
	if line := strings.SplitN(out, "\n", 2)[0]; len(line) < 9 || line[2] != ':' || line[5] != ':' || line[8] != ' ' {
		t.Errorf("mirror line not HH:MM:SS message: %q", line)
	}
	// Nil logger and span are safe.
	var nl *Logger
	nl.Infof("x")
	ns := nl.Step("x", nil)
	ns.Set("a", 1)
	if ns.End(io.EOF) != io.EOF {
		t.Error("nil span End must return its error")
	}
}

func TestGuessLevel(t *testing.T) {
	for in, want := range map[string]string{"WARNING: 3 unreadable": Warn, "pass FAILED: x": Error, "CLEANUP PROBLEM: y": Error, "pass complete": Info} {
		if g := GuessLevel(in); g != want {
			t.Errorf("%q: %s, want %s", in, g, want)
		}
	}
}

// Without a shipper the buffer is a plain ring of recent events.
func TestRingOverflowStandalone(t *testing.T) {
	l := quiet(Options{MaxEvents: 100})
	for i := 0; i < 1000; i++ {
		l.Debugf("e%d", i)
	}
	n, _ := l.BufferStats()
	r := l.Recent(1000)
	if n != 100 || len(r) != 100 || r[0].Msg != "e900" || r[99].Msg != "e999" {
		t.Fatalf("ring: %d live, first %q last %q", n, r[0].Msg, r[len(r)-1].Msg)
	}
	for _, e := range r {
		if e.Step == "log.dropped" {
			t.Fatal("stand-alone ring must not report drops")
		}
	}
}

// With a shipper that cannot deliver, the buffer drops debug first, then
// info, keeps warn/error and step start/end, and reports the gap once.
func TestDropOrder(t *testing.T) {
	l := quiet(Options{MaxEvents: 50, MaxBytes: 1 << 30})
	NewShipper(l, func(context.Context, []byte) (uint64, error) { return 0, errors.New("down") })
	for i := 0; i < 20; i++ {
		l.Warnf("warn %d", i)
	}
	for i := 0; i < 10; i++ {
		s := l.Step("disk.send", F{"disk": i})
		s.End(nil)
	}
	for i := 0; i < 200; i++ {
		l.Infof("info %d", i)
		l.Debugf("debug %d", i)
	}
	lines, _ := l.Pending(0, 10000, 1<<30)
	ev := decode(t, lines)
	warns, spans, infos, debugs, notes := 0, 0, 0, 0, 0
	for _, e := range ev {
		switch {
		case e.Step == "log.dropped":
			notes++
		case e.Level == Warn && e.Step == "":
			warns++
		case e.Step == "disk.send":
			spans++
		case e.Level == Info:
			infos++
		case e.Level == Debug:
			debugs++
		}
	}
	if warns != 20 || spans != 20 {
		t.Errorf("warn %d (want 20), span events %d (want 20) must all survive", warns, spans)
	}
	if debugs > 1 || infos != 50-40-debugs-notes {
		t.Errorf("debug kept %d, info kept %d: debug must go first", debugs, infos)
	}
	l.DropNote()
	lines, _ = l.Pending(0, 10000, 1<<30)
	ev = decode(t, lines)
	last := ev[len(ev)-1]
	if last.Step != "log.dropped" || last.Level != Warn || !strings.Contains(last.Msg, "events dropped") || !strings.Contains(last.Msg, "debug=") {
		t.Errorf("drop note: %+v", last)
	}
	// Byte bound as well as count.
	l2 := quiet(Options{MaxEvents: 1 << 20, MaxBytes: 64 << 10})
	NewShipper(l2, func(context.Context, []byte) (uint64, error) { return 0, errors.New("down") })
	big := strings.Repeat("x", 1000)
	for i := 0; i < 1000; i++ {
		l2.Infof("%d %s", i, big)
	}
	if _, b := l2.BufferStats(); b > 64<<10 {
		t.Errorf("buffer holds %d bytes, bound is %d", b, 64<<10)
	}
}

func TestRotation(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "x.jsonl")
	r := &RotFile{Path: p, MaxBytes: 1000, Keep: 3}
	line := []byte(strings.Repeat("a", 99) + "\n")
	for i := 0; i < 100; i++ {
		r.Write(line)
	}
	r.Close()
	segs := Segments(p)
	if len(segs) != 4 {
		t.Fatalf("segments: %v", segs)
	}
	for _, s := range segs {
		st, _ := os.Stat(s)
		if st.Size() > 1000 || st.Size()%100 != 0 {
			t.Errorf("%s: %d bytes", s, st.Size())
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", s, st.Mode().Perm())
		}
	}
	if st, _ := os.Stat(filepath.Dir(p)); st.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v", st.Mode().Perm())
	}
	// The logger's own JSONL file.
	lp := filepath.Join(dir, "log.jsonl")
	l := quiet(Options{File: lp})
	l.Infof("hello")
	l.SyncFiles(2 * time.Second)
	b, _ := os.ReadFile(lp)
	if !bytes.Contains(b, []byte(`"msg":"hello"`)) {
		t.Errorf("file: %s", b)
	}
}

// fakeManager stores batches the way the manager does: dedupe by (stream, seq).
type fakeManager struct {
	mu     sync.Mutex
	high   map[string]uint64
	events []Event
	dups   int
	hang   chan struct{}
}

func (m *fakeManager) send(ctx context.Context, body []byte) (uint64, error) {
	if m.hang != nil {
		select {
		case <-m.hang:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	var b Batch
	if err := json.Unmarshal(body, &b); err != nil {
		return 0, err
	}
	if len(b.Events) > BatchMaxEvents || len(body) > BatchMaxBytes {
		return 0, errors.New("batch too large")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.high == nil {
		m.high = map[string]uint64{}
	}
	for _, raw := range b.Events {
		var e Event
		json.Unmarshal(raw, &e)
		if e.Seq <= m.high[b.Stream] {
			m.dups++
			continue
		}
		m.high[b.Stream] = e.Seq
		m.events = append(m.events, e)
	}
	return m.high[b.Stream], nil
}

func TestShipAckResend(t *testing.T) {
	fm := &fakeManager{}
	down := true
	var mu sync.Mutex
	l := quiet(Options{})
	sh := NewShipper(l, func(ctx context.Context, b []byte) (uint64, error) {
		mu.Lock()
		d := down
		mu.Unlock()
		if d {
			return 0, errors.New("connection refused")
		}
		return fm.send(ctx, b)
	})
	for i := 0; i < 1200; i++ {
		l.Infof("event %d", i)
	}
	if err := sh.Flush(300 * time.Millisecond); err == nil {
		t.Fatal("flush must fail while the manager is down")
	}
	mu.Lock()
	down = false
	mu.Unlock()
	if err := sh.Flush(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	// A resend of an old batch (ack lost) is ignored by the manager.
	fm.send(context.Background(), EncodeBatch(l.Stream(), 1, [][]byte{MarshalLine(&Event{Seq: 5, Level: Info, Msg: "dup"})}))
	if len(fm.events) != 1200 || fm.dups != 1 {
		t.Fatalf("manager has %d events (%d dups)", len(fm.events), fm.dups)
	}
	for i, e := range fm.events {
		if e.Seq != uint64(i+1) || e.Msg != fmt.Sprintf("event %d", i) {
			t.Fatalf("event %d: %+v", i, e)
		}
	}
	if n, _ := l.BufferStats(); n != 0 {
		t.Errorf("acknowledged events still buffered: %d", n)
	}
}

// Logging never waits for the network: with the manager hanging, events are
// still accepted at once: in about the time the same events take on a log that
// is sent nowhere, measured right before, because the machine may be busy.
func TestLogDoesNotBlockOnHangingManager(t *testing.T) {
	many := func(l *Logger) time.Duration {
		start := time.Now()
		for i := 0; i < 20000; i++ {
			l.Errorf("error %d", i) // errors also wake the shipper
		}
		return time.Since(start)
	}
	alone := many(quiet(Options{}))
	fm := &fakeManager{hang: make(chan struct{})}
	defer close(fm.hang)
	l := quiet(Options{})
	sh := NewShipper(l, fm.send)
	sh.Interval = 10 * time.Millisecond
	stop := make(chan struct{})
	defer close(stop)
	go sh.Run(stop)
	time.Sleep(50 * time.Millisecond) // the shipper is now stuck in send
	if d := many(l); d > 3*time.Second*raceSlowdown+10*alone {
		t.Fatalf("20000 events took %s with a hanging manager, and %s without one", d, alone)
	}
}

func TestSpoolRestartResume(t *testing.T) {
	Secret("spool-secret-value-42424242")
	dir := t.TempDir()
	fm := &fakeManager{}
	// First run: 300 events, the manager gets the first part only, then the
	// agent "crashes" (no clean shutdown beyond what was written).
	sp, err := OpenSpool(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	l := quiet(Options{Spool: sp})
	sh := NewShipper(l, fm.send)
	for i := 0; i < 100; i++ {
		l.Infof("run1 %d spool-secret-value-42424242", i)
	}
	if err := sh.Flush(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	for i := 100; i < 300; i++ {
		l.Infof("run1 %d", i)
	}
	l.SyncFiles(5 * time.Second) // written, never acknowledged
	stream := l.Stream()

	// Second run resumes: same stream, continues the numbering, ships only
	// what the manager does not have.
	sp2, err := OpenSpool(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if sp2.PendingCount() != 200 {
		t.Fatalf("pending after restart: %d, want 200", sp2.PendingCount())
	}
	l2 := quiet(Options{Spool: sp2})
	if l2.Stream() != stream {
		t.Fatal("stream changed across restart")
	}
	sh2 := NewShipper(l2, fm.send)
	for i := 0; i < 50; i++ {
		l2.Infof("run2 %d", i)
	}
	if err := sh2.Flush(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if fm.dups != 0 || len(fm.events) != 350 {
		t.Fatalf("manager: %d events, %d duplicates", len(fm.events), fm.dups)
	}
	for i, e := range fm.events {
		if e.Seq != uint64(i+1) {
			t.Fatalf("gap or reorder at %d: seq %d", i, e.Seq)
		}
	}
	l2.SyncFiles(5 * time.Second)
	// The spool never holds a registered secret, and its files are private.
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if fi == nil || fi.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		if bytes.Contains(b, []byte("spool-secret-value-42424242")) {
			t.Errorf("%s contains the secret", p)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", p, fi.Mode().Perm())
		}
		return nil
	})
	f, _ := os.Open(filepath.Join(dir, "events.jsonl"))
	defer f.Close()
	// The spool holds what the manager had not acknowledged when it was
	// written. An event that is acknowledged before the background writer
	// gets to it is never spooled (by design), so the number of lines is not
	// fixed. What must hold: no event twice (the resumed run does not write
	// the pending events again), nothing beyond the 350 issued, and every
	// event that was unacknowledged at the "crash" (101..300) is there.
	seen := map[uint64]bool{}
	for sc := bufio.NewScanner(f); sc.Scan(); {
		var h struct {
			Seq uint64 `json:"seq"`
		}
		if json.Unmarshal(sc.Bytes(), &h) != nil || h.Seq == 0 || h.Seq > 350 {
			t.Fatalf("unexpected spool line: %s", sc.Text())
		}
		if seen[h.Seq] {
			t.Fatalf("event %d is in the spool twice", h.Seq)
		}
		seen[h.Seq] = true
	}
	for q := uint64(101); q <= 300; q++ {
		if !seen[q] {
			t.Fatalf("event %d was unacknowledged at the restart but is not in the spool", q)
		}
	}
}

// A machine is set back to a snapshot: the spool on its disk has the old numbers and
// the stream's name. What it writes from then on reaches the manager (the lab,
// 2026-12-25: 218 lines were acknowledged and thrown away).
func TestASpoolThatWasSetBackStartsANewStream(t *testing.T) {
	dir, fm := t.TempDir(), &fakeManager{}
	run := func(at string, say ...string) *Logger {
		t.Helper()
		sp, err := OpenSpool(at, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		l := quiet(Options{Spool: sp})
		sh := NewShipper(l, fm.send)
		for _, s := range say {
			l.Infof("%s", s)
		}
		if err := sh.Flush(5 * time.Second); err != nil {
			t.Fatal(err)
		}
		l.SyncFiles(5 * time.Second)
		l.CloseSpool()
		return l
	}
	many := func(what string, n int) (l []string) {
		for i := 0; i < n; i++ {
			l = append(l, fmt.Sprintf("%s %d", what, i))
		}
		return l
	}
	first := run(dir, many("before", 20)...)
	was := t.TempDir() // the snapshot
	for _, f := range spoolFiles(dir) {
		if b, err := os.ReadFile(f); err == nil {
			if err := os.WriteFile(filepath.Join(was, filepath.Base(f)), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	os.Chmod(was, 0o700)
	run(dir, many("later", 80)...)

	back := run(was, many("after", 10)...)
	if back.Stream() == first.Stream() {
		t.Fatal("the stream kept its name")
	}
	again := run(was, many("restarted", 5)...)
	if again.Stream() != back.Stream() {
		t.Fatal("the new name is not in the spool")
	}
	got := map[string]int{}
	for _, e := range fm.events {
		got[strings.Fields(e.Msg)[0]]++
	}
	if got["before"] != 20 || got["later"] != 80 || got["after"] != 10 || got["restarted"] != 5 {
		t.Fatalf("the manager has %v", got)
	}
}
