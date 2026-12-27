package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
)

// lookRig: a new system whose clock runs with its pauses.
type lookRig struct {
	lookRun
	clock  time.Time
	took   time.Duration              // what a reading takes
	open   func(at time.Duration) int // the last UDP port that is open by then
	answer func(at time.Duration) (int, int)
	said   []string
	reads  int
	tally  func(users, calls int) (*sockets.Talks, bool, func()) // who is connected; nil: the manager does not want to know
	wants  string                                                // of the programs of a desktop, as JSON
	shut   string                                                // the ports that are silent, as JSON
	bound  func(at time.Duration) *inventory.Activation          // what its Windows says of its licence
	has    func(at time.Duration) *inventory.Drives              // its disks and volumes
}

func newLookRig(t *testing.T) *lookRig {
	r := &lookRig{clock: time.Unix(1000, 0), open: func(time.Duration) int { return 514 }, answer: func(time.Duration) (int, int) { return sent, 0 }}
	start := r.clock
	at := func() time.Duration { return r.clock.Sub(start) }
	r.lookRun = lookRun{dir: t.TempDir(), out: io.Discard, now: func() time.Time { return r.clock }, sleep: func(d time.Duration) { r.clock = r.clock.Add(d) },
		net: func() string { return "eth0 up" }, name: func() string { return "SERVER" }}
	r.lookRun.open = func() inventory.OpenPorts {
		r.reads++
		r.clock = r.clock.Add(r.took)
		return inventory.OpenPorts{UDP: []inventory.Listen{{Port: r.open(at()), UDP: true}}}
	}
	r.licence = func(time.Time) *inventory.Activation {
		if r.bound == nil {
			return nil
		}
		return r.bound(at())
	}
	r.drives = func(time.Time) *inventory.Drives {
		if r.has == nil {
			return nil
		}
		return r.has(at())
	}
	r.talks = func(users, calls int) (*sockets.Talks, bool, func()) { return r.tally(users, calls) }
	r.send = func(body []byte) (int, []byte) {
		var in struct {
			Event string
			Name  string
			Open  inventory.OpenPorts
			Talks *sockets.Talks
			Desk  *deskWord

			Firewall   *fireWord
			Activation *inventory.Activation
			Drives     *inventory.Drives
		}
		if err := json.Unmarshal(body, &in); err != nil || in.Event != "look" || in.Name != "SERVER" || len(body) > 16<<10 {
			t.Fatalf("%d bytes, %v", len(body), err)
		}
		rc, again := r.answer(at())
		r.said = append(r.said, fmt.Sprintf("%s %s %d", at(), in.Open.UDP[0].Number(), rc))
		if in.Talks != nil {
			r.said[len(r.said)-1] += fmt.Sprintf(" %d users", len(in.Talks.Users[0].From))
		}
		if a := in.Activation; a != nil {
			r.said[len(r.said)-1] += strings.TrimRight(" "+a.State+" "+a.Why, " ")
		}
		if d := in.Drives; d != nil {
			r.said[len(r.said)-1] += fmt.Sprintf(" %d disks, %d volumes", d.Disks, len(d.Here))
		}
		if in.Desk != nil {
			r.said[len(r.said)-1] += fmt.Sprintf(" %d signed in, %s run", in.Desk.People, in.Desk.Runs)
		}
		if in.Firewall != nil {
			r.said[len(r.said)-1] += fmt.Sprintf(" closed %v on card %d", in.Firewall.Closed, in.Firewall.Card)
		}
		if again == 0 {
			return rc, []byte(`{"ok":true}`)
		}
		more := ""
		if r.wants != "" {
			more += `,"desk":` + r.wants
		}
		if r.shut != "" {
			more += `,"firewall":` + r.shut
		}
		return rc, []byte(fmt.Sprintf(`{"ok":true,"look":{"again_s":%d,"talks":%v%s}}`, again, r.tally != nil, more))
	}
	return r
}

