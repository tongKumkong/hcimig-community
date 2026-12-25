package source

// How long one small read of a disk takes on Windows (winDisk.ProbeRead).
//
// Two things stand between the disk and somebody who looks at the clock before
// and after the read. The first is the clock: Go's goes on with the clock
// interrupt there, which comes every 15.6 ms on Server 2019 and later and every
// millisecond before, and what the pace of a copy has to see is one millisecond
// more (transfer.ReadPace). So Windows' performance counter is asked.
//
// The second is the way back: a goroutine that was in a call that takes its time
// waits until one of the program's CPUs is free for it, and beside a copy that
// packs on all of them that is longer than the read. So the read is only begun,
// and the thread looks whether it is finished, again and again, without letting
// go of its CPU: Windows writes the answer into the program's own memory.

import (
	"runtime"
	"time"
)

// lookFor: so long the thread looks for the end of a read. Go takes a CPU away
// from a goroutine that has had it for 10 ms; and when a read takes longer than
// this, some milliseconds more in the way back tell nothing new. The small reads
// take 3 % of the time at the most (ReadPace), and so does the looking.
const lookFor = 8 * time.Millisecond

// timeRead begins a read and says how long it took. finished may be asked any
// number of times; result waits for the end when that has not come, and says
// what came of the read.
func timeRead(clock func() time.Duration, begin func() error, finished func() bool, result func() error) (time.Duration, error) {
	runtime.Gosched() // the 10 ms begin here
	start := clock()
	if err := begin(); err != nil {
		return 0, err
	}
	var took time.Duration
	seen := false
	for !seen && took < lookFor {
		seen = finished()
		took = clock() - start
	}
	err := result()
	if !seen {
		took = clock() - start
	}
	return took, err
}

// ticksTime: what a counter with so many ticks a second has counted, as time.
// (Ticks times a billion are more than 64 bits hold after some minutes.)
func ticksTime(ticks, perSecond int64) time.Duration {
	return time.Duration(ticks/perSecond)*time.Second + time.Duration(ticks%perSecond)*time.Second/time.Duration(perSecond)
}
