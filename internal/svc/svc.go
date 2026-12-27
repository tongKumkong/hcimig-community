// Package svc looks at services of the system it runs in, and starts them, for the
// program with which a new VM reports (cmd/hcimig-report). It asks Windows' service
// control manager, or systemd.
package svc

import (
	"fmt"
	"time"
)

// State is what the system says of one service.
type State struct {
	// Up: it runs. New: for less than a minute: one that ends again and again is
	// started again by its system each time. Waits: it is starting, or in line for it.
	Up, New, Waits bool
	// Auto: it starts with the system. Gone: it cannot be started: it was switched
	// off, or is not there.
	Auto, Gone bool
	// Error: what the system says went wrong with one that is not up; "": nothing did,
	// it ended by itself.
	Error string
}

const steady = time.Minute

// winEnded reads Windows' numbers of a service that does not run: how it ended, or that
// its turn has not come.
func winEnded(code, own uint32, auto bool) (failed string, waits bool) {
	const neverStarted, itsOwn = 1077, 1066
	switch code {
	case 0:
		return "", false
	case neverStarted: // since Windows was started
		return "", auto
	case itsOwn:
		return fmt.Sprintf("error %d, %d", code, own), false
	}
	return fmt.Sprintf("error %d", code), false
}
