package inventory

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// On which days a job starts, where that is not every day or every week.
func TestTheDaysOfAScheduledJob(t *testing.T) {
	l := time.FixedZone("", 7*3600)
	from := time.Date(2026, 12, 9, 22, 0, 0, 0, l) // a Wednesday
	for what, c := range map[string]struct {
		t    JobTimes
		want string
	}{
		"the last Friday":                       {JobTimes{Days: []string{"fri"}, Nth: []int{-1}}, "25"},
		"the third and the last Thursday":       {JobTimes{Days: []string{"thu"}, Nth: []int{3, -1}}, "17 31"},
		"every other week, counted by weeks":    {JobTimes{Days: []string{"mon"}, EveryWeeks: 2, From: &from}, "21"}, // the 14th is in the week after
		"every other week, on the day it began": {JobTimes{Days: []string{"wed"}, EveryWeeks: 2, From: &from}, "9 23"},
		"every ten days":                        {JobTimes{EveryDays: 10, From: &from}, "9 19 29"},
		"from a day on":                         {JobTimes{Days: []string{"wed"}, From: &from}, "9 16 23 30"},
	} {
		c.t.At = []int{22 * 60}
		j := ScheduledJob{Times: []JobTimes{c.t}}
		var got []string
		for _, at := range j.Between(time.Date(2026, 12, 1, 0, 0, 0, 0, l), time.Date(2027, 1, 1, 0, 0, 0, 0, l), l) {
			got = append(got, fmt.Sprint(at.Day()))
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s: %v, want %s", what, got, c.want)
		}
	}
}

// What comes from another machine is kept within bounds, and no larger than it has to be: it is sent
// with the inventory, and again when it changes.
func TestScheduledJobsWithinBounds(t *testing.T) {
	if CleanScheduled(nil) != nil || CleanScheduled(&Scheduled{Jobs: []ScheduledJob{{Name: "x", Elsewhere: true}}}) != nil {
		t.Error("nothing, or no clock: it cannot be used")
	}
	var hourly, late []int
	for h := 0; h < 24; h++ {
		hourly, late = append(hourly, h*60), append(late, h*60+30)
	}
	in := &Scheduled{Zone: "+07:00", Jobs: []ScheduledJob{
		{Name: "z; rm -rf \x07", Times: []JobTimes{{At: []int{90, 60, 90, -1, 2880}}}, TookS: 2390},
		{Name: "a", Times: []JobTimes{{}}}, {Name: "\x01", Elsewhere: true},
		{Name: "b", Times: []JobTimes{{At: hourly}}, TookS: 12},
		{Name: "c", Times: []JobTimes{{Often: true}}, TookS: 12},
		{Name: "d", Times: []JobTimes{{At: []int{60}}}, TookS: 1},
		{Name: "e", Times: []JobTimes{{At: []int{60}}}, TookS: -5},
		{Name: "f", Times: []JobTimes{{At: []int{60}}}, TookS: 8000},
		{Name: "g", Times: []JobTimes{{At: hourly}, {At: late}, {At: []int{5}}}}, // often, in more than one line
	}}
	var got []string
	for _, j := range CleanScheduled(in).Jobs {
		n := 0
		for _, x := range j.Times {
			n += len(x.At)
		}
		got = append(got, fmt.Sprint(j.Name, " ", n, " ", j.TookS))
	}
	if want := "b 24 0|c 0 0|d 1 60|e 1 0|f 1 9000|g 0 0|z, rm -rf 2 2400"; strings.Join(got, "|") != want {
		t.Errorf("%s, want %s", strings.Join(got, "|"), want)
	}
	// A look at the copied disks may say 64 KiB in all.
	many := &Scheduled{Zone: "Asia/Bangkok"}
	for i := 0; i < 500; i++ {
		ts := make([]JobTimes, 40)
		for k := range ts {
			ts[k] = JobTimes{At: []int{1000 + k, 1100 + k}, Days: []string{"mon", "tue"}}
		}
		many.Jobs = append(many.Jobs, ScheduledJob{Name: fmt.Sprint(strings.Repeat("long name ", 20), i), Times: ts[:1+i%40]})
	}
	out := CleanScheduled(many)
	b, _ := json.Marshal(out)
	if len(out.Jobs) != scheduledMost || len(b) > 48<<10 {
		t.Errorf("%d jobs, %d bytes", len(out.Jobs), len(b))
	}
}
