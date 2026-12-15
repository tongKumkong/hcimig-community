package receiver

import (
	"net"
	"strings"
	"testing"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/transfer"
)

// A source that calls before the manager has told the new VM its job waits
// for it; a new VM with another job refuses at once, one without any after
// a while.
func TestSenderMayComeBeforeTheAssignment(t *testing.T) {
	old := assignWait
	assignWait = 400 * time.Millisecond
	defer func() { assignWait = old }()
	call := func(s *Server, job string) error {
		a, b := net.Pipe()
		defer a.Close()
		go s.handle(b, "fp")
		return proto.ClientHandshake(proto.NewConn(a), proto.RoleSender, job, "token", "fp")
	}
	s := &Server{R: &transfer.Receiver{}}
	go func() { time.Sleep(100 * time.Millisecond); s.SetJob("j1", "token", "") }()
	if err := call(s, "j1"); err != nil {
		t.Fatalf("the source came 100 ms early: %v", err)
	}
	start := time.Now()
	if err := call(s, "j2"); err == nil || !strings.Contains(err.Error(), "unknown job") || time.Since(start) > 300*time.Millisecond {
		t.Fatalf("another job: %v after %v", err, time.Since(start))
	}
	if err := call(&Server{R: &transfer.Receiver{}}, "j1"); err == nil || !strings.Contains(err.Error(), "unknown job") {
		t.Fatalf("never assigned: %v", err)
	}
}
