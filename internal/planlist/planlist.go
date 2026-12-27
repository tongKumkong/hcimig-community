// Package planlist reads the list of machines a customer already has (an
// RVTools export, its sheets saved as CSV, or a CSV with hcimig's own
// column names) into rows hcimig can plan with, and says what can be told
// from the list alone about migrating each machine (assess.go).
//
// The file is a customer's: it is only read as text. Nothing in it is
// executed or followed (no formula, macro, link or external reference),
// every value is cleaned before it is kept, and sizes are bounded.
package planlist

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Kinds of list.
const (
	KindRVToolsXLSX = "rvtools-xlsx" // the workbook RVTools writes
	KindRVToolsCSV  = "rvtools-csv"  // its sheets saved as CSV (one file, or several in a zip)
	KindCSV         = "csv"          // hcimig's own column names
	KindXLSX        = "xlsx"         // a workbook with hcimig's own column names
)

// Limits of one list. A list is read as a stream, row by row: what a zip
// unpacks to bounds the work, and the memory a list takes is bounded by
// maxRowBytes for the row being read and MaxKept for what is kept of all
// rows.
type Limits struct {
	MaxBytes    int64 // the file itself
	MaxUnpacked int64 // what a zip may unpack to (each time a part is read)
	MaxRows     int   // machines
	// MaxKept: the text kept of the list's rows, each row and each machine
	// of the other sheets counted with 64 bytes more (0: the default).
	MaxKept int64
}

// DefaultLimits: the file up to 64 MiB, 1 GiB unpacked, 100,000 machines,
// 256 MiB of text kept (a list of 100,000 machines from RVTools keeps
// about 50 MiB).
var DefaultLimits = Limits{MaxBytes: 64 << 20, MaxUnpacked: 1 << 30, MaxRows: 100000, MaxKept: 256 << 20}

// maxRowBytes bounds one row of a sheet as it is read: a CSV record, or the
// XML of a row or of a shared string of a workbook. A row of a real list
// is a few KiB.
const maxRowBytes = 4 << 20

// errRowTooLong: a row passed maxRowBytes.
var errRowTooLong = fmt.Errorf("a row of the list is longer than %d MiB, which no list of machines has: save the sheet again as CSV or .xlsx and give that", maxRowBytes>>20)

// rowLimit stops a reader after left bytes; the caller sets left before
// each row. The reader that reads ahead of the parser (4 KiB) is counted
// too, so a row may be that much longer.
type rowLimit struct {
	r    io.Reader
	left int64
}

