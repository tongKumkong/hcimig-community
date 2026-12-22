package manager

import "testing"

func TestGroupStateSaysWhenNothingGoesOn(t *testing.T) {
	js := func(states ...string) (out []*Job) {
		for _, s := range states {
			out = append(out, &Job{State: s})
		}
		return
	}
	for want, in := range map[string][]*Job{
		"stopped":     js("failed", "synced", "done"),
		"copying":     js("failed", "syncing"),
		"ready":       js("synced", "synced"),
		"partly-done": js("synced", "done"),
	} {
		if got := groupStateOf(&AppGroup{}, groupCountsOf(in)); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}
