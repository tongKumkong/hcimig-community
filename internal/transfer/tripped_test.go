package transfer

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
)

// The watch (a datastore short of space) trips between two disks, when
// there is no disk for it to end: the next one is not begun. It was read to
// its end, and the copy called good.
func TestAWatchThatTripsBetweenDisksEndsTheCopy(t *testing.T) {
	s := &sender{}
	short := errors.New("the datastore is short of space")
	s.tripped.Store(&short)
	s.fail(short)
	if err := s.sendDisk(&sendDisk{idx: 1}); !errors.Is(err, short) {
		t.Fatalf("the next disk was begun: %v", err)
	}
}

// The connection breaks in the moment in which a watch ends the copy: two
// errors of different types were stored at once, and the program that reads
// the source died of it.
func TestTwoErrorsAtOnce(t *testing.T) {
	for i := 0; i < 3000; i++ {
		s, start := &sender{}, make(chan struct{})
		var wg sync.WaitGroup
		for _, err := range []error{errors.New("short of space"), &net.OpError{Op: "read", Err: net.ErrClosed}, fmt.Errorf("receiver: %w", net.ErrClosed)} {
			wg.Add(1)
			go func(err error) { defer wg.Done(); <-start; s.fail(err) }(err)
		}
		close(start)
		if wg.Wait(); s.over() == nil {
			t.Fatal("no error is kept")
		}
	}
}