// Who is connected is said only to a manager that wants to know it, each once, in as many
// reports as it takes; and once more when the report did not arrive.
func TestLookSaysWhoIsConnected(t *testing.T) {
	r := newLookRig(t)
	var waiting []netip.Addr
	for i := 0; i < 900; i++ {
		waiting = append(waiting, netip.AddrFrom16([16]byte{0x20, 1, 0xd, 0xb8, 0x12, 0x34, 0x12, 0x34, 0x12, 0x34, 0x12, 0x34, 0x12, 0x34, byte(i >> 8), byte(i)}))
	}
	r.tally = func(users, calls int) (*sockets.Talks, bool, func()) {
		if len(waiting) == 0 {
			return nil, false, func() {}
		}
		l := waiting
		if len(l) > users {
			l = l[:users]
		}
		return &sockets.Talks{Users: []sockets.PortUsers{{Port: 1433, From: l}}}, len(l) < len(waiting), func() { waiting = waiting[len(l):] }
	}
	n := 0
	r.answer = func(at time.Duration) (int, int) {
		switch n++; {
		case n == 3:
			return notSent, 0
		case at > 3*time.Minute:
			return sent, 0
		}
		return sent, 60
	}
	want := []string{"0s 514/udp 0", "1m0s 514/udp 0 256 users", "1m0s 514/udp -1 256 users", "1m15s 514/udp 0 256 users", "1m15s 514/udp 0 256 users", "1m15s 514/udp 0 132 users",
		"2m15s 514/udp 0", "3m15s 514/udp 0"}
	if rc := r.loop(); rc != sent || fmt.Sprint(r.said) != strings.ReplaceAll(fmt.Sprint(want), "-1", fmt.Sprint(notSent)) {
		t.Fatalf("%d %q", rc, r.said)
	}
}

// Where the manager waits for programs that ran at somebody's desktop, the new system says
// which of them run and how many people are signed in: when it is asked, and at once when
// that changes.
func TestLookSaysWhichProgramsOfADesktopRun(t *testing.T) {
	r := newLookRig(t)
	r.wants = `["control","scale"]`
	start := r.clock
	r.desk = func(want []string) *deskWord {
		if fmt.Sprint(want) != "[control scale]" {
			t.Fatalf("asked for %q", want)
		}
		w := &deskWord{Runs: []string{}}
		if at := r.clock.Sub(start); at >= 4*time.Minute {
			w.People = 1
			if at >= 6*time.Minute {
				w.Runs = want
			}
		}
		return w
	}
	r.answer = func(at time.Duration) (int, int) {
		if at > 6*time.Minute {
			return sent, 0
		}
		return sent, 300
	}
	want := []string{"0s 514/udp 0", "15s 514/udp 0 0 signed in, [] run", "4m0s 514/udp 0 1 signed in, [] run", "6m30s 514/udp 0 1 signed in, [control scale] run"}
	if rc := r.loop(); rc != sent || !reflect.DeepEqual(r.said, want) {
		t.Fatalf("%d %q\nwant %q", rc, r.said, want)
	}
}

// The new system says which ports it has open until the manager has what it wants to
// know: at once, when something changed, and when the manager asked for it.
func TestLookSaysWhichPortsAreOpen(t *testing.T) {
	r := newLookRig(t)
	if rc := r.loop(); rc != sent || !reflect.DeepEqual(r.said, []string{"0s 514/udp 0"}) {
		t.Fatalf("all is there: %d %q", rc, r.said)
	}
	if rc := r.loop(); rc != sent || len(r.said) != 1 {
		t.Fatalf("the call at the end of the script: %d %q", rc, r.said)
	}

	// The service starts 100 seconds after the system.
	r = newLookRig(t)
	r.open = func(at time.Duration) int {
		if at < 100*time.Second {
			return 161
		}
		return 514
	}
	r.answer = func(at time.Duration) (int, int) {
		if at < 100*time.Second {
			return sent, 60
		}
		return sent, 0
	}
	if rc := r.loop(); rc != sent || !reflect.DeepEqual(r.said, []string{"0s 161/udp 0", "1m0s 161/udp 0", "1m45s 514/udp 0"}) {
		t.Fatalf("a service that comes later: %d %q", rc, r.said)
	}

	r = newLookRig(t)
	r.answer = func(time.Duration) (int, int) { return refused, 0 }
	if rc := r.loop(); rc != refused || len(r.said) != 1 {
		t.Fatalf("refused: %d %q", rc, r.said)
	}
}

