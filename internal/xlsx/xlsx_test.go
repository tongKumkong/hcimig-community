package xlsx

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// parts unpacks a workbook; every part must be whole XML.
func parts(t *testing.T, b []byte) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		x, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		d := xml.NewDecoder(bytes.NewReader(x))
		for {
			if _, err := d.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("%s: %v\n%s", f.Name, err, x)
			}
		}
		out[f.Name] = string(x)
	}
	return out
}

type wsCell struct {
	R    string `xml:"r,attr"`
	S    int    `xml:"s,attr"`
	T    string `xml:"t,attr"`
	V    string `xml:"v"`
	Text string `xml:"is>t"`
}

func cellsOf(t *testing.T, part string) map[string]wsCell {
	t.Helper()
	var ws struct {
		Rows []struct {
			C []wsCell `xml:"c"`
		} `xml:"sheetData>row"`
	}
	if err := xml.Unmarshal([]byte(part), &ws); err != nil {
		t.Fatal(err)
	}
	out := map[string]wsCell{}
	for _, r := range ws.Rows {
		for _, c := range r.C {
			out[c.R] = c
		}
	}
	return out
}

func TestWorkbook(t *testing.T) {
	bkk := time.FixedZone("", 7*3600)
	var b bytes.Buffer
	w := NewWriter(&b, Look{Title: "Machines & more", By: "hcimig", Made: time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)})
	if err := w.Table("Machines", []Column{{"Machine", 20}, {"Result", 14}, {"At", 0}, {"Took", 9}, {"GiB", 9}, {"Copies", 9}}); err != nil {
		t.Fatal(err)
	}
	w.Row(Text("=cmd|' /C calc'!A0"), State(Good, "Checked"), Time(time.Date(2026, 12, 25, 17, 30, 0, 0, time.UTC).In(bkk)), Took(3725.4), GiB(3<<30+1<<29), Int(12345))
	w.Row(Text(" a <b> & \"c\"\r\nd_x000D_e _x _y\x01"), Cell{}, Time(time.Time{}), Took(0), GiB(0), Int(0))
	w.Row(Long("ภาษาไทย 😀"))
	if err := w.Page("About / this: [file]?", 40, 60); err != nil {
		t.Fatal(err)
	}
	w.Row(Title("About"))
	w.Table("machines", []Column{{"A", 5}}) // the name is taken
	w.Table(strings.Repeat("ย", 40), []Column{{"A", 5}})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	p := parts(t, b.Bytes())
	c := cellsOf(t, p["xl/worksheets/sheet1.xml"])
	for ref, want := range map[string]wsCell{
		"A1": {T: "inlineStr", Text: "Machine", S: int(head)},
		"A2": {T: "inlineStr", Text: "=cmd|' /C calc'!A0"}, // text, never a formula
		"B2": {T: "inlineStr", Text: "Checked", S: int(Good)},
		"C2": {V: "46382.020833333336", S: int(moment)}, // 26 December 00:30 on that clock
		"D2": {V: "0.04311342592592592", S: int(span)},
		"E2": {V: "3.5", S: int(decimal)},
		"F2": {V: "12345", S: int(number)},
		"A3": {T: "inlineStr", Text: " a <b> & \"c\"\nd_x005F_x000D_e _x _y\uFFFD"},
		"F3": {V: "0", S: int(number)},
		"A4": {T: "inlineStr", Text: "ภาษาไทย 😀", S: int(Wrap)},
	} {
		want.R = ref
		if c[ref] != want {
			t.Errorf("%s: %+v, want %+v", ref, c[ref], want)
		}
	}
	for _, ref := range []string{"B3", "C3", "D3", "E3"} {
		if x, ok := c[ref]; ok {
			t.Errorf("%s should be empty: %+v", ref, x)
		}
	}
	one := p["xl/worksheets/sheet1.xml"]
	at := -1
	for _, e := range []string{"<sheetPr>", "<sheetViews>", "<sheetFormatPr", "<cols>", "<sheetData>", "<autoFilter ref=\"A1:F4\"/>", "<pageMargins", "<pageSetup", "<headerFooter>"} {
		if i := strings.Index(one, e); i <= at { // in this order, or Excel offers to repair the file
			t.Errorf("%s is missing or out of its place", e)
		} else {
			at = i
		}
	}
	if !strings.Contains(one, "&amp;LMachines &amp;&amp; more&amp;R") {
		t.Error("the foot of the page")
	}
	if strings.Contains(one, "<f>") || strings.Contains(p["xl/worksheets/sheet2.xml"], "autoFilter") {
		t.Error("a formula, or a filter on a page of text")
	}
	book := p["xl/workbook.xml"]
	for _, want := range []string{`name="Machines"`, `name="About   this   file"`, `name="machines 2"`, `name="` + strings.Repeat("ย", 31) + `"`,
		`<definedName name="_xlnm._FilterDatabase" localSheetId="0" hidden="1">'Machines'!$A$1:$F$4</definedName>`, `<definedName name="_xlnm.Print_Titles" localSheetId="2">'machines 2'!$1:$1</definedName>`} {
		if !strings.Contains(book, want) {
			t.Errorf("no %s in %s", want, book)
		}
	}
	// One style per constant.
	if n := strings.Count(strings.SplitN(p["xl/styles.xml"], "<cellXfs", 2)[1], "<xf "); n != int(title)+1 {
		t.Errorf("%d styles for %d constants", n, title+1)
	}
	if f := os.Getenv("HCIMIG_XLSX_OUT"); f != "" {
		os.WriteFile(f, b.Bytes(), 0o644)
	}
}

func TestCellsStayInTheirLimits(t *testing.T) {
	if got := escape(strings.Repeat("x", maxText+10)); len(got) != maxText {
		t.Errorf("%d characters", len(got))
	}
	if got := clipUnits("a😀b", 2); got != "a" { // half of a character of two units is none
		t.Errorf("%q", got)
	}
	for i, want := range map[int]string{0: "A", 25: "Z", 26: "AA", 51: "AZ", 52: "BA", 701: "ZZ", 702: "AAA"} {
		if got := colName(i); got != want {
			t.Errorf("column %d: %s, want %s", i, got, want)
		}
	}
	if err := NewWriter(io.Discard, Look{}).Row(Text("x")); err == nil {
		t.Error("a row without a sheet")
	}
	if err := NewWriter(io.Discard, Look{}).Close(); err == nil {
		t.Error("a workbook without a sheet")
	}
}

type broken struct{ left int }

func (b *broken) Write(p []byte) (int, error) {
	if b.left -= len(p); b.left < 0 {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

// A reader that goes away ends the writing with its error, at once and not in a panic.
func TestTheReaderGoesAway(t *testing.T) {
	w := NewWriter(&broken{left: 100}, Look{})
	w.Table("a", []Column{{"A", 5}})
	var err error
	n := 0
	for ; n < 3_000_000 && err == nil; n++ {
		if n >= maxRows-1 {
			w.Table("b", []Column{{"A", 5}})
		}
		err = w.Row(Text("some text that is not all the same "), Int(int64(n*7919)))
	}
	if err == nil {
		err = w.Close()
	}
	if err != io.ErrClosedPipe {
		t.Fatalf("after %d rows: %v", n, err)
	}
}
