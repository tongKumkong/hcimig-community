package planlist

// A reader for .xlsx workbooks with the standard library only: the file is
// a zip of XML parts. Only what a list needs is read: the sheets' names,
// the shared strings and each sheet's rows as text. Styles, formulas,
// macros and everything else in the file are never opened; nothing in it is
// executed. Sizes are bounded (a small zip can unpack to a very large one).

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
)

// budget counts the bytes unpacked from one workbook.
type budget struct {
	left int64
}

var errTooBig = errors.New("the file unpacks to more than this manager reads from one list")

// reader gives a part of the zip, stopping at the budget.
func (b *budget) reader(r io.Reader) io.Reader { return &budgetReader{r: r, b: b} }

type budgetReader struct {
	r io.Reader
	b *budget
}

func (br *budgetReader) Read(p []byte) (int, error) {
	if br.b.left <= 0 {
		return 0, errTooBig
	}
	if int64(len(p)) > br.b.left {
		p = p[:br.b.left]
	}
	n, err := br.r.Read(p)
	br.b.left -= int64(n)
	return n, err
}

// workbook is an opened .xlsx: its sheets by name and its shared strings.
type workbook struct {
	z      *zip.Reader
	b      *budget
	sheets []wbSheet
	shared []string
}

type wbSheet struct {
	Name string
	part string // "xl/worksheets/sheet1.xml"
}

// maxSharedBytes bounds the text of the shared strings kept in memory.
const maxSharedBytes = 192 << 20

