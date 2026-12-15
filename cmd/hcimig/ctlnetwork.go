package main

import "time"

// confirmNetwork confirms a change of the manager's own network through the
// first of its addresses that answers, and returns that address. All are
// asked at the same time, each for a few seconds only: a manager behind a
// NAT has an inside address this machine cannot reach, and waiting a whole
// minute for it used up the minute the manager waits before it takes the
// change back (a tenant's manager on the lab, 2026-12-14). window: how long
// to go on asking, less than that minute.
func confirmNetwork(bases []string, window, pause time.Duration, confirm func(base string, limit time.Duration) error) (string, error) {
	type answer struct {
		base string
		err  error
	}
	end := time.Now().Add(window)
	var last error
	for {
		ch := make(chan answer, len(bases))
		for _, b := range bases {
			go func(b string) { ch <- answer{b, confirm(b, 8*time.Second)} }(b)
		}
		for range bases {
			a := <-ch
			if a.err == nil {
				return a.base, nil
			}
			last = a.err
		}
		if time.Now().Add(pause).After(end) {
			return "", last
		}
		time.Sleep(pause)
	}
}
