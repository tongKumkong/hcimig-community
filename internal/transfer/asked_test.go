package transfer

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
)

// countedPair is pair with a wire between the two that counts what the
// receiver says.
func countedPair(t *testing.T) (snd, rcv *proto.Conn, said *int64) {
	t.Helper()
	cert, fp, err := proto.SelfSigned()
	if err != nil {
		t.Fatal(err)
	}
	far, err := tls.Listen("tcp", "127.0.0.1:0", proto.ServerTLS(cert))
	if err != nil {
		t.Fatal(err)
	}
	near, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer far.Close()
	defer near.Close()
	said = new(int64)
	go func() {
		a, err := near.Accept()
		if err != nil {
			return
		}
		b, err := net.Dial("tcp", far.Addr().String())
		if err != nil {
			a.Close()
			return
		}
		go func() { io.Copy(b, a); b.Close() }()
		buf := make([]byte, 64<<10)
		for {
			n, err := b.Read(buf)
			atomic.AddInt64(said, int64(n))
			if _, werr := a.Write(buf[:n]); err != nil || werr != nil {
				a.Close()
				b.Close()
				return
			}
		}
	}()
	got := make(chan *proto.Conn, 1)
	go func() {
		c, err := far.Accept()
		if err != nil {
			got <- nil
			return
		}
		pc := proto.NewConn(c)
		proto.ServerHandshake(pc, fp, func(string, string) (string, bool) { return "secret", true })
		got <- pc
	}()
	c, seen, err := proto.DialTLS(near.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	snd = proto.NewConn(c)
	if err := proto.ClientHandshake(snd, proto.RoleSender, "job1", "secret", seen); err != nil {
		t.Fatal(err)
	}
	return snd, <-got, said
}

// A later copy needs the hashes of the blocks it compares: the check blocks
// and what was written. It waited for those of the whole disk, because they
// come in order and the last check block is the last block of the disk.
func TestALaterCopyWaitsForTheHashesItNeedsOnly(t *testing.T) {
	const bs = 64 << 10
	run := func(blocks int64, older, lies bool) (said int64) {
		src := &memSource{data: make([]byte, blocks*bs-512)}
		rand.New(rand.NewSource(blocks)).Read(src.data[:40*bs]) // the rest is empty: the first copy is not what is looked at
		tg := &memTarget{name: "/dev/vda", data: make([]byte, blocks*bs)}
		r := &Receiver{Disks: []TargetDisk{tg}, Workers: 2, older: older}
		var memo *PassMemo
		pass := func() *SendResult {
			v := &sinceView{memView: src.open("disk0", 0, nil, "ask"), hidden: map[int64]bool{}}
			v.state, v.alloc = "", nil
			if lies {
				v.hidden[0] = true
			}
			snd, rcv, n := countedPair(t)
			done := make(chan struct{})
			go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
			res, err := Send(snd, &inventory.Machine{OS: "test"}, []SourceDisk{v}, SendOptions{BlockSize: bs, Workers: 2, Last: memo})
			snd.Close()
			<-done
			if err != nil {
				t.Fatal(err)
			}
			said = atomic.LoadInt64(n)
			if !bytes.Equal(tg.data[:len(src.data)], src.data) {
				t.Fatalf("%d blocks, older %v, a record that lies %v: the copy differs from the source", blocks, older, lies)
			}
			return res
		}
		memo = pass().Memo
		for _, b := range []int64{0, 7, 8, blocks / 2, blocks - 1} {
			src.write(b*bs+100, []byte(fmt.Sprintf("written to block %d", b)))
		}
		if res := pass(); res.ReportWrong != lies {
			t.Fatalf("the record was called wrong: %v", res.ReportWrong)
		}
		return said
	}
	const each = 60 // bytes for one hash by itself, with its frame and TLS
	small, large := run(512, false, false), run(2048, false, false)
	if most := int64(261*each + 8<<10); small > most || large > most {
		t.Fatalf("the new VM said %d bytes for a disk of 512 blocks and %d for one of 2048; the 261 hashes that are needed are %d at the most", small, large, most)
	}
	// A new VM of before tells them all, and when the record turns out wrong
	// all are needed.
	for _, c := range []struct{ older, lies bool }{{true, false}, {false, true}, {true, true}} {
		if n := run(1024, c.older, c.lies); n < 1024*proto.HashSize {
			t.Fatalf("%+v: only %d bytes for the hashes of 1024 blocks", c, n)
		}
	}
}

// What is asked for: all of the blocks, in no more areas than a message
// takes, and none twice.
func TestWhichHashesAreAskedFor(t *testing.T) {
	const bs, n = 1 << 20, 1 << 20
	s := &sender{bs: bs, asks: true}
	for seed := int64(0); seed < 6; seed++ {
		rnd := rand.New(rand.NewSource(seed))
		sd := &sendDisk{n: n, bs: bs}
		var told bitset
		take := func(want []Extent) {
			for _, q := range runsOf(normExtents(want, n*bs-512), bs, n) {
				for b := q.from; b < q.end; b++ {
					if !told.set(b) {
						t.Fatalf("seed %d: block %d is asked for twice", seed, b)
					}
				}
			}
		}
		for round := 0; round < 3; round++ {
			blocks := make([]int64, 1+rnd.Intn(20000))
			for i := range blocks {
				blocks[i] = rnd.Int63n(n)
			}
			want := s.ask(sd, blocks)
			if round == 0 && len(*want) > sinceMost {
				t.Fatalf("seed %d: %d areas", seed, len(*want))
			}
			take(*want)
			for _, b := range blocks {
				if !told.has(b) {
					t.Fatalf("seed %d: block %d was not asked for", seed, b)
				}
			}
		}
		take(without([]Extent{{0, n * bs}}, sd.asked)) // askRest
		for b := int64(0); b < n; b++ {
			if !told.has(b) {
				t.Fatalf("seed %d: block %d was never asked for", seed, b)
			}
		}
	}
	// Nothing to compare is a question for none, not for all.
	var m Msg
	if p, err := json.Marshal(Msg{Op: "disk_begin", Want: s.ask(&sendDisk{n: n, bs: bs}, []int64{})}); err != nil || json.Unmarshal(p, &m) != nil || m.Want == nil || len(*m.Want) != 0 {
		t.Fatalf("no block asked for arrives as %+v (%v)", m.Want, err)
	}
	// A block nobody asked for is an error, not a wait without an end.
	sd := &sendDisk{n: n, bs: bs, dst: newHashList(6)}
	sd.cond = sync.NewCond(&sd.mu)
	s.ask(sd, []int64{5})
	if _, err := sd.dstHash(6); err == nil {
		t.Fatal("a hash that nobody asked for")
	}
	if !sd.tell(5, make([]byte, proto.HashSize)) || sd.tell(5, make([]byte, proto.HashSize)) || sd.tell(n, make([]byte, proto.HashSize)) || sd.tell(-1, make([]byte, proto.HashSize)) {
		t.Fatal("which answers count")
	}
	if _, err := sd.dstHash(5); err != nil {
		t.Fatal(err)
	}
}
