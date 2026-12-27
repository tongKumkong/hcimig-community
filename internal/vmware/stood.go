package vmware

// How long a running VM stands still for a copy.
//
// ESXi stops a VM for a moment when a snapshot of it is made, and once or more when that is
// removed and what was written since is merged into its disks. Mostly it is a fraction of a
// second. On busy or slow storage it is seconds, and in that time the VM answers nobody: a
// server that stands in for it can take it for dead. vSphere's interface does not say how
// long it was. The VM's own log does, and that lies where the disks lie that a copy reads.
//
// What counts is what the log got while the snapshot was made, and while it was removed: by
// its length before and after, not by the times in it, which are another clock's. A log that
// is not given out (a right that is missing, another host that has it open), or that says
// nothing of a stop (logging is off), is let be for a day. No copy fails of it.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"time"

	"hcimig/internal/platform"
)

const (
	logMost  = 1 << 20          // what is read of a log at once: at most its newest part
	logTakes = 10 * time.Second // what one question to it may take
	logAgain = 24 * time.Hour   // one that was of no use is not asked before
)

// stopLine: what a VM's log says when the VM goes on. What stands before it in the line is
// not the same in every release.
var stopLine = regexp.MustCompile(`Checkpoint_Unstun: vm stopped for (\d+) us`)

// vmLog is the log of a running VM while a copy's snapshot is made or removed. nil, or one
// without a url: nothing is known of its stops.
type vmLog struct {
	c   *Client
	vm  string
	url string
	end int64 // how much of it was there before
}

// logOf finds the log of v.
func (c *Client) logOf(ctx context.Context, v *vmInfo) *vmLog {
	if at, ok := c.noLog.Load(v.Ref.Value); ok && c.now().Sub(at.(time.Time)) < logAgain {
		return nil
	}
	l := &vmLog{c: c, vm: v.Ref.Value}
	name, dir, err := parseDSPath(v.LogDir)
	if err != nil {
		return nil // logging is off
	}
	for _, ds := range v.Datastores {
		if ds.Name == name {
			l.url = c.folderURL(ds.DCPath, ds.Name, path.Join(dir, "vmware.log"))
			return l
		}
	}
	for _, r := range v.AllStores { // no disk of the VM is there
		if _, disk := v.Datastores[r.Value]; disk {
			continue
		}
		if ds, err := c.datastore(ctx, r); err == nil && ds.Name == name {
			l.url = c.folderURL(ds.DCPath, ds.Name, path.Join(dir, "vmware.log"))
			return l
		}
	}
	l.noUse(fmt.Errorf("the datastore of %s was not found", v.LogDir))
	return l
}

// noUse: nothing is asked of this log any more today.
func (l *vmLog) noUse(why error) {
	l.c.logf("vmware: how long the VM stands still for a copy is not known: its vmware.log: %v", why)
	l.c.noLog.Store(l.vm, l.c.now())
	l.url = ""
}

// part reads the bytes from..to of the log and says how long it is. One try: a copy is under
// way, and does not depend on it.
func (l *vmLog) part(from, to int64) (data []byte, size int64, err error) {
	ctx, cancel := ctxTimeout(logTakes)
	defer cancel()
	resp, _, err := l.c.get(ctx, l.url, fmt.Sprintf("bytes=%d-%d", from, to))
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 206 {
		return nil, 0, httpErr(resp)
	}
	a, b, size, err := parseContentRange(resp.Header.Get("Content-Range"))
	if err != nil || a != from || size < 0 {
		return nil, 0, fmt.Errorf("an answer without its place in the file (%q)", resp.Header.Get("Content-Range"))
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, b-a+1))
	return data, size, err
}

// mark: what is there now was there before.
func (l *vmLog) mark() {
	if l == nil || l.url == "" {
		return
	}
	_, size, err := l.part(0, 0)
	if err != nil {
		l.noUse(err)
		return
	}
	l.end = size
}

