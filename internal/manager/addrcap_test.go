package manager

import (
	"net"
	"testing"
	"time"
)

// One address with many nodes behind it (a remote site's NAT) gets room for
// them; an address no node proved itself from keeps the small cap.
func TestAddressCapGrowsWithItsNodes(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pl := &pubListener{Listener: ln, m: m, lim: listenLimits{PerAddr: 2, Unauth: 100}, perIP: map[string]int{}}
	defer pl.Close()
	got := make(chan net.Conn, 100)
	go func() {
		for {
			c, err := pl.Accept()
			if err != nil {
				return
			}
			got <- c
		}
	}()
	dial := func() net.Conn {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	accepted := func(want int) {
		t.Helper()
		n := 0
		for {
			select {
			case <-got:
				n++
				continue
			case <-time.After(300 * time.Millisecond):
			}
			break
		}
		if n != want {
			t.Fatalf("accepted %d, want %d", n, want)
		}
	}
	for i := 0; i < 3; i++ {
		dial()
	}
	accepted(2) // a stranger: the cap of the address
	// Two nodes proved themselves from this address: 2 + 2*4 at once.
	pl.nodeSeen("127.0.0.1", "n1")
	pl.nodeSeen("127.0.0.1", "n2")
	for i := 0; i < 10; i++ {
		dial()
	}
	accepted(8)
	// Their proof is old: back to the small cap for new connections.
	pl.mu.Lock()
	for id := range pl.nodesAt["127.0.0.1"] {
		pl.nodesAt["127.0.0.1"][id] = time.Now().Add(-time.Hour)
	}
	c := pl.capFor("127.0.0.1")
	pl.mu.Unlock()
	if c != 2 {
		t.Fatalf("cap after the nodes went quiet: %d", c)
	}
}
