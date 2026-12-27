package manager

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// hookSrv is the customer's side in these tests: an HTTPS server that
// keeps what it was sent and answers as told.
type hookSrv struct {
	*httptest.Server
	mu     sync.Mutex
	got    []hookGot
	status int
	body   string
	sleep  time.Duration
}

type hookGot struct {
	path, event, sig, delivery string
	body                       []byte
}

func newHookSrv(t *testing.T) *hookSrv {
	t.Helper()
	h := &hookSrv{status: 200}
	h.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.got = append(h.got, hookGot{r.URL.Path, r.Header.Get("X-Hcimig-Event"), r.Header.Get("X-Hcimig-Signature"), r.Header.Get("X-Hcimig-Delivery"), b})
		st, body, sl := h.status, h.body, h.sleep
		h.mu.Unlock()
		if sl > 0 {
			select {
			case <-time.After(sl):
			case <-r.Context().Done():
			}
		}
		if st == 302 {
			w.Header().Set("Location", "https://192.0.2.99/elsewhere")
		}
		w.WriteHeader(st)
		io.WriteString(w, body)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *hookSrv) fp() string {
	sum := sha256.Sum256(h.Certificate().Raw)
	return hex.EncodeToString(sum[:])
}

func (h *hookSrv) set(status int, body string, sleep time.Duration) {
	h.mu.Lock()
	h.status, h.body, h.sleep = status, body, sleep
	h.mu.Unlock()
}

func (h *hookSrv) calls() []hookGot {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hookGot(nil), h.got...)
}

func (h *hookSrv) reset() {
	h.mu.Lock()
	h.got = nil
	h.mu.Unlock()
}

// msgs decodes what a notification webhook got.
func (h *hookSrv) msgs(t *testing.T) []NotifyMessage {
	t.Helper()
	var out []NotifyMessage
	for _, g := range h.calls() {
		var m NotifyMessage
		if err := json.Unmarshal(g.body, &m); err != nil {
			t.Fatalf("not a notification document: %s", g.body)
		}
		out = append(out, m)
	}
	return out
}

func waitSoon(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("waited in vain for: %s", what)
}

// trustSrv makes outgoing calls trust the test server's certificate as a
// customer's own authority would be trusted.
func trustSrv(t *testing.T, srvs ...*hookSrv) {
	t.Helper()
	old := outRoots
	outRoots = x509.NewCertPool()
	for _, s := range srvs {
		outRoots.AddCert(s.Certificate())
	}
	t.Cleanup(func() { outRoots = old })
}

