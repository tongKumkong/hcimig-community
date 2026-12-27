package manager

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
)

// TestMain: started by the manager as a reader (attachVM), this program
// notes its start and ends as HCIMIG_TEST_READER says.
func TestMain(mt *testing.M) {
	platAsked = false // platanswer_test.go
	if how := os.Getenv("HCIMIG_TEST_READER"); how != "" && os.Getenv(ReaderEnv) == "manager" {
		if f, err := os.OpenFile(os.Getenv("HCIMIG_TEST_STARTS"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			fmt.Fprintln(f, time.Now().UnixMilli())
			f.Close()
		}
		switch how {
		case "ends":
			fmt.Fprintln(os.Stderr, "vSphere https://192.0.2.10: connection refused")
			os.Exit(1)
		case "refused":
			fmt.Fprintln(os.Stderr, collector.RefusedMark+": Cannot complete login due to an incorrect user name or password.")
			os.Exit(1)
		case "gone":
			fmt.Fprintln(os.Stderr, collector.GoneMark+": it has no VM with the id vm-1")
			os.Exit(1)
		case "killed":
			p, _ := os.FindProcess(os.Getpid())
			p.Kill()
			time.Sleep(time.Minute)
		}
	}
	// No test of this package waits minutes for the word of a source: the
	// ones that are about that wait set it themselves.
	AgentWordWait = 2 * time.Second
	startAgain = []time.Duration{time.Millisecond}
	lookHolds = false
	os.Exit(mt.Run())
}

// letGo: a test that failed while it held a manager's lock leaves it
// locked, and everything that ends the test then waits for it until the
// suite's time is up. Registered last, it runs first: the lock is let go,
// and the test says at once why it failed.
func letGo(t *testing.T, m *Manager) {
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for i := 0; i < 100 && !m.mu.TryLock(); i++ {
			time.Sleep(10 * time.Millisecond)
		}
		m.mu.Unlock()
	})
}

// takesOrders: tookAt of a source in a test that fetches every order as it
// comes. The queue is left as it is, for the test to read.
var takesOrders = time.Now().Add(1000 * time.Hour)

// localReaderRig: a manager that reads vm-1 of a vCenter itself; its reader
// ends as how says.
func localReaderRig(t *testing.T, m *Manager, how string) (starts func() []int64) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "starts")
	t.Setenv("HCIMIG_TEST_READER", how)
	t.Setenv("HCIMIG_TEST_STARTS", f)
	min, max := readerPauseMin, readerPauseMax
	readerPauseMin, readerPauseMax = 50*time.Millisecond, 200*time.Millisecond
	m.mu.Lock()
	m.Conns["vc-lr"] = &Connection{Name: "vc-lr", Kind: "vsphere", URL: "https://192.0.2.10", User: "u", password: "p",
		Thumbprint: strings.Repeat("AA:", 19) + "AA", Local: []CollectorVM{{VM: "vm-1", Name: "web01"}}}
	m.mu.Unlock()
	t.Cleanup(func() {
		conns.mu.Lock()
		delete(conns.children, "vc-lr/vm-1")
		conns.mu.Unlock()
		time.Sleep(300 * time.Millisecond) // a start that was under way
		readerPauseMin, readerPauseMax = min, max
	})
	return func() (at []int64) {
		b, _ := os.ReadFile(f)
		for _, l := range strings.Fields(string(b)) {
			n, _ := strconv.ParseInt(l, 10, 64)
			at = append(at, n)
		}
		return at
	}
}

func startsReach(t *testing.T, starts func() []int64, n int) []int64 {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if at := starts(); len(at) >= n {
			return at
		}
	}
	t.Fatalf("started %d time(s), want %d", len(starts()), n)
	return nil
}

