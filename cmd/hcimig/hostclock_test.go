package main

import (
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
	"hcimig/internal/vmware"
)

// The manager hears both times of a first copy that did not begin for them,
// and nothing of the kind for any other end of a copy.
func TestTheReportOfAWrongHostClock(t *testing.T) {
	own := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	err := &vmware.ClockError{VM: "db01", Clock: vmware.HostClock{Host: "esx07.example", Says: own.Add(-time.Hour), Own: own}}
	h := wrongClock(fmt.Errorf("db01: %w", err))
	if h == nil || h.Host != "esx07.example" || !h.HostTime.Equal(own.Add(-time.Hour)) || !h.OurTime.Equal(own) || h.AcceptedAt != nil {
		t.Errorf("%+v", h)
	}
	if h := wrongClock(errors.New("the VM is gone")); h != nil {
		t.Errorf("another end: %+v", h)
	}
}

// The manager's order says whether a person is asked, and what one copy found
// is not the next one's.
func TestTheReaderAsksAboutTheClockWhenToldTo(t *testing.T) {
	vm, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	src := &passSource{name: "db01", platform: "vmware"}
	src.open = func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		if src.askClock {
			src.hostClock = &manager.HostClock{Host: "esx07.example"}
		}
		return nil, nil, nil, errors.New("opened")
	}
	for _, ask := range []bool{true, false} {
		managedPass(&mgrClient{clock: newNodeClock(false)}, &agentFlags{}, src,
			manager.Command{Job: "j1", Pass: 3, Token: "t", Targets: []string{vm.Addr().String()}, Options: map[string]string{}, AskClock: ask}, newPassCtl("j1", 3))
		if (src.hostClock != nil) != ask {
			t.Errorf("told to ask %v: %+v", ask, src.hostClock)
		}
	}
}
