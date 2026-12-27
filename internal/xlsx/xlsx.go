// Package xlsx writes a workbook that Excel, LibreOffice, Numbers and Google Sheets
// open: tables of text, numbers, dates and durations, with a heading that stays in view
// and can be filtered. Only what hcimig's exports need, with the standard library, and
// row by row: a table of any length needs the memory of one row.
//
// No cell is ever a formula: a name such as "=cmd|..." is text here, whoever chose it.
package xlsx

import (
	"archive/zip"
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Style of a cell (the order is that of cellXfs in styles).
type Style int

const (
	Plain Style = iota
	Wrap        // text over several lines
	Good        // a state: in colour and in bold, always with its word
	Warn
	Bad
	Off
	head
	number
	decimal
	moment
	span
	title
)

// Cell is one value of a row. The zero Cell is empty.
type Cell struct {
	text  string
	num   float64
	isNum bool
	style Style
}

// Text is a line of text; Long is text that may take several lines in its cell.
func Text(s string) Cell { return Cell{text: s} }
func Long(s string) Cell { return Cell{text: s, style: Wrap} }

// State is a word in the colour of its style (Good, Warn, Bad, Off).
func State(st Style, s string) Cell { return Cell{text: s, style: st} }

// Title is a line in large letters.
func Title(s string) Cell { return Cell{text: s, style: title} }

// Int is a whole number, Num one with a decimal place.
func Int(n int64) Cell   { return Cell{num: float64(n), isNum: true, style: number} }
func Num(f float64) Cell { return Cell{num: f, isNum: true, style: decimal} }

// GiB is a number of bytes as GiB; nothing for none.
func GiB(bytes int64) Cell {
	if bytes <= 0 {
		return Cell{}
	}
	return Num(math.Round(float64(bytes)/(1<<30)*10) / 10)
}

// Time is a moment as the clock of its own zone shows it (a workbook knows no zones);
// nothing for the zero time.
func Time(t time.Time) Cell {
	if t.IsZero() {
		return Cell{}
	}
	wall := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
	days := wall.Sub(time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)).Seconds() / 86400
	return Cell{num: days, isNum: true, style: moment}
}

// Took is a duration (hours:minutes:seconds); nothing for less than a second.
func Took(seconds float64) Cell {
	if seconds < 1 {
		return Cell{}
	}
	return Cell{num: math.Round(seconds) / 86400, isNum: true, style: span}
}

// Column is a column of a table: its heading, and its width in characters.
type Column struct {
	Head  string
	Width float64
}

// Look is what holds for the whole workbook.
type Look struct {
	Font  string // the font of all cells ("": Calibri)
	Size  int    // its size in points (0: 11)
	Title string // the document's title, also at the foot of each printed page
	By    string // the program that made it
	Made  time.Time
}

type sheet struct {
	name  string
	cols  int
	rows  int
	table bool
}

// Writer writes a workbook to an io.Writer, one sheet after the other.
type Writer struct {
	z      *zip.Writer
	out    *bufio.Writer // of the sheet that is being written
	look   Look
	sheets []sheet
	open   bool
	err    error
}

// maxText: what one cell holds, in UTF-16 units. maxRows: the rows of a sheet.
const (
	maxText = 32767
	maxRows = 1048576
)

const xmlHead = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"

// NewWriter begins a workbook.
func NewWriter(w io.Writer, look Look) *Writer {
	if look.Font == "" {
		look.Font = "Calibri"
	}
	if look.Size == 0 {
		look.Size = 11
	}
	return &Writer{z: zip.NewWriter(w), look: look}
}

func (w *Writer) put(s string) {
	if w.err == nil {
		_, w.err = w.out.WriteString(s)
	}
}

// Table begins a sheet with a heading row that stays in view and can be filtered.
func (w *Writer) Table(name string, cols []Column) error {
	w.begin(name, cols, true)
	cells := make([]Cell, len(cols))
	for i, c := range cols {
		cells[i] = Cell{text: c.Head, style: head}
	}
	return w.Row(cells...)
}

// Page begins a sheet of plain lines.
func (w *Writer) Page(name string, widths ...float64) error {
	cols := make([]Column, len(widths))
	for i, x := range widths {
		cols[i].Width = x
	}
	w.begin(name, cols, false)
	return w.err
}

