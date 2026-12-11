package main

import (
	"bytes"
	"strings"
	"sync"
	"testing"

	"hcimig/internal/platform"
)

// The Hyper-V host agent printed "Untested: ..." at every start and install
// although its route is tested (the lab, newest build). It says it only
// while the route is marked untested.
func TestHypervHostStartSaysUntestedOnlyForAnUntestedRoute(t *testing.T) {
	var out bytes.Buffer
	was := announceOut
	announceOut = &out
	defer func() { announceOut = was }()
	announceOnce = sync.Once{}
	defer func() { announceOnce = sync.Once{} }()

	hypervHostStarts()
	if strings.Contains(out.String(), "Untested") {
		t.Fatalf("a tested route printed: %q", out.String())
	}
	// Set back to untested: said.
	var i int
	for i = range platform.Routes {
		if platform.Routes[i].ID == "hyperv" {
			break
		}
	}
	sup := platform.Routes[i].Support
	platform.Routes[i].Support = platform.Untested
	defer func() { platform.Routes[i].Support = sup }()
	hypervHostStarts()
	if !strings.Contains(out.String(), platform.UntestedNote) {
		t.Fatalf("an untested route said nothing: %q", out.String())
	}
}