// A reader the manager runs itself that ends by itself is started again,
// after a pause that grows to a limit. Until 2026-12-24 its machine stayed
// offline until a person did something.
func TestTheManagersOwnReaderIsStartedAgain(t *testing.T) {
	m, _ := testManager(t)
	starts := localReaderRig(t, m, "ends")
	m.ResumeLocal("")
	at := startsReach(t, starts, 5)
	if first, later := at[1]-at[0], at[4]-at[3]; first < 50 || later < 200 {
		t.Errorf("the pauses do not grow: %v", at)
	}
	conns.mu.Lock()
	ch := conns.children["vc-lr/vm-1"]
	said := ch.err + ch.lastErr
	conns.mu.Unlock()
	if !strings.Contains(said, "connection refused") {
		t.Errorf("the connection's card does not say why it ended: %q", said)
	}
	// No longer read: not started again.
	m.mu.Lock()
	c := m.Conns["vc-lr"]
	m.mu.Unlock()
	if err := m.detachVM(c, "vm-1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	n := len(starts())
	time.Sleep(500 * time.Millisecond)
	if got := len(starts()); got != n {
		t.Errorf("a VM that is no longer read was read again: %d starts, then %d", n, got)
	}
}

// With a sign-in the platform refused, no reader tries again by itself (it
// would lock the account out); the connection says so. When the platform
// takes the sign-in again, the reader comes back.
func TestTheManagersOwnReaderLeavesARefusedSignInAlone(t *testing.T) {
	m, _ := testManager(t)
	starts := localReaderRig(t, m, "refused")
	m.ResumeLocal("")
	startsReach(t, starts, 1)
	refused := func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.Conns["vc-lr"].Refused != nil
	}
	for end := time.Now().Add(5 * time.Second); !refused() && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
	}
	if !refused() {
		t.Fatal("the connection does not say that its sign-in was refused")
	}
	time.Sleep(600 * time.Millisecond)
	if n := len(starts()); n != 1 {
		t.Fatalf("a refused sign-in was tried %d times", n)
	}
	m.signInResult("vc-lr", "p", nil)
	startsReach(t, starts, 2)
	// Refused with a password that was replaced while the reader started:
	// started again with the new one, and nothing is said of that one.
	for end := time.Now().Add(5 * time.Second); !refused() && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
	}
	conns.mu.Lock()
	ch := conns.children["vc-lr/vm-1"]
	conns.mu.Unlock()
	m.mu.Lock()
	m.Conns["vc-lr"].password, m.Conns["vc-lr"].Refused = "p2", nil
	m.mu.Unlock()
	m.readerEnded(ch, nil, collector.RefusedMark+": wrong password")
	startsReach(t, starts, 3)
}

// The platform does not have the VM any more: its reader is started again less and
// less often, up to once an hour. A copy that is to start does not wait for that.
func TestTheReaderOfAVMThatIsGoneIsLeftAlone(t *testing.T) {
	m, _ := testManager(t)
	starts := localReaderRig(t, m, "gone")
	m.ResumeLocal("")
	at := startsReach(t, starts, 6)
	if last := at[5] - at[4]; last < 800 {
		t.Fatalf("the fifth pause is %d ms, want 800: more than any other reader waits", last)
	}
	time.Sleep(250 * time.Millisecond) // readerPauseMax has passed; it waits 1600 ms
	src := &Node{ID: "n1", Kind: "agent", Name: "web01", Conn: "vc-lr", VMRef: "vm-1"}
	m.mu.Lock()
	started, off := m.readerBack(src)
	m.readerBack(src) // once
	said := m.ownReaderOff(src)
	m.mu.Unlock()
	if started+off != "" || !strings.Contains(said, "starts it again by itself") {
		t.Errorf("%q %q %q", started, off, said)
	}
	at = startsReach(t, starts, 7)
	if g := at[6] - at[5]; g > 1500 {
		t.Errorf("a copy that was to start waited %d ms", g)
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(starts()); n != 7 {
		t.Errorf("%d starts, want 7", n)
	}
}

// A reader that was killed says so, and so does the copy it ran, which said
// only that the connection was lost.
func TestAKilledReaderIsNamed(t *testing.T) {
	m, j, src, _ := retryRig(t)
	starts := localReaderRig(t, m, "killed")
	m.ResumeLocal("")
	startsReach(t, starts, 2)
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Conn, src.VMRef = "vc-lr", "vm-1"
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	m.readerEnrolled(src, "192.0.2.77", false)
	if !strings.Contains(j.Detail, collector.KilledWords) || j.RetryAt == nil {
		t.Fatalf("retry at %v: %s", j.RetryAt, j.Detail)
	}
}
