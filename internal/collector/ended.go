package collector

import (
	"errors"
	"os/exec"
	"strings"
	"syscall"
)

// KilledWords begin what is said of a reader the system killed.
const KilledWords = "the reader was stopped by the system, as a rule because the machine it runs on is out of memory"

// EndWords says how a reader's process ended: err is what waiting for it
// gave, last the last line it wrote.
func EndWords(err error, last string) string {
	msg := "the reader ended by itself"
	if err != nil {
		msg = err.Error()
	}
	var x *exec.ExitError
	if errors.As(err, &x) {
		if ws, ok := x.Sys().(syscall.WaitStatus); ok && ws.Signaled() && ws.Signal() == syscall.SIGKILL {
			msg = KilledWords
		}
	}
	if last = strings.TrimSpace(last); last != "" {
		msg += ": " + last
	}
	return msg
}
