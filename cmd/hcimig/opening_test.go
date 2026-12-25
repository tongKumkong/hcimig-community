package main

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// A source whose opening takes long says what it waits for, each time anew, and
// nothing of it stays when it is open. One that opens soon says nothing.
func TestOpeningSaysWhatItWaitsFor(t *testing.T) {
	was, again := openingLong, openingAgain
	defer func() { openingLong, openingAgain = was, again }()
	openingLong, openingAgain = 10*time.Millisecond, 10*time.Millisecond
	src, got := &passSource{}, make(chan transfer.Progress, 1000)
	done := tellOpening(src, func(p transfer.Progress) { got <- p })
	for _, what := range []string{"SCP to switch changed-block tracking on", "SCP to take the snapshot"} {
		src.opening.Store(what)
		for {
			p := <-got
			if p.Phase != "opening" || !strings.HasPrefix(p.Opening, "waiting for SCP to ") || !strings.HasSuffix(p.Opening, " so far)") {
				t.Fatalf("said %+v", p)
			}
			if strings.HasPrefix(p.Opening, "waiting for "+what+" (") {
				break
			}
		}
	}
	done()
	var last transfer.Progress
	for len(got) > 0 {
		last = <-got
	}
	if last.Phase != "opening" || last.Opening != "" {
		t.Errorf("when it was open: %+v", last)
	}

	openingLong = time.Hour
	done = tellOpening(src, func(p transfer.Progress) { got <- p })
	src.opening.Store("SCP to take the snapshot")
	if done(); len(got) != 0 {
		t.Errorf("a quick opening said %+v", <-got)
	}
	tellOpening(src, nil)() // a copy by hand, without a manager
}