// An outgoing call: HTTPS only, the certificate checked (authorities or a
// pinned fingerprint), the body signed, a redirect not followed, and no
// more of the address than its host in what is said about it.
func TestOutgoingCallIsCheckedSignedAndNeverRedirected(t *testing.T) {
	h := newHookSrv(t)
	body := []byte(`{"a":1}`)
	url := h.URL + "/services/T000/B000/SECRETTOKEN"

	// Not trusted by anything: nothing is sent.
	res := postOut(outCall{URL: url, Body: body, Timeout: 2 * time.Second})
	if res.ok() || res.Status != 0 || len(h.calls()) != 0 {
		t.Fatalf("a server whose certificate is not checked got the body: %+v %d", res, len(h.calls()))
	}
	if strings.Contains(res.Err, "SECRETTOKEN") || strings.Contains(res.words(), "/services") {
		t.Fatalf("the address's path is in the error: %q", res.Err)
	}
	// A wrong pin: refused, nothing sent.
	res = postOut(outCall{URL: url, Body: body, Fingerprint: strings.Repeat("ab", 32), Timeout: 2 * time.Second})
	if res.ok() || len(h.calls()) != 0 || !strings.Contains(res.Err, "not the pinned one") {
		t.Fatalf("wrong pin: %+v %d", res, len(h.calls()))
	}
	// The right pin (colons and capitals as people paste them), signed.
	pin := strings.ToUpper(h.fp())
	pin = pin[:2] + ":" + pin[2:]
	res = postOut(outCall{URL: url, Body: body, Fingerprint: pin, Secret: "s3cret", Event: "notify.test", Timeout: 2 * time.Second})
	got := h.calls()
	if !res.ok() || len(got) != 1 || got[0].event != "notify.test" || got[0].delivery != res.ID || string(got[0].body) != string(body) {
		t.Fatalf("pinned: %+v %+v", res, got)
	}
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write(body)
	if got[0].sig != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("signature: %q", got[0].sig)
	}
	// Trusted through an authority; a redirect is the answer, not followed.
	trustSrv(t, h)
	h.reset()
	h.set(302, "", 0)
	res = postOut(outCall{URL: url, Body: body, Timeout: 2 * time.Second})
	if res.ok() || res.Status != 302 || len(h.calls()) != 1 {
		t.Fatalf("redirect: %+v %d", res, len(h.calls()))
	}
	// No answer within the limit.
	h.set(200, "", 2*time.Second)
	res = postOut(outCall{URL: url, Body: body, Timeout: 100 * time.Millisecond})
	if res.Status != 0 || !strings.Contains(res.Err, "did not answer within") || strings.Contains(res.Err, "SECRETTOKEN") {
		t.Fatalf("silence: %+v", res)
	}
	// Addresses that are refused before anything is dialled.
	for _, bad := range []string{"http://192.0.2.1/x", "https://user:pw@192.0.2.1/x", "ftp://192.0.2.1", "192.0.2.1/x", "https://192.0.2.1/a b"} {
		if _, err := checkOutURL(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if w := outWhere("https://hooks.example.invalid/services/T000/B000/SECRETTOKEN"); w != "https://hooks.example.invalid/…OKEN" {
		t.Fatalf("shown as %q", w)
	}
	if _, err := checkFingerprint("abcd"); err == nil {
		t.Fatal("a short fingerprint was accepted")
	}
}

// Gathered events become one message per kind and cause, with a count and
// the first names.
func TestNotificationsAreGatheredIntoOneMessagePerCause(t *testing.T) {
	var evs []notifyEvent
	for i := 0; i < 14; i++ {
		evs = append(evs, notifyEvent{Kind: "collector.offline", Category: "offline", ID: fmt.Sprintf("j%d", i), Name: fmt.Sprintf("web-%02d", i), Wave: "W3", Cause: "collector-offline:c1"})
	}
	evs = append(evs, notifyEvent{Kind: "machine.failed", Category: "problem", ID: "db", Name: "db-01", Cause: "failed:finalize", Detail: "adapting the copied system failed"})
	evs = append(evs, notifyEvent{Kind: "wave.done", Category: "wave-done", Wave: "W1", Counts: &waveNotifyCounts{Machines: 100, Done: 97, Problems: 3}})
	evs = append(evs, notifyEvent{Kind: "cutover.done", Category: "cutover-done", ID: "a", Name: "app-01"})
	msgs := notifyMessages(evs, "ab12cd34", "bkk", "https://192.0.2.10:8443", time.Now(), time.UTC)
	if len(msgs) != 4 {
		t.Fatalf("%d messages, want 4", len(msgs))
	}
	g := msgs[0]
	if g.Count != 14 || g.Kind != "collector.offline" || g.Wave != "W3" || g.Machine != nil || len(g.Machines) != 14 ||
		g.Text != "14 machines (wave W3) need you. The collector or Hyper-V host c1 is not reporting in. Machines: web-00, web-01, web-02, web-03, web-04 and 9 more" ||
		g.Link != "https://192.0.2.10:8443/#/machines?view=table&group=problem" || g.Manager.Name != "bkk" {
		t.Fatalf("the gathered message: %+v", g)
	}
	one := msgs[1]
	if one.Count != 1 || one.Machine == nil || one.Machine.Name != "db-01" || one.Link != "https://192.0.2.10:8443/#/machine/db" ||
		one.Text != "db-01 needs you. Stopped at the step \"Adapt the system to HCI\". Adapting the copied system failed" {
		t.Fatalf("the single message: %+v", one)
	}
	if w := msgs[2]; w.Text != "Wave W1: 97 of 100 machines are cut over, 3 need you. Nothing in it goes on by itself" || w.Counts.Done != 97 || w.Link != "https://192.0.2.10:8443/#/waves/W1" {
		t.Fatalf("the wave: %+v", w)
	}
	if d := msgs[3]; d.Text != "app-01 is cut over" {
		t.Fatalf("done: %+v", d)
	}
}

// A cutover that did not start: one machine says why, and whether it was
// planned or ordered; many say where that stands.
func TestNotificationOfACutoverThatDidNotStart(t *testing.T) {
	say := func(evs ...notifyEvent) string {
		for i := range evs {
			evs[i].Kind, evs[i].Category = "cutover.missed", "problem"
		}
		msgs := notifyMessages(evs, "ab12cd34", "", "https://192.0.2.10:8443", time.Now(), time.UTC)
		if len(msgs) != 1 {
			t.Fatalf("%d messages", len(msgs))
		}
		return msgs[0].Text
	}
	a := notifyEvent{ID: "a", Name: "app-01", Detail: "the source is not reporting in"}
	b := notifyEvent{ID: "b", Name: "db-01", Detail: "the copy before the final copy took too long.", Asked: true}
	for _, c := range []struct{ got, want string }{
		{say(a), "app-01: its cutover did not start: the source is not reporting in. The source was left as it was. Plan it again, or cut over now"},
		{say(b), "db-01: its cutover did not get to its final copy: the copy before the final copy took too long. The source was left as it was. Plan it again, or cut over now"},
		{say(notifyEvent{ID: "a", Name: "app-01"}), "app-01: its cutover did not start. The source was left as it was. Plan it again, or cut over now"},
		{say(a, b), "2 machines: their cutovers did not start. Their sources were left as they were; each machine's page says why. Machines: app-01, db-01"},
	} {
		if c.got != c.want {
			t.Errorf("got  %s\nwant %s", c.got, c.want)
		}
	}
}

// notifyTestManager: a manager whose notifier is driven by the test, with
// one webhook destination that trusts h.
func notifyTestManager(t *testing.T, h *hookSrv, body map[string]interface{}) (*Manager, *httptest.Server, string) {
	t.Helper()
	oldManual := notifyManual
	notifyManual = true
	t.Cleanup(func() { notifyManual = oldManual })
	trustSrv(t, h)
	m, srv := collectorManager(t, t.TempDir())
	if body == nil {
		body = map[string]interface{}{"name": "ops chat", "kind": "webhook", "url": h.URL + "/hook/TOKEN1234", "secret": "s3cret-value"}
	}
	code, out := api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"destination": body})
	if code != 200 {
		t.Fatalf("add a destination: %d %v", code, out)
	}
	id := out["destinations"].([]interface{})[0].(map[string]interface{})["id"].(string)
	return m, srv, id
}

func (m *Manager) testRound() {
	m.testWatch(time.Now())
	m.notifyFlush()
	m.ntf.wg.Wait()
}

// testWatch looks at rows built now (the list is otherwise kept a second).
func (m *Manager) testWatch(now time.Time) {
	atomic.StoreInt32(&m.mc.stale, 1)
	m.notifyWatch(now)
}

