package main

import (
	"fmt"
	"os"

	"hcimig/internal/trace"
)

// moveOldSpool moves the log spool that the service of an earlier version
// kept in old (agentFlags.oldSpoolDir) into spool, before spool is opened,
// so the log events the manager has not received yet go on to it. A folder
// old that is not private to this user (another user made /tmp/hcimig
// before the service did) is left as it is, and its events are not sent:
// nothing in it is read or followed. It returns what records the outcome
// once the log is started.
func moveOldSpool(old, spool string) func() {
	if old == "" || spool == "" || old == spool {
		return func() {}
	}
	if _, err := os.Lstat(old); err != nil {
		return func() {}
	}
	n, err := trace.AdoptSpool(old, spool)
	return func() {
		f := trace.F{"dir": old, "new_dir": spool}
		if err != nil {
			tl().Event(trace.Warn, "log.spool", fmt.Sprintf("the log spool an earlier version of hcimig kept in %s was left as it is, and the log events waiting in it are not sent: %v", old, err), f)
			return
		}
		f["pending"] = n
		tl().Event(trace.Info, "log.spool", fmt.Sprintf("the log spool moved from %s to %s, with %d log events the manager has not received yet", old, spool, n), f)
	}
}
