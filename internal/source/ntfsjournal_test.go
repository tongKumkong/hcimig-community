package source

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Volumes that a Windows was working on when they were caught, without anything being
// brought to the disk first, and what Windows itself made of them.
//
// testdata/ntfs-journal has them, only as much of each as the journal is about: made by a
// small program that writes, renames and deletes files, on a Windows Server 2025 (journal
// version 2.0) and a Server 2008 R2 (1.1), 2026-12-26. A shadow copy of the volume that
// their disk file lay on held them still. For every structure that the journal changes the
// file has a sum of what it was after Windows had opened another copy of the same volume.
// Some are otherwise there: Windows writes to a volume that it opens, and it left out
// changes (ntfsjournal.go says which). For those the sum is that of what is made here;
// chkdsk of the same Windows found nothing wrong with any of these volumes as they are made
// here. With 2008r2-new.gz, whose journal had just begun anew, it did find wrong names in
// the folders as Windows itself had made it.
//
// TestJournalAsWindowsAppliesIt/make writes them, from HCIMIG_CAUGHT: a folder with
// NAME.vhd, as it was caught, and NAME-win.vhd.

type caughtVolume struct {
	What    string
	Size    int64
	Cluster int64
	After   map[string]string // "LCN+byte MAGIC length" of a structure: the sum of what it says, and its LSN ("-": what was taken back)
	Own     map[string]string // the same of what is made here, where Windows has it otherwise
}

// says is what a structure means, without what differs from one writing to the next: its
// update sequence, and bytes that belong to nothing. lsn: the last change that it notes.
func says(b []byte, magic string) (s, lsn string) {
	b = append([]byte(nil), b...)
	if string(b[:4]) != magic {
		return "no " + magic, ""
	}
	if err := unprotect(b, magic); err != nil {
		return err.Error(), ""
	}
	lsn = fmt.Sprintf("%x", le64u(b[8:]))
	if magic == "INDX" {
		return fmt.Sprintf("%x %x", b[24:40], b[24+int(le32b(b[24:])):24+int(le32b(b[28:]))]), lsn
	}
	s = fmt.Sprintf("sequence %d links %d flags %x base %x next %d", le16(b[16:]), le16(b[18:]), le16(b[22:]), le64u(b[32:]), le16(b[40:]))
	for off := le16(b[20:]); off+8 < int(le32b(b[24:])) && le32b(b[off:]) != attrEnd; {
		n := int(le32b(b[off+4:]))
		if n < 24 || off+n > len(b) {
			return s + " broken", lsn
		}
		a := b[off : off+n]
		if a[8] != 0 {
			s += fmt.Sprintf("\n%d %x", n, a) // (the run list ends with a zero; what follows is counted in)
		} else {
			s += fmt.Sprintf("\n%d %x %x", n, a[:le16(a[20:])], a[le16(a[20:]):le16(a[20:])+int(le32b(a[16:]))])
		}
		off += n
	}
	return s, lsn
}

func sum(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))[:16] }

// caughtDisk is such a volume: what was not kept of it reads as an error.
type caughtDisk struct {
	size, cs int64
	have     map[int64][]byte
	asked    map[int64]bool
	from     io.ReaderAt
	wrote    int64
	synced   int
	fail     error
}

func (d *caughtDisk) ReadAt(p []byte, off int64) (int, error) {
	for n := 0; n < len(p); {
		lcn, in := (off+int64(n))/d.cs, (off+int64(n))%d.cs
		b := d.have[lcn]
		if b == nil && d.from != nil {
			b = make([]byte, d.cs)
			if _, err := d.from.ReadAt(b, lcn*d.cs); err != nil {
				return n, err
			}
			d.have[lcn] = b
		}
		if b == nil {
			return n, fmt.Errorf("cluster %d was not kept", lcn)
		}
		d.asked[lcn] = true
		n += copy(p[n:], b[in:])
	}
	return len(p), nil
}

func (d *caughtDisk) WriteAt(p []byte, off int64) (int, error) {
	if d.fail != nil {
		return 0, d.fail
	}
	d.wrote += int64(len(p))
	for n := 0; n < len(p); {
		lcn, in := (off+int64(n))/d.cs, (off+int64(n))%d.cs
		b := append([]byte(nil), d.have[lcn]...)
		if len(b) == 0 {
			b = make([]byte, d.cs)
		}
		n += copy(b[in:], p[n:])
		d.have[lcn] = b
	}
	return len(p), nil
}

func (d *caughtDisk) Sync() error { d.synced++; return nil }

