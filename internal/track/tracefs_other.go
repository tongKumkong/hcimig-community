//go:build !linux

package track

import "errors"

// Start: the block trace events are a Linux matter.
func Start(cfg Config) (*Tracker, error) {
	return nil, errors.New("write tracking needs Linux")
}

// StopLeftover: nothing to stop on this system.
func StopLeftover(Config) (bool, error) { return false, nil }
