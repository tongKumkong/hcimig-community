package source

// RecordSession names the record of writes this process holds in its memory:
// the session its trackers' tokens name ("": none, or it has ended). The
// manager compares it with the one the last copy left (manager,
// agentrecord.go). It never waits for a tracker that is being started.
func RecordSession() string {
	if t := trackerNow.Load(); t != nil {
		return t.Session()
	}
	return ""
}
