package transfer

// A read of the source that is neither answered nor refused. A place that fails
// comes back as an error (readagain.go); a request that is lost in the storage
// under the source, or in a driver of its host, does not come back at all, and
// no limit of time ends it: the read is in the kernel. The copy then stands
// still. That is said, because everything else looks as in a slow copy, and the
// source itself may stand still for the same reason.

import (
	"fmt"
	"sync"
	"time"

	"hcimig/internal/trace"
)

// unansweredAfter: how long none of the reads of a disk has to come back until
// it is said. Windows and Linux hold a read back for a minute or two while a
// path to the storage fails over. First value.
var unansweredAfter = 3 * time.Minute

// openReads are the reads of one disk that were asked for and have not come back.
type openReads struct {
	mu    sync.Mutex
	n     int
	since time.Time // when the last of them came back, or the first was asked for
	said  bool
}

func (o *openReads) asked() {
	o.mu.Lock()
	if o.n == 0 {
		o.since = time.Now()
	}
	o.n++
	o.mu.Unlock()
}

// back: one came back, also with an error. waited: after how long, when it was
// said that none did.
func (o *openReads) back() (waited time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.said {
		waited = time.Since(o.since)
	}
	o.n, o.since, o.said = o.n-1, time.Now(), false
	return waited
}

// late: none came back for unansweredAfter. Once, until one does.
func (o *openReads) late() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.n == 0 || o.said || time.Since(o.since) < unansweredAfter {
		return false
	}
	o.said = true
	return true
}

func (sd *sendDisk) sayLate() {
	if sd.open.late() {
		sd.span.Event(trace.Warn, fmt.Sprintf("the source has not answered a read of disk %d for %s: the copy waits, and goes on by itself when the answer comes. Look at the storage this disk is on: the source may stand still as well", sd.idx, unansweredAfter),
			map[string]interface{}{"disk": sd.idx, "done": get(&sd.scan)})
	}
}

func (sd *sendDisk) readBack() {
	if d := sd.open.back(); d > 0 {
		sd.span.Event(trace.Info, fmt.Sprintf("the source answered after %s: the copy of disk %d goes on", d.Round(time.Second), sd.idx),
			map[string]interface{}{"disk": sd.idx, "waited_ms": d.Milliseconds()})
	}
}