func (w *Writer) begin(name string, cols []Column, table bool) {
	w.end()
	if w.err != nil {
		return
	}
	part := fmt.Sprintf("xl/worksheets/sheet%d.xml", len(w.sheets)+1)
	f, err := w.z.CreateHeader(&zip.FileHeader{Name: part, Method: zip.Deflate, Modified: w.look.Made})
	if err != nil {
		w.err = err
		return
	}
	w.out = bufio.NewWriterSize(f, 32<<10)
	w.sheets, w.open = append(w.sheets, sheet{name: w.sheetName(name), cols: len(cols), table: table}), true
	w.put(xmlHead + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetPr><pageSetUpPr fitToPage="1"/></sheetPr><sheetViews><sheetView`)
	if len(w.sheets) == 1 {
		w.put(` tabSelected="1"`)
	}
	if table {
		w.put(` workbookViewId="0"><pane xSplit="1" ySplit="1" topLeftCell="B2" activePane="bottomRight" state="frozen"/><selection pane="topRight"/><selection pane="bottomLeft"/><selection pane="bottomRight" activeCell="B2" sqref="B2"/></sheetView></sheetViews>`)
	} else {
		w.put(` showGridLines="0" workbookViewId="0"/></sheetViews>`)
	}
	w.put(`<sheetFormatPr defaultRowHeight="15"/>`)
	if len(cols) > 0 {
		w.put(`<cols>`)
		for i, c := range cols {
			x := c.Width
			if x <= 0 {
				x = 12
			}
			w.put(fmt.Sprintf(`<col min="%d" max="%d" width="%s" customWidth="1"/>`, i+1, i+1, number64(x)))
		}
		w.put(`</cols>`)
	}
	w.put(`<sheetData>`)
}

// Row writes a row of the sheet that was begun last.
func (w *Writer) Row(cells ...Cell) error {
	if w.err != nil {
		return w.err
	}
	if !w.open {
		return errors.New("xlsx: a row before the first sheet")
	}
	s := &w.sheets[len(w.sheets)-1]
	if s.rows == maxRows {
		w.err = fmt.Errorf("xlsx: more than %d rows", maxRows)
		return w.err
	}
	s.rows++
	n := strconv.Itoa(s.rows)
	w.put(`<row r="` + n + `">`)
	for i, c := range cells {
		switch {
		case c.isNum && !math.IsNaN(c.num) && !math.IsInf(c.num, 0):
			w.put(`<c r="` + colName(i) + n + `" s="` + strconv.Itoa(int(c.style)) + `"><v>` + number64(c.num) + `</v></c>`)
		case c.text != "":
			w.put(`<c r="` + colName(i) + n + `" s="` + strconv.Itoa(int(c.style)) + `" t="inlineStr"><is><t xml:space="preserve">` + escape(c.text) + `</t></is></c>`)
		}
	}
	w.put(`</row>`)
	return w.err
}

func (w *Writer) end() {
	if !w.open || w.err != nil {
		return
	}
	s := w.sheets[len(w.sheets)-1]
	w.put(`</sheetData>`)
	if s.table && s.cols > 0 {
		w.put(`<autoFilter ref="` + s.ref(false) + `"/>`)
	}
	w.put(`<pageMargins left="0.4" right="0.4" top="0.5" bottom="0.6" header="0.3" footer="0.3"/><pageSetup paperSize="9" orientation="landscape" fitToHeight="0"/>`)
	foot := "&L" + strings.ReplaceAll(w.look.Title, "&", "&&") + "&R&P / &N"
	if len(foot) < 250 { // the most a footer may hold is 255
		w.put(`<headerFooter><oddFooter>` + escape(foot) + `</oddFooter></headerFooter>`)
	}
	w.put(`</worksheet>`)
	if w.err == nil {
		w.err = w.out.Flush()
	}
	w.open = false
}

// ref: the cells of a sheet's table ("A1:F20").
func (s sheet) ref(abs bool) string {
	last := s.rows
	if last < 1 {
		last = 1
	}
	if abs {
		return fmt.Sprintf("$A$1:$%s$%d", colName(s.cols-1), last)
	}
	return fmt.Sprintf("A1:%s%d", colName(s.cols-1), last)
}

func (w *Writer) part(name, body string) {
	if w.err != nil {
		return
	}
	f, err := w.z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: w.look.Made})
	if err == nil {
		_, err = io.WriteString(f, xmlHead+body)
	}
	w.err = err
}

// Close ends the workbook. The io.Writer below it stays open.
func (w *Writer) Close() error {
	if len(w.sheets) == 0 && w.err == nil {
		w.err = errors.New("xlsx: no sheet")
	}
	w.end()
	var types, book, rels, names strings.Builder
	for i, s := range w.sheets {
		n := i + 1
		fmt.Fprintf(&types, `<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, n)
		fmt.Fprintf(&book, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, escape(s.name), n, n)
		fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, n, n)
		if q := "'" + strings.ReplaceAll(s.name, "'", "''") + "'"; s.table {
			fmt.Fprintf(&names, `<definedName name="_xlnm._FilterDatabase" localSheetId="%d" hidden="1">%s!%s</definedName>`, i, escape(q), s.ref(true))
			fmt.Fprintf(&names, `<definedName name="_xlnm.Print_Titles" localSheetId="%d">%s!$1:$1</definedName>`, i, escape(q))
		}
	}
	defined := ""
	if names.Len() > 0 {
		defined = `<definedNames>` + names.String() + `</definedNames>`
	}
	n := len(w.sheets)
	w.part("xl/workbook.xml", `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><bookViews><workbookView xWindow="0" yWindow="0" windowWidth="28800" windowHeight="16000"/></bookViews><sheets>`+
		book.String()+`</sheets>`+defined+`</workbook>`)
	w.part("xl/_rels/workbook.xml.rels", `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`+rels.String()+
		fmt.Sprintf(`<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`, n+1)+`</Relationships>`)
	w.part("xl/styles.xml", w.styles())
	w.part("docProps/core.xml", `<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><dc:title>`+
		escape(w.look.Title)+`</dc:title><dc:creator>`+escape(w.look.By)+`</dc:creator><dcterms:created xsi:type="dcterms:W3CDTF">`+w.look.Made.UTC().Format("2006-01-02T15:04:05Z")+`</dcterms:created></cp:coreProperties>`)
	w.part("_rels/.rels", `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/></Relationships>`)
	w.part("[Content_Types].xml", `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`+
		types.String()+`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/><Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/></Types>`)
	if err := w.z.Close(); w.err == nil {
		w.err = err
	}
	return w.err
}