// The watcher tells about a machine when it starts needing a person and
// not again while it stays so; what exists at the start is not told; a
// finished cutover and a finished wave are told once.
func TestNotifyTellsOnceWhenAMachineStartsNeedingAPerson(t *testing.T) {
	h := newHookSrv(t)
	m, _, _ := notifyTestManager(t, h, nil)
	old := notifyRetry
	notifyRetry = []time.Duration{0}
	defer func() { notifyRetry = old }()
	m.mu.Lock()
	m.Waves = map[string]*Wave{"W1": {Name: "W1"}}
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now().Add(time.Hour), wake: make(chan struct{}, 1)}
	m.Nodes["s"] = src
	mk := func(id, state string) *Job {
		j := &Job{ID: id, Name: id, SourceNode: "s", State: state, Destination: "manual", Wave: "W1", Spec: &dest.VMSpec{Name: id},
			Passes: []Pass{{OK: true, Start: time.Now().Add(-time.Minute), Seconds: 5}}}
		m.Jobs[id] = j
		return j
	}
	old1 := mk("already-bad", "failed")
	old1.FailedStep = "finalize"
	a, b := mk("a", "synced"), mk("b", "synced")
	m.save()
	m.mu.Unlock()

	// The base line: what is wrong already is not told.
	m.testRound()
	if n := len(h.calls()); n != 0 {
		t.Fatalf("%d messages about what existed at the start", n)
	}
	// One machine fails: one message, signed, with its fields.
	m.mu.Lock()
	a.State, a.Detail, a.FailedStep = "failed", "everything is copied, but the copied system could not be prepared for the new VM", "finalize"
	m.save()
	m.mu.Unlock()
	m.testRound()
	msgs := h.msgs(t)
	if len(msgs) != 1 || msgs[0].Kind != "machine.failed" || msgs[0].Category != "problem" || msgs[0].Machine == nil || msgs[0].Machine.ID != "a" || msgs[0].Wave != "W1" ||
		msgs[0].Cause != "failed:finalize" || !strings.Contains(msgs[0].Text, "a (wave W1) needs you. Stopped at the step \"Adapt the system to HCI\"") || !strings.HasSuffix(msgs[0].Link, "/#/machine/a") || msgs[0].Manager.ID != m.ID {
		t.Fatalf("the message: %+v", msgs)
	}
	c := h.calls()[0]
	mac := hmac.New(sha256.New, []byte("s3cret-value"))
	mac.Write(c.body)
	if c.sig != "sha256="+hex.EncodeToString(mac.Sum(nil)) || c.event != "notify.machine.failed" || c.path != "/hook/TOKEN1234" {
		t.Fatalf("the call: %+v", c)
	}
	// It stays failed: nothing more, round after round.
	for i := 0; i < 3; i++ {
		m.mu.Lock()
		m.gen++ // something else changed
		m.mu.Unlock()
		m.testRound()
	}
	if n := len(h.calls()); n != 1 {
		t.Fatalf("told %d times about a machine that stayed failed", n)
	}
	// A failure that is being tried again by itself needs nobody.
	m.mu.Lock()
	at := time.Now().Add(time.Minute)
	b.State, b.FailedStep, b.RetryAt = "failed", "source.read", &at
	m.save()
	m.mu.Unlock()
	m.testRound()
	if n := len(h.calls()); n != 1 {
		t.Fatalf("a failure that retries by itself was told (%d)", n)
	}
	// Both are cut over, the third still needs a person: two cutovers in
	// one message, and the wave is finished with its counts.
	m.mu.Lock()
	a.State, a.FailedStep, b.State, b.RetryAt = "done", "", "done", nil
	m.save()
	m.mu.Unlock()
	h.reset()
	m.testRound()
	msgs = h.msgs(t)
	if len(msgs) != 2 {
		t.Fatalf("after the cutovers: %+v", msgs)
	}
	var done, wave *NotifyMessage
	for i := range msgs {
		switch msgs[i].Kind {
		case "cutover.done":
			done = &msgs[i]
		case "wave.done":
			wave = &msgs[i]
		}
	}
	if done == nil || done.Count != 2 || done.Text != "2 machines (wave W1) are cut over: a, b" {
		t.Fatalf("cutovers: %+v", done)
	}
	if wave == nil || wave.Counts == nil || wave.Counts.Machines != 3 || wave.Counts.Done != 2 || wave.Counts.Problems != 1 || !strings.Contains(wave.Text, "2 of 3 machines are cut over, 1 needs you") {
		t.Fatalf("the wave: %+v", wave)
	}
	h.reset()
	m.testRound()
	if n := len(h.calls()); n != 0 {
		t.Fatalf("the finished wave was told again (%d)", n)
	}
	// Another part of the manager tells through the one entry point.
	m.mu.Lock()
	m.notify("problem", "cutover.needs-a-look", a, "its new system did not get its fixed address")
	m.mu.Unlock()
	m.notifyFlush()
	m.ntf.wg.Wait()
	if msgs = h.msgs(t); len(msgs) != 1 || msgs[0].Kind != "cutover.needs-a-look" || msgs[0].Text != "a (wave W1): its new system did not get its fixed address" {
		t.Fatalf("through notify: %+v", msgs)
	}
}

// A source that only stopped reporting is told about when it has been
// silent for offline_minutes, and a destination gets only the categories it
// chose.
func TestNotifyWaitsBeforeItSaysOfflineAndRespectsTheChoice(t *testing.T) {
	h, h2 := newHookSrv(t), newHookSrv(t)
	m, srv, _ := notifyTestManager(t, h, nil)
	trustSrv(t, h, h2)
	if code, out := api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"destination": map[string]interface{}{"name": "only done", "kind": "webhook", "url": h2.URL + "/x", "events": []string{"cutover-done", "wave-done"}}}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	old := notifyRetry
	notifyRetry = []time.Duration{0}
	defer func() { notifyRetry = old }()
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes["s"] = src
	j := &Job{ID: "a", Name: "a", SourceNode: "s", State: "synced", Destination: "manual", Spec: &dest.VMSpec{Name: "a"}, Passes: []Pass{{OK: true, Start: time.Now()}}}
	m.Jobs["a"] = j
	m.save()
	m.mu.Unlock()
	m.testRound()
	m.mu.Lock()
	src.LastSeen = time.Now().Add(-time.Hour)
	m.save()
	m.mu.Unlock()
	now := time.Now()
	m.testWatch(now)
	m.testWatch(now.Add(9 * time.Minute))
	m.notifyFlush()
	m.ntf.wg.Wait()
	if n := len(h.calls()); n != 0 {
		t.Fatalf("a source silent for 9 minutes was told (%d)", n)
	}
	m.testWatch(now.Add(11 * time.Minute))
	m.testWatch(now.Add(12 * time.Minute))
	m.notifyFlush()
	m.ntf.wg.Wait()
	msgs := h.msgs(t)
	if len(msgs) != 1 || msgs[0].Kind != "source.offline" || msgs[0].Category != "offline" {
		t.Fatalf("offline: %+v", msgs)
	}
	if n := len(h2.calls()); n != 0 {
		t.Fatalf("a destination that chose only finished cutovers got %d other messages", n)
	}
	m.mu.Lock()
	src.LastSeen = time.Now().Add(time.Hour)
	j.State = "done"
	m.save()
	m.mu.Unlock()
	m.testRound()
	if msgs := h2.msgs(t); len(msgs) != 1 || msgs[0].Kind != "cutover.done" {
		t.Fatalf("the second destination: %+v", msgs)
	}
}

