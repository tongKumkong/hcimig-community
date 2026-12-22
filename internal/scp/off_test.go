package scp

import "testing"

// Only "stopped" is off: a source taken as off while it starts, or while
// SCP backs it up, would get its new VM started beside it.
func TestOffIsOnlyStopped(t *testing.T) {
	for _, s := range []string{"running", "run_backup", "starting", "stoping", "backup", "snapshotting", "migrate", "suspend", "paused_io_error", "alert", "resetting", "a word of tomorrow", ""} {
		if (Server{Status: s}).Off() {
			t.Errorf("%q was taken as off", s)
		}
	}
	if !(Server{Status: "stopped"}).Off() || !(Server{Status: "Stopped"}).Off() || !(Server{PowerState: "off"}).Off() {
		t.Error("a VM that is off was not taken as off")
	}
}
