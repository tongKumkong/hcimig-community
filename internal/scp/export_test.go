package scp

import "time"

// TaskUnread sets for how long a task is asked for that SCP does not show, for a
// test of another package.
func TaskUnread(d time.Duration) (back func()) {
	was := taskUnreadForTest
	taskUnreadForTest = d
	return func() { taskUnreadForTest = was }
}