// A destination gets per_hour messages an hour: the last one says more are
// held back, the first one after the hour says how many were.
func TestNotifyHourlyLimit(t *testing.T) {
	h := newHookSrv(t)
	m, srv, id := notifyTestManager(t, h, nil)
	if code, out := api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"settings": map[string]interface{}{"per_hour": 3}}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	push := func(n int, tag string) {
		for i := 0; i < n; i++ {
			m.notify("problem", "machine.failed", &Job{ID: fmt.Sprintf("%s%d", tag, i), Name: fmt.Sprintf("%s%d", tag, i)}, fmt.Sprintf("reason %s %d", tag, i))
		}
		m.notifyFlush()
		m.ntf.wg.Wait()
	}
	push(5, "x")
	msgs := h.msgs(t)
	if len(msgs) != 3 || msgs[0].LimitReached || !msgs[2].LimitReached || !strings.Contains(msgs[2].Text, "This is message 3 of 3 this hour") {
		t.Fatalf("the limit: %d %+v", len(msgs), msgs)
	}
	push(4, "y")
	if n := len(h.calls()); n != 3 {
		t.Fatalf("%d messages past the limit", n)
	}
	_, out := api(t, m, srv, "GET", "/api/notifications", nil)
	d := out["destinations"].([]interface{})[0].(map[string]interface{})
	if d["held_back"].(float64) != 6 || d["sent_last_hour"].(float64) != 3 {
		t.Fatalf("the view: %v", d)
	}
	// An hour later.
	m.ntf.mu.Lock()
	ds := m.ntf.dest[id]
	for i := range ds.sent {
		ds.sent[i] = ds.sent[i].Add(-61 * time.Minute)
	}
	m.ntf.mu.Unlock()
	h.reset()
	push(1, "z")
	msgs = h.msgs(t)
	if len(msgs) != 1 || msgs[0].HeldBack != 6 || !strings.HasPrefix(msgs[0].Text, "(6 earlier messages were not sent: this destination gets at most ") {
		t.Fatalf("after the hour: %+v", msgs)
	}
}

// A destination that hangs or fails holds up nothing: telling returns at
// once, the manager's lock is free meanwhile, a failed message is tried
// again, and the last result is shown.
func TestNotifyNeverBlocksTheManagerAndRetries(t *testing.T) {
	h := newHookSrv(t)
	m, srv, _ := notifyTestManager(t, h, nil)
	oldRetry, oldTO := notifyRetry, notifyTimeout
	notifyRetry, notifyTimeout = []time.Duration{0, 10 * time.Millisecond, 10 * time.Millisecond}, 10*time.Second
	defer func() { m.ntf.wg.Wait(); notifyRetry, notifyTimeout = oldRetry, oldTO }() // no sender still reads them

	h.set(200, "", 2*time.Second) // slow
	t0 := time.Now()
	m.mu.Lock()
	for i := 0; i < 2*notifyQueueMax; i++ { // far more than the line holds
		m.notify("problem", "machine.failed", nil, "same")
	}
	m.mu.Unlock()
	m.notifyFlush()
	if d := time.Since(t0); d > time.Second {
		t.Fatalf("telling and flushing took %s with a slow destination", d)
	}
	// The manager works while the message is under way.
	m.mu.Lock()
	m.mu.Unlock()
	if code, _ := api(t, m, srv, "GET", "/api/summary", nil); code != 200 {
		t.Fatal("the manager did not answer while a message was being sent")
	}
	m.ntf.wg.Wait()
	if n := len(h.calls()); n != 1 {
		t.Fatalf("%d calls for one gathered message", n)
	}
	// Refused twice, taken the third time.
	h.reset()
	h.set(500, "busy", 0)
	go func() {
		waitSoon(t, "two refused tries", func() bool { return len(h.calls()) >= 2 })
		h.set(200, "", 0)
	}()
	m.notify("problem", "machine.failed", nil, "again")
	m.notifyFlush()
	m.ntf.wg.Wait()
	if n := len(h.calls()); n != 3 {
		t.Fatalf("%d tries, want 3", n)
	}
	_, out := api(t, m, srv, "GET", "/api/notifications", nil)
	last := out["destinations"].([]interface{})[0].(map[string]interface{})["last"].(map[string]interface{})
	if last["ok"] != true {
		t.Fatalf("the last result: %v", last)
	}
	// Refused for good: said in the destination's last result, nothing else.
	h.set(403, "no", 0)
	m.notify("problem", "machine.failed", nil, "refused")
	m.notifyFlush()
	m.ntf.wg.Wait()
	_, out = api(t, m, srv, "GET", "/api/notifications", nil)
	last = out["destinations"].([]interface{})[0].(map[string]interface{})["last"].(map[string]interface{})
	if last["ok"] != false || !strings.Contains(last["error"].(string), "HTTP 403") {
		t.Fatalf("the last result: %v", last)
	}
}

