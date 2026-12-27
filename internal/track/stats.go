package track

import (
	"errors"
	"strconv"
	"strings"
)

// parseCPUStats reads one per_cpu/cpuN/stats file:
//
//	entries: 0
//	overrun: 0
//	commit overrun: 0
//	bytes: 0
//	oldest event ts:     0.000000
//	now ts: 80786.593081
//	dropped events: 0
//	read events: 0
//
// "dropped events" and "read events" are missing on some older kernels.
// Events overwritten (overrun, commit overrun) or dropped are lost.
func parseCPUStats(s string) (cpuStat, error) {
	var st cpuStat
	haveEntries := false
	for _, line := range strings.Split(s, "\n") {
		i := strings.IndexByte(line, ':')
		if i < 0 {
			continue
		}
		key, val := strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:])
		n, err := strconv.ParseUint(val, 10, 64)
		switch key {
		case "entries", "overrun", "commit overrun", "dropped events", "read events":
			if err != nil {
				return st, errors.New("unreadable " + key)
			}
		default:
			continue
		}
		switch key {
		case "entries":
			st.entries, haveEntries = n, true
		case "read events":
			st.read, st.haveRead = n, true
		default:
			st.lost += n
		}
	}
	if !haveEntries {
		return st, errors.New("no entries count")
	}
	return st, nil
}

// cpuList reads a list of CPUs as the kernel writes it: "0-3,6".
func cpuList(s string) ([]int, error) {
	var out []int
	for _, part := range strings.Split(s, ",") {
		from, to, some := strings.Cut(part, "-")
		a, err := strconv.Atoi(from)
		b := a
		if err == nil && some {
			b, err = strconv.Atoi(to)
		}
		if err != nil || a < 0 || b < a || b > 1<<16 {
			return nil, errors.New("unexpected list of CPUs " + strconv.Quote(s))
		}
		for ; a <= b; a++ {
			out = append(out, a)
		}
	}
	return out, nil
}