func (l *rowLimit) Read(p []byte) (int, error) {
	if l.left <= 0 {
		return 0, errRowTooLong
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	return n, err
}

// Row is one machine of a list: what the list says about it, the plan
// columns a person filled in, and hcimig's verdict from the list alone.
type Row struct {
	// Key names the row across imports of newer lists: the VM's instance
	// UUID, else its BIOS UUID and name (clones share that UUID), else its
	// id and name, else its place and name.
	Key  string `json:"key"`
	Name string `json:"name"`
	// Ref: the VM's id on its platform as the list gives it (vSphere:
	// "vm-42"). UUID: the VM's instance UUID; BIOSUUID: the one its system
	// sees. Lower case.
	Ref        string `json:"ref,omitempty"`
	UUID       string `json:"uuid,omitempty"`
	BIOSUUID   string `json:"bios_uuid,omitempty"`
	Datacenter string `json:"datacenter,omitempty"`
	Cluster    string `json:"cluster,omitempty"`
	Host       string `json:"host,omitempty"`
	Folder     string `json:"folder,omitempty"`
	// Power: on | off | suspended | "" (not said).
	Power       string `json:"power,omitempty"`
	Template    bool   `json:"template,omitempty"`
	Placeholder bool   `json:"placeholder,omitempty"` // a Site Recovery Manager placeholder
	OS          string `json:"os,omitempty"`
	CPUs        int    `json:"cpus,omitempty"`
	MemoryMB    int64  `json:"memory_mb,omitempty"`
	Disks       int    `json:"disks,omitempty"`
	NICs        int    `json:"nics,omitempty"`
	// ProvisionedMB: the size of its disks. UsedMB: what they take on the
	// datastore; GuestUsedMB: what its file systems hold (VMware Tools).
	// -1: the list does not say.
	ProvisionedMB int64    `json:"provisioned_mb"`
	UsedMB        int64    `json:"used_mb"`
	GuestUsedMB   int64    `json:"guest_used_mb"`
	Networks      []string `json:"networks,omitempty"`
	Firmware      string   `json:"firmware,omitempty"` // bios | efi
	DNSName       string   `json:"dns_name,omitempty"`
	IP            string   `json:"ip,omitempty"`
	// Flags: what the list shows that decides how the machine can be read
	// (Flag* below).
	Flags []string `json:"flags,omitempty"`
	// Platform: what the list is of (vmware, or the platform column of
	// hcimig's own CSV: vmware | hyperv | nutanix | scp | physical).
	Platform string `json:"platform,omitempty"`

	// The plan columns.
	Wave        string            `json:"wave,omitempty"`
	Group       string            `json:"group,omitempty"`
	Order       int               `json:"order,omitempty"`
	Destination string            `json:"destination,omitempty"`
	Datastore   string            `json:"datastore,omitempty"`
	NetworkMap  map[string]string `json:"network_map,omitempty"`
	WindowStart *time.Time        `json:"window_start,omitempty"`
	WindowEnd   *time.Time        `json:"window_end,omitempty"`
	Owner       string            `json:"owner,omitempty"`
	Note        string            `json:"note,omitempty"`
	// The new VM's addresses as the list has them (NewAddrs reads them).
	NewAddress string `json:"new_address,omitempty"`
	NewGateway string `json:"new_gateway,omitempty"`
	NewDNS     string `json:"new_dns,omitempty"`
	// Problems: plan columns of this row that could not be read ("window
	// start: not a date").
	Problems []string `json:"problems,omitempty"`

	// The verdict (assess.go).
	System  string   `json:"system,omitempty"`
	Verdict string   `json:"verdict,omitempty"`
	Route   string   `json:"route,omitempty"`
	Why     []string `json:"why,omitempty"`
}

// HasPlan: a person filled in a plan column of the row.
func (r *Row) HasPlan() bool {
	return r.Wave != "" || r.Group != "" || r.Order != 0 || r.Destination != "" || r.Datastore != "" || len(r.NetworkMap) > 0 ||
		r.WindowStart != nil || r.WindowEnd != nil || r.Owner != "" || r.Note != "" || r.NewAddress != ""
}

// NewAddr is what a list says of one network card of the new VM.
type NewAddr struct {
	Card int // from 1
	// Address, with the length of its network; "" for a card that keeps the source's.
	Address, Gateway string
	DNS              []string
}

// AsSource is written in new_address for a card that keeps the source's address:
// nothing is asked about it any more.
const AsSource = "source"

// NewAddrs reads the columns new_address, new_gateway and new_dns: one value for each
// network card in their order, with ; between two. A card with none is left out.
func (r *Row) NewAddrs() ([]NewAddr, error) {
	split := func(s string) []string {
		if strings.TrimSpace(s) == "" {
			return nil
		}
		return strings.Split(s, ";")
	}
	addrs, gws, dns := split(r.NewAddress), split(r.NewGateway), split(r.NewDNS)
	at := func(l []string, i int) string {
		if i < len(l) {
			return strings.TrimSpace(l[i])
		}
		return ""
	}
	var out []NewAddr
	for i := 0; i < len(addrs) || i < len(gws) || i < len(dns); i++ {
		a := NewAddr{Card: i + 1, Address: at(addrs, i), Gateway: at(gws, i), DNS: strings.FieldsFunc(at(dns, i), func(c rune) bool { return c == ' ' || c == ',' })}
		switch keep := strings.EqualFold(a.Address, AsSource); {
		case a.Address == "" && a.Gateway == "" && len(a.DNS) == 0:
			continue
		case (a.Address == "" || keep) && (a.Gateway != "" || len(a.DNS) > 0):
			return nil, errors.New("a gateway or DNS servers need an address in new_address, for the same network card")
		case keep:
			a.Address = ""
		case !strings.Contains(a.Address, "/") || net.ParseIP(strings.SplitN(a.Address, "/", 2)[0]) == nil:
			return nil, errors.New("write it with the length of its network, for example 192.0.2.20/24, with ; between the network cards")
		}
		out = append(out, a)
	}
	return out, nil
}

// List is a read list.
type List struct {
	Kind string `json:"kind"`
	Rows []Row  `json:"rows"`
	// Sheets: the sheets (or CSV files) that were read.
	Sheets []string `json:"sheets,omitempty"`
	// Unknown: columns of the machines' sheet hcimig did not use (the
	// first 40). Missing: columns it looked for and did not find.
	Unknown []string `json:"unknown_columns,omitempty"`
	Missing []string `json:"missing_columns,omitempty"`
	// Notes: what was left out and why ("3 rows have no name").
	Notes []string `json:"notes,omitempty"`
}

// Flags of a row.
const (
	FlagRDM         = "rdm"            // a raw device mapping
	FlagIndependent = "independent"    // a disk outside snapshots
	FlagShared      = "shared-disk"    // multi-writer, or a controller with bus sharing
	FlagVSAN        = "vsan"           // a disk on a vSAN datastore
	FlagVVol        = "vvol"           // a disk on a vVol datastore
	FlagNoDisks     = "no-disks"       // nothing to copy
	FlagSecureBoot  = "secure-boot"    // EFI Secure Boot is on
	FlagTemplate    = "template"       // a template
	FlagPlaceholder = "placeholder"    // an SRM placeholder
	FlagFT          = "fault-tolerant" // VMware Fault Tolerance is on
)

// ---------------------------------------------------------------------------
// Cleaning

// Clean makes a value of a customer's file safe to keep and show: control
// characters and invisible direction marks out, white space folded, at
// most max runes.
func Clean(s string, max int) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "?")
	}
	var b strings.Builder
	n, space := 0, false
	for _, r := range s {
		switch {
		case r == 0x00a0 || r == 0x202f || unicode.IsSpace(r):
			space = b.Len() > 0
			continue
		case unicode.IsControl(r), r == 0xfeff, r >= 0x200b && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
			continue
		}
		if n >= max {
			break
		}
		if space {
			b.WriteByte(' ')
			n++
			space = false
			if n >= max {
				break
			}
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// CSVSafe makes a value safe as a cell of a CSV a person opens in a
// spreadsheet: a value that would be taken as a formula gets a leading
// apostrophe.
func CSVSafe(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// normHeader folds a column name: lower case, letters, digits and # only,
// "mib" as "mb".
func normHeader(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '#' {
			b.WriteRune(r)
		}
	}
	out := b.String()
	out = strings.ReplaceAll(out, "mib", "mb")
	return out
}

// Int reads a whole number as lists write them: "4,096", "4.096", "4 096",
// "4096.0", "12,5" (rounded). ok is false for anything else.
func Int(s string) (int64, bool) {
	f, ok := Num(s)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f > 1e15 || f < -1e15 {
		return 0, false
	}
	return int64(math.Round(f)), true
}

// Num reads a number written with either decimal mark and with or without
// thousands separators. When both marks are there the last one is the
// decimal mark; one mark followed by exactly three digits is taken as a
// thousands separator (sizes in a list are whole numbers), any other single
// mark as the decimal mark.
func Num(s string) (float64, bool) {
	var b []byte
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r == '.', r == ',', r == '-', r == '+':
			b = append(b, byte(r))
		case r == ' ' || r == 0x00a0 || r == 0x202f || r == '\'' || r == '_':
		case r == 'e' || r == 'E':
			b = append(b, 'e')
		default:
			return 0, false
		}
	}
	if len(b) == 0 {
		return 0, false
	}
	t := string(b)
	dots, commas := strings.Count(t, "."), strings.Count(t, ",")
	lastDot, lastComma := strings.LastIndexByte(t, '.'), strings.LastIndexByte(t, ',')
	dec := byte(0)
	switch {
	case dots > 0 && commas > 0:
		dec = '.'
		if lastComma > lastDot {
			dec = ','
		}
	case dots+commas == 1:
		i := lastDot
		if commas == 1 {
			i = lastComma
		}
		if digitsAfter(t, i) != 3 || strings.ContainsRune(t, 'e') {
			dec = t[i]
		}
	}
	var o []byte
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case c == '.' || c == ',':
			if c == dec && i == strings.LastIndexByte(t, dec) {
				o = append(o, '.')
			}
		default:
			o = append(o, c)
		}
	}
	f, err := strconv.ParseFloat(string(o), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

func digitsAfter(s string, i int) int {
	n := 0
	for j := i + 1; j < len(s) && s[j] >= '0' && s[j] <= '9'; j++ {
		n++
	}
	return n
}

// truth reads a yes/no cell.
func truth(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "y", "1", "x", "on", "wahr", "vrai", "ja", "oui", "si", "sí":
		return true
	}
	return false
}