// The first try can come before the cards have their addresses.
func TestLookWaitsForTheNetwork(t *testing.T) {
	r := newLookRig(t)
	start := r.clock
	up := func() bool { return r.clock.Sub(start) >= 20*time.Minute }
	r.net = func() string { return fmt.Sprint(up()) }
	r.answer = func(time.Duration) (int, int) {
		if up() {
			return sent, 0
		}
		return notSent, 0
	}
	if rc := r.loop(); rc != sent || len(r.said) > 10 || r.clock.Sub(start) > 20*time.Minute+10*time.Second {
		t.Fatalf("%d after %s: %q", rc, r.clock.Sub(start), r.said)
	}
}

// It ends by itself: a day after the manager was last reached, and after four days
// whatever the manager says, also over a restart of the system.
func TestLookEnds(t *testing.T) {
	r := newLookRig(t)
	start := r.clock
	r.answer = func(time.Duration) (int, int) { return notSent, 0 }
	if rc := r.loop(); rc != notSent || len(r.said) > 300 || r.clock.Sub(start) > lookAway+lookRare {
		t.Fatalf("nobody there: %d after %s, %d tries", rc, r.clock.Sub(start), len(r.said))
	}

	r = newLookRig(t)
	r.answer = func(time.Duration) (int, int) { return sent, 3600 }
	keepWaited(filepath.Join(r.dir, "look.waited"), lookFor-2*time.Hour)
	if rc := r.loop(); rc != sent || r.clock.Sub(start) > 2*time.Hour+lookRare || len(r.said) != 2 {
		t.Fatalf("a manager that always asks: %d after %s: %q", rc, r.clock.Sub(start), r.said)
	}

	// Where a reading takes long there are few.
	r = newLookRig(t)
	r.took = 200 * time.Millisecond
	r.answer = func(at time.Duration) (int, int) {
		if at > time.Hour {
			return sent, 0
		}
		return sent, 60
	}
	if r.loop(); r.reads > 20 {
		t.Fatalf("%d readings of 0.2 s in an hour", r.reads)
	}
}

// Two calls of one script: the second waits for the first.
func TestLookAlone(t *testing.T) {
	f := filepath.Join(t.TempDir(), "look.lock")
	over, busy := alone(f)
	if busy {
		t.Fatal("nobody has it")
	}
	if _, busy := alone(f); !busy {
		t.Fatal("two at once")
	}
	over()
	over, busy = alone(f)
	if busy {
		t.Fatal("the first one has ended")
	}
	over()
	if _, busy := alone(filepath.Join(t.TempDir(), "gone", "look.lock")); busy {
		t.Fatal("a file that cannot be made is waited for")
	}
}

// Its lines go to the end of the log, beside those of the script.
func TestLookLog(t *testing.T) {
	r := newLookRig(t)
	f := filepath.Join(r.dir, "first-start.log")
	if err := os.WriteFile(f, []byte("installing\n"), 0644); err != nil {
		t.Fatal(err)
	}
	r.out = logFile(f)
	r.answer = func(at time.Duration) (int, int) {
		if at < time.Minute {
			return sent, 60
		}
		return sent, 0
	}
	r.loop()
	b, _ := os.ReadFile(f)
	if l := strings.Split(string(b), eol); !strings.HasPrefix(string(b), "installing\n") || len(l) < 3 || !strings.Contains(l[len(l)-2], "hcimig: open ports: the manager was told") {
		t.Fatalf("%q", b)
	}
}

// The ports of this very system, and the program behind them.
func TestPortReader(t *testing.T) {
	var r portReader
	for _, l := range r.open().TCP {
		if strings.Contains(l.By, "/") {
			t.Errorf("%+v", l)
		}
	}
}