func readCaught(t *testing.T, name string) (*caughtDisk, caughtVolume) {
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var v caughtVolume
	r := bufio.NewReader(z)
	head, err := r.ReadBytes('\n')
	if err != nil || json.Unmarshal(head, &v) != nil {
		t.Fatal(name, err)
	}
	d := &caughtDisk{size: v.Size, cs: v.Cluster, have: map[int64][]byte{}, asked: map[int64]bool{}}
	for {
		b := make([]byte, 8+v.Cluster)
		if _, err := io.ReadFull(r, b); err == io.EOF {
			return d, v
		} else if err != nil {
			t.Fatal(name, err)
		}
		d.have[int64(le64u(b))] = b[8:]
	}
}

// structures are the places that the journal changed, as the keys of After.
func (j *journal) structures() (keys []string) {
	for at, x := range j.touched {
		keys = append(keys, fmt.Sprintf("%d+%d %s %d", at[0], at[1], x.magic, x.n))
	}
	sort.Strings(keys)
	return keys
}

func structureAt(r io.ReaderAt, cs int64, key string) (s, lsn string) {
	f := strings.Fields(key)
	at := strings.Split(f[0], "+")
	lcn, _ := strconv.ParseInt(at[0], 10, 64)
	in, _ := strconv.ParseInt(at[1], 10, 64)
	n, _ := strconv.Atoi(f[2])
	b := make([]byte, n)
	if _, err := r.ReadAt(b, lcn*cs+in); err != nil {
		return err.Error(), ""
	}
	return says(b, f[1])
}

func TestJournalAsWindowsAppliesIt(t *testing.T) {
	if from := os.Getenv("HCIMIG_CAUGHT"); from != "" {
		t.Run("make", func(t *testing.T) { makeCaught(t, from) })
	}
	files, _ := filepath.Glob("testdata/ntfs-journal/*.gz")
	if len(files) < 6 {
		t.Fatal("caught volumes are missing")
	}
	for _, name := range files {
		t.Run(strings.TrimSuffix(filepath.Base(name), ".gz"), func(t *testing.T) {
			d, want := readCaught(t, name)
			line, err := ApplyJournal(d, d.size)
			if err != nil {
				t.Fatal(err)
			}
			t.Log(want.What, "-", line)
			if !strings.HasPrefix(line, "applied: ") || len(want.After) == 0 {
				t.Fatal(line)
			}
			wrong := 0
			for key, w := range want.After {
				w := strings.Fields(w)
				if got, lsn := structureAt(d, d.cs, key); sum(got) != w[0] || w[1] != "-" && w[1] != lsn {
					if wrong++; wrong < 4 {
						t.Errorf("%s is not as Windows has it (LSN %s, not %s):\n%s", key, lsn, w[1], got)
					}
				}
			}
			if wrong > 0 {
				t.Errorf("%d of %d structures are not as Windows has them", wrong, len(want.After))
			}
			for key, w := range want.Own {
				if got, _ := structureAt(d, d.cs, key); sum(got) != w {
					t.Errorf("%s is not as it was when chkdsk found nothing wrong with it:\n%s", key, got)
				}
			}
			v, mirror, _ := readNTFSBoot(d, 0, d.size)
			one, two := make([]byte, 4*v.rec), make([]byte, 4*v.rec)
			_, err1 := d.ReadAt(one, v.mft[0].LCN*d.cs)
			if _, err := d.ReadAt(two, mirror*d.cs); err != nil || err1 != nil || !bytes.Equal(one, two) {
				t.Error("the second copy of the first file records is not as the first:", err1, err)
			}
			before := d.wrote
			if line, err := ApplyJournal(d, d.size); err != nil || line != "nothing to do: Windows has closed the volume" || d.wrote != before {
				t.Errorf("the second time: %q, %v, %d bytes written", line, err, d.wrote-before)
			}
		})
	}
}

// journalOf opens the journal of a caught volume.
func (d *caughtDisk) journalOf(t *testing.T) *journal {
	v, _, err := readNTFSBoot(d, 0, d.size)
	if err != nil {
		t.Fatal(err)
	}
	l, closed, err := v.openLog()
	if closed || err != nil {
		t.Fatal(closed, err)
	}
	return &journal{ntfsLog: l, v: v, clusters: map[int64][]byte{}, changed: map[int64]bool{}, touched: map[[2]int64]touchedAt{}}
}

