package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// orderSrv is a manager that keeps what it was sent.
type orderSrv struct {
	mu   sync.Mutex
	sent map[string]string // "POST /path" -> the body
	base string
}

func newOrderSrv(t *testing.T, answers map[string]string) *orderSrv {
	s := &orderSrv{sent: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			var b interface{}
			json.NewDecoder(r.Body).Decode(&b)
			s.mu.Lock()
			s.sent[r.Method+" "+r.URL.RequestURI()] = fmt.Sprint(b)
			s.mu.Unlock()
		}
		a := answers[r.URL.Path]
		if a == "" {
			a = `{"id":"b1","state":"done","total":3,"machines":[],"done":[],"refused":[],"lists":[{"id":"l1","name":"l1"}],"list":"l1","connection":"vc","counts":{}}`
		}
		w.Write([]byte(a))
	}))
	t.Cleanup(srv.Close)
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.base = "--manager " + srv.URL + " --token-file " + tok + " "
	return s
}

// run: what ctl says and its exit status, and what the manager was sent by it.
func (s *orderSrv) run(args string) (said string, code int, sent map[string]string) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestCtlSaysWhatIsWrong$")
	cmd.Env = append(os.Environ(), "HCIMIG_TEST_CTL="+s.base+args)
	b, _ := cmd.CombinedOutput()
	s.mu.Lock()
	defer s.mu.Unlock()
	sent, s.sent = s.sent, map[string]string{}
	return string(b), cmd.ProcessState.ExitCode(), sent
}

// The manager answers an order when the platform has done its part. ctl gave most of them up
// after a minute, and a script took a machine for not gone back that was going back.
func TestCtlWaitsForTheAnswerToAnOrder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c := &ctl{base: srv.URL, hc: &http.Client{Timeout: 30 * time.Millisecond}}
	if _, err := c.call("POST", "/api/jobs/j1/go-back", nil); err != nil {
		t.Errorf("the order: %v", err)
	}
	if _, err := c.call("GET", "/api/jobs/j1", nil); err == nil {
		t.Error("a question is waited for as long as an order")
	}
}

// The new destination of "act set-target" was a filter as well: only the machines that were on
// it already got the order, and none of those that were meant.
func TestCtlSetTargetDoesNotPickByTheNewDestination(t *testing.T) {
	s := newOrderSrv(t, nil)
	said, code, sent := s.run("act set-target --wave W3 --destination hci-b --yes")
	if b := sent["POST /api/machines/act"]; code != 0 || !strings.Contains(b, "arg:map[destination:hci-b]") || !strings.Contains(b, "filter:map[wave:[W3]]") {
		t.Errorf("exit %d, sent %v\n%s", code, sent, said)
	}
	if said, code, sent = s.run("act set-target --destination hci-b --yes"); code == 0 || len(sent) > 0 || !strings.Contains(said, "say which machines") {
		t.Errorf("no machines are named: exit %d, sent %v\n%s", code, sent, said)
	}
	if said, _, sent = s.run("act stop --destination hci-b --yes"); !strings.Contains(sent["POST /api/machines/act"], "destination:[hci-b]") {
		t.Errorf("with another action it is a filter: %v\n%s", sent, said)
	}
}