func uuidOf(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.Trim(s, "{}")
	if len(s) > 64 {
		return ""
	}
	n := 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9' || r >= 'a' && r <= 'f':
			n++
		case r == '-' || r == ' ':
		default:
			return ""
		}
	}
	if n != 32 {
		return ""
	}
	// One spelling: 8-4-4-4-12.
	h := strings.NewReplacer("-", "", " ", "").Replace(s)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// Time reads a date and time of a plan column: RFC 3339, "2027-01-16
// 22:00" (in loc), "16/01/2027 22:00" is NOT taken (day and month cannot be
// told apart), or a spreadsheet's serial number of a date cell.
func Time(s string, loc *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	if loc == nil {
		loc = time.UTC
	}
	for _, f := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		var t time.Time
		var err error
		if f == time.RFC3339 {
			t, err = time.Parse(f, s)
		} else {
			t, err = time.ParseInLocation(f, s, loc)
		}
		if err == nil {
			return t, nil
		}
	}
	// A date cell of a spreadsheet: days since 1899-12-30, the time of day
	// as the fraction.
	if f, err := strconv.ParseFloat(s, 64); err == nil && f > 20000 && f < 80000 {
		days := math.Floor(f)
		secs := math.Round((f - days) * 86400)
		t := time.Date(1899, 12, 30, 0, 0, 0, 0, loc).AddDate(0, 0, int(days)).Add(time.Duration(secs) * time.Second)
		return t, nil
	}
	return time.Time{}, errors.New("write it as 2027-01-16 22:00 (or with a zone: 2027-01-16T22:00:00+07:00)")
}

// ---------------------------------------------------------------------------
// Tables: a header row and rows of text, whatever file they came from.

type table struct {
	name string
	head []string // normalized
	raw  []string // as written (cleaned)
}

func newTable(name string, cells []string) *table {
	t := &table{name: name}
	for _, c := range cells {
		c = Clean(c, 80)
		t.raw = append(t.raw, c)
		t.head = append(t.head, normHeader(c))
	}
	return t
}

// col finds the first of the given (normalized) names, -1 when none.
func (t *table) col(names ...string) int {
	for _, n := range names {
		for i, h := range t.head {
			if h == n {
				return i
			}
		}
	}
	return -1
}

func cell(cells []string, i int) string {
	if i < 0 || i >= len(cells) {
		return ""
	}
	return cells[i]
}

// source is a file seen as named tables.
type source interface {
	names() []string
	// rows calls fn with the header row first (head=true), then each row.
	rows(name string, fn func(cells []string) error) error
}

type xlsxSource struct{ wb *workbook }

func (x xlsxSource) names() []string {
	out := make([]string, len(x.wb.sheets))
	for i, s := range x.wb.sheets {
		out[i] = s.Name
	}
	return out
}

func (x xlsxSource) rows(name string, fn func([]string) error) error {
	s := x.wb.sheet(name)
	if s == nil {
		return fmt.Errorf("no sheet %q", name)
	}
	return x.wb.rows(s, fn)
}

// csvSource: one CSV, or several (a zip), each named by what its header
// says it is.
type csvSource struct {
	files map[string]csvPart // table name -> its CSV
	order []string
	b     *budget // what the zip's parts may unpack to
}

// csvPart is one CSV: the bytes of a plain CSV file, or a part of a zip,
// unpacked again each time it is read (never kept whole).
type csvPart struct {
	data []byte
	zf   *zip.File
}

func (c *csvSource) names() []string { return c.order }

func (c *csvSource) rows(name string, fn func([]string) error) error {
	p, ok := c.files[name]
	if !ok {
		return fmt.Errorf("no table %q", name)
	}
	return c.walk(p, fn)
}

// walk reads the rows of one part.
func (c *csvSource) walk(p csvPart, fn func([]string) error) error {
	if p.zf == nil {
		return csvRows(bytes.NewReader(p.data), fn)
	}
	rc, err := p.zf.Open()
	if err != nil {
		return fmt.Errorf("the zip cannot be read (%s): %v", Clean(p.zf.Name, 80), err)
	}
	defer rc.Close()
	return csvRows(c.b.reader(rc), fn)
}

// csvText gives the text of a CSV file as it is read: a byte order mark is
// taken off, UTF-16 (a spreadsheet's "Unicode text") is turned into UTF-8.
func csvText(br *bufio.Reader) io.Reader {
	b, _ := br.Peek(3)
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		br.Discard(3)
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}), bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		le := b[0] == 0xFF
		br.Discard(2)
		return &utf16Reader{r: br, le: le}
	}
	return br
}

// utf16Reader turns UTF-16 into UTF-8 as it is read: a pair of surrogates
// is one character, a lone surrogate is U+FFFD, a last odd byte is left
// out (as utf16.Decode does with the whole text).
type utf16Reader struct {
	r    *bufio.Reader
	le   bool
	buf  [4100]byte // out is a part of it
	out  []byte
	pend int32 // a unit read after a lone surrogate, plus one; 0: none
	done bool
}