// put writes a page of the journal, with its protection.
func (l *ntfsLog) put(t *testing.T, d *caughtDisk, off int64, p []byte) {
	if err := protect(p); err != nil {
		t.Fatal(err)
	}
	for _, q := range l.runs {
		if at := off - q.VCN*d.cs; at >= 0 && at < q.N*d.cs {
			wrote := d.wrote
			d.WriteAt(p, q.LCN*d.cs+at)
			d.wrote = wrote
			return
		}
	}
	t.Fatal("no such page")
}

// What is not understood changes nothing on the volume.
func TestJournalNotUnderstood(t *testing.T) {
	// inRecord changes a record of the journal that is applied: the last that pick takes.
	inRecord := func(pick func(c *change) bool, do func(b []byte)) func(*testing.T, *caughtDisk) {
		return func(t *testing.T, d *caughtDisk) {
			j := d.journalOf(t)
			var put func()
			r, err := j.record(j.restart)
			if err != nil {
				t.Fatal(err)
			}
			for r = j.next(r); r != nil; r = j.next(r) {
				c, err := r.change()
				off := int64(r.lsn&(1<<j.placeBits-1)) << 3
				page := off &^ (j.page - 1)
				if r.kind != 1 || err != nil || !pick(c) || j.tails[page] != nil || int(off-page)+j.head+80 > int(j.page) {
					continue
				}
				put = func() {
					p := append([]byte(nil), j.at(page)...)
					do(p[int(off-page)+j.head:])
					j.put(t, d, page, p)
				}
			}
			put()
		}
	}
	first := func(at int, n int) func(*testing.T, *caughtDisk) { // both of its first pages
		return func(t *testing.T, d *caughtDisk) {
			j := d.journalOf(t)
			for off := int64(0); off < 2*j.page; off += j.page {
				p := j.logPage(off, "RSTR")
				put16(p[at:], n)
				j.put(t, d, off, p)
			}
		}
	}
	added := func(c *change) bool { return c.redo == jBlockAdd || c.redo == jRootAdd }
	for _, c := range []struct {
		name, says string
		do         func(*testing.T, *caughtDisk)
	}{
		{"a later version", "version 3.1: not known here", first(28, 3)},
		{"other pages", "pages of 4096 and 8192 bytes: not known here", first(20, 8192)},
		{"a kind of change that nobody has seen", "(0x23): a kind of change that is not known here", inRecord(added, func(b []byte) { put16(b, 0x23) })},
		{"a record that holds less than it says", "a record of its journal says more than it holds", inRecord(added, func(b []byte) { put16(b[4:], 0xF000) })},
		{"a change where nothing like it is", "what it changes is not there", inRecord(added, func(b []byte) { put16(b[18:], le16(b[18:])+4) })},
		{"a place outside the volume", "it lies outside the volume", inRecord(func(c *change) bool { return len(c.lcns) > 0 && changesPlace(c.redo) }, func(b []byte) { put64(b[32:], 1<<40) })},
		{"a number that leads nowhere", "the last checkpoint of its journal: no record of the journal lies there", func(t *testing.T, d *caughtDisk) {
			j := d.journalOf(t)
			for off := int64(0); off < 2*j.page; off += j.page {
				p := j.logPage(off, "RSTR")
				ra := p[le16(p[24:]):]
				put64(ra[le16(ra[22:])+8:], j.restart+1)
				j.put(t, d, off, p)
			}
		}},
		{"a disk that does not write", "no more", func(t *testing.T, d *caughtDisk) { d.fail = fmt.Errorf("no more") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, _ := readCaught(t, "testdata/ntfs-journal/2008r2-files.gz")
			c.do(t, d)
			line, err := ApplyJournal(d, d.size)
			if err == nil || !strings.Contains(err.Error(), c.says) || line != "" {
				t.Errorf("%q, %v, not %q", line, err, c.says)
			}
			if d.wrote != 0 || d.synced != 0 {
				t.Errorf("%d bytes were written", d.wrote)
			}
		})
	}
}