// bind has the next copy write over a VM's disks. It was ordered at once, without a word on
// what is on them.
func TestCtlBindSaysWhatIsOnTheDisks(t *testing.T) {
	s := newOrderSrv(t, map[string]string{
		"/api/jobs":      `{"jobs":[{"id":"jweb","name":"web","state":"new"}]}`,
		"/api/jobs/web":  `{"id":"jweb","name":"web","state":"new","log":[]}`,
		"/api/jobs/jweb": `{"id":"jweb","name":"web","state":"new","log":[]}`,
		"/api/nodes": `{"nodes":[{"id":"n1","name":"files-old","kind":"receiver","online":true,"ips":["192.0.2.9"],"disk_mb":[102400],"disk_data":[true]},
			{"id":"n2","name":"new-web","kind":"receiver","online":true,"disk_mb":[51200,1024],"disk_data":[false,false]},
			{"id":"n3","name":"old-image","kind":"receiver","online":true,"disk_mb":[51200]}]}`,
	})
	for vm, says := range map[string]string{
		"files-old": "files-old (192.0.2.9), disks: 100.0 GiB; they already hold data",
		"new-web":   "new-web (-), disks: 50.0 GiB, 1.0 GiB; they are empty",
		"old-image": "old-image (-), disks: 50.0 GiB; its boot image is an older one and cannot tell",
	} {
		said, code, sent := s.run("bind web " + vm)
		if code == 0 || len(sent) > 0 || !strings.Contains(said, says) || !strings.Contains(said, "repeat with --yes") {
			t.Errorf("%s: exit %d, sent %v\n%s", vm, code, sent, said)
		}
	}
	if said, code, sent := s.run("bind web files-old --yes"); code != 0 || len(sent) != 1 || !strings.Contains(said, "they already hold data") {
		t.Errorf("with --yes: exit %d, sent %v\n%s", code, sent, said)
	}
}

// batch and list read the flags of create, and dropped those that they cannot pass on: the
// machines were set up otherwise than was ordered.
func TestCtlRefusesFlagsThatItCannotPassOn(t *testing.T) {
	s := newOrderSrv(t, nil)
	for _, f := range []string{"--disks sda", "--empty-disks sdb", "--source-cards eth0", "--raid as-is", "--keep-agent"} {
		name := strings.Fields(f)[0]
		if said, code, sent := s.run("batch vc --refs vm-1 --no-wait " + f); code == 0 || len(sent) > 0 || !strings.Contains(said, "batch does not take "+name+":") {
			t.Errorf("batch %s: exit %d, sent %v\n%s", f, code, sent, said)
		}
	}
	for _, f := range []string{"--destination hci-b", "--pool p --tenant t", "--network n1", "--datastore d", "--disks sda"} {
		name := strings.Fields(f)[0]
		if said, code, sent := s.run("list apply l1 vc --yes --no-wait " + f); code == 0 || len(sent) > 0 || !strings.Contains(said, "list does not take "+name+":") {
			t.Errorf("list apply %s: exit %d, sent %v\n%s", f, code, sent, said)
		}
	}
	if said, _, sent := s.run("list apply l1 vc --yes --no-wait --path relay"); !strings.Contains(fmt.Sprint(sent), "path:relay") {
		t.Errorf("list apply --path: sent %v\n%s", sent, said)
	}
}

// All commands share one set of flags, and one that belongs to another command was dropped without a
// word. "times limit 80 --source db01" set the limit for the copies of every machine (2026-12-27).
func TestCtlRefusesAFlagOfAnotherCommand(t *testing.T) {
	s := newOrderSrv(t, nil)
	for _, c := range [][2]string{
		{"times limit 80 --source db01", "times does not take --source; nothing was done\n  times  "},
		{"times off --host esx1", "times does not take --host; nothing was done"},
		{"act pause --wave W1 --yes --source db01", "act does not take --source; nothing was done"},
		{"sync db01 --wave W1", "sync does not take --wave; nothing was done"},
		{"cutover db01 --yes --keep-mac", "cutover does not take --keep-mac; nothing was done"},
	} {
		if said, code, sent := s.run(c[0]); code != 2 || len(sent) > 0 || !strings.HasPrefix(said, "hcimig: "+c[1]) {
			t.Errorf("%s: exit %d, sent %v\n%s", c[0], code, sent, said)
		}
	}
	for args, sends := range map[string]bool{"times limit 80 --wave W1": true, "act pause --wave W1 --yes": true, "create --source db01 --datastore d --shutdown-source": false} {
		if said, _, sent := s.run(args); sends && len(sent) == 0 || strings.Contains(said, "does not take") {
			t.Errorf("%s: sent %v\n%s", args, sent, said)
		}
	}
}
