package sockets

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"reflect"
	"testing"
)

func conn(own, far string, s State, owner uint64) Conn {
	return Conn{Own: netip.MustParseAddrPort(own), Far: netip.MustParseAddrPort(far), State: s, Owner: owner}
}

// Who comes to a port that is served, and whom the machine calls itself: once each,
// however many connections there are; ports that are new at each start count as one.
func TestTally(t *testing.T) {
	table := []Conn{
		conn("192.0.2.10:1433", "192.0.2.77:50001", Up, 11), conn("192.0.2.10:1433", "192.0.2.77:50002", Over, 0), conn("192.0.2.10:1433", "192.0.2.78:50003", Up, 12),
		conn("192.0.2.10:49700", "192.0.2.77:50004", Up, 13), conn("192.0.2.10:49701", "192.0.2.77:50005", Up, 14),
		conn("[fe80::10]:445", "[fe80::77]:50006", Up, 15), conn("192.0.2.10:1433", "192.0.2.11:50007", Up, 16), // its own second address
		conn("192.0.2.10:52000", "198.51.100.5:993", Over, 0), conn("192.0.2.10:52001", "198.51.100.5:993", Up, 21),
		conn("192.0.2.10:52002", "198.51.100.6:5432", Trying, 22), conn("192.0.2.10:52003", "192.0.2.2:8443", Up, 23),
	}
	asked := 0
	read := func(ta *Tally) {
		ta.add(map[int]bool{1433: true, 445: true, 49700: true, 49701: true}, 49152, 65535, map[netip.Addr]bool{netip.MustParseAddr("192.0.2.11"): true},
			func(each func(Conn)) {
				for _, c := range table {
					each(c)
				}
			}, func(want map[uint64]bool) map[uint64]string {
				asked += len(want)
				return map[uint64]string{21: "fetchmail", 22: "app", 23: "hcimig"}
			})
	}
	ta := &Tally{}
	read(ta)
	table = table[2:] // 192.0.2.77 has gone from port 1433
	read(ta)
	w, _, taken := ta.Talks(10, 10)
	b, _ := json.Marshal(w)
	got := map[string]bool{}
	for _, p := range w.Users {
		for _, a := range p.From {
			got[fmt.Sprint(p.Port, "<", a)] = true
		}
	}
	for _, c := range w.Calls {
		got[fmt.Sprint(c.To, " ", c.By, " ", c.Silent)] = true
	}
	if want := (map[string]bool{"1433<192.0.2.77": true, "1433<192.0.2.78": true, "0<192.0.2.77": true, "198.51.100.5:993 fetchmail false": true, "198.51.100.6:5432 app true": true}); !reflect.DeepEqual(got, want) {
		t.Errorf("%s", b)
	}
	for _, p := range w.Users {
		if p.Port == 1433 && (p.From[1].String() != "192.0.2.77" || p.Steady != 1) {
			t.Errorf("the one that was there once does not stand last, after the one that is always there: %s", b)
		}
	}
	if asked != 3 {
		t.Errorf("asked for %d programs, want each once", asked)
	}
	// Passed on: only what is new comes the next time. One that has an answer now is.
	taken()
	if w, _, _ := ta.Talks(10, 10); w != nil {
		t.Errorf("said twice: %+v", w)
	}
	read(ta)
	if w, _, taken = ta.Talks(10, 10); w == nil || len(w.Users) != 0 || len(w.Calls) != 1 || !w.Calls[0].Silent {
		t.Errorf("one that is still without an answer is said again, and only that: %+v", w)
	}
	taken()
	for i, c := range table {
		if c.State == Trying {
			table[i].State = Up
		}
	}
	table = append(table, conn("192.0.2.10:1433", "192.0.2.90:50001", Up, 31), conn("192.0.2.10:1433", "192.0.2.91:50001", Up, 32))
	read(ta)
	w, more, taken := ta.Talks(1, 10)
	if len(w.Users) != 1 || len(w.Users[0].From) != 1 || len(w.Calls) != 1 || w.Calls[0].Silent || !more {
		t.Errorf("%+v", w)
	}
	taken()
	if w, more, _ = ta.Talks(10, 10); len(w.Users) != 1 || len(w.Calls) != 0 || more {
		t.Errorf("what did not fit comes with the next word: %+v", w)
	}
	ta.Fresh()
	if w, _, _ = ta.Talks(10, 10); w != nil {
		t.Errorf("%+v", w)
	}
}

// Of a crowd that is another one at each reading, those that are always there stay.
func TestTallyOfACrowd(t *testing.T) {
	ta := &Tally{}
	for r := 0; r < 4; r++ {
		ta.add(map[int]bool{443: true}, 49152, 65535, nil, func(each func(Conn)) {
			for i := 0; i < tallyMost; i++ {
				a := netip.AddrFrom4([4]byte{10, byte(r), byte(i >> 8), byte(i)})
				if i < 20 {
					a = netip.AddrFrom4([4]byte{192, 0, 2, byte(i)})
				}
				each(Conn{Own: netip.MustParseAddrPort("192.0.2.200:443"), Far: netip.AddrPortFrom(a, 50000), State: Up})
			}
		}, nil)
	}
	if len(ta.users) > tallyMost+tallyMost/4 {
		t.Errorf("%d are kept", len(ta.users))
	}
	w, _, _ := ta.Talks(20, 0)
	for _, a := range w.Users[0].From {
		if !netip.MustParsePrefix("192.0.2.0/24").Contains(a) {
			t.Errorf("%s stands before one that was always there", a)
		}
	}
}

func TestUserAsAKey(t *testing.T) {
	in := map[User]int{{1433, netip.MustParseAddr("192.0.2.7")}: 1, {0, netip.MustParseAddr("2001:db8::7")}: 2}
	b, err := json.Marshal(in)
	if want := `{"0 2001:db8::7":2,"1433 192.0.2.7":1}`; err != nil || string(b) != want {
		t.Fatalf("%s %v, want %s", b, err, want)
	}
	var out map[User]int
	if err := json.Unmarshal(b, &out); err != nil || !reflect.DeepEqual(in, out) {
		t.Fatalf("%v %v", out, err)
	}
	for _, bad := range []string{`{"":1}`, `{"1433":1}`, `{"x 192.0.2.7":1}`, `{"1 here":1}`} {
		if json.Unmarshal([]byte(bad), &out) == nil {
			t.Errorf("%s was taken", bad)
		}
	}
}
