//go:build !linux && !windows

package source

import "time"

// UpFor: not known here.
func UpFor() time.Duration { return 0 }
