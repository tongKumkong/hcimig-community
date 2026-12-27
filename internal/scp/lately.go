package scp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// What this client has just read of a VM. SCP takes 1 to 3 s to show the record of one VM,
// and up to 13 s right after an order (6.12, the lab, 2026-12-26). The steps of a cutover
// follow one another with the source off, and each of them began with the question that the
// one before it had ended with. Server always asks; Known and SeenOff say what it said last.

// lately is that, per VM.
type lately struct {
	mu  sync.Mutex
	vms map[string]*lastRead
}

type lastRead struct {
	at     time.Time // when it was asked for
	record []byte    // as SCP sent it; nil: an order on the VM was given since
	server Server
	off    time.Time // when it was seen off; zero: it was not, or was told to start since
	orders int       // so many were sent or ended: what is read across one of them is not kept
}

// latelyMost: older ones are of use to nobody, and go.
const latelyMost = 15 * time.Minute

// of returns the entry of a VM. l.mu held.
func (l *lately) of(id string) *lastRead {
	e := l.vms[id]
	if e == nil {
		if l.vms == nil {
			l.vms = map[string]*lastRead{}
		}
		for k, o := range l.vms {
			if time.Since(o.at) > latelyMost {
				delete(l.vms, k)
			}
		}
		e = &lastRead{at: time.Now()}
		l.vms[id] = e
	}
	return e
}

// ordered: an order on the VM that this path names was sent, or has ended.
func (l *lately) ordered(path string) {
	_, id, ok := strings.Cut(path, "/servers/")
	id, what, _ := strings.Cut(id, "/")
	if u, err := url.PathUnescape(id); err == nil {
		id = u
	}
	if !ok || id == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.of(id)
	e.at, e.record = time.Now(), nil
	e.orders++
	if what == "start" {
		e.off = time.Time{}
	}
}

// record asks SCP for a VM's record (GET /janus/20220725/servers/{id}), and returns it as
// SCP sent it and as read.
func (c *Client) record(ctx context.Context, id string) ([]byte, Server, error) {
	c.lately.mu.Lock()
	orders := c.lately.of(id).orders
	c.lately.mu.Unlock()
	asked := time.Now()
	var b json.RawMessage
	if err := c.call(ctx, http.MethodGet, "/janus/20220725/servers/"+url.PathEscape(id), nil, nil, &b); err != nil {
		return nil, Server{}, err
	}
	var r serverRow
	if len(b) > 0 {
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, Server{}, fmt.Errorf("SCP sent the record of a VM in a form this version of hcimig does not understand: %v", err)
		}
	}
	s := r.server()
	c.lately.mu.Lock()
	defer c.lately.mu.Unlock()
	if e := c.lately.of(id); e.orders == orders {
		e.at, e.record, e.server, e.off = asked, b, s, time.Time{}
		if s.Off() {
			e.off = asked
		}
	}
	return b, s, nil
}

// known is what record returned for a question of the last age; nil when there is none, or
// this client gave an order on the VM since.
func (c *Client) known(id string, age time.Duration) ([]byte, Server) {
	c.lately.mu.Lock()
	defer c.lately.mu.Unlock()
	if e := c.lately.vms[id]; e != nil && e.record != nil && time.Since(e.at) < age {
		return e.record, e.server
	}
	return nil, Server{}
}

// Known is what Server said of the VM within the last age, for a step that follows another
// one on the same VM; false when that is not known, or this client gave an order on the VM
// since. Nothing is asked. Somebody else may have changed the VM in that time, as he may
// between any look and the order after it.
func (c *Client) Known(id string, age time.Duration) (Server, bool) {
	b, s := c.known(id, age)
	return s, b != nil
}

// SeenOff: this client saw the VM off within the last age and has not told it to start since.
// No other order of its own changes that.
func (c *Client) SeenOff(id string, age time.Duration) bool {
	c.lately.mu.Lock()
	defer c.lately.mu.Unlock()
	e := c.lately.vms[id]
	return e != nil && !e.off.IsZero() && time.Since(e.off) < age
}