func (u *utf16Reader) unit() (rune, bool) {
	if u.pend > 0 {
		c := rune(u.pend - 1)
		u.pend = 0
		return c, true
	}
	b0, err := u.r.ReadByte()
	if err != nil {
		return 0, false
	}
	b1, err := u.r.ReadByte()
	if err != nil {
		return 0, false
	}
	if u.le {
		return rune(b0) | rune(b1)<<8, true
	}
	return rune(b1) | rune(b0)<<8, true
}

func (u *utf16Reader) Read(p []byte) (int, error) {
	for len(u.out) == 0 {
		if u.done {
			return 0, io.EOF
		}
		u.out = u.buf[:0]
		for len(u.out) < 4096 {
			c, ok := u.unit()
			if !ok {
				u.done = true
				break
			}
			if utf16.IsSurrogate(c) {
				d, ok := u.unit()
				if c < 0xDC00 && ok && d >= 0xDC00 && d < 0xE000 {
					c = utf16.DecodeRune(c, d)
				} else {
					c = utf8.RuneError
					if ok {
						u.pend = int32(d) + 1
					}
				}
			}
			u.out = utf8.AppendRune(u.out, c)
		}
	}
	n := copy(p, u.out)
	u.out = u.out[n:]
	return n, nil
}

// csvDelim picks the separator from the first line: the most frequent of
// comma, semicolon and tab outside quotes.
func csvDelim(data []byte) rune {
	line := data
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		line = data[:i]
	}
	best, bestN := ',', 0
	for _, d := range []rune{',', ';', '\t'} {
		n, q := 0, false
		for _, r := range string(line) {
			if r == '"' {
				q = !q
			} else if r == d && !q {
				n++
			}
		}
		if n > bestN {
			best, bestN = d, n
		}
	}
	return best
}

// csvRows reads a CSV row by row; no row may pass maxRowBytes.
func csvRows(in io.Reader, fn func([]string) error) error {
	text := bufio.NewReaderSize(csvText(bufio.NewReaderSize(in, 64<<10)), 64<<10)
	head, _ := text.Peek(64 << 10) // the first line, or as much of it as tells the separator
	lim := &rowLimit{r: text}
	r := csv.NewReader(lim)
	r.Comma = csvDelim(head)
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	r.ReuseRecord = true
	for {
		lim.left = maxRowBytes
		rec, err := r.Read()
		if err == io.EOF {
			return nil
		}
		if errors.Is(err, errTooBig) || errors.Is(err, errRowTooLong) {
			return err
		}
		if err != nil {
			return fmt.Errorf("the CSV cannot be read: %v", err)
		}
		if err := fn(rec); err != nil {
			return err
		}
	}
}

// ---------------------------------------------------------------------------
// Reading a list

// errStop ends a walk over rows early.
var errStop = errors.New("stop")

// Parse reads a list from the bytes of a file. name is the file's name (for
// messages only); loc is the time zone that dates without one are in.
func Parse(data []byte, name string, loc *time.Location, lim Limits) (*List, error) {
	if lim.MaxBytes == 0 {
		lim = DefaultLimits
	}
	if int64(len(data)) > lim.MaxBytes {
		return nil, fmt.Errorf("the file is %d MiB: a list may be %d MiB at most. Split it by datacenter or cluster, or save only the vInfo, vDisk, vNetwork and vPartition sheets", len(data)>>20, lim.MaxBytes>>20)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("the file is empty")
	}
	var src source
	kind := ""
	if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		z, err := openZip(data)
		if err != nil {
			return nil, fmt.Errorf("the file looks like an Excel workbook or a zip and cannot be opened: %v", err)
		}
		b := &budget{left: lim.MaxUnpacked}
		isBook := false
		for _, f := range z.File {
			if strings.EqualFold(f.Name, "xl/workbook.xml") {
				isBook = true
			}
		}
		if isBook {
			wb, err := openWorkbook(z, b)
			if err != nil {
				return nil, tooBig(err, lim)
			}
			src, kind = xlsxSource{wb}, KindRVToolsXLSX
		} else {
			cs := &csvSource{files: map[string]csvPart{}, b: b}
			for _, f := range z.File {
				if !strings.HasSuffix(strings.ToLower(f.Name), ".csv") || f.FileInfo().IsDir() {
					continue
				}
				if err := cs.add(Clean(f.Name, 80), csvPart{zf: f}); err != nil {
					return nil, tooBig(partErr(Clean(f.Name, 80), err), lim)
				}
			}
			if len(cs.order) == 0 {
				return nil, errors.New("the zip holds no workbook and no .csv file: give the RVTools .xlsx, its sheets saved as .csv (alone or in a zip), or a CSV with hcimig's column names")
			}
			src, kind = cs, KindRVToolsCSV
		}
	} else if bytes.HasPrefix(data, []byte{0xD0, 0xCF, 0x11, 0xE0}) {
		return nil, errors.New("this is an old Excel file (.xls): save it as .xlsx or as CSV and give that")
	} else {
		cs := &csvSource{files: map[string]csvPart{}}
		if err := cs.add(Clean(name, 80), csvPart{data: data}); err != nil {
			return nil, tooBig(err, lim)
		}
		src, kind = cs, KindCSV
	}
	l, err := read(src, kind, loc, lim)
	if err != nil {
		return nil, tooBig(err, lim)
	}
	return l, nil
}

func tooBig(err error, lim Limits) error {
	if errors.Is(err, errKept) {
		return fmt.Errorf("the list holds more than %d MiB of text in the columns hcimig keeps: split it by datacenter or cluster and import the parts", lim.maxKept()>>20)
	}
	if errors.Is(err, errTooBig) {
		return fmt.Errorf("the file unpacks to more than %d MiB: a list that large is not read. Split it by datacenter or cluster, or save only the vInfo, vDisk, vNetwork and vPartition sheets", lim.MaxUnpacked>>20)
	}
	return err
}

// errKept: the rows kept of a list passed Limits.MaxKept.
var errKept = errors.New("the list keeps more text than this manager reads from one list")

func (lim Limits) maxKept() int64 {
	if lim.MaxKept > 0 {
		return lim.MaxKept
	}
	return DefaultLimits.MaxKept
}

