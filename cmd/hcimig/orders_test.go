package main

import (
	"encoding/json"
	"fmt"
	"io/ioutil"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/manager"
)

// With each poll the agent says which order it took last and which copy it
// runs, until the manager has the report of its end.
func TestThePollSaysTheLastOrderAndTheCopy(t *testing.T) {
	st := &agentBusy{}
	polls := make(chan map[string]json.RawMessage, 10)
	answers := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/node/poll" {
			w.Write([]byte(`{"id":"n1","secret":"s1"}`))
			return
		}
		var in map[string]json.RawMessage
		json.NewDecoder(r.Body).Decode(&in)
		polls <- in
		w.Write([]byte(<-answers))
	}))
	defer srv.Close()
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), runs: st.runs}
	c.shipOnce.Do(func() {}) // no log shipping
	got := make(chan manager.Command, 10)
	go c.loop(func() *manager.RegisterReq { return &manager.RegisterReq{Kind: "agent"} }, nil, func(cmd manager.Command) {
		if cmd.Cmd == "end" {
			runtime.Goexit()
		}
		got <- cmd
	})
	next := func() (order, runs string) {
		t.Helper()
		select {
		case in := <-polls:
			return string(in["order"]), string(in["runs"])
		case <-time.After(5 * time.Second):
			t.Fatal("no poll")
		}
		return "", ""
	}
	if o, r := next(); o != `""` || r != `{"job":"","pass":0}` {
		t.Errorf("the first poll said order %s, runs %s", o, r)
	}
	answers <- `{"commands":[{"cmd":"a","order":"m-1"},{"cmd":"b","order":"m-2"}]}`
	if o, _ := next(); o != `"m-2"` {
		t.Errorf("after two orders it said %s", o)
	}
	if a, b := <-got, <-got; a.Cmd != "a" || b.Cmd != "b" {
		t.Errorf("carried out %s, %s", a.Cmd, b.Cmd)
	}
	st.mu.Lock()
	st.ctl = newPassCtl("j1", 4) // (its copy is over, its report is not answered)
	st.mu.Unlock()
	answers <- `{"commands":null}`
	if o, r := next(); o != `"m-2"` || r != `{"job":"j1","pass":4}` {
		t.Errorf("with a copy it said order %s, runs %s", o, r)
	}
	answers <- `{"commands":[{"cmd":"end"}]}`
}

// A new VM hears which copies are over before it is opened to a source again.
func TestTheWordOnCopiesThatAreOverComesBeforeTheOrders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/node/poll" {
			w.Write([]byte(`{"id":"n1","secret":"s1"}`))
			return
		}
		w.Write([]byte(`{"commands":[{"cmd":"serve","job":"j1"}],"over":{"job":"j1","pass":4}}`))
	}))
	defer srv.Close()
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false)}
	c.shipOnce.Do(func() {})
	said := make(chan string, 2)
	c.over = func(o manager.CopiesOver) { said <- fmt.Sprintf("%s %d", o.Job, o.Pass) }
	go c.loop(func() *manager.RegisterReq { return &manager.RegisterReq{Kind: "receiver"} }, nil, func(cmd manager.Command) {
		said <- cmd.Cmd
		runtime.Goexit()
	})
	for _, want := range []string{"j1 4", "serve"} {
		select {
		case got := <-said:
			if got != want {
				t.Errorf("%q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("nothing was said")
		}
	}
}

// A copy that cannot begin is refused until the manager has heard it: one
// that does not mark its orders (an older manager) is told once, as before.
func TestARefusedCopyIsSaidUntilItIsHeard(t *testing.T) {
	for _, order := range []string{"m-7", ""} {
		var mu sync.Mutex
		var heard []manager.Report
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var rep manager.Report
			json.NewDecoder(r.Body).Decode(&rep)
			mu.Lock()
			defer mu.Unlock()
			heard = append(heard, rep)
			if len(heard) == 1 {
				http.Error(w, "the answer is lost", http.StatusBadGateway)
				return
			}
			w.Write([]byte("{}"))
		}))
		c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), id: "n1", secret: "s1"}
		c.notTaken(manager.Command{Cmd: "sync", Job: "j1", Pass: 4, Order: order}, manager.SourceBusy)
		want := 2
		if order == "" {
			want = 1
		}
		n := 0
		for i := 0; i < 200; i++ {
			mu.Lock()
			n = len(heard)
			mu.Unlock()
			if n >= want && (want == 2 || i > 5) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		if n != want || heard[n-1].Order != order || heard[n-1].Pass != 4 || !heard[n-1].Done || heard[n-1].Error != manager.SourceBusy {
			t.Errorf("order %q: heard %d times: %+v", order, n, heard)
		}
		mu.Unlock()
		srv.Close()
	}
}

