package manager

import (
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"hcimig/internal/dest"
)

// lineFake answers as LINE's Messaging API does by its reference (developers.line.biz, read on
// 2026-12-26): what it takes, what it refuses with which words, and its count of the month.
type lineFake struct {
	*httptest.Server
	mu     sync.Mutex
	token  string
	knows  map[string]int // the ids it sends to, and how many people each is
	used   int
	limit  int // 0: none
	down   int // so many calls get an HTTP 500 first
	lose   int // so many messages are taken, and their answer gets lost
	keys   map[string]bool
	got    []lineGot
	others []string // what was asked for besides messages
	odd    []string // what no call of ours should have
}

type lineGot struct{ to, text, key string }

func newLineFake(t *testing.T, limit int, knows map[string]int) *lineFake {
	t.Helper()
	f := &lineFake{token: "tok/EN+of-the-channel=", knows: knows, limit: limit, keys: map[string]bool{}}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	oldRoots, oldAPI := outRoots, lineAPI
	outRoots, lineAPI = x509.NewCertPool(), f.URL
	outRoots.AddCert(f.Certificate())
	t.Cleanup(func() { outRoots, lineAPI = oldRoots, oldAPI })
	return f
}

var uuidForm = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func (f *lineFake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	say := func(status int, doc string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, doc)
	}
	for h := range r.Header {
		if strings.HasPrefix(h, "X-Hcimig") {
			f.odd = append(f.odd, h)
		}
	}
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		say(401, `{"message":"Authentication failed due to the following reason: invalid token. Confirm that the access token in the authorization header is valid."}`)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v2/bot/message/quota":
		f.others = append(f.others, r.URL.Path)
		if f.limit == 0 {
			say(200, `{"type":"none"}`)
			return
		}
		say(200, fmt.Sprintf(`{"type":"limited","value":%d}`, f.limit))
		return
	case "GET /v2/bot/message/quota/consumption":
		f.others = append(f.others, r.URL.Path)
		say(200, fmt.Sprintf(`{"totalUsage":%d}`, f.used))
		return
	case "POST /v2/bot/message/push":
	default:
		say(404, `{"message":"Not found"}`)
		return
	}
	var in struct {
		To       string
		Messages []struct{ Type, Text string }
	}
	b, _ := io.ReadAll(r.Body)
	key := r.Header.Get("X-Line-Retry-Key")
	if json.Unmarshal(b, &in) != nil || len(in.Messages) != 1 || in.Messages[0].Type != "text" || in.Messages[0].Text == "" ||
		len(utf16.Encode([]rune(in.Messages[0].Text))) > 5000 || r.Header.Get("Content-Type") != "application/json" || !uuidForm.MatchString(key) {
		f.odd = append(f.odd, string(b)+" "+key)
		say(400, `{"message":"The request body has 1 error(s)"}`)
		return
	}
	people, known := f.knows[in.To]
	switch {
	case f.down > 0:
		f.down--
		say(500, `{"message":"Internal error"}`)
	case f.keys[key]:
		say(409, `{"message":"The retry key is already accepted"}`)
	case !known:
		say(400, `{"message":"Failed to send messages"}`)
	case f.limit > 0 && f.used+people > f.limit:
		say(429, `{"message":"You have reached your monthly limit."}`)
	default:
		f.keys[key], f.used = true, f.used+people
		f.got = append(f.got, lineGot{in.To, in.Messages[0].Text, key})
		if f.lose > 0 {
			f.lose--
			panic(http.ErrAbortHandler) // the message is taken, and the line breaks
		}
		say(200, `{"sentMessages":[{"id":"461230966842064897","quoteToken":"IStG5h1Tz7b"}]}`)
	}
}

func (f *lineFake) seen() []lineGot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]lineGot(nil), f.got...)
}

func (f *lineFake) set(do func()) {
	f.mu.Lock()
	do()
	f.mu.Unlock()
}

const (
	lineMe    = "U0123456789abcdef0123456789abcdef"
	lineGroup = "Cfedcba9876543210fedcba9876543210"
)

// lineDest: the first destination as the API gives it.
func lineDest(out map[string]interface{}) map[string]interface{} {
	return out["destinations"].([]interface{})[0].(map[string]interface{})
}