// add names a CSV by what its header says it is: vInfo, vDisk, vNetwork,
// vPartition, vDatastore, or "machines" (hcimig's own columns). Only the
// header is read here.
func (c *csvSource) add(file string, p csvPart) error {
	var head []string
	err := c.walk(p, func(cells []string) error {
		head = append([]string(nil), cells...)
		return errStop
	})
	if err != nil && err != errStop {
		return err
	}
	t := newTable(file, head)
	name := ""
	has := func(n ...string) bool { return t.col(n...) >= 0 }
	switch {
	case has("vm") && has("powerstate") && (has("cpus") || has("osaccordingtotheconfigurationfile") || has("vmuuid")) && !has("capacitymb") && !has("adapter"):
		name = "vInfo"
	case has("vm") && has("capacitymb") && (has("diskmode") || has("raw") || has("thin")):
		name = "vDisk"
	case has("vm") && has("capacitymb") && (has("consumedmb") || has("freemb")):
		name = "vPartition"
	case has("vm") && has("adapter") && (has("network") || has("macaddress")):
		name = "vNetwork"
	case has("name") && has("type") && (has("capacitymb") || has("accessible")) && !has("vm"):
		name = "vDatastore"
	case has("name") || has("vm"):
		name = "machines"
	default:
		return nil
	}
	if _, dup := c.files[name]; dup {
		return nil
	}
	c.files[name] = p
	c.order = append(c.order, name)
	return nil
}

// The columns of the machines' sheet: field -> the header names it may
// have (normalized). RVTools 3.x and 4.x names, and hcimig's own.
var infoCols = map[string][]string{
	"name":        {"vm", "name", "vmname"},
	"power":       {"powerstate", "power"},
	"template":    {"template"},
	"placeholder": {"srmplaceholder"},
	"dns":         {"dnsname"},
	"cpus":        {"cpus", "numcpu"},
	"memory":      {"memory", "memorymb"},
	"nics":        {"nics"},
	"disks":       {"disks"},
	"provisioned": {"provisionedmb", "totaldiskcapacitymb"},
	"disk_gb":     {"diskgb", "provisionedgb"},
	"used":        {"inusemb", "usedmb"},
	"guest_used":  {"guestusedmb"},
	"folder":      {"folder"},
	"firmware":    {"firmware"},
	"secureboot":  {"efisecureboot", "secureboot"},
	"ft":          {"ftstate"},
	"datacenter":  {"datacenter"},
	"cluster":     {"cluster"},
	"host":        {"host"},
	"os_tools":    {"osaccordingtothevmwaretools"},
	"os_config":   {"osaccordingtotheconfigurationfile", "os", "guest", "guestos"},
	"ref":         {"vmid", "ref"},
	"uuid":        {"vmuuid", "uuid", "instanceuuid"},
	"bios_uuid":   {"smbiosuuid", "biosuuid"},
	"ip":          {"primaryipaddress", "ip"},
	"networks":    {"networks"},
	"flags":       {"flags"},
	"platform":    {"platform"},
}

// The plan columns. In an RVTools sheet they must carry "hcimig" in front
// ("hcimig wave"): a custom attribute of the customer's own may be called
// Group or Notes. Owner is the exception (a custom attribute of that name
// is the contact).
var planCols = map[string][]string{
	"wave":         {"wave"},
	"group":        {"group", "applicationgroup"},
	"order":        {"order", "startorder"},
	"destination":  {"destination"},
	"datastore":    {"datastore", "targetdatastore"},
	"network_map":  {"networkmap", "networkmapping"},
	"window_start": {"windowstart", "cutoverwindowstart"},
	"window_end":   {"windowend", "cutoverwindowend"},
	"owner":        {"owner", "contact"},
	"note":         {"note", "notes"},
	"new_address":  {"newaddress", "newip", "newipaddress"},
	"new_gateway":  {"newgateway"},
	"new_dns":      {"newdns", "newdnsservers"},
}

// Columns of hcimig's own CSV that it writes and does not read back (the
// verdict is worked out again).
var ownIgnored = map[string]bool{"system": true, "verdict": true, "route": true, "why": true, "problems": true}

// Columns looked for in an RVTools vInfo sheet: named in Missing when
// they are not there.
var wantRV = []struct{ field, say string }{
	{"power", "Powerstate"}, {"cpus", "CPUs"}, {"memory", "Memory"}, {"provisioned", "Provisioned MiB"}, {"used", "In Use MiB"},
	{"os_config", "OS according to the configuration file"}, {"datacenter", "Datacenter"}, {"cluster", "Cluster"}, {"host", "Host"},
	{"folder", "Folder"}, {"ref", "VM ID"}, {"uuid", "VM UUID"},
}

type extra struct {
	disks                             int
	capMB                             int64
	guestUsed                         int64
	hasGuest                          bool
	rdm, indep, shared, vsan, vvol    bool
	networks                          []string
	seenDisk, seenPart, seenNet, used bool
}

