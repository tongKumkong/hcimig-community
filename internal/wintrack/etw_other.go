//go:build !windows || !(amd64 || arm64)

package wintrack

import "errors"

// Start is only available on 64-bit Windows.
func Start(cfg Config) (*Tracker, error) {
	return nil, errors.New("write tracking through the Windows disk trace is not available on this system (64-bit Windows only)")
}

// StopLeftover: nothing to stop on this system.
func StopLeftover() {}
