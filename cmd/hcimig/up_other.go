//go:build !linux && !windows

package main

import "time"

// upFor: not known here.
func upFor() time.Duration { return 0 }