// styles: the colours are those of the migration report.
func (w *Writer) styles() string {
	font := func(size int, color string, bold bool) string {
		b := ""
		if bold {
			b = "<b/>"
		}
		return fmt.Sprintf(`<font>%s<sz val="%d"/><color rgb="FF%s"/><name val="%s"/><family val="2"/></font>`, b, size, color, escape(w.look.Font))
	}
	fill := func(color string) string {
		return `<fill><patternFill patternType="solid"><fgColor rgb="FF` + color + `"/><bgColor indexed="64"/></patternFill></fill>`
	}
	var xfs strings.Builder
	xf := func(num, font, fill, border int, align string) {
		fmt.Fprintf(&xfs, `<xf numFmtId="%d" fontId="%d" fillId="%d" borderId="%d" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment %s/></xf>`, num, font, fill, border, align)
	}
	xf(0, 0, 0, 0, `vertical="top"`)                                 // Plain
	xf(0, 0, 0, 0, `vertical="top" wrapText="1"`)                    // Wrap
	xf(0, 2, 3, 0, `vertical="top"`)                                 // Good
	xf(0, 3, 4, 0, `vertical="top"`)                                 // Warn
	xf(0, 4, 5, 0, `vertical="top"`)                                 // Bad
	xf(0, 5, 6, 0, `vertical="top"`)                                 // Off
	xf(0, 1, 2, 1, `vertical="center" wrapText="1"`)                 // head
	xf(3, 0, 0, 0, `horizontal="right" vertical="top" indent="1"`)   // number
	xf(166, 0, 0, 0, `horizontal="right" vertical="top" indent="1"`) // decimal
	xf(164, 0, 0, 0, `horizontal="left" vertical="top"`)             // moment
	xf(165, 0, 0, 0, `horizontal="right" vertical="top" indent="1"`) // span
	xf(0, 6, 0, 0, `vertical="top"`)                                 // title
	sz := w.look.Size
	return `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="3"><numFmt numFmtId="164" formatCode="yyyy\-mm\-dd\ hh:mm"/><numFmt numFmtId="165" formatCode="[h]:mm:ss"/><numFmt numFmtId="166" formatCode="#,##0.0"/></numFmts>` +
		`<fonts count="7">` + font(sz, "16202E", false) + font(sz, "16202E", true) + font(sz, "17794A", true) + font(sz, "9A5B00", true) + font(sz, "B3261E", true) + font(sz, "5D6978", true) + font(sz+5, "16202E", true) + `</fonts>` +
		`<fills count="7"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill>` + fill("E9EEF4") + fill("E6F4EC") + fill("FDF2DD") + fill("FDEBE9") + fill("EDF0F4") + `</fills>` +
		`<borders count="2"><border><left/><right/><top/><bottom/><diagonal/></border><border><left/><right/><top/><bottom style="medium"><color rgb="FF1D4F91"/></bottom><diagonal/></border></borders>` +
		`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
		fmt.Sprintf(`<cellXfs count="%d">`, int(title)+1) + xfs.String() + `</cellXfs><cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles></styleSheet>`
}

// sheetName: a name a workbook takes: at most 31 characters, none of []:*?/\ and no
// apostrophe at an end, and unlike those before it.
func (w *Writer) sheetName(s string) string {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`[]:*?/\`, r) || r < ' ' {
			return ' '
		}
		return r
	}, s)
	s = strings.Trim(strings.TrimSpace(s), "'")
	if s == "" {
		s = "Sheet"
	}
	name := clipUnits(s, 31)
	for n := 2; w.has(name); n++ {
		end := fmt.Sprintf(" %d", n)
		name = clipUnits(s, 31-len(end)) + end
	}
	return name
}

func (w *Writer) has(name string) bool {
	for _, s := range w.sheets {
		if strings.EqualFold(s.name, name) {
			return true
		}
	}
	return false
}

// clipUnits: s, cut to n UTF-16 units.
func clipUnits(s string, n int) string {
	have := 0
	for i, r := range s {
		have++
		if r > 0xFFFF {
			have++
		}
		if have > n {
			return s[:i]
		}
	}
	return s
}

func number64(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// colName: A, B, ..., Z, AA, ... for 0, 1, ...
func colName(i int) string {
	s := ""
	for i++; i > 0; i = (i - 1) / 26 {
		s = string(rune('A'+(i-1)%26)) + s
	}
	return s
}

// escape makes s the text of an XML element or attribute as a workbook reads it:
// without the characters XML does not allow, and with an underscore that would begin a
// character code (_x000D_) written as one.
func escape(s string) string {
	s = clipUnits(s, maxText)
	plain := true
	for i := 0; i < len(s) && plain; i++ {
		c := s[i]
		plain = c >= ' ' && c < utf8.RuneSelf && c != '&' && c != '<' && c != '>' && c != '"' && c != '_'
	}
	if plain {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 16)
	for i, r := range s {
		switch {
		case r == '&':
			b.WriteString("&amp;")
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '"':
			b.WriteString("&quot;")
		case r == '_' && charCode(s[i:]):
			b.WriteString("_x005F_")
		case r == '\r': // of a line's end the \n is enough
		case r < ' ' && r != '\n' && r != '\t', r == 0xFFFE, r == 0xFFFF:
			b.WriteRune(utf8.RuneError)
		default:
			b.WriteRune(r) // bytes that are no UTF-8 come as the mark for it
		}
	}
	return b.String()
}

// charCode: s begins like the code of a character in a workbook (_x000D_).
func charCode(s string) bool {
	if len(s) < 7 || s[1] != 'x' || s[6] != '_' {
		return false
	}
	_, err := strconv.ParseUint(s[2:6], 16, 16)
	return err == nil
}
