package scp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// longList is an SCP with rows VMs that takes a moment for each page of them.
type longList struct {
	rows, refused int // refused: the page that SCP refuses (0: none)
	// together: it answers no page but the first until so many are under way or the last one has been
	// asked for, for two seconds at most: a test does not go by how fast this machine is.
	together int

	mu                       sync.Mutex
	open, most, asked, turns int // turns: how often a page was asked for while no other one was under way
	met                      chan struct{}
}

func (l *longList) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("page_num"))
	l.mu.Lock()
	if l.asked++; l.open == 0 {
		l.turns++
	}
	if l.open++; l.open > l.most {
		l.most = l.open
	}
	if l.met == nil {
		l.met = make(chan struct{})
	}
	met := l.met
	if l.open >= l.together || l.asked*100 >= l.rows || n == 0 {
		close(l.met)
		l.met = nil
	}
	l.mu.Unlock()
	select {
	case <-met:
	case <-time.After(2 * time.Second):
	}
	time.Sleep(20 * time.Millisecond)
	l.mu.Lock()
	l.open--
	no := l.refused > 0 && n == l.refused
	l.mu.Unlock()
	if no {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"code":403,"message":"not for you","data":{}}`)
		return
	}
	next, rows := "", []string{}
	for i := n * 100; i < (n+1)*100 && i < l.rows; i++ {
		rows = append(rows, fmt.Sprintf(`{"id":"vm-%d","name":"web%d"}`, i, i))
	}
	if (n+1)*100 < l.rows {
		next = strconv.Itoa(n + 1)
	}
	fmt.Fprintf(w, `{"code":0,"message":"","data":{"total_size":%d,"page_num":%d,"next_page_num":%q,"data":[%s]}}`, l.rows, n, next, strings.Join(rows, ","))
}

func (l *longList) set(do func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	do()
}

func (l *longList) client(t *testing.T) *Client {
	srv := httptest.NewTLSServer(l)
	t.Cleanup(srv.Close)
	c, err := New(Config{URL: srv.URL, AccessKey: "0123456789abcdef0123456789abcdef", SecretKey: "fedcba9876543210fedcba9876543210", Insecure: true, ReadsPerMinute: 1000000})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The VMs of a large SCP are dozens of pages of 1 to 2 s each. They are not asked for one after
// the other, and never more than three of them at once.
func TestALongListIsNotReadPageByPage(t *testing.T) {
	l := &longList{rows: 650, together: 3}
	c := l.client(t)
	whole := func() {
		vms, err := c.Servers(ctx(t), "", "")
		if err != nil || len(vms) != l.rows {
			t.Errorf("%d VMs, %v", len(vms), err)
			return
		}
		for i, v := range vms {
			if v.ID != fmt.Sprint("vm-", i) {
				t.Errorf("row %d is %s", i, v.ID)
				return
			}
		}
	}
	began := time.Now()
	whole()
	took := time.Since(began)
	l.set(func() {
		if l.asked != 7 || l.most != 3 {
			t.Errorf("%d pages, up to %d at once", l.asked, l.most)
		}
		if l.turns > 4 {
			t.Errorf("7 pages in %d turns, %s", l.turns, took)
		}
	})
	// Three lists at once: each its own page, and two ahead for all of them.
	l.set(func() { l.most, l.together = 0, 0 })
	var all sync.WaitGroup
	for i := 0; i < 3; i++ {
		all.Add(1)
		go func() { defer all.Done(); whole() }()
	}
	all.Wait()
	l.set(func() {
		if l.most > 5 {
			t.Errorf("up to %d pages at once", l.most)
		}
		l.refused = 3
	})
	// What SCP refuses is the end of the list, and the next list is read as before.
	if _, err := c.Servers(ctx(t), "", ""); err == nil || !strings.Contains(err.Error(), "not for you") {
		t.Errorf("a page was refused: %v", err)
	}
	time.Sleep(50 * time.Millisecond) // what was asked ahead ends
	l.set(func() { l.refused, l.most, l.asked, l.together = 0, 0, 0, 3 })
	whole()
	l.set(func() {
		if l.most != 3 {
			t.Errorf("after a refused page up to %d at once", l.most)
		}
	})
}
