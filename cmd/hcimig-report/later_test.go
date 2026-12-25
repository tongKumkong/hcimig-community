package main

import (
	"io/ioutil"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A new VM that starts without its network says that it is up when it has
// one: at once when the network changes, else after growing pauses, for a
// day at most, also across a restart.
func TestReportIsSaidLater(t *testing.T) {
	type rig struct {
		laterRun
		dir   string
		clock time.Time
		tries []time.Duration
		args  []string
		env   []string
	}
	mk := func(t *testing.T, works func(at time.Duration) bool, network func(at time.Duration) string) *rig {
		dir, err := ioutil.TempDir("", "later")
		if err != nil {
			t.Fatal(err)
		}
		if err := ioutil.WriteFile(filepath.Join(dir, "later-ok"), []byte("ok\r\n1\r\n0\r\nna\r\nenv HCIMIG_REP_SECS=7\r\n"), 0600); err != nil {
			t.Fatal(err)
		}
		r := &rig{dir: dir, clock: time.Unix(1000, 0)}
		at := func() time.Duration { return r.clock.Sub(time.Unix(1000, 0)) }
		r.laterRun = laterRun{dir: dir, out: ioutil.Discard, now: func() time.Time { return r.clock },
			sleep: func(d time.Duration) { r.clock = r.clock.Add(d) }, net: func() string { return network(at()) }}
		r.run = func(args, env []string) {
			r.tries, r.args, r.env = append(r.tries, at()), args, env
			if works(at()) {
				os.Remove(filepath.Join(dir, "later-ok"))
			}
		}
		return r
	}
	never := func(time.Duration) bool { return false }
	same := func(time.Duration) string { return "eth0 down" }

	// The cards are connected after 3 hours: it is said within seconds.
	on := 3 * time.Hour
	r := mk(t, func(at time.Duration) bool { return at >= on }, func(at time.Duration) string {
		if at >= on {
			return "eth0 up"
		}
		return "eth0 down"
	})
	defer os.RemoveAll(r.dir)
	if rc := r.loop(); rc != sent {
		t.Fatalf("status %d", rc)
	}
	if last := r.tries[len(r.tries)-1]; last > on+20*time.Second {
		t.Fatalf("said %s after the network came", last-on)
	}
	if want := []string{"ok", "1", "0", "na"}; !reflect.DeepEqual(r.args, want) || !reflect.DeepEqual(r.env, []string{"HCIMIG_REP_SECS=7"}) {
		t.Fatalf("the reporter was run with %q %q", r.args, r.env)
	}
	if want := []time.Duration{1 * time.Minute, 3 * time.Minute, 7 * time.Minute, 15 * time.Minute, 30 * time.Minute}; !reflect.DeepEqual(r.tries[:5], want) {
		t.Fatalf("tries at %v, want %v", r.tries[:5], want)
	}

	// Never reached: over after a day, with few tries.
	r = mk(t, never, same)
	defer os.RemoveAll(r.dir)
	if rc := r.loop(); rc != notSent || r.clock.Sub(time.Unix(1000, 0)) > laterFor+laterMost || len(r.tries) > 110 {
		t.Fatalf("status %d after %s and %d tries", rc, r.clock.Sub(time.Unix(1000, 0)), len(r.tries))
	}
	// A restart in between does not start the day again.
	if err := ioutil.WriteFile(filepath.Join(r.dir, "later.waited"), []byte("82800"), 0600); err != nil {
		t.Fatal(err)
	}
	from := r.clock
	if rc := r.loop(); rc != notSent || r.clock.Sub(from) > time.Hour+laterMost {
		t.Fatalf("after a restart: status %d, %s more", rc, r.clock.Sub(from))
	}
	// Nothing to say: it ends at once.
	os.Remove(filepath.Join(r.dir, "later-ok"))
	if rc := r.loop(); rc != sent {
		t.Fatalf("nothing to say: %d", rc)
	}
}

// The reporter of a Windows without PowerShell leaves word of what has to
// arrive, and takes it back when it did.
func TestSelfLeavesWordForLater(t *testing.T) {
	dir, err := ioutil.TempDir("", "later")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := ioutil.WriteFile(filepath.Join(dir, "report.conf"), []byte("job=j1\ntoken=t\nurl=https://127.0.0.1:1\nlimit=1\nretry=\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f := selfFiles{dir: dir, log: filepath.Join(dir, "log"), result: filepath.Join(dir, "res")}
	for _, ev := range []string{"start", "up"} {
		selfReport([]string{ev, "0", "na", "na", "na"}, f, map[string]string{}, ioutil.Discard, func(time.Duration) {})
	}
	marks, _ := filepath.Glob(filepath.Join(dir, "later-*"))
	if len(marks) != 1 || !strings.HasSuffix(marks[0], "later-up") {
		t.Fatalf("left for later: %v", marks)
	}
	if args, _ := markOf(marks[0]); !reflect.DeepEqual(args, []string{"up", "0", "na", "na", "na"}) {
		t.Fatalf("with %q", args)
	}
}
