//go:build !linux

package main

import (
	"errors"
	"time"
)

// setSystemClock: hcimig's appliances run Linux; elsewhere it is not set.
func setSystemClock(time.Time) error {
	return errors.New("setting the clock is only done on hcimig's own appliances (Linux)")
}