func openWorkbook(z *zip.Reader, b *budget) (*workbook, error) {
	wb := &workbook{z: z, b: b}
	rels := map[string]string{}
	if f := wb.part("xl/_rels/workbook.xml.rels"); f != nil {
		if err := wb.each(f, func(d *xml.Decoder, se xml.StartElement) error {
			if se.Name.Local != "Relationship" {
				return nil
			}
			id, target := attr(se, "Id"), attr(se, "Target")
			if id != "" && target != "" {
				if strings.HasPrefix(target, "/") {
					target = strings.TrimPrefix(target, "/")
				} else {
					target = path.Join("xl", target)
				}
				rels[id] = target
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	f := wb.part("xl/workbook.xml")
	if f == nil {
		return nil, errors.New("not an Excel workbook (.xlsx): it has no xl/workbook.xml")
	}
	n := 0
	if err := wb.each(f, func(d *xml.Decoder, se xml.StartElement) error {
		if se.Name.Local != "sheet" {
			return nil
		}
		n++
		name, rid := attr(se, "name"), attr(se, "id")
		p := rels[rid]
		if p == "" {
			p = fmt.Sprintf("xl/worksheets/sheet%d.xml", n) // the usual place
		}
		if name != "" && len(wb.sheets) < 200 {
			wb.sheets = append(wb.sheets, wbSheet{Name: name, part: p})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if f := wb.part("xl/sharedStrings.xml"); f != nil {
		if err := wb.readShared(f); err != nil {
			return nil, err
		}
	}
	return wb, nil
}

func (wb *workbook) part(name string) *zip.File {
	for _, f := range wb.z.File {
		if strings.EqualFold(f.Name, name) {
			return f
		}
	}
	return nil
}

func attr(se xml.StartElement, local string) string {
	for _, a := range se.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// each walks the start elements of a part.
func (wb *workbook) each(f *zip.File, fn func(*xml.Decoder, xml.StartElement) error) error {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("the workbook cannot be read (%s): %v", f.Name, err)
	}
	defer rc.Close()
	lim := &rowLimit{r: wb.b.reader(rc), left: maxRowBytes}
	d := xml.NewDecoder(lim)
	d.Strict = false
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return partErr(f.Name, err)
		}
		if se, ok := tok.(xml.StartElement); ok {
			lim.left = maxRowBytes
			if err := fn(d, se); err != nil {
				return err
			}
		}
	}
}

func partErr(name string, err error) error {
	if errors.Is(err, errTooBig) {
		return errTooBig
	}
	if errors.Is(err, errRowTooLong) || errors.Is(err, errKept) {
		return err
	}
	return fmt.Errorf("the workbook cannot be read (%s): %v", name, err)
}

// readShared reads xl/sharedStrings.xml: one string per <si>, its <t>
// texts joined (phonetic runs, <rPh>, left out).
func (wb *workbook) readShared(f *zip.File) error {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("the workbook cannot be read (%s): %v", f.Name, err)
	}
	defer rc.Close()
	lim := &rowLimit{r: wb.b.reader(rc), left: maxRowBytes}
	d := xml.NewDecoder(lim)
	d.Strict = false
	var cur strings.Builder
	var total int64
	inSI, inT, skip := false, false, 0
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return partErr(f.Name, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				cur.Reset()
			case "rPh":
				skip++
			case "t":
				inT = inSI && skip == 0
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "si":
				inSI = false
				lim.left = maxRowBytes
				s := cur.String()
				total += int64(len(s)) + 16
				if total > maxSharedBytes {
					return errTooBig
				}
				wb.shared = append(wb.shared, s)
			case "rPh":
				if skip > 0 {
					skip--
				}
			case "t":
				inT = false
			}
		case xml.CharData:
			if inT {
				cur.Write(t)
			}
		}
	}
}

// sheet finds a sheet by name, case-insensitively.
func (wb *workbook) sheet(name string) *wbSheet {
	for i := range wb.sheets {
		if strings.EqualFold(wb.sheets[i].Name, name) {
			return &wb.sheets[i]
		}
	}
	return nil
}

// maxCols: cells past this column are not read (a list has a few hundred).
const maxCols = 1024

// rows calls fn with each row of a sheet as text, the cells at their
// column's place (empty cells are ""). The slice is reused between calls.
func (wb *workbook) rows(s *wbSheet, fn func(cells []string) error) error {
	f := wb.part(s.part)
	if f == nil {
		return fmt.Errorf("the workbook names a sheet %q that is not in the file", s.Name)
	}
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("the workbook cannot be read (%s): %v", f.Name, err)
	}
	defer rc.Close()
	lim := &rowLimit{r: wb.b.reader(rc), left: maxRowBytes}
	d := xml.NewDecoder(lim)
	d.Strict = false
	var cells []string
	var val strings.Builder
	col, next := -1, 0
	typ := ""
	inRow, inV, inIS, inT := false, false, false, false
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return partErr(f.Name, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if !inRow {
				lim.left = maxRowBytes // what lies between rows is bounded element by element
			}
			switch t.Name.Local {
			case "row":
				inRow = true
				cells = cells[:0]
				next = 0
			case "c":
				if !inRow {
					continue
				}
				col = next
				if r := attr(t, "r"); r != "" {
					if c := colIndex(r); c >= 0 {
						col = c
					}
				}
				next = col + 1
				typ = attr(t, "t")
				val.Reset()
			case "v":
				inV = col >= 0
			case "is":
				inIS = col >= 0
			case "t":
				inT = inIS
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "row":
				if inRow {
					if err := fn(cells); err != nil {
						return err
					}
				}
				inRow = false
				lim.left = maxRowBytes
			case "c":
				if col >= 0 && col < maxCols {
					s := val.String()
					switch typ {
					case "s":
						if i, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && i >= 0 && i < len(wb.shared) {
							s = wb.shared[i]
						} else {
							s = ""
						}
					case "b":
						if strings.TrimSpace(s) == "1" {
							s = "True"
						} else {
							s = "False"
						}
					case "e":
						s = ""
					}
					for len(cells) <= col {
						cells = append(cells, "")
					}
					cells[col] = s
				}
				col = -1
			case "v":
				inV = false
			case "is":
				inIS = false
			case "t":
				inT = false
			}
		case xml.CharData:
			if inV || inT {
				val.Write(t)
			}
		}
	}
}

// colIndex turns a cell reference ("AB12") into its column, from 0.
func colIndex(ref string) int {
	n := 0
	seen := false
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		switch {
		case c >= 'A' && c <= 'Z':
			n = n*26 + int(c-'A') + 1
		case c >= 'a' && c <= 'z':
			n = n*26 + int(c-'a') + 1
		default:
			if !seen {
				return -1
			}
			return n - 1
		}
		seen = true
		if n > 1<<20 {
			return -1
		}
	}
	if !seen {
		return -1
	}
	return n - 1
}

// openZip opens the bytes of a zip.
func openZip(data []byte) (*zip.Reader, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	if len(z.File) > 5000 {
		return nil, errors.New("the file has more parts than a workbook has")
	}
	return z, nil
}