// The API: admins only, never an address in full, a secret or a password;
// changes are in the audit record without them; they survive a restart in
// the vault, not in the state; a test message can be sent.
func TestNotificationSettingsAPI(t *testing.T) {
	h := newHookSrv(t)
	oldManual := notifyManual
	notifyManual = true
	defer func() { notifyManual = oldManual }()
	trustSrv(t, h)
	dir := t.TempDir()
	m, srv := collectorManager(t, dir)

	for _, bad := range []map[string]interface{}{
		{"name": "x", "kind": "webhook", "url": "http://192.0.2.1/x"},
		{"name": "x", "kind": "webhook"},
		{"name": "x", "kind": "pager"},
		{"name": "", "kind": "webhook", "url": "https://192.0.2.1/x"},
		{"name": "x", "kind": "webhook", "url": "https://192.0.2.1/x", "events": []string{"everything"}},
		{"name": "x", "kind": "webhook", "url": "https://192.0.2.1/x", "fingerprint": "12:34"},
		{"name": "x", "kind": "email", "host": "relay.example.invalid", "from": "hcimig@example.invalid", "to": []string{}},
		{"name": "x", "kind": "email", "host": "relay.example.invalid", "from": "hcimig@example.invalid", "to": []string{"ops@example.invalid"}, "tls": "none", "user": "u", "password": "p"},
		{"name": "x", "kind": "email", "host": "relay.example.invalid", "from": "not an address", "to": []string{"ops@example.invalid"}},
	} {
		if code, out := api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"destination": bad}); code != 400 {
			t.Fatalf("accepted %v: %d %v", bad, code, out)
		}
	}
	code, out := api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"destination": map[string]interface{}{"name": "ops chat", "kind": "webhook", "url": h.URL + "/services/SECRETPATH", "secret": "the-shared-secret"}})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	code, out = api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"destination": map[string]interface{}{"name": "ops mail", "kind": "email", "host": "relay.example.invalid", "user": "hcimig", "password": "smtp-pass-word",
		"from": "hcimig@example.invalid", "to": []string{"ops@example.invalid"}}})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	raw, _ := json.Marshal(out)
	for _, secret := range []string{"SECRETPATH", "the-shared-secret", "smtp-pass-word"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("%q is in the API's answer: %s", secret, raw)
		}
	}
	dests := out["destinations"].([]interface{})
	d0, d1 := dests[0].(map[string]interface{}), dests[1].(map[string]interface{})
	if d0["where"] != "https://"+strings.TrimPrefix(h.URL, "https://")+"/…PATH" || d0["has_secret"] != true || d1["port"].(float64) != 587 || d1["tls"] != "starttls" || d1["has_secret"] != true {
		t.Fatalf("the view: %v", dests)
	}
	id := d0["id"].(string)
	// A test message, now.
	code, res := api(t, m, srv, "POST", "/api/notifications/"+id+"/test", nil)
	if code != 200 || res["ok"] != true || len(h.calls()) != 1 || h.msgs(t)[0].Kind != "test" || !h.msgs(t)[0].Test {
		t.Fatalf("test message: %d %v %d", code, res, len(h.calls()))
	}
	// Changed without retyping the address: it is kept.
	code, out = api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"destination": map[string]interface{}{"id": id, "events": []string{"problem"}, "off": true}})
	if code != 200 || out["destinations"].([]interface{})[0].(map[string]interface{})["address_kept"] != true {
		t.Fatalf("%d %v", code, out)
	}
	// Other roles: no route.
	for _, role := range []string{RoleOperator, RoleReadOnly} {
		for _, p := range []string{"/api/notifications", "/api/hooks", "/api/notifications/" + id + "/test", "/api/hooks/test"} {
			for _, method := range []string{"GET", "POST", "DELETE"} {
				req, _ := http.NewRequest(method, "https://192.0.2.10"+p, nil)
				if err := m.allowed(&reqInfo{actor: "x", account: &Account{Name: "x", Role: role, Scope: Scope{Waves: []string{"W1"}}}}, req); err == nil {
					t.Fatalf("%s may %s %s", role, method, p)
				}
			}
		}
	}
	// Not in the state, the audit record or the logs; in the vault, sealed.
	m.Flush()
	bad := []string{"SECRETPATH", "the-shared-secret", "smtp-pass-word"}
	found := map[string]string{}
	filepath.Walk(filepath.Join(dir, "data"), func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		for _, s := range bad {
			if strings.Contains(string(b), s) {
				found[s] = p
			}
		}
		return nil
	})
	if len(found) != 0 {
		t.Fatalf("on the data disk in clear: %v", found)
	}
	aud, _ := os.ReadFile(filepath.Join(dir, "data", "logs", "audit.jsonl"))
	for _, want := range []string{"notifications.add", "notifications.change", "notifications.test"} {
		if !strings.Contains(string(aud), want) {
			t.Fatalf("the audit record lacks %s:\n%s", want, aud)
		}
	}
	// A restart: the destinations and their secrets are back.
	m.Close()
	m2, err := New(Config{DataDir: filepath.Join(dir, "data"), Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: filepath.Join(dir, "dist"), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	m2.mu.Lock()
	if m2.Notify == nil || len(m2.Notify.Destinations) != 2 || m2.secretGet("notify/"+id+"/url") != h.URL+"/services/SECRETPATH" || m2.secretGet("notify/"+id+"/secret") != "the-shared-secret" {
		t.Fatalf("after a restart: %+v %v", m2.Notify, m2.secrets)
	}
	m2.mu.Unlock()
	srv2 := httptest.NewServer(m2.Handler())
	defer srv2.Close()
	if code, _ := api(t, m2, srv2, "DELETE", "/api/notifications/"+id, nil); code != 200 {
		t.Fatalf("remove: %d", code)
	}
	m2.mu.Lock()
	if len(m2.Notify.Destinations) != 1 || m2.secretGet("notify/"+id+"/url") != "" {
		t.Fatal("removed, but its address is still kept")
	}
	m2.mu.Unlock()
}

// The real loop: a destination added, a machine fails, a message comes by
// itself; the loop ends when the last destination is switched off.
func TestNotifyLoopRunsByItself(t *testing.T) {
	h := newHookSrv(t)
	trustSrv(t, h)
	oldStep, oldWatch, oldRetry := notifyStep, notifyWatchEvery, notifyRetry
	notifyStep, notifyWatchEvery, notifyRetry = 5*time.Millisecond, 10*time.Millisecond, []time.Duration{0}
	defer func() { notifyStep, notifyWatchEvery, notifyRetry = oldStep, oldWatch, oldRetry }()
	m, srv := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Notify = &NotifySettings{GatherSeconds: 0}
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now().Add(time.Hour), wake: make(chan struct{}, 1)}
	m.Nodes["s"] = src
	j := &Job{ID: "a", Name: "a", SourceNode: "s", State: "synced", Destination: "manual", Spec: &dest.VMSpec{Name: "a"}, Passes: []Pass{{OK: true, Start: time.Now()}}}
	m.Jobs["a"] = j
	m.mu.Unlock()
	code, out := api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"settings": map[string]interface{}{"gather_seconds": 5},
		"destination": map[string]interface{}{"name": "ops", "kind": "webhook", "url": h.URL + "/x"}})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	id := out["destinations"].([]interface{})[0].(map[string]interface{})["id"].(string)
	waitSoon(t, "the base line", func() bool { m.ntf.mu.Lock(); defer m.ntf.mu.Unlock(); return m.ntf.baselined })
	m.mu.Lock()
	m.Notify.GatherSeconds = 0
	j.State, j.FailedStep = "failed", "finalize"
	m.save()
	m.mu.Unlock()
	// gather_seconds 0 is the default (30 s): too long for a test, so the
	// first event's time is moved back instead.
	waitSoon(t, "the event in line", func() bool {
		m.ntf.mu.Lock()
		defer m.ntf.mu.Unlock()
		if len(m.ntf.queue) > 0 {
			m.ntf.first = time.Now().Add(-time.Hour)
			return true
		}
		return false
	})
	waitSoon(t, "the message", func() bool { return len(h.calls()) == 1 })
	if code, _ := api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"destination": map[string]interface{}{"id": id, "off": true}}); code != 200 {
		t.Fatal("switch off")
	}
	waitSoon(t, "the loop to end", func() bool { m.ntf.mu.Lock(); defer m.ntf.mu.Unlock(); return !m.ntf.running })
}