func read(src source, kind string, loc *time.Location, lim Limits) (*List, error) {
	l := &List{Kind: kind}
	names := src.names()
	find := func(want string) string {
		for _, n := range names {
			if strings.EqualFold(n, want) {
				return n
			}
		}
		return ""
	}
	info := find("vInfo")
	rv := info != ""
	if rv && kind == KindCSV {
		l.Kind = KindRVToolsCSV
	}
	if !rv {
		// hcimig's own columns: a table called machines, else the first
		// table that has a name column.
		info = find("machines")
		for _, n := range names {
			if info != "" {
				break
			}
			ok := false
			src.rows(n, func(cells []string) error {
				t := newTable(n, cells)
				ok = t.col("name", "vm") >= 0
				return errStop
			})
			if ok {
				info = n
			}
		}
		if info == "" {
			return nil, errors.New("no list of machines found: an RVTools export has a sheet called vInfo; a CSV of hcimig's own needs a column called name")
		}
		if kind == KindRVToolsXLSX {
			l.Kind = KindXLSX
		} else {
			l.Kind = KindCSV
		}
	}

	// What is kept of the rows, counted against lim.MaxKept: a sheet stops
	// with errKept once it passes.
	maxKept, kept := lim.maxKept(), int64(0)
	keep := func(n int) error {
		kept += int64(n) + 64
		if kept > maxKept {
			return errKept
		}
		return nil
	}

	// The other sheets first, by VM: what they add to a machine's row.
	ex := map[string]*extra{}
	at := func(key string) (*extra, error) {
		e := ex[key]
		if e == nil {
			if len(ex) >= lim.MaxRows*2 {
				return &extra{}, nil
			}
			if err := keep(len(key)); err != nil {
				return nil, err
			}
			e = &extra{}
			ex[key] = e
		}
		return e, nil
	}
	dsType := map[string]string{}
	if rv {
		if n := find("vDatastore"); n != "" {
			var t *table
			err := src.rows(n, func(cells []string) error {
				if t == nil {
					t = newTable(n, cells)
					return nil
				}
				name, typ := Clean(cell(cells, t.col("name")), 200), strings.ToLower(Clean(cell(cells, t.col("type")), 40))
				if name != "" && len(dsType) < 100000 {
					if err := keep(len(name) + len(typ)); err != nil {
						return err
					}
					dsType[strings.ToLower(name)] = typ
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			l.Sheets = append(l.Sheets, n)
		}
		if n := find("vDisk"); n != "" {
			var t *table
			var cVM, cID, cCap, cRaw, cMode, cShare, cBus, cPath int
			err := src.rows(n, func(cells []string) error {
				if t == nil {
					t = newTable(n, cells)
					cVM, cID, cCap = t.col("vm"), t.col("vmid"), t.col("capacitymb")
					cRaw, cMode, cShare, cBus, cPath = t.col("raw"), t.col("diskmode"), t.col("sharingmode"), t.col("sharedbus"), t.col("path")
					return nil
				}
				k := joinKey(cell(cells, cID), cell(cells, cVM))
				if k == "" {
					return nil
				}
				e, err := at(k)
				if err != nil {
					return err
				}
				e.seenDisk = true
				e.disks++
				if v, ok := Int(cell(cells, cCap)); ok && v > 0 {
					e.capMB += v
				}
				if truth(cell(cells, cRaw)) {
					e.rdm = true
				}
				if strings.HasPrefix(strings.ToLower(strings.TrimSpace(cell(cells, cMode))), "independent") {
					e.indep = true
				}
				if s := strings.ToLower(strings.TrimSpace(cell(cells, cShare))); strings.Contains(s, "multiwriter") || strings.Contains(s, "multi-writer") {
					e.shared = true
				}
				if s := strings.ToLower(strings.TrimSpace(cell(cells, cBus))); s == "physicalsharing" || s == "virtualsharing" {
					e.shared = true
				}
				if p := strings.TrimSpace(cell(cells, cPath)); strings.HasPrefix(p, "[") {
					if i := strings.IndexByte(p, ']'); i > 1 {
						switch typ := dsType[strings.ToLower(p[1:i])]; {
						case strings.HasPrefix(typ, "vsan"):
							e.vsan = true
						case typ == "vvol":
							e.vvol = true
						}
					}
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			l.Sheets = append(l.Sheets, n)
		}
		if n := find("vPartition"); n != "" {
			var t *table
			var cVM, cID, cUsed int
			err := src.rows(n, func(cells []string) error {
				if t == nil {
					t = newTable(n, cells)
					cVM, cID, cUsed = t.col("vm"), t.col("vmid"), t.col("consumedmb")
					return nil
				}
				k := joinKey(cell(cells, cID), cell(cells, cVM))
				if k == "" {
					return nil
				}
				e, err := at(k)
				if err != nil {
					return err
				}
				e.seenPart = true
				if v, ok := Int(cell(cells, cUsed)); ok && v >= 0 {
					e.guestUsed += v
					e.hasGuest = true
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			l.Sheets = append(l.Sheets, n)
		}
		if n := find("vNetwork"); n != "" {
			var t *table
			var cVM, cID, cNet int
			err := src.rows(n, func(cells []string) error {
				if t == nil {
					t = newTable(n, cells)
					cVM, cID, cNet = t.col("vm"), t.col("vmid"), t.col("network")
					return nil
				}
				k := joinKey(cell(cells, cID), cell(cells, cVM))
				if k == "" {
					return nil
				}
				e, err := at(k)
				if err != nil {
					return err
				}
				e.seenNet = true
				if len(e.networks) < 16 {
					n := Clean(cell(cells, cNet), 120)
					if err := keep(len(n)); err != nil {
						return err
					}
					e.networks = append(e.networks, n)
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			l.Sheets = append(l.Sheets, n)
		}
	}

	// The machines.
	var t *table
	col := map[string]int{}
	var netCols []int
	noName, dupes, tooMany, rowNo := 0, 0, false, 0
	seen := map[string]int{} // key -> the row of the sheet that named it first
	var dupeRows []string
	err := src.rows(info, func(cells []string) error {
		rowNo++ // the row of the sheet, the header being row 1
		if t == nil {
			t = newTable(info, cells)
			used := map[int]bool{}
			for f, names := range infoCols {
				col[f] = t.col(names...)
				used[col[f]] = true
			}
			for f, names := range planCols {
				var want []string
				for _, n := range names {
					want = append(want, "hcimig"+n)
					if !rv || f == "owner" {
						want = append(want, n)
					}
				}
				col[f] = t.col(want...)
				used[col[f]] = true
			}
			// "Network #1" ... "Network #8" (also the older "Network 1").
			for i, h := range t.head {
				if strings.HasPrefix(h, "network#") || (rv && strings.HasPrefix(h, "network") && len(h) > 7 && h[7] >= '1' && h[7] <= '9') {
					netCols = append(netCols, i)
					used[i] = true
				}
			}
			if col["name"] < 0 {
				return fmt.Errorf("the sheet %s has no column for the machine's name (VM, or name)", info)
			}
			for i, h := range t.head {
				if !used[i] && h != "" && !ownIgnored[h] && len(l.Unknown) < 40 {
					l.Unknown = append(l.Unknown, t.raw[i])
				}
			}
			if rv {
				for _, w := range wantRV {
					if col[w.field] < 0 {
						l.Missing = append(l.Missing, w.say)
					}
				}
			}
			return nil
		}
		get := func(f string) string { return cell(cells, col[f]) }
		name := Clean(get("name"), 200)
		if name == "" {
			blank := true
			for _, c := range cells {
				if strings.TrimSpace(c) != "" {
					blank = false
					break
				}
			}
			if !blank {
				noName++
			}
			return nil
		}
		if len(l.Rows) >= lim.MaxRows {
			tooMany = true
			return errStop
		}
		r := Row{Name: name, ProvisionedMB: -1, UsedMB: -1, GuestUsedMB: -1}
		r.Ref = Clean(get("ref"), 120)
		r.UUID, r.BIOSUUID = uuidOf(get("uuid")), uuidOf(get("bios_uuid"))
		r.Datacenter, r.Cluster, r.Host = Clean(get("datacenter"), 120), Clean(get("cluster"), 120), Clean(get("host"), 200)
		r.Folder = strings.Trim(Clean(get("folder"), 400), "/")
		switch p := strings.ToLower(strings.TrimSpace(get("power"))); {
		case p == "poweredon" || p == "on" || p == "running":
			r.Power = "on"
		case p == "poweredoff" || p == "off" || p == "stopped":
			r.Power = "off"
		case p == "suspended" || p == "paused" || p == "saved":
			r.Power = "suspended"
		}
		r.Template, r.Placeholder = truth(get("template")), truth(get("placeholder"))
		r.OS = Clean(get("os_tools"), 120)
		if r.OS == "" {
			r.OS = Clean(get("os_config"), 120)
		}
		if v, ok := Int(get("cpus")); ok && v > 0 && v < 100000 {
			r.CPUs = int(v)
		}
		if v, ok := Int(get("memory")); ok && v > 0 {
			r.MemoryMB = v
		}
		if v, ok := Int(get("disks")); ok && v >= 0 && v < 100000 {
			r.Disks = int(v)
		}
		if v, ok := Int(get("nics")); ok && v >= 0 && v < 100000 {
			r.NICs = int(v)
		}
		if v, ok := Int(get("provisioned")); ok && v >= 0 {
			r.ProvisionedMB = v
		} else if f, ok := Num(get("disk_gb")); ok && f >= 0 && f < 1e12 {
			r.ProvisionedMB = int64(math.Round(f * 1024))
		}
		if v, ok := Int(get("used")); ok && v >= 0 {
			r.UsedMB = v
		}
		if v, ok := Int(get("guest_used")); ok && v >= 0 {
			r.GuestUsedMB = v
		}
		switch f := strings.ToLower(strings.TrimSpace(get("firmware"))); {
		case strings.Contains(f, "efi"):
			r.Firmware = "efi"
		case strings.Contains(f, "bios"):
			r.Firmware = "bios"
		}
		r.DNSName, r.IP = Clean(get("dns"), 200), Clean(get("ip"), 60)
		r.Platform = strings.ToLower(Clean(get("platform"), 20))
		if rv && r.Platform == "" {
			r.Platform = "vmware"
		}
		for _, i := range netCols {
			if n := Clean(cell(cells, i), 120); n != "" && len(r.Networks) < 16 {
				r.Networks = append(r.Networks, n)
			}
		}
		if s := get("networks"); s != "" && len(r.Networks) == 0 {
			for _, n := range strings.Split(s, ";") {
				if n = Clean(n, 120); n != "" && len(r.Networks) < 16 {
					r.Networks = append(r.Networks, n)
				}
			}
		}
		flag := map[string]bool{}
		for _, f := range strings.FieldsFunc(strings.ToLower(get("flags")), func(r rune) bool { return r == ';' || r == ',' || r == ' ' }) {
			if knownFlag[f] {
				flag[f] = true
			}
		}
		if truth(get("secureboot")) {
			flag[FlagSecureBoot] = true
		}
		if s := strings.ToLower(strings.TrimSpace(get("ft"))); s != "" && s != "notconfigured" && s != "not configured" && s != "disabled" {
			flag[FlagFT] = true
		}
		// What the other sheets say about this VM.
		e := ex[joinKey(r.Ref, "")]
		if e == nil || e.used {
			e = ex[joinKey("", r.Name)] // a sheet without the VM's id
		}
		if e != nil && !e.used {
			e.used = true
			if e.seenDisk {
				if r.Disks == 0 {
					r.Disks = e.disks
				}
				if r.ProvisionedMB < 0 && e.capMB > 0 {
					r.ProvisionedMB = e.capMB
				}
				flag[FlagRDM] = flag[FlagRDM] || e.rdm
				flag[FlagIndependent] = flag[FlagIndependent] || e.indep
				flag[FlagShared] = flag[FlagShared] || e.shared
				flag[FlagVSAN] = flag[FlagVSAN] || e.vsan
				flag[FlagVVol] = flag[FlagVVol] || e.vvol
			}
			if e.hasGuest && r.GuestUsedMB < 0 {
				r.GuestUsedMB = e.guestUsed
			}
			if len(r.Networks) == 0 {
				r.Networks = e.networks
			}
		}
		r.Template, r.Placeholder = r.Template || flag[FlagTemplate], r.Placeholder || flag[FlagPlaceholder]
		if r.Template {
			flag[FlagTemplate] = true
		}
		if r.Placeholder {
			flag[FlagPlaceholder] = true
		}
		if col["disks"] >= 0 && r.Disks == 0 && !r.Template {
			flag[FlagNoDisks] = true
		}
		for f, on := range flag {
			if on {
				r.Flags = append(r.Flags, f)
			}
		}
		sort.Strings(r.Flags)

		// The plan.
		r.Wave, r.Group = Clean(get("wave"), 80), Clean(get("group"), 80)
		if strings.ContainsAny(r.Wave, "/?#") {
			r.Problems = append(r.Problems, "wave: its name may not contain / ? #")
			r.Wave = ""
		}
		if s := strings.TrimSpace(get("order")); s != "" {
			if v, ok := Int(s); ok && v >= 0 && v <= 9999 {
				r.Order = int(v)
			} else {
				r.Problems = append(r.Problems, "order: write a whole number from 0 to 9999")
			}
		}
		r.Destination, r.Datastore = Clean(get("destination"), 120), Clean(get("datastore"), 120)
		if s := get("network_map"); strings.TrimSpace(s) != "" {
			r.NetworkMap = map[string]string{}
			for _, p := range strings.Split(s, ";") {
				if strings.TrimSpace(p) == "" {
					continue
				}
				i := strings.Index(p, "=")
				from, to := "", ""
				if i >= 0 {
					from, to = Clean(p[:i], 120), Clean(p[i+1:], 120)
				}
				if from == "" || to == "" || len(r.NetworkMap) >= 16 {
					r.Problems = append(r.Problems, "network map: write source network=destination network, with ; between several")
					r.NetworkMap = nil
					break
				}
				r.NetworkMap[from] = to
			}
		}
		for _, w := range []struct {
			f, say string
			to     **time.Time
		}{{"window_start", "window start", &r.WindowStart}, {"window_end", "window end", &r.WindowEnd}} {
			if s := strings.TrimSpace(get(w.f)); s != "" {
				tm, err := Time(s, loc)
				if err != nil {
					r.Problems = append(r.Problems, w.say+": "+err.Error())
					continue
				}
				tm = tm.UTC()
				*w.to = &tm
			}
		}
		if r.WindowStart != nil && r.WindowEnd != nil && !r.WindowEnd.After(*r.WindowStart) {
			r.Problems = append(r.Problems, "the cutover window ends before it starts")
			r.WindowStart, r.WindowEnd = nil, nil
		}
		r.Owner, r.Note = Clean(get("owner"), 120), Clean(get("note"), 400)
		r.NewAddress, r.NewGateway, r.NewDNS = Clean(get("new_address"), 200), Clean(get("new_gateway"), 200), Clean(get("new_dns"), 400)
		if _, err := r.NewAddrs(); err != nil {
			r.Problems = append(r.Problems, "new address: "+err.Error())
			r.NewAddress, r.NewGateway, r.NewDNS = "", "", ""
		}

		r.Key = rowKey(&r)
		if first := seen[r.Key]; first > 0 {
			dupes++
			if len(dupeRows) < 10 {
				dupeRows = append(dupeRows, fmt.Sprintf("row %d (%s, as row %d)", rowNo, r.Name, first))
			}
			return nil
		}
		if err := keep(r.textBytes() + len(r.Key)); err != nil {
			return err
		}
		seen[r.Key] = rowNo
		l.Rows = append(l.Rows, r)
		return nil
	})
	if err != nil && err != errStop {
		return nil, err
	}
	if tooMany {
		return nil, fmt.Errorf("the list has more than %d machines: split it by datacenter or cluster and import the parts", lim.MaxRows)
	}
	if t == nil || len(l.Rows) == 0 {
		return nil, fmt.Errorf("the list %s has no machines (a header row and at least one row with a name are needed)", info)
	}
	l.Sheets = append([]string{info}, l.Sheets...)
	if noName > 0 {
		if noName == 1 {
			l.Notes = append(l.Notes, "1 row has no name and was left out")
		} else {
			l.Notes = append(l.Notes, fmt.Sprintf("%d rows have no name and were left out", noName))
		}
	}
	if dupes > 0 {
		more := ""
		if dupes > len(dupeRows) {
			more = fmt.Sprintf(" and %d more", dupes-len(dupeRows))
		}
		l.Notes = append(l.Notes, fmt.Sprintf("%d row(s) name a machine that an earlier row already names (same UUID, or same id, place and name): the first is kept. Left out: %s%s", dupes, strings.Join(dupeRows, ", "), more))
	}
	for i := range l.Rows {
		Assess(&l.Rows[i])
	}
	return l, nil
}

var knownFlag = map[string]bool{FlagRDM: true, FlagIndependent: true, FlagShared: true, FlagVSAN: true, FlagVVol: true, FlagNoDisks: true,
	FlagSecureBoot: true, FlagTemplate: true, FlagPlaceholder: true, FlagFT: true}

// textBytes: the text a row keeps.
func (r *Row) textBytes() int {
	n := len(r.Key) + len(r.Name) + len(r.Ref) + len(r.UUID) + len(r.BIOSUUID) + len(r.Datacenter) + len(r.Cluster) + len(r.Host) +
		len(r.Folder) + len(r.Power) + len(r.OS) + len(r.Firmware) + len(r.DNSName) + len(r.IP) + len(r.Platform) +
		len(r.Wave) + len(r.Group) + len(r.Destination) + len(r.Datastore) + len(r.Owner) + len(r.Note) +
		len(r.NewAddress) + len(r.NewGateway) + len(r.NewDNS)
	for _, x := range r.Networks {
		n += len(x) + 16
	}
	for _, x := range r.Flags {
		n += len(x) + 16
	}
	for _, x := range r.Problems {
		n += len(x) + 16
	}
	for k, v := range r.NetworkMap {
		n += len(k) + len(v) + 32
	}
	return n
}

// joinKey: how a row of another sheet finds its machine: by the VM's id
// when the sheet has it, else by its name. The id is cleaned and bounded
// as the machine's own (Row.Ref) is.
func joinKey(id, name string) string {
	if id = strings.ToLower(Clean(id, 120)); id != "" {
		return "id:" + id
	}
	if name = strings.ToLower(Clean(name, 200)); name != "" {
		return "n:" + name
	}
	return ""
}

func rowKey(r *Row) string {
	switch {
	case r.UUID != "":
		return "u:" + r.UUID
	case r.BIOSUUID != "":
		// Clones of one machine share the UUID their systems see.
		return "b:" + r.BIOSUUID + "|" + strings.ToLower(r.Name)
	case r.Ref != "":
		return "r:" + strings.ToLower(r.Ref) + "|" + strings.ToLower(r.Name)
	}
	return "n:" + strings.ToLower(r.Datacenter+"/"+r.Cluster+"/"+r.Folder+"/"+r.Name)
}
