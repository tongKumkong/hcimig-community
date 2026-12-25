package manager

import (
	"io"
	"testing"
	"time"
)

// The copy before a cutover is stopped, or the machine is paused, and the
// manager is started anew before the source has said that it ended the copy. It
// does not begin again by itself, nor does the cutover follow; and the source,
// which may not have had the order, is told once more.
func TestAStopOutlivesAManagersRestart(t *testing.T) {
	old := restartResumeAfter
	restartResumeAfter = time.Millisecond
	defer func() { restartResumeAfter = old }()
	for _, action := range []string{"stop", "pause"} {
		t.Run(action, func(t *testing.T) {
			m, j, _ := lateRig(t)
			m.mu.Lock()
			m.cutoverPlanTick()
			before := j.State == "syncing" && j.ThenCutover
			m.mu.Unlock()
			if err := m.Action("j1", action, ""); err != nil || !before {
				t.Fatalf("not the case that is meant: %v, %s", err, j.State)
			}
			m.Close()
			m, err := New(Config{DataDir: m.cfg.DataDir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			m.mu.Lock()
			j, src := m.Jobs["j1"], m.Nodes["s"]
			src.LastSeen, m.Nodes["r"].LastSeen = time.Now(), time.Now()
			told := len(src.queue) == 1 && src.queue[0].Cmd == "abort" && src.queue[0].Pass == j.PassNo
			m.mu.Unlock()
			time.Sleep(5 * time.Millisecond)
			m.schedulerTick()
			m.mu.Lock()
			defer m.mu.Unlock()
			if j.State != "synced" || j.ThenCutover || j.RetryAt != nil || !told || j.Paused != (action == "pause") {
				t.Fatalf("%s %q, the cutover follows: %v, tried again at %v; told: %v, paused: %v", j.State, j.Detail, j.ThenCutover, j.RetryAt, told, j.Paused)
			}
		})
	}
}