// ---------------------------------------------------------------------------
// A fake SMTP relay.

type smtpFake struct {
	ln       net.Listener
	cert     tls.Certificate
	startTLS bool   // offers STARTTLS
	auth     string // "PLAIN", "LOGIN" or "" (no AUTH)
	rcpt     string // the answer to RCPT TO ("" = 250 ok)
	rcpts    int
	mu       sync.Mutex
	mails    []smtpMail
	sawAuth  []string
}

type smtpMail struct {
	from string
	to   []string
	data string
	tls  bool
}

func newSMTPFake(t *testing.T, h *hookSrv, startTLS bool, auth string) *smtpFake {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &smtpFake{ln: ln, startTLS: startTLS, auth: auth, cert: h.TLS.Certificates[0]}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *smtpFake) port() int { return f.ln.Addr().(*net.TCPAddr).Port }

func (f *smtpFake) serve(c net.Conn) {
	defer c.Close()
	rd := bufio.NewReader(c)
	say := func(s string) { io.WriteString(c, s+"\r\n") }
	say("220 relay.example.invalid ESMTP")
	var cur smtpMail
	onTLS := false
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "EHLO"):
			ext := []string{"relay.example.invalid"}
			if f.startTLS && !onTLS {
				ext = append(ext, "STARTTLS")
			}
			if f.auth != "" {
				ext = append(ext, "AUTH "+f.auth)
			}
			for i, e := range ext {
				sep := "-"
				if i == len(ext)-1 {
					sep = " "
				}
				say("250" + sep + e)
			}
		case up == "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{f.cert}})
			if err := tc.Handshake(); err != nil {
				return
			}
			c, rd, onTLS = tc, bufio.NewReader(tc), true
		case strings.HasPrefix(up, "AUTH PLAIN"):
			b, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(line[len("AUTH PLAIN"):]))
			f.mu.Lock()
			f.sawAuth = append(f.sawAuth, fmt.Sprintf("PLAIN %s tls=%v", strings.ReplaceAll(string(b), "\x00", "|"), onTLS))
			f.mu.Unlock()
			say("235 ok")
		case strings.HasPrefix(up, "AUTH LOGIN"):
			say("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
			u, _ := rd.ReadString('\n')
			say("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
			p, _ := rd.ReadString('\n')
			ub, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(u))
			pb, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(p))
			f.mu.Lock()
			f.sawAuth = append(f.sawAuth, fmt.Sprintf("LOGIN %s|%s tls=%v", ub, pb, onTLS))
			f.mu.Unlock()
			say("235 ok")
		case strings.HasPrefix(up, "MAIL FROM:"):
			cur = smtpMail{from: strings.Trim(line[len("MAIL FROM:"):], "<> "), tls: onTLS}
			say("250 ok")
		case strings.HasPrefix(up, "RCPT TO:"):
			cur.to = append(cur.to, strings.Trim(line[len("RCPT TO:"):], "<> "))
			f.mu.Lock()
			f.rcpts++
			answer := f.rcpt
			f.mu.Unlock()
			if answer != "" {
				say(answer)
				continue
			}
			say("250 ok")
		case up == "DATA":
			say("354 go")
			var b strings.Builder
			for {
				l, err := rd.ReadString('\n')
				if err != nil || l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			cur.data = b.String()
			f.mu.Lock()
			f.mails = append(f.mails, cur)
			f.mu.Unlock()
			say("250 queued")
		case up == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func (f *smtpFake) got() ([]smtpMail, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]smtpMail(nil), f.mails...), append([]string(nil), f.sawAuth...)
}

// Email through the customer's relay: STARTTLS with a checked certificate,
// the sign-in only over TLS, a relay without STARTTLS refused rather than
// used in clear, and a relay inside the network without a sign-in.
func TestNotifyByEmail(t *testing.T) {
	h := newHookSrv(t) // only for its certificate (valid for 127.0.0.1)
	trustSrv(t, h)
	msg := &NotifyMessage{Version: 1, Kind: "machine.failed", Text: "db-01 needs you. Stopped at the step \"Adapt the system to HCI\" — ดูที่ console", Count: 1, Time: time.Now().UTC(), Link: "https://192.0.2.10:8443/#/machine/db"}
	msg.Manager.ID, msg.Manager.Name = "ab12cd34", "bkk"
	target := func(f *smtpFake, tlsMode, user string) notifyTarget {
		return notifyTarget{NotifyDest: NotifyDest{ID: "e", Name: "mail", Kind: "email", Host: "127.0.0.1", Port: f.port(), TLS: tlsMode, User: user, From: "hcimig <hcimig@example.invalid>", To: []string{"ops@example.invalid", "night@example.invalid"}},
			secret: "smtp-pass-word", helo: "192.0.2.10"}
	}
	// STARTTLS and PLAIN.
	f := newSMTPFake(t, h, true, "PLAIN")
	if err := notifySend(target(f, "starttls", "hcimig"), msg); err != nil {
		t.Fatal(err)
	}
	mails, auths := f.got()
	if len(mails) != 1 || !mails[0].tls || mails[0].from != "hcimig@example.invalid" || len(mails[0].to) != 2 || len(auths) != 1 || auths[0] != "PLAIN |hcimig|smtp-pass-word tls=true" {
		t.Fatalf("starttls: %+v %v", mails, auths)
	}
	d := mails[0].data
	if !strings.Contains(d, "Subject: =?utf-8?q?[hcimig_bkk]_db-01_needs_you") || !strings.Contains(d, "To: ops@example.invalid, night@example.invalid") ||
		!strings.Contains(d, "Content-Type: text/plain; charset=utf-8") || !strings.Contains(d, "https://192.0.2.10:8443/#/machine/db") || !strings.Contains(d, "not a Sangfor product") {
		t.Fatalf("the message:\n%s", d)
	}
	// A relay that only knows LOGIN.
	f = newSMTPFake(t, h, true, "LOGIN")
	if err := notifySend(target(f, "starttls", "hcimig"), msg); err != nil {
		t.Fatal(err)
	}
	if _, auths = f.got(); len(auths) != 1 || auths[0] != "LOGIN hcimig|smtp-pass-word tls=true" {
		t.Fatalf("login: %v", auths)
	}
	// A relay without STARTTLS: refused, nothing sent, no password in clear.
	f = newSMTPFake(t, h, false, "PLAIN")
	err := notifySend(target(f, "starttls", "hcimig"), msg)
	mails, auths = f.got()
	if err == nil || !strings.Contains(err.Error(), "does not offer STARTTLS") || len(mails) != 0 || len(auths) != 0 {
		t.Fatalf("no STARTTLS: %v %v %v", err, mails, auths)
	}
	// "none" with a user is refused even if somebody put it into the state.
	if err := notifySend(target(f, "none", "hcimig"), msg); err == nil || len(f.mails) != 0 {
		t.Fatalf("a password over a plain connection: %v", err)
	}
	// A relay inside the network that takes mail as it is.
	f = newSMTPFake(t, h, false, "")
	if err := notifySend(target(f, "none", ""), msg); err != nil {
		t.Fatal(err)
	}
	if mails, _ = f.got(); len(mails) != 1 || mails[0].tls {
		t.Fatalf("plain relay: %+v", mails)
	}
	// A certificate nobody vouches for: refused before the sign-in.
	old := outRoots
	outRoots = x509.NewCertPool()
	f = newSMTPFake(t, h, true, "PLAIN")
	err = notifySend(target(f, "starttls", "hcimig"), msg)
	outRoots = old
	if _, auths = f.got(); err == nil || len(auths) != 0 {
		t.Fatalf("an unchecked relay got the sign-in: %v %v", err, auths)
	}
}

