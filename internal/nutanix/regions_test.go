package nutanix

import (
	"reflect"
	"sync"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// covers: every byte of [off, off+n) lies in one of the extents.
func covers(ext []transfer.Extent, off, n int64) bool {
	for _, e := range ext {
		if e.Offset <= off && e.Offset+e.Length >= off+n {
			return true
		}
	}
	return false
}

// twoPasses: a first pass, then what write does to the VM's first disk, then
// a second pass; the second pass's disk and the token it asks with.
func twoPasses(t *testing.T, f *fake, c *Client, write func()) (*Disk, string) {
	t.Helper()
	s1 := passAt(t, c, t0, false)
	tok := tokens(t, s1)["scsi.0"]
	s1.Close()
	write()
	s2 := passAt(t, c, t0.Add(time.Hour), false)
	t.Cleanup(func() { s2.Close() })
	return diskByKey(t, s2, "scsi.0"), tok
}

// A Prism whose answer about more than 4,000 regions leaves some out: every
// write is named all the same.
func TestChangedRegionsManyRegions(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	f.crtBlock, f.crtFault = 512, 4000
	c := connectT(t, f, nil)
	c.crt.partMin = 1 << 20
	const n = 5000
	d, tok := twoPasses(t, f, c, func() {
		for i := 0; i < n; i++ {
			f.writeDisk(1, 1<<20+i*1024, []byte("written"))
		}
	})
	ext, err := d.ChangedSince(tok)
	if err != nil {
		t.Fatal(err)
	}
	if len(ext) != n {
		t.Fatalf("%d regions named, %d written", len(ext), n)
	}
	missed := 0
	for i := int64(0); i < n; i++ {
		if !covers(ext, 1<<20+i*1024, 512) {
			missed++
		}
	}
	if missed > 0 {
		t.Fatalf("%d of %d writes are not named", missed, n)
	}
}

// failedParts notes what a hook refused.
type failedParts struct {
	mu sync.Mutex
	n  map[int64]int
}

func (p *failedParts) add(start int64) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.n == nil {
		p.n = map[int64]int{}
	}
	p.n[start]++
	return p.n[start]
}

// A part of the disk that Prism never answers for is compared, not the disk.
func TestChangedRegionsOnePartFails(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	c.crt.part, c.crt.partMin, c.crt.partSlow, c.crt.partMax = 1<<20, 1<<20, 1<<20, 2<<20 // (however fast it answers, no part is all of the disk)
	d, tok := twoPasses(t, f, c, func() { f.writeDisk(1, 9<<20, []byte("written")) })
	f.crtHook = func(start, end int64) int {
		if start < 4<<20 && end > 3<<20 {
			return 500
		}
		return 0
	}
	ext, err := d.ChangedSince(tok)
	if err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, e := range ext {
		sum += e.Length
	}
	if !covers(ext, 9<<20, 512) || !covers(ext, 3<<20, 1<<20) || sum > 3<<20 {
		t.Fatalf("named %v (%d bytes)", ext, sum)
	}
}

// Prism restarts while it is asked: the question goes on where it was.
func TestChangedRegionsPrismRestarts(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	d, tok := twoPasses(t, f, c, func() { f.writeDisk(1, 9<<20, []byte("written")) })
	f.failNext("POST", v3Base+"/data/changed_regions", 503, 9, `{"message":"starting"}`)
	ext, err := d.ChangedSince(tok)
	if err != nil {
		t.Fatal(err)
	}
	if len(ext) != 1 || ext[0].Offset != 9<<20 {
		t.Fatalf("named %v", ext)
	}
}

// A question that takes too long is asked again about less of the disk.
func TestChangedRegionsSilent(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	c.crt.wait, c.crt.partSlow = 100*time.Millisecond, 1<<20
	d, tok := twoPasses(t, f, c, func() { f.writeDisk(1, 9<<20, []byte("written")) })
	var silent failedParts
	f.crtHook = func(start, end int64) int {
		if end-start > 4<<20 {
			silent.add(start)
			return crtSilent
		}
		return 0
	}
	ext, err := d.ChangedSince(tok)
	if err != nil {
		t.Fatal(err)
	}
	if len(ext) != 1 || ext[0].Offset != 9<<20 {
		t.Fatalf("named %v", ext)
	}
	if len(silent.n) == 0 {
		t.Fatal("the disk was never asked about in one question")
	}
}

