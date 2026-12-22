package transfer

import (
	"errors"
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
