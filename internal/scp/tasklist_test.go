package scp

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// Each order of SCP is a task of 12 to 14 s, and whoever gave it asks for it every two seconds.
// Orders that wait at the same time ask together: one list of SCP's newest tasks for all of
// them. An order alone asks for its own, and so does one that the list does not help.
func TestOrdersThatWaitAtTheSameTimeShareTheListOfTasks(t *testing.T) {
	const poll, one, long = 10 * time.Millisecond, 4 * time.Millisecond, 200 * time.Millisecond
	for _, c := range []struct {
		what         string
		orders       int
		fails        bool // the first one ends as failed
		list         func(ids []string) []string
		slow         time.Duration // so long the list takes
		lists, looks int           // the most of each
	}{
		{"one order alone", 1, false, func(ids []string) []string { return ids }, 0, 0, 25},
		{"ten orders", 10, false, func(ids []string) []string { return ids }, 0, 30, 10}, // those that are last to end may ask alone
		{"one of ten fails", 10, true, func(ids []string) []string { return ids }, 0, 30, 11},
		{"others gave 100 orders since", 10, false, func([]string) []string { return []string{"another"} }, 0, 10, 250},
		{"the list fails", 10, false, nil, 0, 1, 250},
		{"the list takes far too long", 10, false, func(ids []string) []string { return ids }, 60 * time.Millisecond, 3, 250},
	} {
		// alone: the list took too long twice in a row, as it may on a busy machine as well, and the
		// orders asked for their own from then on.
		count := func() (lists, looks int, alone bool) {
			f := newFakeSCP(t)
			f.taskTakes = one
			cfg := f.config()
			cfg.PollEvery = poll
			cl, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			until := time.Now().Add(long)
			ids := []string{}
			f.tasks["another"] = &fakeTask{status: "finish"}
			for i := 0; i < c.orders; i++ {
				id := fmt.Sprintf("order-%d", i)
				ids = append(ids, id)
				f.tasks[id] = &fakeTask{status: "finish", desc: "done " + id, until: until}
			}
			if c.fails {
				f.tasks["order-0"].status = "failure"
			}
			if c.list != nil {
				f.taskList = func() []string { time.Sleep(c.slow); return c.list(ids) }
			}
			if _, err := cl.Wait(ctx(t), "another"); err != nil { // how long SCP takes for one is known
				t.Fatal(err)
			}
			before := len(f.callsMatching(""))
			var all sync.WaitGroup
			for _, id := range ids {
				all.Add(1)
				go func(id string) {
					defer all.Done()
					said, err := cl.Wait(ctx(t), id)
					if te := (*TaskError)(nil); c.fails && id == "order-0" {
						if !errors.As(err, &te) || te.Description != "done order-0" { // its reason is that of the task itself
							t.Errorf("%s: %s: %v", c.what, id, err)
						}
					} else if err != nil || said == "" {
						t.Errorf("%s: %s: %q %v", c.what, id, said, err)
					}
					if early := time.Until(until); early > 0 {
						t.Errorf("%s: %s ended %v before its task", c.what, id, early)
					}
				}(id)
			}
			all.Wait()
			for _, call := range f.callsMatching("")[before:] {
				switch {
				case strings.HasPrefix(call, "GET /janus/20180725/tasks/"):
					looks++
				case strings.HasPrefix(call, "GET /janus/20180725/tasks"):
					lists++
				}
			}
			return lists, looks, cl.noTasks.Load() != 0
		}
		lists, looks, alone := count()
		for n := 0; n < 10 && alone && c.list != nil && c.slow == 0; n++ {
			lists, looks, alone = count()
		}
		if lists > c.lists || looks > c.looks || lists+looks == 0 {
			t.Errorf("%s: %d lists and %d looks at single tasks, want at most %d and %d", c.what, lists, looks, c.lists, c.looks)
		}
		t.Logf("%s: %d lists, %d single tasks", c.what, lists, looks)
	}
}