// A message to LINE: the token in its header and nowhere else, a call for each who gets it, only
// what needs a person unless more is asked for, and LINE's own count of the month beside the result.
func TestNotifyByLINE(t *testing.T) {
	oldManual := notifyManual
	notifyManual = true
	defer func() { notifyManual = oldManual }()
	f := newLineFake(t, 300, map[string]int{lineMe: 1, lineGroup: 5})
	m, srv := collectorManager(t, t.TempDir())
	m.Name = "Riverside"
	code, out := api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"destination": map[string]interface{}{
		"kind": "line", "name": "night shift", "token": " " + f.token + "\n", "to": []string{lineMe, " " + lineGroup, ""}}})
	if code != 200 {
		t.Fatalf("add: %d %v", code, out)
	}
	d := lineDest(out)
	if fmt.Sprint(d["events"]) != "[problem platform]" || fmt.Sprint(d["to"]) != "["+lineMe+" "+lineGroup+"]" || d["has_secret"] != true || d["month"] != nil {
		t.Fatalf("a new destination: %v", d)
	}
	id := d["id"].(string)

	// The test is one message to each of them; LINE's count follows.
	if code, out = api(t, m, srv, "POST", "/api/notifications/"+id+"/test", nil); code != 200 || out["ok"] != true {
		t.Fatalf("test: %d %v", code, out)
	}
	got := f.seen()
	if len(got) != 2 || got[0].to != lineMe || got[1].to != lineGroup || got[0].key == got[1].key ||
		!strings.HasPrefix(got[0].text, "[hcimig Riverside] This is a test message from the hcimig manager. Nothing needs you.\nhttps://") {
		t.Fatalf("what LINE got: %+v", got)
	}
	_, out = api(t, m, srv, "GET", "/api/notifications", nil)
	if mo, _ := lineDest(out)["month"].(map[string]interface{}); mo == nil || mo["used"] != 6.0 || mo["limit"] != 300.0 || mo["at"] == nil {
		t.Fatalf("LINE's count: %v", lineDest(out))
	}

	// A machine that needs a person is told; a finished cutover is not, by what is chosen at first.
	j := &Job{ID: "j1", Name: "pms", SourceNode: "s", State: "synced", Destination: "manual", Spec: &dest.VMSpec{Name: "pms"}, Passes: []Pass{{OK: true, Start: time.Now().Add(-time.Minute), Seconds: 5}}}
	m.mu.Lock()
	m.Nodes["s"] = &Node{ID: "s", Kind: "agent", Name: "pms", LastSeen: time.Now().Add(time.Hour), wake: make(chan struct{}, 1)}
	m.Jobs["j1"] = j
	m.save()
	m.mu.Unlock()
	m.testRound()
	m.mu.Lock()
	j.State, j.Detail, j.FailedStep = "failed", "the copied system could not be prepared for the new VM", "finalize"
	m.save()
	m.mu.Unlock()
	m.testRound()
	if got = f.seen(); len(got) != 4 || !strings.Contains(got[2].text, "pms needs you. ") || !strings.HasSuffix(got[2].text, "/#/machine/j1") {
		t.Fatalf("a machine needs a person: %+v", got)
	}
	m.mu.Lock()
	j.State, j.Detail, j.FailedStep = "done", "", ""
	m.save()
	m.mu.Unlock()
	m.testRound()
	if n := len(f.seen()); n != 4 {
		t.Fatalf("a finished cutover was not asked for: %d messages", n)
	}
	// Chosen is chosen, also everything.
	if code, out = api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"destination": map[string]interface{}{"id": id, "events": []string{}}}); code != 200 || fmt.Sprint(lineDest(out)["events"]) != fmt.Sprint(notifyCategories) || lineDest(out)["has_secret"] != true {
		t.Fatalf("everything: %d %v", code, out)
	}

	// The token is in no answer and no file but the vault's.
	_, out = api(t, m, srv, "GET", "/api/notifications", nil)
	if b, _ := json.Marshal(out); strings.Contains(string(b), "of-the-channel") {
		t.Fatalf("the token is in an answer: %s", b)
	}
	m.mu.Lock()
	b, _ := json.Marshal(m.Notify)
	m.mu.Unlock()
	if strings.Contains(string(b), "of-the-channel") {
		t.Fatalf("the token is in the state: %s", b)
	}
	if len(f.odd) != 0 {
		t.Fatalf("LINE got what it does not know: %q", f.odd)
	}
}