// A relay's permanent refusal (5xx) is not tried again: the same answer
// would come back (the lab, 2026-12-10: a 550 was tried three times). A
// temporary one (4xx) is.
func TestNotifyMailPermanentRefusalIsNotRetried(t *testing.T) {
	h := newHookSrv(t)
	trustSrv(t, h)
	old := notifyRetry
	notifyRetry = []time.Duration{0, time.Millisecond, time.Millisecond}
	defer func() { notifyRetry = old }()
	m, _ := collectorManager(t, t.TempDir())
	msg := &NotifyMessage{Version: 1, Kind: "machine.failed", Text: "db-01 needs you", Count: 1, Time: time.Now().UTC()}
	for _, c := range []struct {
		answer string
		tries  int
	}{{"550 5.1.1 <ops@example.invalid>: Recipient address rejected: User unknown", 1}, {"451 4.3.0 try again later", 3}} {
		f := newSMTPFake(t, h, false, "")
		f.rcpt = c.answer
		tg := notifyTarget{NotifyDest: NotifyDest{ID: "e", Name: "mail", Kind: "email", Host: "127.0.0.1", Port: f.port(), TLS: "none", From: "hcimig@example.invalid", To: []string{"ops@example.invalid"}}}
		err := m.notifyDeliver(tg, msg, true)
		f.mu.Lock()
		n := f.rcpts
		f.mu.Unlock()
		if err == nil || !strings.Contains(err.Error(), c.answer[:3]) || n != c.tries {
			t.Errorf("%s: %v, %d tries (want %d)", c.answer[:3], err, n, c.tries)
		}
	}
}

// newsRig: a manager that tells, with a machine "db" whose source is silent.
func newsRig(t *testing.T, state string, silent time.Duration) (h *hookSrv, m *Manager, j *Job, news func(func()) string) {
	h = newHookSrv(t)
	m, _, _ = notifyTestManager(t, h, nil)
	old := notifyRetry
	notifyRetry = []time.Duration{0}
	t.Cleanup(func() { notifyRetry = old })
	m.mu.Lock()
	m.Nodes["s"] = &Node{ID: "s", Kind: "agent", Name: "db", LastSeen: time.Now().Add(-silent), wake: make(chan struct{}, 1)}
	j = &Job{ID: "db", Name: "db", SourceNode: "s", State: state, Destination: "manual", Spec: &dest.VMSpec{Name: "db"},
		Passes: []Pass{{OK: true, Start: time.Now().Add(-time.Minute), Seconds: 5}}}
	m.Jobs["db"] = j
	m.mu.Unlock()
	// news: what is told after a change, as "<kind> <cause>".
	news = func(change func()) string {
		h.reset()
		m.mu.Lock()
		change()
		m.save()
		m.mu.Unlock()
		m.testRound()
		out := []string{}
		for _, msg := range h.msgs(t) {
			out = append(out, msg.Kind+" "+msg.Cause)
		}
		return strings.Join(out, ", ")
	}
	if got := news(func() {}); got != "" {
		t.Fatalf("at the first look: %s", got)
	}
	return h, m, j, news
}

// The manager is started anew in the middle of a cutover that has just shut its
// source down: at the first look the source is silent, as it should be. What comes of
// that cutover is told all the same. What had failed before the start is not.
func TestACutoverThatFailsAfterARestartIsTold(t *testing.T) {
	hold := &SourceHold{At: time.Now(), Why: "silent"}
	for name, c := range map[string]struct {
		before string // the job's state at the first look
		hold   *SourceHold
		step   string
		back   bool // its source reports again
		want   string
	}{
		"it waits for a person":           {"cutover", hold, "power.source-off", false, "cutover.held failed:power.source-off"},
		"its new VM was not started":      {"cutover", nil, "power.start", true, "machine.failed failed:power.start"},
		"it had failed before that start": {"failed", nil, "finalize", true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, m, j, news := newsRig(t, c.before, time.Hour)
			if got := news(func() {
				j.State, j.FailedStep, j.SourceHold = "failed", c.step, c.hold
				if c.back {
					m.Nodes["s"].LastSeen = time.Now().Add(time.Hour)
				}
			}); got != c.want {
				t.Errorf("told %q, not %q", got, c.want)
			}
		})
	}
}

// The watch looks every 15 seconds. A machine that was in trouble when the manager
// was started, and is in other trouble at the next look, is told, although its job
// "failed" both times; one of which nothing new is known is not.
func TestWhatGoesWrongBetweenTwoLooksIsTold(t *testing.T) {
	waits := SrcDown{Wait: true, Said: "the source is still off, and its reader does not report"}
	for name, c := range map[string]struct {
		then func(*Manager, *Job)
		want string
	}{
		"its cutover went on, and waits": {func(m *Manager, j *Job) {
			j.SrcDown, j.FailedStep, j.HookHold = nil, "", &HookHold{At: time.Now()}
			j.failStep("hook.before-start")
		}, "cutover.held failed:hook.before-start"},
		"its source could not be started again": {func(m *Manager, j *Job) {
			m.srcDown(j, SrcDown{Said: stillOff + ": it could not be started again"})
		}, "machine.failed source-off"},
		"its source is off, as it was": {func(m *Manager, j *Job) { m.srcDown(j, waits) }, ""},
		"its reader reports again":     {func(m *Manager, j *Job) { j.SrcDown = nil }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, m, j, news := newsRig(t, "failed", time.Hour)
			if got := news(func() { j.SrcDown, j.FailedStep = &waits, "pass.done" }); got != "" {
				t.Fatalf("before: %q", got)
			}
			if got := news(func() {
				c.then(m, j)
				m.Nodes["s"].LastSeen = time.Now().Add(time.Hour)
			}); got != c.want {
				t.Errorf("told %q, not %q", got, c.want)
			}
		})
	}
}