// A Windows says with each report whether it is activated, and at once when that changes.
func TestANewWindowsSaysWhetherItIsActivated(t *testing.T) {
	r := newLookRig(t)
	r.bound = func(at time.Duration) *inventory.Activation {
		switch {
		case at < time.Minute:
			return &inventory.Activation{State: inventory.ActivationAsked}
		case at < 40*time.Minute:
			return &inventory.Activation{State: inventory.NotActivated, Why: "0xC004F00F"}
		}
		return &inventory.Activation{State: inventory.Activated}
	}
	r.answer = func(at time.Duration) (int, int) {
		switch {
		case at < time.Minute:
			return sent, 60
		case at < 40*time.Minute:
			return sent, 1800
		}
		return sent, 0
	}
	if rc := r.loop(); rc != sent {
		t.Fatal(rc)
	}
	want := []string{"0s 514/udp 0 asked", "1m0s 514/udp 0 not-activated 0xC004F00F", "31m0s 514/udp 0 not-activated 0xC004F00F", "41m0s 514/udp 0 activated"}
	if !reflect.DeepEqual(r.said, want) {
		t.Errorf("said %q", r.said)
	}
}

// Each report says which disks and volumes the system has, and one comes as soon as there is
// another: somebody brought a disk online. What would make a report too long is left out, and
// the rest gets through.
func TestTheNewSystemSaysWhichDrivesItHas(t *testing.T) {
	r, many := newLookRig(t), 1
	r.has = func(at time.Duration) *inventory.Drives {
		d := &inventory.Drives{Disks: 2}
		for i := 0; i < many; i++ {
			d.Here = append(d.Here, inventory.DiskVolume{At: fmt.Sprintf(`C:\Data\folder %032d\`, i)})
		}
		if at >= 20*time.Minute {
			d.Here = append(d.Here, inventory.DiskVolume{At: "D:", Size: 1 << 40})
		}
		return d
	}
	r.answer = func(at time.Duration) (int, int) {
		if at < 20*time.Minute {
			return sent, 3600
		}
		return sent, 0
	}
	r.loop()
	if got, want := strings.Join(r.said, "; "), "0s 514/udp 0 2 disks, 1 volumes; 20m0s 514/udp 0 2 disks, 2 volumes"; got != want {
		t.Errorf("said %s, want %s", got, want)
	}
	r, many = newLookRig(t), 2000
	r.has = func(time.Duration) *inventory.Drives {
		return &inventory.Drives{Offline: make([]inventory.OfflineDisk, many)}
	}
	r.loop()
	if got := strings.Join(r.said, "; "); got != "0s 514/udp 0" {
		t.Errorf("of a list that is too long: %s", got)
	}
}

// A disk that answers late does not hold up the rest, and the manager hears that it is asked.
func TestADiskThatAnswersLate(t *testing.T) {
	late := make(chan bool)
	w := drivesNow(func() *inventory.Drives { <-late; return &inventory.Drives{Disks: 3} })
	w.wait = time.Millisecond
	start := time.Unix(1000, 0)
	if d := w.now(start); d == nil || !d.Asked {
		t.Errorf("before the answer: %+v", d)
	}
	late <- true
	w.wait = time.Minute
	if d := w.now(start.Add(time.Second)); d == nil || d.Asked || d.Disks != 3 {
		t.Errorf("after it: %+v", d)
	}
}

// Its licence service is asked once in five minutes, and nothing waits long for it.
func TestTheLicenceServiceIsAskedSeldom(t *testing.T) {
	var asked int
	slow := make(chan bool, 1)
	w := windowsLicence(func() (inventory.Activation, bool) {
		asked++
		return inventory.Activation{State: inventory.Activated, Key: fmt.Sprint(asked)}, true
	})
	start, got := time.Unix(1000, 0), ""
	for m := 0; m <= 10; m++ {
		got += w.now(start.Add(time.Duration(m) * time.Minute)).Key
	}
	if got != "11111222223" {
		t.Errorf("answers %s", got)
	}
	w = windowsLicence(func() (inventory.Activation, bool) {
		<-slow
		return inventory.Activation{State: inventory.Activated}, true
	})
	w.wait = time.Millisecond
	if a := w.now(start); a.State != inventory.ActivationAsked {
		t.Errorf("while it does not answer: %+v", a)
	}
	slow <- true
	for i := 0; w.now(start).State != inventory.Activated; i++ {
		if time.Sleep(time.Millisecond); i > 5000 {
			t.Fatal("its answer was not taken")
		}
	}
	// A system that is no Windows, or one that does not say it: nothing is told of it.
	w = windowsLicence(func() (inventory.Activation, bool) { return inventory.Activation{}, false })
	if a := w.now(start); a != nil {
		t.Errorf("without an answer: %+v", a)
	}
}