// Damage anywhere: an answer, and nothing written when it is an error.
func TestJournalDamaged(t *testing.T) {
	d, _ := readCaught(t, "testdata/ntfs-journal/2025-mixed.gz")
	var lcns []int64
	for lcn := range d.have {
		lcns = append(lcns, lcn)
	}
	sort.Slice(lcns, func(a, b int) bool { return lcns[a] < lcns[b] })
	was, rnd := d.have, rand.New(rand.NewSource(20261226))
	refused, applied := 0, 0
	for n := 0; n < 600; n++ {
		d := &caughtDisk{size: d.size, cs: d.cs, have: map[int64][]byte{}, asked: map[int64]bool{}}
		for lcn, b := range was {
			d.have[lcn] = b
		}
		what := ""
		for k := 0; k <= n%12; k++ {
			lcn, at := lcns[rnd.Intn(len(lcns))], rnd.Intn(int(d.cs))
			b := append([]byte(nil), d.have[lcn]...)
			b[at] ^= byte(1 + rnd.Intn(255))
			d.have[lcn] = b
			what += fmt.Sprintf(" cluster %d byte %d", lcn, at)
		}
		line, err := ApplyJournal(d, d.size)
		switch {
		case err != nil && (d.wrote != 0 || line != ""):
			t.Errorf("%s: %v, and %d bytes were written", what, err, d.wrote)
		case err != nil:
			refused++
		default:
			applied++
		}
	}
	t.Logf("refused %d, applied %d", refused, applied)
	if refused < 60 || applied < 60 {
		t.Error("the damage does not reach both")
	}
}

// How long the index block is that a change is about, when no record has named its stream.
func TestJournalUnnamedStream(t *testing.T) {
	block, other := make([]byte, 4096), make([]byte, 4096)
	copy(block, "INDX")
	put16(block[6:], 9)
	put32(block[32:], 4096-24)
	j := &journal{v: &rawNTFS{cs: 4096, clusters: 10}, clusters: map[int64][]byte{5: block, 6: other}, streams: map[int]openStream{1: {typ: attrIndexAlloc, block: 8192}, 2: {typ: attrData}}}
	for _, c := range []struct {
		what string
		attr int
		op   int
		lcn  int64
		data []byte
		n    int
	}{
		{"a folder's stream says it", 1, jBlockAdd, 6, nil, 8192},
		{"another stream", 2, jContent, 5, make([]byte, 64), 0},
		{"no name, and an index block lies there", 3, jBlockAdd, 5, nil, 4096},
		{"no name, and it is written whole", 3, jContent, 6, block, 4096},
		{"no name, and nothing of the kind lies there", 3, jContent, 6, make([]byte, 64), 0},
	} {
		if n, err := j.indexBlock(&change{attr: c.attr, lcns: []int64{c.lcn}}, c.op, c.data); err != nil || n != c.n {
			t.Errorf("%s: %d, %v, not %d", c.what, n, err, c.n)
		}
	}
}

// Two kinds of changes that none of the caught volumes has.
func TestJournalRareKinds(t *testing.T) {
	b := fileRecord(1024, false, resAttr(attrFileName, "", make([]byte, 66)))
	used := int(le32b(b[24:]))
	end := []byte{0xFF, 0xFF, 0xFF, 0xFF, 0, 0, 0, 0}
	if err := changeRecord(b, &change{record: le16(b[20:])}, jEndRecord, end); err != nil || int(le32b(b[24:])) != le16(b[20:])+8 || le32b(b[le16(b[20:]):]) != attrEnd {
		t.Errorf("the end of a file record (was %d): %v, %x", used, err, b[:80])
	}
	if err := changeRecord(b, &change{record: le16(b[20:]) + 8}, jEndRecord, end); err != errOddPlace {
		t.Error("an end behind the end:", err)
	}
	x := make([]byte, 4096)
	put32(x[24:], 40)    // its entries begin
	put32(x[28:], 40+48) // how far they go
	put32(x[32:], 4096-24)
	e := x[64:]
	put16(e, 24) // the data of the entry begins, its length
	put16(e[2:], 8)
	put16(e[8:], 32)
	put16(e[10:], 8)
	put16(x[64+32+8:], 16)
	put16(x[64+32+12:], 2)
	if err := changeBlock(x, &change{attrOff: 64}, jBlockData, []byte("12345678")); err != nil || string(e[24:32]) != "12345678" {
		t.Errorf("the data of an entry: %v, %x", err, x[:120])
	}
	if err := changeBlock(x, &change{attrOff: 64}, jBlockData, []byte("123456789")); err != errOddPlace {
		t.Error("more data than the entry has:", err)
	}
	if err := changeBlock(x, &change{attrOff: 72}, jBlockData, []byte("1")); err != errOddPlace {
		t.Error("no entry begins there:", err)
	}
}

