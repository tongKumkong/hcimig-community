//go:build !windows

package source

import "time"

// localRestartWait: updates that are finished by a restart are Windows'.
func localRestartWait() *time.Time { return nil }