// What LINE refuses is said in words that help, and only what may pass is tried again, without
// that anybody gets a message twice.
func TestLINERefusalsAndTriesAgain(t *testing.T) {
	oldRetry := notifyRetry
	notifyRetry = []time.Duration{0, time.Millisecond, time.Millisecond}
	defer func() { notifyRetry = oldRetry }()
	f := newLineFake(t, 10, map[string]int{lineMe: 1, lineGroup: 5})
	m, _ := collectorManager(t, t.TempDir())
	target := func(token string, to ...string) notifyTarget {
		return notifyTarget{NotifyDest: NotifyDest{ID: "d", Name: "x", Kind: "line", To: to}, secret: token}
	}
	msg := func(id string) *NotifyMessage {
		return &NotifyMessage{ID: id, Kind: "machine.failed", Text: "web01 needs you"}
	}
	want := func(what string, err error, words string, calls int) {
		t.Helper()
		if words == "" && err != nil || words != "" && (err == nil || !strings.Contains(err.Error(), words)) {
			t.Errorf("%s: %v", what, err)
		}
		if n := len(f.seen()); n != calls {
			t.Errorf("%s: LINE took %d messages, not %d", what, n, calls)
		}
	}
	want("another token", m.notifyDeliver(target("old", lineMe), msg("a"), true), "LINE does not accept this token", 0)
	want("a person this channel does not know", m.notifyDeliver(target(f.token, "U"+strings.Repeat("9", 32)), msg("b"), true), `LINE does not send to U9999…9999 (its answer: "Failed to send messages"). The id and the token`, 0)
	want("a group the account is not in", m.notifyDeliver(target(f.token, "C"+strings.Repeat("9", 32)), msg("c"), true), "must be a member of that group", 0)
	// Trouble of LINE's own passes: the second try gets through.
	f.set(func() { f.down = 1 })
	want("LINE has trouble", m.notifyDeliver(target(f.token, lineMe), msg("d"), true), "", 1)
	// The answer got lost: the try again is taken as the same message.
	f.set(func() { f.lose = 1 })
	want("a lost answer", m.notifyDeliver(target(f.token, lineMe), msg("e"), true), "", 2)
	// One who cannot be reached keeps nobody else from the message, and is named.
	want("one of two", m.notifyDeliver(target(f.token, "U"+strings.Repeat("9", 32), lineGroup), msg("f"), true), "LINE does not send to U9999…9999", 3)
	// The month's messages: 7 of 10 are used, a group of five does not fit any more.
	want("the month is used up", m.notifyDeliver(target(f.token, lineGroup), msg("g"), true), "no messages left this month", 3)
	want("no token kept", m.notifyDeliver(target("", lineMe), msg("h"), true), "enter it again", 3)
	// No way out.
	f.Close()
	want("no way out", m.notifyDeliver(target(f.token, lineMe), msg("i"), false), "The manager needs a way out to api.line.me, TCP port 443", 3)
	// What is final is not tried again, and what may pass is.
	for _, c := range []struct {
		status int
		words  string
		final  bool
	}{{401, "", true}, {403, "Not authorized", true}, {400, "Failed to send messages", true}, {429, "You have reached your monthly limit.", true}, {429, "The API rate limit has been exceeded. Try again later.", false}, {500, "", false}, {503, "", false}} {
		doc, _ := json.Marshal(map[string]string{"message": c.words})
		if err := lineAnswer(outResult{Status: c.status, raw: doc}, lineMe); permanentRefusal(err) != c.final {
			t.Errorf("HTTP %d %q: final %v (%v)", c.status, c.words, !c.final, err)
		}
	}
}

// What is typed wrong most easily is said when it is typed: the channel's secret for its token, the
// LINE ID by which friends find each other for the id that LINE sends to.
func TestLINESettings(t *testing.T) {
	f := newLineFake(t, 0, map[string]int{lineMe: 1})
	m, srv := collectorManager(t, t.TempDir())
	add := func(d map[string]interface{}) (int, map[string]interface{}) {
		d["kind"], d["name"] = "line", "night shift"
		return api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"destination": d})
	}
	for _, c := range []struct {
		d    map[string]interface{}
		want string
	}{
		{map[string]interface{}{"to": []string{lineMe}}, "LINE needs the channel access token"},
		{map[string]interface{}{"token": "0123456789abcdef0123456789abcdef", "to": []string{lineMe}}, "this is the channel secret"},
		{map[string]interface{}{"token": "Bearer " + f.token, "to": []string{lineMe}}, "one line without spaces"},
		{map[string]interface{}{"token": f.token}, "to: 1 to 20 ids"},
		{map[string]interface{}{"token": f.token, "to": []string{"somchai.k"}}, `"somchai.k" is not an id that LINE sends to`},
	} {
		if code, out := add(c.d); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), c.want) {
			t.Errorf("%v: %d %v", c.d, code, out)
		}
	}
	code, out := add(map[string]interface{}{"token": f.token, "to": []string{lineMe}, "events": []string{"wave-done"}})
	if code != 200 || fmt.Sprint(lineDest(out)["events"]) != "[wave-done]" {
		t.Fatalf("what is chosen at once counts: %d %v", code, out)
	}
	// An account without a limit has none to show.
	id := lineDest(out)["id"].(string)
	api(t, m, srv, "POST", "/api/notifications/"+id+"/test", nil)
	_, out = api(t, m, srv, "GET", "/api/notifications", nil)
	if mo, _ := lineDest(out)["month"].(map[string]interface{}); mo == nil || mo["used"] != 1.0 || mo["limit"] != nil {
		t.Fatalf("no limit: %v", lineDest(out)["month"])
	}
}