// A machine was in trouble when the manager was started. Its source reports again, it
// is cut over, and that waits for a person, all between two looks: that is news too.
func TestAShortCutoverAfterARestartIsTold(t *testing.T) {
	for want, short := range map[string]bool{"cutover.held failed:hook.before-start": true, "": false} {
		_, m, j, news := newsRig(t, "failed", 26*time.Hour)
		if got := news(func() {
			m.Nodes["s"].LastSeen, j.FailedStep = time.Now().Add(time.Hour), "hook.before-start"
			if j.HookHold = (&HookHold{At: time.Now()}); short {
				j.Passes = append(j.Passes, Pass{OK: true, Final: true, Start: time.Now(), Seconds: 2})
			}
		}); got != want {
			t.Errorf("a copy began since: %v: told %q, not %q", short, got, want)
		}
	}
}

// A cutover that waits for its source goes on by itself when that is seen off. When it
// then waits for something else, a person has to know that too.
func TestACutoverThatWaitsForSomethingElseIsTold(t *testing.T) {
	_, m, j, news := newsRig(t, "cutover", 0)
	held := func(step string) func() {
		return func() {
			j.State, j.FailedStep, j.SourceHold, m.Nodes["s"].LastSeen = "failed", step, &SourceHold{At: time.Now(), Why: "silent"}, time.Now().Add(-time.Hour)
		}
	}
	if got := news(held("power.source-off")); got != "cutover.held failed:power.source-off" {
		t.Fatalf("held for its source: %q", got)
	}
	if got := news(held("hook.before-start")); got != "cutover.held failed:hook.before-start" {
		t.Fatalf("then for its hook: %q", got)
	}
	if got := news(held("power.source-off")); got != "" {
		t.Fatalf("the same once more: %q", got)
	}
	// It went on before the message about it went out: that one is not sent, and
	// does not count as told.
	news(func() {
		j.State, j.FailedStep, j.SourceHold, m.Nodes["s"].LastSeen = "synced", "", nil, time.Now().Add(time.Hour)
	})
	m.mu.Lock()
	held("power.source-off")()
	m.save()
	m.mu.Unlock()
	m.testWatch(time.Now())
	if got := news(func() {
		j.State, j.FailedStep, j.SourceHold = "cutover", "", nil
	}); got != "" {
		t.Fatalf("it is not held any more: %q", got)
	}
	if got := news(held("power.source-off")); got != "cutover.held failed:power.source-off" {
		t.Fatalf("held again: %q", got)
	}
}

// A reader that falls silent about when the manager is started anew: that is told as
// always, after the wait. One that was silent for long before is not.
func TestAReaderThatDoesNotComeBackAfterARestartIsTold(t *testing.T) {
	for silent, want := range map[time.Duration]int{3 * time.Minute: 1, 26 * time.Hour: 0} {
		h, m, _, _ := newsRig(t, "synced", silent)
		m.testWatch(time.Now().Add(9 * time.Minute))
		m.notifyFlush()
		m.ntf.wg.Wait()
		if msgs := h.msgs(t); len(msgs) != 0 {
			t.Fatalf("silent for %s, 9 minutes after the start: %+v", silent, msgs)
		}
		m.testWatch(time.Now().Add(11 * time.Minute))
		m.notifyFlush()
		m.ntf.wg.Wait()
		if msgs := h.msgs(t); len(msgs) != want || want == 1 && msgs[0].Kind != "source.offline" {
			t.Fatalf("silent for %s, 11 minutes after the start: %+v", silent, msgs)
		}
	}
}

// The manager dies in the middle of cutovers. What it makes of them when it is started
// again, before its first look, nobody has been told: a person looks at them first.
func TestCutoversThatARestartStoppedAreTold(t *testing.T) {
	h := newHookSrv(t)
	m, _, _ := notifyTestManager(t, h, nil)
	old := notifyRetry
	notifyRetry = []time.Duration{0}
	defer func() { notifyRetry = old }()
	at := time.Now().Add(-time.Minute)
	m.mu.Lock()
	m.Nodes["s"] = &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now().Add(time.Hour), wake: make(chan struct{}, 1)}
	for name, set := range map[string]func(*Job){
		"copied":  func(j *Job) {},
		"started": func(j *Job) { j.StartOrdered = &at },
		"waited":  func(j *Job) { j.SrcWaitSince = &at },
		"handed": func(j *Job) {
			j.SCP, j.Target = &Handover{State: "running"}, &Target{Pool: "p", Tenant: "t", TenantName: "finance"}
		},
		"long ago": func(j *Job) { j.State, j.FailedStep = "failed", "finalize" },
	} {
		j := &Job{ID: strings.Fields(name)[0], Name: name, SourceNode: "s", State: "cutover", Destination: "manual", Spec: &dest.VMSpec{Name: name}, PassNo: 1,
			Passes: []Pass{{Final: true, Start: at}}}
		set(j)
		m.Jobs[j.ID] = j
	}
	m.save()
	m.mu.Unlock()
	m.Flush()
	m2, err := New(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	m2.testRound()
	got := map[string]string{}
	for _, msg := range h.msgs(t) {
		if msg.Machine != nil {
			got[msg.Machine.Name] = msg.Kind + " " + msg.Cause
		} else {
			t.Errorf("%+v", msg)
		}
	}
	for name, want := range map[string]string{"copied": "machine.failed failed:pass.done", "started": "machine.failed failed:power.dest-on",
		"waited": "cutover.held failed:power.source-off", "handed": "handover.failed handover:finance", "long ago": ""} {
		if got[name] != want {
			t.Errorf("%s: told %q, not %q", name, got[name], want)
		}
	}
	h.reset()
	m2.testRound()
	if msgs := h.msgs(t); len(msgs) != 0 {
		t.Fatalf("told twice: %+v", msgs)
	}
}
