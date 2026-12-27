package source

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"math/rand"
	"os"
	"strings"
	"testing"
)

// testdata/ntfs-rights has whole volumes, only the log and the table of upper-case letters
// are blank: mkntfs.gz as mkntfs makes one; many-CLUSTER.gz after 130 folders got a
// descriptor of their own through ntfs-3g (testRights(0) to (129)), and then the first
// folder that of number 65, with a list of what is to be audited.

func zipped(t *testing.T, name string) []byte {
	t.Helper()
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sidOf(authority byte, sub ...uint32) []byte {
	b := []byte{1, byte(len(sub)), 0, 0, 0, 0, 0, authority}
	for _, s := range sub {
		b = binary.LittleEndian.AppendUint32(b, s)
	}
	return b
}

type testACE struct {
	kind, flags byte
	mask        uint32
	who         []byte
}

// descriptor puts one together as a program does that sets one: owner and group stand
// behind the lists.
func descriptor(control int, owner, group []byte, audited, list []testACE) []byte {
	acl := func(l []testACE) []byte {
		b := make([]byte, 8)
		for _, a := range l {
			b = append(b, a.kind, a.flags, byte(8+len(a.who)), 0)
			b = append(binary.LittleEndian.AppendUint32(b, a.mask), a.who...)
		}
		b[0] = 2
		put16(b[2:], len(b))
		put16(b[4:], len(l))
		return b
	}
	b := make([]byte, 20)
	b[0] = 1
	put16(b[2:], control)
	if audited != nil {
		put32(b[12:], len(b))
		b = append(b, acl(audited)...)
	}
	if list != nil {
		put32(b[16:], len(b))
		b = append(b, acl(list)...)
	}
	put32(b[4:], len(b))
	b = append(b, owner...)
	put32(b[8:], len(b))
	return append(b, group...)
}

var (
	testAdmins, testUsers, testSystem = sidOf(5, 32, 544), sidOf(5, 32, 545), sidOf(5, 18)
	testAudit                         = []testACE{{2, 0xc3, 0x10000, sidOf(1, 0)}}
)

func testRights(n int) []byte {
	return descriptor(0x9404, sidOf(5, 20), testAdmins, nil, []testACE{
		{0, 3, 0x1f01ff, testAdmins}, {0, 3, 0x1200a9, testUsers}, {0, 3, 0x1301bf, sidOf(5, 21, 1, 2, 3, 1000+uint32(n))}})
}

// The descriptor of the first folder is found where each of the ways to make and to change
// a volume leaves it: on real volumes of mkntfs, of ntfs-3g and of Windows.
func TestRightsOfTheFirstFolder(t *testing.T) {
	signedIn := sidOf(5, 11)
	mkntfs := descriptor(0x8004, testSystem, testSystem, nil, []testACE{
		{0, 0, 0x1f01ff, testAdmins}, {0, 11, 0x10000000, testAdmins}, {0, 0, 0x1f01ff, testSystem}, {0, 11, 0x10000000, testSystem},
		{0, 0, 0x1301bf, signedIn}, {0, 11, 0xe0010000, signedIn}, {0, 0, 0x1200a9, testUsers}, {0, 11, 0xa0000000, testUsers}})
	for file, want := range map[string][]byte{"mkntfs": mkntfs, "many-512": testRights(65), "many-4096": testRights(65), "many-65536": testRights(65)} {
		b := zipped(t, "testdata/ntfs-rights/"+file+".gz")
		f, no, err := describeNTFS(bytes.NewReader(b), 0, int64(len(b)))
		if err != nil || no != nil || f.NoRights != "" || !bytes.Equal(f.Rights, want) {
			t.Errorf("%s: %v %+v %+v\n%x, not\n%x", file, err, no, f, f.Rights, want)
		}
	}
	// Two that Windows made. Its group is the machine's own.
	for _, file := range []string{"2008r2-new", "2025-64k"} {
		d, _ := readCaught(t, "testdata/ntfs-journal/"+file+".gz")
		v, _, err := readNTFSBoot(d, 0, d.size)
		if err != nil {
			t.Fatal(err)
		}
		got, err := v.rootRights()
		if err != nil || len(got) != 228 {
			t.Errorf("%s: %v %x", file, err, got)
			continue
		}
		group := got[200:]
		want := descriptor(0x8004, testAdmins, group, nil, []testACE{
			{0, 3, 0x1f01ff, testAdmins}, {0, 3, 0x1f01ff, testSystem}, {0, 11, 0x10000000, sidOf(3, 0)}, {0, 3, 0x1200a9, testUsers},
			{0, 2, 4, testUsers}, {0, 10, 2, testUsers}, {0, 0, 0x1200a9, sidOf(1, 0)}})
		if !bytes.Equal(got, want) || le32b(group[8:]) != 21 || le32b(group[24:]) != 513 {
			t.Errorf("%s:\n%x, not\n%x", file, got, want)
		}
	}
}

// Every number leads to its own descriptor, also through the blocks below the root of the
// index, and a number that nobody has to none.
func TestRightsByNumber(t *testing.T) {
	for _, cluster := range []string{"512", "4096", "65536"} {
		b := zipped(t, "testdata/ntfs-rights/many-"+cluster+".gz")
		v, err := openNTFS(bytes.NewReader(b), 0, int64(len(b)))
		if err != nil {
			t.Fatal(err)
		}
		for n := 0; n < 130; n++ {
			if got, err := v.sharedRights(uint32(0x102 + n)); err != nil || !bytes.Equal(got, testRights(n)) {
				t.Errorf("clusters of %s, number %d: %v %x", cluster, n, err, got)
			}
		}
		for _, n := range []uint32{0, 0xff, 0x185, 0xffffffff} {
			if got, err := v.sharedRights(n); err == nil {
				t.Errorf("clusters of %s: number %#x, which nobody has, gives %x", cluster, n, got)
			}
		}
	}
}

// Damage leads to the second copy or to a word, never to another descriptor.
func TestRightsOfADamagedVolume(t *testing.T) {
	b := zipped(t, "testdata/ntfs-rights/many-4096.gz")
	whole := append([]byte(nil), b...)
	size, want := int64(len(b)), testRights(65)
	v, err := openNTFS(bytes.NewReader(b), 0, size)
	if err != nil {
		t.Fatal(err)
	}
	runs, _, _, _ := v.data(recSecure, "$SDS", true)
	place, length, err := v.rightsPlace(0x184)
	if err != nil {
		t.Fatal(err)
	}
	spoil := func(off int64) {
		for _, q := range runs {
			if from := q.VCN * v.cs; off >= from && off < from+q.N*v.cs {
				b[q.LCN*v.cs+off-from] ^= 1
			}
		}
	}
	spoil(place + 40)
	if got, err := v.rootRights(); err != nil || !bytes.Equal(got, want) {
		t.Errorf("the first copy is damaged: %v %x", err, got)
	}
	spoil(place + sdsBlock + int64(length) - 1)
	f, no, err := describeNTFS(bytes.NewReader(b), 0, size)
	if err != nil || no != nil || f.Rights != nil || !strings.Contains(f.NoRights, "number 388 is not where the index has it") {
		t.Errorf("both copies are damaged: %v %+v %+v", err, no, f)
	}
	copy(b, whole)
	index, _, _, _ := v.stream(recSecure, attrIndexAlloc, "$SII", false)
	each := func(do func(block []byte)) {
		for _, q := range index {
			do(b[q.LCN*v.cs:][:q.N*v.cs])
		}
	}
	// The index has the place of a neighbour, whose descriptor is as long and whole.
	at, _, _ := v.rightsPlace(0x110)
	next, _, _ := v.rightsPlace(0x111)
	is, says := binary.LittleEndian.AppendUint64([]byte{0x10, 1, 0, 0}, uint64(at)), binary.LittleEndian.AppendUint64([]byte{0x10, 1, 0, 0}, uint64(next))
	each(func(block []byte) { copy(block, bytes.ReplaceAll(block, is, says)) })
	if place, _, err := v.rightsPlace(0x110); err != nil || place != next {
		t.Fatalf("the test did not change the index: %v %d", err, place)
	}
	if got, err := v.sharedRights(0x110); err == nil {
		t.Errorf("the index leads to a neighbour: %x", got)
	}
	copy(b, whole)
	// A block of the index was written in part.
	each(func(block []byte) { block[511]++ })
	if _, err := v.rootRights(); err == nil || err.Error() != "the index of its descriptors: it was written in part only" {
		t.Errorf("a block of the index is damaged: %v", err)
	}
	copy(b, whole)
	// Anywhere in $Secure and its index. (The folder's own record says only a number: another
	// one would be right by itself.)
	r := rand.New(rand.NewSource(7))
	record := v.mft[0].LCN*v.cs + recSecure*v.rec
	right := 0
	for i := 0; i < 4000; i++ {
		at, n := record, v.rec
		if i%2 == 1 {
			q := index[r.Intn(len(index))]
			at, n = q.LCN*v.cs, q.N*v.cs
		}
		for k := r.Intn(3); k >= 0; k-- {
			b[at+r.Int63n(n)] = byte(r.Intn(256))
		}
		if got, err := v.rootRights(); err == nil && !bytes.Equal(got, want) {
			t.Fatalf("damage %d gives %x", i, got)
		} else if err == nil {
			right++
		}
		copy(b[at:at+n], whole[at:at+n])
	}
	if right < 400 || right > 3600 {
		t.Errorf("%d of 4000 damages did not matter: the test does not test much", right)
	}
}

// Only the owner, the group and the list of who may do what go over, and only from a
// descriptor that is whole.
func TestRightsOnly(t *testing.T) {
	list := []testACE{{0, 3, 0x1f01ff, testAdmins}, {1, 3, 0x2, testUsers}}
	plain := descriptor(0x9507, testSystem, testAdmins, nil, list) // 20 bytes, the list with 56, 12, 16
	change := func(b []byte, do func(b []byte)) []byte {
		b = append([]byte(nil), b...)
		do(b)
		return b
	}
	wide := change(append(append([]byte(nil), plain[:20+56]...), make([]byte, 100+12+16)...), func(b []byte) { // room in the list that is not used
		put16(b[22:], 56+100)
		copy(b[20+156:], plain[20+56:])
		put32(b[4:], 20+156)
		put32(b[8:], 20+156+12)
	})
	for _, c := range []struct {
		name       string
		give, want []byte // no want: it is refused
	}{
		{"as it is", plain, plain},
		{"something is audited", descriptor(0xfff7&^0xd0, testSystem, testAdmins, testAudit, list), plain},
		{"room that is not used", wide, plain},
		{"a list of nobody", descriptor(0x8004, testSystem, testAdmins, nil, []testACE{}), descriptor(0x8004, testSystem, testAdmins, nil, []testACE{})},
		{"no list: everybody", descriptor(0x8004, testSystem, testAdmins, nil, nil), descriptor(0x8004, testSystem, testAdmins, nil, nil)},
		{"a list that does not count", descriptor(0x8000, testSystem, testAdmins, nil, list), descriptor(0x8000, testSystem, testAdmins, nil, nil)},
		{"nothing", nil, nil},
		{"another version", change(plain, func(b []byte) { b[0] = 2 }), nil},
		{"in pieces", change(plain, func(b []byte) { b[3] &^= 0x80 }), nil},
		{"no owner", change(plain, func(b []byte) { put32(b[4:], 0) }), nil},
		{"the group behind its end", change(plain, func(b []byte) { put32(b[8:], len(b)-4) }), nil},
		{"the group longer than it", change(plain, func(b []byte) { b[20+56+12+1] = 3 }), nil},
		{"an account of another version", change(plain, func(b []byte) { b[20+56] = 9 }), nil},
		{"the list behind its end", change(plain, func(b []byte) { put32(b[16:], len(b)-7) }), nil},
		{"the list in its head", change(plain, func(b []byte) { put32(b[16:], 12) }), nil},
		{"the list longer than it", change(plain, func(b []byte) { put16(b[22:], 1000) }), nil},
		{"more lines than the list has", change(plain, func(b []byte) { put16(b[24:], 3) }), nil},
		{"a line longer than the list", change(plain, func(b []byte) { put16(b[28+24+2:], 28) }), nil},
		{"a line without length", change(plain, func(b []byte) { put16(b[28+2:], 0) }), nil},
		{"a list of another kind", change(plain, func(b []byte) { b[20] = 7 }), nil},
	} {
		got, err := rightsOnly(c.give)
		if (err != nil) != (c.want == nil) || !bytes.Equal(got, c.want) {
			t.Errorf("%s: %v\n%x, not\n%x", c.name, err, got, c.want)
		}
	}
	for n := range plain { // cut off anywhere
		if got, err := rightsOnly(plain[:n]); err == nil {
			t.Errorf("%d of %d bytes give %x", n, len(plain), got)
		}
	}
}