// makeCaught writes the files in testdata.
func makeCaught(t *testing.T, from string) {
	files, _ := filepath.Glob(filepath.Join(from, "*-win.vhd"))
	for _, name := range files {
		name = strings.TrimSuffix(filepath.Base(name), "-win.vhd")
		open := func(file string) *io.SectionReader {
			b, err := os.ReadFile(filepath.Join(from, file))
			if err != nil {
				t.Fatal(err)
			}
			at := int64(le32b(b[446+8:])) * 512
			// The numbers in the names of the accounts are those of the machine it ran on.
			// (The last two bytes of a sector are kept in the head of its structure.)
			account := []byte{1, 5, 0, 0, 0, 0, 0, 5, 21, 0, 0, 0}
			for i, k := 0, 0; k >= 0 && i+24 < len(b); i += k + 1 {
				if k = bytes.Index(b[i:], account); k < 0 {
					break
				}
				for n := range [12]int{} {
					if x := i + k + 12 + n; x%512 < 510 && x < len(b) {
						b[x] = []byte{1, 0, 0, 0, 2, 0, 0, 0, 3, 0, 0, 0}[n]
					}
				}
			}
			return io.NewSectionReader(bytes.NewReader(b), at, int64(len(b))-at)
		}
		was, win := open(name+".vhd"), open(name+"-win.vhd")
		boot := make([]byte, 512)
		was.ReadAt(boot, 0)
		cs := int64(le16(boot[11:])) * int64(boot[13])
		if boot[13] > 128 {
			cs = int64(le16(boot[11:])) << uint(256-int(boot[13]))
		}
		d := &caughtDisk{size: was.Size(), cs: cs, have: map[int64][]byte{}, asked: map[int64]bool{}, from: was}
		v, _, err := readNTFSBoot(d, 0, d.size)
		if err != nil {
			t.Fatal(name, err)
		}
		kinds, last := map[bool]map[int]int{false: {}, true: {}}, map[[2]int64]string{}
		j, err := v.replay(func(op int, back bool, lcn, off int64) {
			kinds[back][op]++
			if last[[2]int64{lcn, off}] = fmt.Sprintf("%x", op); back {
				last[[2]int64{lcn, off}] = "back"
			}
		})
		if err != nil || j == nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		which := map[bool]string{true: "Server 2008 R2", false: "Server 2025"}[strings.HasPrefix(name, "w08")]
		c := caughtVolume{What: fmt.Sprintf("%s, clusters of %d bytes", which, cs), Size: d.size, Cluster: cs, After: map[string]string{}, Own: map[string]string{}}
		other, odd := []string{}, map[string]int{}
		for _, key := range j.structures() {
			mine, lsn := structureAt(j, cs, key)
			theirs, its := structureAt(win, cs, key)
			if os.Getenv("HCIMIG_CAUGHT_ALL") != "" {
				t.Logf("LSN %s %s: %s, same content %v", lsn, its, key, mine == theirs)
			}
			switch {
			case mine != theirs:
				other, c.Own[key] = append(other, key+": "+whereApart(mine, theirs)), sum(mine)
			case lsn == its:
				c.After[key] = sum(theirs) + " " + its
			default:
				c.After[key] = sum(theirs) + " -"
				var at [2]int64
				fmt.Sscanf(key, "%d+%d", &at[0], &at[1])
				odd[last[at]]++
			}
		}
		// What it takes: the clusters that were read.
		var lcns []int64
		for lcn := range d.asked {
			lcns = append(lcns, lcn)
		}
		sort.Slice(lcns, func(a, b int) bool { return lcns[a] < lcns[b] })
		// Of the first one what describes the volume. The rest is a program of Microsoft's.
		for i := range d.have[0] {
			if i >= 84 && i != 510 && i != 511 {
				d.have[0][i] = 0
			}
		}
		var out bytes.Buffer
		z, _ := gzip.NewWriterLevel(&out, gzip.BestCompression)
		head, _ := json.Marshal(c)
		z.Write(append(head, '\n'))
		for _, lcn := range lcns {
			var n [8]byte
			binary.LittleEndian.PutUint64(n[:], uint64(lcn))
			z.Write(n[:])
			z.Write(d.have[lcn])
		}
		z.Close()
		t.Logf("%s: %d bytes, %d clusters, %d changed structures, %d as Windows has them; applied %d of %d, taken back %d; kinds %x, taken back %x\n   the same but for the LSN, by the last change: %v\n   not compared: %s", name, out.Len(), len(lcns), len(j.touched), len(c.After), j.applied, j.records, j.undone, kinds[false], kinds[true], odd, strings.Join(other, "\n      "))
		if to := os.Getenv("HCIMIG_CAUGHT_TO"); to != "" {
			if err := os.WriteFile(filepath.Join(to, name+".gz"), out.Bytes(), 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func whereApart(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	cut := func(s string) string {
		s = s[i:]
		if len(s) > 60 {
			s = s[:60]
		}
		return s
	}
	return fmt.Sprintf("from %d on %q, Windows %q", i, cut(a), cut(b))
}
