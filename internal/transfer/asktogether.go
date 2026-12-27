package transfer

import (
	"sync"
	"time"
)

// askAtOnce: so many disks are asked at the same time what was written to them. Each can be a
// process on the source's host, or a list of many pages.
const askAtOnce = 4

// writtenSaid is what the platform said of one disk.
type writtenSaid struct {
	ext  []Extent
	err  error
	took time.Duration
}

// askWritten asks the disks in which what was written to them since the states named in since.
// In a final copy somebody waits for the answers, seconds for each on some platforms: together,
// several are asked at a time (SendOptions.AskTogether).
func askWritten(disks []SourceDisk, which []int, since []string, together bool) []writtenSaid {
	out := make([]writtenSaid, len(disks))
	most := 1
	if together {
		most = askAtOnce
	}
	turn := make(chan struct{}, most)
	var wg sync.WaitGroup
	for _, i := range which {
		turn <- struct{}{}
		wg.Add(1)
		go func(i int) {
			defer func() { <-turn; wg.Done() }()
			t0 := time.Now()
			ext, err := disks[i].(ChangeTracker).ChangedSince(since[i])
			out[i] = writtenSaid{ext, err, time.Since(t0)}
		}(i)
	}
	wg.Wait()
	return out
}
