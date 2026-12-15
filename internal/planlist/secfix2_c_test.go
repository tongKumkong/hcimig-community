package planlist

import (
	"archive/zip"
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
)

// zipOf makes a zip with the given parts (compressed).
func zipOf(t *testing.T, parts map[string][]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for n, d := range parts {
		w, err := z.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(d)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// allocated runs fn and says how many bytes it allocated.
func allocated(fn func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	fn()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// A small zip that unpacks to one enormous CSV row is refused with words
// that say which limit was passed, and reading it allocates a few MiB, not
// a multiple of what the zip unpacks to: a list is read row by row.
func TestHugeRowIsRefusedWithoutHoldingIt(t *testing.T) {
	big := make([]byte, 0, 64<<20+16)
	big = append(big, "name\n"...)
	big = append(big, bytes.Repeat([]byte("a"), 64<<20)...)
	big = append(big, '\n')
	data := zipOf(t, map[string][]byte{"machines.csv": big})
	big = nil
	if len(data) > 1<<20 {
		t.Fatalf("the zip is %d bytes", len(data))
	}
	var err error
	n := allocated(func() { _, err = Parse(data, "list.zip", nil, DefaultLimits) })
	if err == nil || !strings.Contains(err.Error(), "row of the list is longer than 4 MiB") {
		t.Fatalf("a 64 MiB row: %v", err)
	}
	if n > 32<<20 {
		t.Fatalf("reading a 64 MiB row allocated %d MiB", n>>20)
	}

	// The same as UTF-16, and as a workbook's shared string.
	u := []byte{0xFF, 0xFE}
	for _, c := range "name\n" + strings.Repeat("b", 16<<20) + "\n" {
		u = append(u, byte(c), byte(c>>8))
	}
	data = zipOf(t, map[string][]byte{"machines.csv": u})
	u = nil
	n = allocated(func() { _, err = Parse(data, "list.zip", nil, DefaultLimits) })
	if err == nil || !strings.Contains(err.Error(), "longer than 4 MiB") {
		t.Fatalf("a UTF-16 row of 16 MiB: %v", err)
	}
	if n > 32<<20 {
		t.Fatalf("reading a UTF-16 row of 16 MiB allocated %d MiB", n>>20)
	}
	book := makeXLSX(t, false, sheetData{"vInfo", [][]string{{"VM", "Powerstate", "CPUs"}, {strings.Repeat("c", 8<<20), "poweredOn", "2"}}})
	if _, err := Parse(book, "list.xlsx", nil, DefaultLimits); err == nil || !strings.Contains(err.Error(), "longer than 4 MiB") {
		t.Fatalf("a workbook cell of 8 MiB: %v", err)
	}
}

// What is kept of a list is bounded (MaxKept): a list whose kept text
// passes it is refused with words that name the limit. A list of the size
// an enterprise has (100,000 machines from RVTools) stays well below the
// default.
func TestKeptTextIsBounded(t *testing.T) {
	var b strings.Builder
	b.WriteString("name,note,owner,folder\n")
	for i := 0; i < 5000; i++ {
		fmt.Fprintf(&b, "vm-%05d,%s,%s,%s\n", i, strings.Repeat("n", 400), strings.Repeat("o", 120), strings.Repeat("f", 400))
	}
	if _, err := Parse([]byte(b.String()), "plan.csv", nil, Limits{MaxBytes: 64 << 20, MaxUnpacked: 1 << 30, MaxRows: 100000, MaxKept: 1 << 20}); err == nil ||
		!strings.Contains(err.Error(), "more than 1 MiB of text") {
		t.Fatalf("over the kept limit: %v", err)
	}
	if l, err := Parse([]byte(b.String()), "plan.csv", nil, Limits{}); err != nil || len(l.Rows) != 5000 {
		t.Fatalf("the same list with the default limits: %v", err)
	}

	// 100,000 machines of a vInfo sheet saved as CSV, in a zip.
	var info bytes.Buffer
	info.WriteString(strings.Join(vInfoHead, ",") + "\n")
	for i := 0; i < 100000; i++ {
		row := vInfoRow(fmt.Sprintf("app-%06d.corp.example.com", i), "poweredOn", "Microsoft Windows Server 2019 (64-bit)",
			fmt.Sprintf("vm-%d", 1000+i), fmt.Sprintf("5001aaaa-0000-0000-0000-%012d", i), nil)
		for j := range row {
			row[j] = `"` + row[j] + `"`
		}
		info.WriteString(strings.Join(row, ",") + "\n")
	}
	data := zipOf(t, map[string][]byte{"RVTools_tabvInfo.csv": info.Bytes()})
	l, err := Parse(data, "export.zip", nil, DefaultLimits)
	if err != nil || len(l.Rows) != 100000 {
		t.Fatalf("100,000 machines: %v", err)
	}
	var kept int
	for i := range l.Rows {
		kept += l.Rows[i].textBytes() + len(l.Rows[i].Key) + 64
	}
	if int64(kept) > DefaultLimits.MaxKept/4 {
		t.Fatalf("100,000 machines keep %d MiB, too close to the default limit", kept>>20)
	}
}

// UTF-16 is turned into UTF-8 as it is read, with the same result as
// before: pairs of surrogates are one character, a lone surrogate is
// U+FFFD, and a row is not cut where a read ends.
func TestUTF16ReadAsAStream(t *testing.T) {
	var b strings.Builder
	b.WriteString("name,note\n")
	for i := 0; i < 3000; i++ {
		fmt.Fprintf(&b, "vm-%04d-\U0001F600,ok\n", i)
	}
	units := utf16.Encode([]rune(b.String()))
	units = append(units, utf16.Encode([]rune("lone-"))...)
	units = append(units, 0xD800)
	units = append(units, utf16.Encode([]rune("x,y\n"))...)
	for _, le := range []bool{true, false} {
		data := []byte{0xFE, 0xFF}
		if le {
			data = []byte{0xFF, 0xFE}
		}
		for _, c := range units {
			if le {
				data = append(data, byte(c), byte(c>>8))
			} else {
				data = append(data, byte(c>>8), byte(c))
			}
		}
		l, err := Parse(data, "plan.csv", nil, Limits{})
		if err != nil || len(l.Rows) != 3001 {
			t.Fatalf("little endian %v: %v", le, err)
		}
		if l.Rows[1234].Name != "vm-1234-\U0001F600" || l.Rows[3000].Name != "lone-�x" {
			t.Fatalf("little endian %v: %q %q", le, l.Rows[1234].Name, l.Rows[3000].Name)
		}
	}
}
