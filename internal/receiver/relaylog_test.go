package receiver

import (
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// A relay that cannot be reached is a debug line per try and one warning
// (with the port to open) once it has lasted relayWarnAfter, not a line per
// try at info.
func TestRelayOutOfReachWarnsOnce(t *testing.T) {
	old := relayWarnAfter
	relayWarnAfter = 0
	t.Cleanup(func() { relayWarnAfter = old })
	tl := trace.New(trace.Options{Node: "vm1", Role: "receiver", Stderr: io.Discard})
	tries := make(chan struct{}, 10)
	s := &Server{Job: "job1", Token: "tok-0123456789", Trace: tl,
		Dial: func(string, time.Duration) (net.Conn, string, error) {
			select {
			case tries <- struct{}{}:
			default:
			}
			return nil, "", errors.New("connection refused")
		}}
	go s.Relay("192.0.2.10:7443")
	<-tries
	<-tries // a second try: still one warning
	time.Sleep(50 * time.Millisecond)
	warns, debug := 0, 0
	for _, e := range tl.Recent(100) {
		switch {
		case e.Level == trace.Warn && e.Step == "relay":
			warns++
			if !strings.Contains(e.Msg, "TCP port 7443") || e.Job != "job1" {
				t.Errorf("warning without the port or the job: %+v", e)
			}
		case e.Level == trace.Debug && e.Step == "relay":
			debug++
		case e.Level != trace.Debug:
			t.Errorf("unexpected line: %s %s", e.Level, e.Msg)
		}
	}
	if warns != 1 || debug < 2 {
		t.Fatalf("%d warnings and %d debug lines, want 1 and at least 2", warns, debug)
	}
}
