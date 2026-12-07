package transfer

import "testing"

// A copy that compares everything (verify) reads a denser sample of the
// areas the platform calls unused than an ordinary copy, and says how many
// it read; the rest is taken on the platform's word.
func TestVerifyReadsASampleOfUnusedAreas(t *testing.T) {
	const bs = 64 << 10
	s := &memSource{data: make([]byte, 64<<20)}
	s.write(0, []byte("boot"))
	tg := &memTarget{name: "/dev/vda", data: make([]byte, len(s.data))}
	r := &Receiver{Disks: []TargetDisk{tg}}
	plain, err := memPass(t, r, []SourceDisk{s.open("disk0", 0, nil, "vu")}, SendOptions{BlockSize: bs, Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	verify, err := memPass(t, r, []SourceDisk{s.open("disk0", 0, nil, "vu")}, SendOptions{BlockSize: bs, Workers: 1, Rehash: true})
	if err != nil {
		t.Fatal(err)
	}
	p, v := plain.Disks[0], verify.Disks[0]
	if v.Unallocated < 1000 || v.UnusedRead <= p.UnusedRead || v.UnusedRead < v.Unallocated/8 {
		t.Fatalf("unused %d: read %d in a copy, %d in a verify (want about one in 8)", v.Unallocated, p.UnusedRead, v.UnusedRead)
	}
}