// An agent inside its machine names the session of its record of writes when
// it signs in and with each poll; another reader says nothing of one.
func TestTheAgentNamesItsRecord(t *testing.T) {
	said := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]json.RawMessage
		json.NewDecoder(r.Body).Decode(&in)
		said <- r.URL.Path + " " + string(in["record"])
		if r.URL.Path != "/api/node/poll" {
			w.Write([]byte(`{"id":"n1","secret":"s1"}`))
			return
		}
		w.Write([]byte(`{"commands":[{"cmd":"end"}]}`))
	}))
	defer srv.Close()
	for want, record := range map[string]func() string{`"ab12"`: func() string { return "ab12" }, `""`: func() string { return "" }, ``: nil} {
		c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), record: record}
		c.shipOnce.Do(func() {})
		go c.loop(func() *manager.RegisterReq { return &manager.RegisterReq{Kind: "agent"} }, nil, func(manager.Command) { runtime.Goexit() })
		for _, path := range []string{"/api/node/register ", "/api/node/poll "} {
			select {
			case s := <-said:
				if s != path+want {
					t.Errorf("said %q, want %q", s, path+want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("nothing was said")
			}
		}
	}
}

// The order to end the record of the machine's writes waits for the end of a copy.
func TestTheRecordEndsBetweenCopies(t *testing.T) {
	c, st, sess, ended := &mgrClient{}, &agentBusy{}, "ab12", 0
	end := func() { ended++; sess = "" }
	c.record = func() string { return sess }
	st.running, st.ctl = true, newPassCtl("j1", 3)
	if recordOff(c, st, end); ended != 0 {
		t.Fatal("a copy lost the record it goes by")
	}
	st.running, st.ctl = false, nil
	if recordOff(c, st, end); ended != 1 {
		t.Fatal("the record goes on")
	}
	if recordOff(c, st, end); ended != 1 {
		t.Error("ended twice")
	}
}

// An answer to a poll that is lost on the way is not waited for until the limit of every
// request: an order may have been in it, and the manager gives it again.
func TestALostAnswerIsAskedForAgain(t *testing.T) {
	wait, slack := manager.PollWait, pollSlack
	defer func() { manager.PollWait, pollSlack = wait, slack }()
	manager.PollWait, pollSlack = 50*time.Millisecond, 100*time.Millisecond
	ends := make(chan struct{})
	defer close(ends)
	n := make(chan int, 10)
	n <- 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := <-n
		n <- i + 1
		if i == 0 {
			ioutil.ReadAll(r.Body)
			select {
			case <-r.Context().Done():
			case <-ends:
			}
			return
		}
		w.Write([]byte(`{"commands":[{"cmd":"shutdown-source","order":"m-1"}]}`))
	}))
	defer srv.Close()
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false)}
	t0 := time.Now()
	err := c.poll(map[string]string{}, nil)
	if took := time.Since(t0); err == nil || !strings.Contains(err.Error(), "no answer from the manager within 150ms") || took > 5*time.Second {
		t.Fatalf("after %s: %v", took, err)
	}
	var out struct{ Commands []manager.Command }
	if err := c.poll(map[string]string{}, &out); err != nil || len(out.Commands) != 1 {
		t.Fatalf("the next poll: %v, %v", err, out.Commands)
	}
}

// A machine that removes hcimig takes no new secret, whenever the order for that comes: the
// file it is kept in would be left behind (the lab, 2026-12-25). One whose removal was refused does.
func TestNoNewSecretWhileHcimigIsRemoved(t *testing.T) {
	p := filepath.Join(t.TempDir(), "node.json")
	if err := writeNodeState(p, &nodeState{Manager: "https://m:8443", ID: "id1", Secret: "old"}); err != nil {
		t.Fatal(err)
	}
	answers := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/node/poll" {
			w.Write([]byte(<-answers))
			return
		}
		w.Write([]byte(`{"id":"id1","secret":"old"}`))
	}))
	defer srv.Close()
	defer close(answers) // (first: the server's end waits for the poll it still holds)
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), id: "id1", secret: "old", nodeFile: p}
	c.shipOnce.Do(func() {}) // no log shipping
	got := make(chan string, 10)
	go c.loop(func() *manager.RegisterReq { return &manager.RegisterReq{Kind: "agent"} }, nil, func(cmd manager.Command) {
		if cmd.Cmd == "end" {
			runtime.Goexit()
		}
		got <- cmd.Cmd
	})
	heard := func(want, secret string) {
		t.Helper()
		select {
		case cmd := <-got:
			ns, err := readNodeState(p)
			if cmd != want || err != nil || ns.Secret != secret {
				t.Fatalf("at %s (want %s): %+v, %v", cmd, want, ns, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s", want)
		}
	}
	answers <- `{"commands":[{"cmd":"uninstall","order":"m-1"},{"cmd":"rekey","secret":"second","order":"m-2"},{"cmd":"a","order":"m-3"}]}`
	heard("uninstall", "old")
	heard("a", "old")
	c.leaving.Store(false) // the removal was refused
	answers <- `{"commands":[{"cmd":"rekey","secret":"third","order":"m-4"},{"cmd":"b","order":"m-5"}]}`
	heard("b", "third")
	answers <- `{"commands":[{"cmd":"end"}]}`
}
