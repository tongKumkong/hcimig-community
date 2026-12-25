package vmware

import (
	"testing"
	"time"
)

// A guest in the middle of its shutdown is not powered off because vCenter did
// not answer (it restarts, the line breaks), and neither is one that was never
// asked for that reason.
func TestShutdownWhileVCenterIsAway(t *testing.T) {
	const down = 30 * time.Millisecond
	for _, tc := range []struct {
		name   string
		onCall func(method string, nth int) string
		guest  time.Duration // its time; 0: a minute
		cuts   int           // power-offs
		on     bool          // the VM runs on, and that is said
	}{
		{name: "the answer to the order is lost", onCall: func(m string, n int) string {
			if m == "ShutdownGuest" && n == 1 {
				return "lost"
			}
			return ""
		}},
		{name: "its Tools have ended when the order is given again", onCall: func(m string, n int) string {
			switch {
			case m == "ShutdownGuest" && n == 1:
				return "lost"
			case m == "ShutdownGuest":
				return "ToolsUnavailable"
			}
			return ""
		}},
		{name: "the order did not get there", onCall: func(m string, n int) string {
			if m == "ShutdownGuest" && n <= 2 {
				return "503"
			}
			return ""
		}},
		{name: "the host was lost over the order", onCall: func(m string, n int) string {
			if m == "ShutdownGuest" && n == 1 {
				return "HostCommunication"
			}
			return ""
		}},
		{name: "a backup's task holds the VM", onCall: func(m string, n int) string {
			if m == "ShutdownGuest" && n <= 3 {
				return "TaskInProgress"
			}
			return ""
		}},
		{name: "vCenter does not say whether it runs", onCall: func(m string, n int) string {
			if m == "RetrievePropertiesEx" && n <= 9 {
				return "503"
			}
			return ""
		}},
		{name: "vCenter comes back after the guest's time", guest: 20 * time.Millisecond, on: true, onCall: func() func(string, int) string {
			var first time.Time
			return func(m string, n int) string {
				if first.IsZero() {
					first = time.Now()
				}
				if time.Since(first) < 400*time.Millisecond {
					return "503"
				}
				return ""
			}
		}()},
		{name: "no Tools", cuts: 1, onCall: func(m string, n int) string {
			if m == "ShutdownGuest" {
				return "ToolsUnavailable"
			}
			return ""
		}},
		{name: "the answer to the power-off is lost", cuts: 1, onCall: func(m string, n int) string {
			switch m {
			case "ShutdownGuest":
				return "ToolsUnavailable"
			case "PowerOffVM_Task":
				return "lost"
			}
			return ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.webVM("vm-1", "poweredOn")
			c := connect(t, f)
			guest := tc.guest
			if guest == 0 {
				guest = time.Minute
			}
			f.mu.Lock()
			f.calls, f.onCall, f.downAfter = map[string]int{}, tc.onCall, down
			f.mu.Unlock()
			err := c.Shutdown("vm-1", guest, time.Minute)
			f.mu.Lock()
			f.onCall = nil
			f.mu.Unlock()
			if (err != nil) != tc.on {
				t.Fatalf("the shutdown said %v", err)
			}
			if n := f.count("PowerOffVM_Task"); n != tc.cuts {
				t.Fatalf("the VM was powered off %d times, want %d", n, tc.cuts)
			}
			if st, err := c.PowerState("vm-1"); err != nil || (st == "poweredOn") != tc.on {
				t.Fatalf("the VM is %s (%v)", st, err)
			}
		})
	}
}

// The answer to the order that takes a source off the network is lost: taken
// for failed, its cards would stay disconnected when the cutover does not
// happen. A refusal is said at once.
func TestCardsAreSetThoughTheAnswerIsLost(t *testing.T) {
	for _, tc := range []struct {
		name   string
		how    []string // what becomes of the first calls
		orders int
		fails  bool
	}{
		{"lost", []string{"lost"}, 2, false},
		{"the first order is still at work, or a backup's task", []string{"lost", "TaskInProgress"}, 3, false},
		{"vCenter is away", []string{"503", "503"}, 3, false},
		{"refused", []string{"NoPermission"}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.webVM("vm-1", "poweredOn")
			c := connect(t, f)
			f.mu.Lock()
			f.calls = map[string]int{}
			f.onCall = func(m string, n int) string {
				if m == "ReconfigVM_Task" && n <= len(tc.how) {
					return tc.how[n-1]
				}
				return ""
			}
			f.mu.Unlock()
			was, err := c.DisconnectNICs("vm-1", time.Minute)
			if (err != nil) != tc.fails || !tc.fails && len(was) != 2 {
				t.Fatalf("cards %+v, %v", was, err)
			}
			if n := f.count("ReconfigVM_Task"); n != tc.orders {
				t.Fatalf("ordered %d times, want %d", n, tc.orders)
			}
		})
	}
}
