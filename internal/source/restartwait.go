package source

import "time"

// restartWait: since when a system that started at start has been waiting for
// the restart that marks ask for: the earliest of them (inventory's
// RestartWaitSince). A mark from before the start does not count: the restart
// it asked for has been, and what is left of it (an update that could not be
// finished) is not finished by another one. start zero: not known, every mark
// counts.
func restartWait(marks []time.Time, start time.Time) *time.Time {
	var since *time.Time
	for _, t := range marks {
		if t := t.UTC().Truncate(time.Second); t.After(start) && (since == nil || t.Before(*since)) {
			since = &t
		}
	}
	return since
}
