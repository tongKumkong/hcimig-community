package main

import (
	"strings"
	"testing"
	"time"
)

// H2, the lab 2026-12-11: a copy ordered while the previous pass still
// released its Hyper-V checkpoint was answered only "still busy". The
// answer says with what and since when.
func TestBusySaysWithWhatAndSinceWhen(t *testing.T) {
	since := time.Now().Add(-90 * time.Second)
	if w := busyWhat(since); !strings.Contains(w, "that copy runs since "+since.UTC().Format("15:04:05")+" UTC") {
		t.Fatalf("running: %q", w)
	}
	releasing(true)
	defer releasing(false)
	if w := busyWhat(since); !strings.Contains(w, "it is releasing the previous copy's snapshot or checkpoint, since") || !strings.Contains(w, "Hyper-V") {
		t.Fatalf("releasing: %q", w)
	}
}
