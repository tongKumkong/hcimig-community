package main

import (
	"testing"

	"hcimig/internal/platform"
)

// The manager is told how the disks came from the platform, with this reader's own address
// on that way; a reader that cannot read in the clear says nothing.
func TestTheReaderSaysHowTheDisksCame(t *testing.T) {
	ps := &passSource{}
	if w := ps.wayReport(); w != nil {
		t.Errorf("nothing was opened: %+v", w)
	}
	ps.way = func() platform.Way {
		return platform.Way{How: platform.WayNBD, Clear: true, From: "127.0.0.1, 192.0.2.7"}
	}
	if w := ps.wayReport(); w == nil || *w != (platform.Way{How: "NBD", Clear: true, From: "127.0.0.1, 192.0.2.7", To: "127.0.0.1"}) {
		t.Errorf("%+v", w)
	}
	ps.way = func() platform.Way { return platform.Way{How: platform.WayHTTPS} }
	if w := ps.wayReport(); w == nil || *w != (platform.Way{How: "HTTPS"}) {
		t.Errorf("%+v", w)
	}
}