// stopped: the longest stop since mark, in milliseconds; 0: not known.
func (l *vmLog) stopped() int64 {
	if l == nil || l.url == "" {
		return 0
	}
	longest := int64(0)
	for again := false; ; again = true {
		_, size, err := l.part(0, 0)
		from := l.end
		if size < from {
			from = 0 // begun anew
		}
		if size-from > logMost {
			from = size - logMost
		}
		var data []byte
		if err == nil && size > from {
			data, _, err = l.part(from, size-1)
		}
		if err != nil {
			l.noUse(err)
			return 0
		}
		l.end = from + int64(bytes.LastIndexByte(data, '\n')) + 1 // a line that is being written is read again
		for _, m := range stopLine.FindAllSubmatch(data, -1) {
			if us, _ := strconv.ParseInt(string(m[1]), 10, 64); us > longest {
				longest = us
			}
		}
		if longest > 0 {
			return (longest + 500) / 1000
		}
		if again {
			l.noUse(errors.New("it says nothing of a stop"))
			return 0
		}
		time.Sleep(l.c.backoff) // it may be written a moment later
	}
}

// Stood says how long the VM stood still for this copy, once the session is closed.
func (s *Session) Stood() platform.Stood { return s.stood }

// noteGone takes the stop at the removal of the snapshot. After a long one somebody may want
// to copy this VM when it does least.
func (s *Session) noteGone() {
	if ms := s.log.stopped(); ms > s.stood.Gone {
		s.stood.Gone = ms
	}
	if s.stood.Longest() >= platform.StoodLong {
		s.stood.Busy = s.c.busyHours(s.vm)
	}
}

// busyHours: how much a VM did in each hour of the last day, by the hour in UTC: what went to
// and from its disks, or, where this server does not count that, the work of its processors.
// nil: not known.
func (c *Client) busyHours(vm moRef) []int {
	ctx, cancel := ctxTimeout(30 * time.Second)
	defer cancel()
	ids, err := c.counters(ctx)
	if err != nil {
		return nil
	}
	now, err := time.Parse(time.RFC3339, c.serverTime(ctx))
	if err != nil {
		return nil
	}
	q := vm.xml("entity") + tag("startTime", now.Add(-24*time.Hour).UTC().Format(time.RFC3339))
	disk, cpu := ids["disk usage"], ids["cpu usage"]
	if disk == "" || cpu == "" {
		return nil // every server counts both
	}
	for _, id := range []string{disk, cpu} {
		q += "<metricId>" + tag("counterId", id) + tag("instance", "") + "</metricId>"
	}
	r, err := c.call(ctx, "QueryPerf", c.sc.PerfManager.xml("_this")+"<querySpec>"+q+tag("intervalId", "300")+tag("format", "normal")+"</querySpec>")
	if err != nil {
		c.logf("vmware: what the VM did in the last day is not known: %v", err)
		return nil
	}
	rv := r.child("returnval")
	at := rv.children("sampleInfo")
	hours := map[string][]int{}
	for _, s := range rv.children("value") {
		var sum, n [24]int64
		all := int64(0)
		for i, v := range s.children("value") {
			if i >= len(at) || v.int64() < 0 { // -1: no value
				continue
			}
			if t, err := time.Parse(time.RFC3339, at[i].str("timestamp")); err == nil {
				h := t.UTC().Hour()
				sum[h], n[h], all = sum[h]+v.int64(), n[h]+1, all+v.int64()
			}
		}
		if all == 0 {
			continue // it counts nothing (disks on NFS or vSAN)
		}
		l := make([]int, 24)
		for h := range l {
			l[h] = -1
			if n[h] > 0 {
				l[h] = int(sum[h] / n[h])
			}
		}
		hours[s.str("id", "counterId")] = l
	}
	if l := hours[disk]; l != nil {
		return l
	}
	return hours[cpu]
}
