package manager

import (
	"testing"

	"hcimig/internal/transfer"
)

// Before a cutover the console says what the final copy will read and how
// long the cutover is expected to take. The answer comes from what the last
// copy left behind: a source whose platform names what was written is read
// only there; a source that only knows "not written since" is short as long
// as it stays untouched; anything else is compared in full, and its time is
// taken from a repeat copy, never from the first copy (which also sent
// everything) and never from a failed or final one.
func TestCutoverForecast(t *testing.T) {
	memo := func(tokens, changes []string) *transfer.PassMemo {
		return &transfer.PassMemo{Seal: "s", BlockSize: 1 << 20, Tokens: tokens, Sizes: make([]int64, len(tokens)), Changes: changes}
	}
	first := Pass{OK: true, Seconds: 3000}
	repeat := Pass{OK: true, Seconds: 620}
	quick := Pass{OK: true, Seconds: 8, Unchanged: true, NotRead: 60 << 30}
	delta := Pass{OK: true, Seconds: 40, Written: 2 << 30, NotRead: 58 << 30}
	cases := []struct {
		name   string
		job    Job
		reads  string
		secs   float64
		over   bool
		absent bool
	}{
		{name: "no copy yet", job: Job{State: "ready"}, absent: true},
		{name: "only a failed copy", job: Job{State: "failed", Passes: []Pass{{Seconds: 5}}}, absent: true},
		{name: "after the cutover", job: Job{State: "done", Passes: []Pass{first}}, absent: true},
		{name: "first copy, source without any report", job: Job{State: "synced", Passes: []Pass{first}, Memo: memo([]string{""}, nil)}, reads: "all"},
		{name: "repeat copy of such a source", job: Job{State: "synced", Passes: []Pass{first, repeat}, Memo: memo([]string{""}, nil)}, reads: "all", secs: 680, over: true},
		{name: "no memo at all", job: Job{State: "synced", Passes: []Pass{first, repeat}}, reads: "all", secs: 680, over: true},
		{name: "powered-off VM after its first copy", job: Job{State: "synced", Passes: []Pass{first}, Memo: memo([]string{"cid"}, nil)}, reads: "unchanged"},
		{name: "powered-off VM after a quick check", job: Job{State: "synced", Passes: []Pass{first, quick}, Memo: memo([]string{"cid"}, nil)}, reads: "unchanged", secs: 68},
		{name: "running VM with change tracking", job: Job{State: "synced", Passes: []Pass{first, delta}, Memo: memo([]string{"cid"}, []string{"52 aa/7"})}, reads: "written", secs: 100},
		{name: "two disks, one without tracking", job: Job{State: "synced", Passes: []Pass{first}, Memo: memo([]string{"a", "b"}, []string{"52 aa/7", ""})}, reads: "unchanged"},
		{name: "two disks, one without any report", job: Job{State: "synced", Passes: []Pass{first}, Memo: memo([]string{"a", ""}, []string{"52 aa/7", ""})}, reads: "all"},
		{name: "source caught with a wrong report", job: Job{State: "synced", NoMemo: true, Passes: []Pass{first, repeat}, Memo: memo([]string{"cid"}, []string{"x"})}, reads: "all", secs: 680, over: true},
		{name: "a failed copy after a good one does not count", job: Job{State: "failed", Passes: []Pass{first, repeat, {Seconds: 3}}}, reads: "all", secs: 680, over: true},
		{name: "a short copy says nothing about a full compare", job: Job{State: "synced", Passes: []Pass{first, quick}}, reads: "all"},
	}
	for _, c := range cases {
		j := c.job
		f := forecast(&j)
		if c.absent {
			if f != nil {
				t.Errorf("%s: forecast %+v, want none", c.name, f)
			}
			continue
		}
		if f == nil || f.Reads != c.reads || f.Seconds != c.secs || f.OverTarget != c.over {
			t.Errorf("%s: forecast %+v, want reads %q, %v s, over target %v", c.name, f, c.reads, c.secs, c.over)
		}
	}
}