// Prism takes no question that ends before the disk does: the disk is asked
// about in one, as before.
func TestChangedRegionsPartsRefused(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	c.crt.part = 1 << 20
	d, tok := twoPasses(t, f, c, func() { f.writeDisk(1, 9<<20, []byte("written")) })
	f.crtHook = func(start, end int64) int {
		if end < d.size {
			return 400
		}
		return 0
	}
	ext, err := d.ChangedSince(tok)
	if err != nil || len(ext) != 1 || ext[0].Offset != 9<<20 {
		t.Fatalf("named %v, %v", ext, err)
	}
}

// A cluster that answers for all that follows, whatever end is asked for: it is
// asked about the whole disk in one question, and so is every further disk at
// once; not in ever smaller parts that each name all the rest.
func TestChangedRegionsEndNotHeeded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		writes int
		ok     bool // so many are believed in one answer
	}{{"few", 90, true}, {"many", 150, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.addVM(legacyVM())
			f.crtBlock, f.crtNoEnd = 512, true
			c := connectT(t, f, nil)
			c.crt.part, c.crt.partMin, c.crt.regions = 2<<20, 1<<20, 100
			d, tok := twoPasses(t, f, c, func() {
				for i := 0; i < tc.writes; i++ {
					f.writeDisk(1, 10<<20+i*1024, []byte("written"))
				}
			})
			calls := func() int {
				f.mu.Lock()
				defer f.mu.Unlock()
				return f.crtCalls
			}
			for i, most := range []int{crtAtOnce + 1, 1} {
				before := calls()
				ext, err := d.ChangedSince(tok)
				if (err == nil) != tc.ok || tc.ok && len(ext) != tc.writes {
					t.Fatalf("question %d: %d regions named, %d written, %v", i+1, len(ext), tc.writes, err)
				}
				if n := calls() - before; n > most {
					t.Fatalf("question %d: %d calls, at most %d are needed", i+1, n, most)
				}
			}
		})
	}
}

// Parts and one question name the same regions, whatever the parts cut
// through.
func TestChangedRegionsPartsAgree(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	d, tok := twoPasses(t, f, c, func() {
		for _, off := range []int{0, 1<<20 - 3, 5<<20 - 100<<10, 7 << 20, 11 << 20} {
			f.writeDisk(1, off, randData(200<<10, int64(off)))
		}
	})
	one, err := d.ChangedSince(tok)
	if err != nil {
		t.Fatal(err)
	}
	c.crt.part, c.crt.partMax = 1<<20, 1<<20
	parts, err := d.ChangedSince(tok)
	if err != nil {
		t.Fatal(err)
	}
	if len(one) < 4 || !reflect.DeepEqual(one, parts) {
		t.Fatalf("one question: %v\nin parts: %v", one, parts)
	}
}

// A cluster that names a region in the part where it begins, and not again in
// the next one: nothing of the region is lost at the border.
func TestChangedRegionsNamedWhereTheyBegin(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	f.crtByStart = true
	c := connectT(t, f, nil)
	c.crt.part, c.crt.partMax = 4<<20, 4<<20
	d, tok := twoPasses(t, f, c, func() { f.writeDisk(1, 3<<20, randData(3<<20, 1)) })
	ext, err := d.ChangedSince(tok)
	if err != nil {
		t.Fatal(err)
	}
	if want := []transfer.Extent{{Offset: 3 << 20, Length: 3 << 20}}; !reflect.DeepEqual(ext, want) {
		t.Fatalf("named %v, written %v", ext, want)
	}
}

// An answer that holds nothing of what an answer has is no "nothing changed
// here": that part is compared.
func TestChangedRegionsAnswerSaysNothing(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	c.crt.part, c.crt.partMax = 4<<20, 4<<20
	d, tok := twoPasses(t, f, c, func() { f.writeDisk(1, 5<<20, []byte("written")) })
	f.crtEdit = func(ans map[string]interface{}) {
		if l := ans["region_list"].([]map[string]interface{}); len(l) > 0 {
			for k := range ans {
				delete(ans, k)
			}
		}
	}
	ext, err := d.ChangedSince(tok)
	if err != nil {
		t.Fatal(err)
	}
	if want := []transfer.Extent{{Offset: 4 << 20, Length: 4 << 20}}; !reflect.DeepEqual(ext, want) {
		t.Fatalf("named %v, want the part without an answer: %v", ext, want)
	}
}
