package planlist

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// sheetData is one sheet of a workbook a test writes.
type sheetData struct {
	name string
	rows [][]string
}

// colName: 0 -> A, 26 -> AA.
func colName(i int) string {
	s := ""
	for i++; i > 0; i = (i - 1) / 26 {
		s = string(rune('A'+(i-1)%26)) + s
	}
	return s
}

func esc(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

// makeXLSX writes a real workbook: the zip, the workbook part with its
// relations, the shared strings and one part per sheet. inline: cells as
// inline strings without cell references (what some writers produce)
// instead of shared strings.
func makeXLSX(t testing.TB, inline bool, sheets ...sheetData) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	put := func(name, body string) {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	put("[Content_Types].xml", `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`)
	var wb, rels strings.Builder
	wb.WriteString(`<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>`)
	rels.WriteString(`<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	shared := map[string]int{}
	var sharedList []string
	for i, s := range sheets {
		fmt.Fprintf(&wb, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, esc(s.name), i+1, i+10)
		fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/tab%d.xml"/>`, i+10, i+1)
		var sh strings.Builder
		sh.WriteString(`<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
		for ri, row := range s.rows {
			fmt.Fprintf(&sh, `<row r="%d">`, ri+1)
			for ci, v := range row {
				if v == "" && !inline {
					continue // an empty cell is simply not there
				}
				switch {
				case inline:
					fmt.Fprintf(&sh, `<c t="inlineStr"><is><t>%s</t></is></c>`, esc(v))
				case strings.HasPrefix(v, "#num:"):
					fmt.Fprintf(&sh, `<c r="%s%d"><v>%s</v></c>`, colName(ci), ri+1, v[5:])
				default:
					id, ok := shared[v]
					if !ok {
						id = len(sharedList)
						shared[v] = id
						sharedList = append(sharedList, v)
					}
					fmt.Fprintf(&sh, `<c r="%s%d" t="s"><v>%d</v></c>`, colName(ci), ri+1, id)
				}
			}
			sh.WriteString(`</row>`)
		}
		sh.WriteString(`</sheetData></worksheet>`)
		put(fmt.Sprintf("xl/worksheets/tab%d.xml", i+1), sh.String())
	}
	wb.WriteString(`</sheets></workbook>`)
	rels.WriteString(`</Relationships>`)
	put("xl/workbook.xml", wb.String())
	put("xl/_rels/workbook.xml.rels", rels.String())
	var ss strings.Builder
	ss.WriteString(`<?xml version="1.0" encoding="UTF-8"?><sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	for _, s := range sharedList {
		fmt.Fprintf(&ss, `<si><t xml:space="preserve">%s</t></si>`, esc(s))
	}
	ss.WriteString(`</sst>`)
	put("xl/sharedStrings.xml", ss.String())
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The columns of an RVTools 4 vInfo sheet that matter here, in the order
// of the public samples, with columns hcimig does not use in between.
var vInfoHead = []string{"VM", "Powerstate", "Template", "SRM Placeholder", "Config status", "DNS Name", "CPUs", "Memory", "NICs", "Disks",
	"Network #1", "Network #2", "Folder", "Provisioned MiB", "In Use MiB", "Firmware", "EFI Secure boot", "Annotation", "CostCenter",
	"Datacenter", "Cluster", "Host", "OS according to the configuration file", "OS according to the VMware Tools", "VM ID", "SMBIOS UUID", "VM UUID", "VI SDK UUID"}

func vInfoRow(name, power, os, id, uuid string, mod func(map[string]string)) []string {
	m := map[string]string{"VM": name, "Powerstate": power, "Template": "False", "SRM Placeholder": "False", "CPUs": "4", "Memory": "8,192",
		"NICs": "1", "Disks": "2", "Network #1": "VM Network", "Folder": "/Finance/Web", "Provisioned MiB": "204,800", "In Use MiB": "51,200",
		"Firmware": "bios", "EFI Secure boot": "False", "Datacenter": "DC-East", "Cluster": "Prod-01", "Host": "esx01.example.test",
		"OS according to the configuration file": os, "OS according to the VMware Tools": os, "VM ID": id,
		"SMBIOS UUID": strings.Replace(uuid, "5", "4", 1), "VM UUID": uuid, "VI SDK UUID": "11111111-2222-3333-4444-555555555555"}
	if mod != nil {
		mod(m)
	}
	out := make([]string, len(vInfoHead))
	for i, h := range vInfoHead {
		out[i] = m[h]
	}
	return out
}

func rowNamed(t *testing.T, l *List, name string) *Row {
	t.Helper()
	for i := range l.Rows {
		if l.Rows[i].Name == name {
			return &l.Rows[i]
		}
	}
	t.Fatalf("no row %q in %d rows", name, len(l.Rows))
	return nil
}

func TestRVToolsWorkbook(t *testing.T) {
	info := sheetData{"vInfo", [][]string{vInfoHead,
		vInfoRow("web-01", "poweredOn", "Microsoft Windows Server 2019 (64-bit)", "vm-101", "5001aaaa-0000-0000-0000-000000000101", nil),
		vInfoRow("db-01", "poweredOn", "Amazon Linux 2 (64-bit)", "vm-102", "5001aaaa-0000-0000-0000-000000000102", func(m map[string]string) {
			m["Annotation"], m["CostCenter"] = "=cmd|' /C calc'!A0", "CC-7"
		}),
		vInfoRow("old-01", "poweredOff", "Microsoft Windows Server 2003 (32-bit)", "vm-103", "5001aaaa-0000-0000-0000-000000000103", func(m map[string]string) {
			m["Disks"], m["Provisioned MiB"] = "1", "40.960"
		}),
		vInfoRow("tpl-rocky", "poweredOff", "Rocky Linux (64-bit)", "vm-104", "5001aaaa-0000-0000-0000-000000000104", func(m map[string]string) { m["Template"] = "True" }),
		vInfoRow("bsd-01", "poweredOn", "FreeBSD 13 (64-bit)", "vm-105", "5001aaaa-0000-0000-0000-000000000105", func(m map[string]string) {
			m["Firmware"], m["EFI Secure boot"] = "efi", "True"
		}),
		vInfoRow("san-01", "poweredOn", "Ubuntu Linux (64-bit)", "vm-106", "5001aaaa-0000-0000-0000-000000000106", nil),
		{"", "", "", ""}, // an empty row
	}}
	disk := sheetData{"vDisk", [][]string{
		{"VM", "Powerstate", "Disk", "Capacity MiB", "Raw", "Disk Mode", "Sharing mode", "Thin", "Controller", "Shared Bus", "Path", "VM ID"},
		{"web-01", "poweredOn", "Hard disk 1", "102,400", "False", "persistent", "sharingNone", "True", "SCSI controller 0", "noSharing", "[ds-vmfs-1] web-01/web-01.vmdk", "vm-101"},
		{"web-01", "poweredOn", "Hard disk 2", "102,400", "False", "independent_persistent", "sharingNone", "True", "SCSI controller 0", "noSharing", "[ds-vmfs-1] web-01/web-01_1.vmdk", "vm-101"},
		{"db-01", "poweredOn", "Hard disk 1", "102,400", "False", "persistent", "sharingNone", "False", "SCSI controller 0", "noSharing", "[ds-vmfs-1] db-01/db-01.vmdk", "vm-102"},
		{"db-01", "poweredOn", "Hard disk 2", "102,400", "True", "persistent", "sharingMultiWriter", "False", "SCSI controller 1", "physicalSharing", "[ds-vmfs-1] db-01/db-01_1.vmdk", "vm-102"},
		{"san-01", "poweredOn", "Hard disk 1", "204,800", "False", "persistent", "sharingNone", "True", "SCSI controller 0", "noSharing", "[vsanDatastore] 1234/san-01.vmdk", "vm-106"},
	}}
	nets := sheetData{"vNetwork", [][]string{
		{"VM", "Powerstate", "Network", "Adapter", "Mac Address", "Connected", "VM ID"},
		{"web-01", "poweredOn", "VM Network", "Vmxnet3", "00:50:56:00:00:01", "True", "vm-101"},
	}}
	part := sheetData{"vPartition", [][]string{
		{"VM", "Powerstate", "Disk", "Capacity MiB", "Consumed MiB", "Free MiB", "Free %", "VM ID"},
		{"web-01", "poweredOn", "C:\\", "102,400", "30,000", "72,400", "70", "vm-101"},
		{"web-01", "poweredOn", "D:\\", "102,400", "1,500", "100,900", "98", "vm-101"},
	}}
	dstore := sheetData{"vDatastore", [][]string{
		{"Name", "Config status", "Address", "Accessible", "Type", "# VMs", "Capacity MiB"},
		{"ds-vmfs-1", "green", "", "True", "VMFS", "5", "1,048,576"},
		{"vsanDatastore", "green", "", "True", "vsan", "1", "2,097,152"},
	}}
	for _, inline := range []bool{false, true} {
		l, err := Parse(makeXLSX(t, inline, sheetData{"vSummary", [][]string{{"x"}}}, info, disk, nets, part, dstore), "export.xlsx", time.UTC, Limits{})
		if err != nil {
			t.Fatalf("inline=%v: %v", inline, err)
		}
		if l.Kind != KindRVToolsXLSX || len(l.Rows) != 6 {
			t.Fatalf("inline=%v: kind %s, %d rows", inline, l.Kind, len(l.Rows))
		}
		w := rowNamed(t, l, "web-01")
		if w.Ref != "vm-101" || w.UUID != "5001aaaa-0000-0000-0000-000000000101" || w.BIOSUUID != "4001aaaa-0000-0000-0000-000000000101" || w.Key != "u:"+w.UUID ||
			w.Power != "on" || w.CPUs != 4 || w.MemoryMB != 8192 || w.Disks != 2 || w.ProvisionedMB != 204800 || w.UsedMB != 51200 || w.GuestUsedMB != 31500 ||
			w.Datacenter != "DC-East" || w.Cluster != "Prod-01" || w.Folder != "Finance/Web" || len(w.Networks) != 1 || w.Networks[0] != "VM Network" || w.Platform != "vmware" {
			t.Fatalf("inline=%v: web-01 read wrongly: %+v", inline, *w)
		}
		// An independent disk on a running VM: not read from outside.
		if w.Verdict != Tested || w.System != "Windows Server 2019" || w.Route != RouteAgent || !w.has(FlagIndependent) || w.has(FlagRDM) {
			t.Fatalf("inline=%v: web-01 judged wrongly: %s %s %s %v", inline, w.System, w.Verdict, w.Route, w.Flags)
		}
		d := rowNamed(t, l, "db-01")
		if d.Verdict != Untested || d.Route != RouteAgent || !d.has(FlagRDM) || !d.has(FlagShared) || d.GuestUsedMB != -1 {
			t.Fatalf("inline=%v: db-01: %s %s %v guest %d", inline, d.Verdict, d.Route, d.Flags, d.GuestUsedMB)
		}
		// A custom attribute called CostCenter, and the annotation, are not
		// read into the plan.
		if d.Note != "" || d.Owner != "" || d.Group != "" {
			t.Fatalf("a customer's own columns became plan columns: %+v", *d)
		}
		o := rowNamed(t, l, "old-01")
		if o.Verdict != Tested || o.Route != RouteAgentless || o.ProvisionedMB != 40960 || o.Power != "off" {
			t.Fatalf("old-01: %s %s %d", o.Verdict, o.Route, o.ProvisionedMB)
		}
		if r := rowNamed(t, l, "tpl-rocky"); !r.Template || r.Route != RouteSkip || r.Verdict != "" {
			t.Fatalf("template: %+v", *r)
		}
		if r := rowNamed(t, l, "bsd-01"); r.Verdict != AsIs || !r.has(FlagSecureBoot) || r.Firmware != "efi" {
			t.Fatalf("bsd-01: %+v", *r)
		}
		if r := rowNamed(t, l, "san-01"); !r.has(FlagVSAN) || r.Route != RouteAgentless || r.Verdict != Tested {
			t.Fatalf("san-01: %s %s %v", r.Verdict, r.Route, r.Flags)
		}
		if got := strings.Join(l.Sheets, ","); got != "vInfo,vDatastore,vDisk,vPartition,vNetwork" {
			t.Fatalf("sheets read: %s", got)
		}
		if got := strings.Join(l.Unknown, ","); !strings.Contains(got, "CostCenter") || !strings.Contains(got, "Annotation") || strings.Contains(got, "Powerstate") {
			t.Fatalf("unknown columns: %s", got)
		}
		if len(l.Missing) != 0 {
			t.Fatalf("missing: %v", l.Missing)
		}
		a := Summarize(l.Rows)
		if a.Machines != 5 || a.Templates != 1 || a.PoweredOff != 1 || a.PoweredOn != 4 || a.ProvisionedMB != 4*204800+40960 || a.GuestUsedKnown != 1 ||
			a.Verdicts[Tested] != 3 || a.Verdicts[Untested] != 1 || a.Verdicts[AsIs] != 1 || a.Routes[RouteAgent] != 2 || a.Routes[RouteAgentless] != 3 {
			t.Fatalf("assessment: %+v", *a)
		}
		if a.Basis == "" || len(a.Unknown) == 0 || len(a.Systems) != 5 || len(a.Flags) == 0 {
			t.Fatalf("assessment has no basis, unknowns or tables: %+v", *a)
		}
	}
}

// An older export: other column names (MB), no ids on the other sheets, no
// UUID column.
func TestOlderColumnNames(t *testing.T) {
	info := sheetData{"vInfo", [][]string{
		{"VM", "Powerstate", "CPUs", "Memory", "Disks", "Provisioned MB", "In Use MB", "Datacenter", "Cluster", "Host", "OS according to the configuration file"},
		{"app-1", "poweredOn", "2", "4096", "1", "51200", "1024", "DC", "C1", "h1", "CentOS 4/5 or later (64-bit)"},
	}}
	disk := sheetData{"vDisk", [][]string{{"VM", "Disk", "Capacity MB", "Raw", "Disk Mode"}, {"app-1", "Hard disk 1", "51200", "True", "persistent"}}}
	l, err := Parse(makeXLSX(t, false, info, disk), "old.xlsx", nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	r := rowNamed(t, l, "app-1")
	if r.ProvisionedMB != 51200 || r.UsedMB != 1024 || !r.has(FlagRDM) || r.Key != "n:dc/c1//app-1" {
		t.Fatalf("%+v", *r)
	}
	// CentOS 4/5 has no agent: with an RDM it goes switched off.
	if r.Verdict != Tested || r.Route != RouteOff {
		t.Fatalf("%s %s %v", r.Verdict, r.Route, r.Why)
	}
	if got := strings.Join(l.Missing, ","); !strings.Contains(got, "VM UUID") || !strings.Contains(got, "VM ID") || !strings.Contains(got, "Folder") {
		t.Fatalf("missing columns not named: %s", got)
	}
}

func TestCSVVariants(t *testing.T) {
	own := "name;ref;os;cpus;memory_mb;disk_gb;wave;group;order;destination;network_map;window_start;window_end;owner;note\r\n" +
		"web-01;vm-101;Windows Server 2022;4;8.192;12,5;Wave 1;shop;2;hci-east;VM Network=prod-10;2027-01-16 22:00;2027-01-17T02:00:00+07:00;A. Person;first\r\n" +
		"web-02;vm-102;Ubuntu 22.04;2;4096;40;Wave 1;shop;x;hci-east;bad;not a date;;;\r\n"
	bkk := time.FixedZone("ICT", 7*3600)
	check := func(what string, data []byte) {
		t.Helper()
		l, err := Parse(data, "plan.csv", bkk, Limits{})
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if l.Kind != KindCSV || len(l.Rows) != 2 {
			t.Fatalf("%s: %s %d", what, l.Kind, len(l.Rows))
		}
		a := rowNamed(t, l, "web-01")
		if a.MemoryMB != 8192 || a.ProvisionedMB != 12800 || a.Wave != "Wave 1" || a.Group != "shop" || a.Order != 2 || a.Destination != "hci-east" ||
			a.NetworkMap["VM Network"] != "prod-10" || a.Owner != "A. Person" || a.Note != "first" || len(a.Problems) != 0 {
			t.Fatalf("%s: web-01: %+v", what, *a)
		}
		if a.WindowStart == nil || !a.WindowStart.Equal(time.Date(2027, 1, 16, 15, 0, 0, 0, time.UTC)) || a.WindowEnd == nil || !a.WindowEnd.Equal(time.Date(2027, 1, 16, 19, 0, 0, 0, time.UTC)) {
			t.Fatalf("%s: window %v %v", what, a.WindowStart, a.WindowEnd)
		}
		b := rowNamed(t, l, "web-02")
		if len(b.Problems) != 3 || b.Order != 0 || b.NetworkMap != nil || b.WindowStart != nil {
			t.Fatalf("%s: web-02 problems: %v", what, b.Problems)
		}
	}
	check("semicolons", []byte(own))
	check("with a byte order mark", append([]byte{0xEF, 0xBB, 0xBF}, own...))
	u := utf16.Encode([]rune(own))
	le := []byte{0xFF, 0xFE}
	for _, c := range u {
		le = append(le, byte(c), byte(c>>8))
	}
	check("UTF-16", le)
	check("commas", []byte(strings.NewReplacer("12,5", "\"12,5\"", ";", ",").Replace(own)))
	check("tabs", []byte(strings.ReplaceAll(own, ";", "\t")))

	// The vInfo sheet saved as CSV, alone and with vDisk in a zip.
	var info, disk bytes.Buffer
	info.WriteString(strings.Join(vInfoHead, ",") + "\n")
	row := vInfoRow("web-01", "poweredOn", "Microsoft Windows Server 2019 (64-bit)", "vm-101", "5001aaaa-0000-0000-0000-000000000101", nil)
	for i := range row {
		row[i] = `"` + row[i] + `"`
	}
	info.WriteString(strings.Join(row, ",") + "\n")
	l, err := Parse(info.Bytes(), "RVTools_tabvInfo.csv", nil, Limits{})
	if err != nil || l.Kind != KindRVToolsCSV || len(l.Rows) != 1 || l.Rows[0].MemoryMB != 8192 || l.Rows[0].Platform != "vmware" {
		t.Fatalf("vInfo as CSV: %v %+v", err, l)
	}
	disk.WriteString("VM,Disk,Capacity MiB,Raw,Disk Mode,VM ID\nweb-01,Hard disk 1,1024,True,persistent,vm-101\n")
	var zb bytes.Buffer
	z := zip.NewWriter(&zb)
	for n, d := range map[string][]byte{"RVTools_tabvInfo.csv": info.Bytes(), "RVTools_tabvDisk.csv": disk.Bytes(), "readme.txt": []byte("x")} {
		w, _ := z.Create(n)
		w.Write(d)
	}
	z.Close()
	l, err = Parse(zb.Bytes(), "export.zip", nil, Limits{})
	if err != nil || l.Kind != KindRVToolsCSV || len(l.Rows) != 1 || !l.Rows[0].has(FlagRDM) {
		t.Fatalf("zip of CSVs: %v %+v", err, l)
	}
}

// Plan columns in an RVTools sheet carry "hcimig" in front; a date cell of
// a spreadsheet is a serial number.
func TestPlanColumnsInWorkbook(t *testing.T) {
	head := append(append([]string{}, vInfoHead...), "Notes", "Group", "Owner", "hcimig wave", "hcimig group", "hcimig order", "hcimig destination", "hcimig window start", "hcimig note")
	r := append(vInfoRow("web-01", "poweredOn", "Microsoft Windows Server 2022 (64-bit)", "vm-101", "5001aaaa-0000-0000-0000-000000000101", nil),
		"the customer's own notes", "their grouping", "B. Owner", "Wave A", "billing", "#num:3", "hci-east", "#num:46403.916666666664", "db first")
	l, err := Parse(makeXLSX(t, false, sheetData{"vInfo", [][]string{head, r}}), "x.xlsx", time.UTC, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	w := &l.Rows[0]
	if w.Wave != "Wave A" || w.Group != "billing" || w.Order != 3 || w.Destination != "hci-east" || w.Note != "db first" || w.Owner != "B. Owner" {
		t.Fatalf("%+v", *w)
	}
	if w.WindowStart == nil || !w.WindowStart.Equal(time.Date(2027, 1, 16, 22, 0, 0, 0, time.UTC)) {
		t.Fatalf("serial date: %v %v", w.WindowStart, w.Problems)
	}
}

func TestNum(t *testing.T) {
	for in, want := range map[string]float64{"4096": 4096, "4,096": 4096, "4.096": 4096, "4 096": 4096, "1,048,576": 1048576, "1.048.576": 1048576,
		"12,5": 12.5, "12.5": 12.5, "1.234,5": 1234.5, "1,234.5": 1234.5, "0": 0, "4096.0": 4096, "1'024": 1024, "4\u00a0096": 4096} {
		if got, ok := Num(in); !ok || got != want {
			t.Errorf("Num(%q) = %v %v, want %v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "abc", "12 GB", "=1+1", "0x10"} {
		if _, ok := Num(in); ok {
			t.Errorf("Num(%q) taken as a number", in)
		}
	}
}

func TestCleanAndCSVSafe(t *testing.T) {
	if got := Clean("  a\tb\r\nc\x00\x1b[31m  d\u202e  ", 100); got != "a b c[31m d" {
		t.Fatalf("%q", got)
	}
	if got := Clean(strings.Repeat("x", 500), 10); len(got) != 10 {
		t.Fatalf("not cut: %d", len(got))
	}
	if got := Clean("a\xffb", 10); got != "a?b" {
		t.Fatalf("%q", got)
	}
	// What a spreadsheet would run is written so that it is text.
	rows := []Row{{Name: "=HYPERLINK(\"http://192.0.2.9\")", Note: "+1", Owner: "@x", OS: "-2", ProvisionedMB: -1, UsedMB: -1, GuestUsedMB: -1}}
	var b bytes.Buffer
	if err := WriteCSV(&b, rows, nil); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, bad := range []string{",=HYPERLINK", "\n=HYPERLINK", ",+1", ",@x", ",-2"} {
		if strings.Contains(out, bad) {
			t.Fatalf("a formula got through (%s):\n%s", bad, out)
		}
	}
	if !strings.Contains(out, `"'=HYPERLINK(""http://192.0.2.9"")"`) {
		t.Fatalf("not defused as expected:\n%s", out)
	}
}

// The assessment CSV is the file a person fills in and imports again.
func TestRoundTrip(t *testing.T) {
	info := sheetData{"vInfo", [][]string{vInfoHead,
		vInfoRow("web-01", "poweredOn", "Microsoft Windows Server 2019 (64-bit)", "vm-101", "5001aaaa-0000-0000-0000-000000000101", nil),
		vInfoRow("db-01", "poweredOff", "Debian GNU/Linux 12 (64-bit)", "vm-102", "5001aaaa-0000-0000-0000-000000000102", nil),
	}}
	l, err := Parse(makeXLSX(t, false, info), "x.xlsx", nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	ws := time.Date(2027, 1, 16, 15, 0, 0, 0, time.UTC)
	l.Rows[0].Wave, l.Rows[0].Group, l.Rows[0].Order, l.Rows[0].NetworkMap, l.Rows[0].WindowStart = "Wave 1", "shop", 2, map[string]string{"VM Network": "prod-10", "b": "c"}, &ws
	var b bytes.Buffer
	if err := WriteCSV(&b, l.Rows, time.FixedZone("ICT", 7*3600)); err != nil {
		t.Fatal(err)
	}
	l2, err := Parse(b.Bytes(), "plan.csv", nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if l2.Kind != KindCSV || len(l2.Rows) != 2 || len(l2.Unknown) != 0 {
		t.Fatalf("%s %d unknown %v", l2.Kind, len(l2.Rows), l2.Unknown)
	}
	for i := range l.Rows {
		a, b := l.Rows[i], l2.Rows[i]
		if a.Key != b.Key || a.Name != b.Name || a.UUID != b.UUID || a.BIOSUUID != b.BIOSUUID || a.Ref != b.Ref || a.Verdict != b.Verdict || a.Route != b.Route ||
			a.ProvisionedMB != b.ProvisionedMB || a.UsedMB != b.UsedMB || a.GuestUsedMB != b.GuestUsedMB || a.Wave != b.Wave || a.Group != b.Group || a.Order != b.Order ||
			len(a.NetworkMap) != len(b.NetworkMap) || a.Power != b.Power || a.Folder != b.Folder || strings.Join(a.Networks, ";") != strings.Join(b.Networks, ";") {
			t.Fatalf("row %d changed on the way:\n%+v\n%+v", i, a, b)
		}
	}
	if l2.Rows[0].WindowStart == nil || !l2.Rows[0].WindowStart.Equal(ws) {
		t.Fatalf("window: %v", l2.Rows[0].WindowStart)
	}
}

// The addresses of the new VM: one value for each network card, read back as they were
// written, and nothing of a row that is only half right.
func TestNewAddressColumns(t *testing.T) {
	head := "name;new_address;new_gateway;new_dns\n"
	for _, c := range []struct {
		row, want string // want: what NewAddrs reads
		problem   string
	}{
		{"web-01;;;", "[]", ""},
		{"web-01;198.51.100.20/24;198.51.100.1;198.51.100.53 198.51.100.54", "[{1 198.51.100.20/24 198.51.100.1 [198.51.100.53 198.51.100.54]}]", ""},
		{"web-01;198.51.100.20/255.255.255.0;;", "[{1 198.51.100.20/255.255.255.0  []}]", ""},
		{`web-01;"198.51.100.20/24; 203.0.113.9/28";198.51.100.1;`, "[{1 198.51.100.20/24 198.51.100.1 []} {2 203.0.113.9/28  []}]", ""},
		{`web-01;";203.0.113.9/28";";203.0.113.1";`, "[{2 203.0.113.9/28 203.0.113.1 []}]", ""},
		{"web-01;Source;;", "[{1   []}]", ""},
		{"web-01;198.51.100.20;;", "[]", "with the length of its network"},
		{"web-01;head office;;", "[]", "with the length of its network"},
		{"web-01;;198.51.100.1;", "[]", "need an address in new_address"},
		{"web-01;source;198.51.100.1;", "[]", "need an address in new_address"},
		{`web-01;198.51.100.20/24;"198.51.100.1;203.0.113.1";`, "[]", "need an address in new_address"},
	} {
		l, err := Parse([]byte(head+c.row+"\n"), "plan.csv", nil, Limits{})
		if err != nil || len(l.Rows) != 1 || len(l.Unknown) != 0 {
			t.Fatalf("%s: %v %+v", c.row, err, l)
		}
		r := &l.Rows[0]
		got, err := r.NewAddrs()
		if fmt.Sprint(got) != c.want || err != nil {
			t.Errorf("%s: %v %v, want %s", c.row, got, err, c.want)
		}
		if p := strings.Join(r.Problems, "|"); (p == "") != (c.problem == "") || !strings.Contains(p, c.problem) {
			t.Errorf("%s: the problem is %q, want %q", c.row, p, c.problem)
		}
		if r.HasPlan() != (c.want != "[]") {
			t.Errorf("%s: something is planned: %v", c.row, r.HasPlan())
		}
		var b bytes.Buffer
		if err := WriteCSV(&b, l.Rows, nil); err != nil {
			t.Fatal(err)
		}
		again, err := Parse(b.Bytes(), "plan.csv", nil, Limits{})
		if err != nil || again.Rows[0].NewAddress != r.NewAddress || again.Rows[0].NewGateway != r.NewGateway || again.Rows[0].NewDNS != r.NewDNS {
			t.Errorf("%s: changed on the way: %v %+v", c.row, err, again)
		}
	}
}

func TestDuplicatesAndNotes(t *testing.T) {
	csv := "name,uuid\nA,5001aaaa-0000-0000-0000-000000000101\nA again,5001AAAA-0000-0000-0000-000000000101\nB,\nB,\n,\n,x\n"
	l, err := Parse([]byte(csv), "a.csv", nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Rows) != 2 || len(l.Notes) != 2 || !strings.Contains(l.Notes[0], "1 row has no name") || !strings.Contains(l.Notes[1], "2 row(s) name a machine") {
		t.Fatalf("%d rows, notes %v", len(l.Rows), l.Notes)
	}
	// Which rows were left out is said (lab r139, ops 8: only a count).
	if !strings.HasSuffix(l.Notes[1], "Left out: row 3 (A again, as row 2), row 5 (B, as row 4)") {
		t.Fatalf("the rows are not named: %s", l.Notes[1])
	}
}

func TestRefusals(t *testing.T) {
	big := "name\n" + strings.Repeat("vm\n", 5)
	for _, c := range []struct {
		what string
		data []byte
		lim  Limits
		want string
	}{
		{"empty", []byte("  \n"), Limits{}, "empty"},
		{"no name column", []byte("a,b\n1,2\n"), Limits{}, "no list of machines"},
		{"header only", []byte("name,os\n"), Limits{}, "no machines"},
		{"old excel", []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}, Limits{}, ".xls"},
		{"too large a file", []byte(big), Limits{MaxBytes: 10, MaxUnpacked: 1 << 20, MaxRows: 10}, "MiB at most"},
		{"too many machines", []byte("name\na\nb\nc\n"), Limits{MaxBytes: 1 << 20, MaxUnpacked: 1 << 20, MaxRows: 2}, "more than 2 machines"},
		{"a broken zip", []byte("PK\x03\x04 not a zip at all"), Limits{}, "cannot be opened"},
	} {
		_, err := Parse(c.data, "f", nil, c.lim)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v (want %q)", c.what, err, c.want)
		}
	}
	// A small file that unpacks to a large one is stopped at the limit.
	rows := [][]string{{"VM", "Powerstate", "CPUs"}}
	for i := 0; i < 3000; i++ {
		rows = append(rows, []string{fmt.Sprintf("vm-%04d", i), "poweredOn", "2"})
	}
	data := makeXLSX(t, true, sheetData{"vInfo", rows})
	if _, err := Parse(data, "bomb.xlsx", nil, Limits{MaxBytes: 1 << 20, MaxUnpacked: 20000, MaxRows: 10000}); err == nil || !strings.Contains(err.Error(), "unpacks to more than") {
		t.Fatalf("unpack limit: %v", err)
	}
	if _, err := Parse(data, "ok.xlsx", nil, Limits{MaxBytes: 1 << 20, MaxUnpacked: 8 << 20, MaxRows: 10000}); err != nil {
		t.Fatal(err)
	}
}

func TestSystemOf(t *testing.T) {
	for os, want := range map[string]string{
		"Microsoft Windows Server 2022 (64-bit)":          "Windows Server 2022|tested|agent",
		"Microsoft Windows Server 2016 or later (64-bit)": "Windows Server 2016 or later|tested|agent",
		"Microsoft Windows Server 2016 (64-bit)":          "Windows Server 2016|tested|agent",
		"Microsoft Windows 10 or later (64-bit)":          "Windows 10 or later|tested|agent",
		"Microsoft Windows Server 2012 (64-bit)":          "Windows Server 2012 / 2012 R2|tested|agent",
		"Microsoft Windows Server 2008 R2 (64-bit)":       "Windows Server 2008 R2|tested|agent",
		"Microsoft Windows Server 2008 (32-bit)":          "Windows Server 2008|tested|",
		"Microsoft Windows Server 2003 Standard (32-bit)": "Windows Server 2003|tested|",
		"Microsoft Windows 7 (64-bit)":                    "Windows 7|tested|agent",
		"Microsoft Windows 10 (64-bit)":                   "Windows 10|tested|agent",
		"Microsoft Windows XP Professional (32-bit)":      "Windows XP|tested|",
		"Microsoft Windows Server 2025 Datacenter":        "Windows Server 2025|tested|agent",
		"Microsoft Windows 8.1 (64-bit)":                  "Windows 8 / 8.1|tested|agent",
		"Ubuntu Linux (64-bit)":                           "Ubuntu|tested|agent",
		"Debian GNU/Linux 12 (64-bit)":                    "Debian|tested|agent",
		"Debian GNU/Linux 13 (64-bit)":                    "Debian|tested|agent",
		"CentOS 8 (64-bit)":                               "CentOS 8|tested|agent",
		"openEuler 22.03":                                 "openEuler|tested|agent",
		"Anolis OS 8.9":                                   "Anolis OS|tested|agent",
		"AlmaLinux 10.0":                                  "AlmaLinux|tested|agent",
		"TencentOS Server 3.1":                            "TencentOS Server 3.1|untested|agent",
		"Kylin Linux Advanced Server V10":                 "Kylin Linux Advanced Server V10|untested|agent",
		"UnionTech OS Server 20":                          "UnionTech OS Server 20|untested|agent",
		"Rocky Linux (64-bit)":                            "Rocky Linux|tested|agent",
		"CentOS 4/5 or later (64-bit)":                    "CentOS 3 to 5|tested|",
		"CentOS 6 (64-bit)":                               "CentOS 6|tested|agent",
		"CentOS 7 (64-bit)":                               "CentOS 7|tested|agent",
		"Red Hat Enterprise Linux 8 (64-bit)":             "Red Hat Enterprise Linux|tested|agent",
		"Red Hat Enterprise Linux 5 (64-bit)":             "Red Hat Enterprise Linux 5 or older|untested|",
		"SUSE Linux Enterprise 15 (64-bit)":               "SUSE Linux Enterprise|tested|agent",
		"SUSE Linux Enterprise 11 (64-bit)":               "SUSE Linux Enterprise 11 or older|tested|agent",
		"Oracle Linux 8 (64-bit)":                         "Oracle Linux|tested|agent",
		"Other 3.x or later Linux (64-bit)":               "Linux (the list does not say which)|untested|agent",
		"Other 2.4.x Linux (32-bit)":                      "Linux (the list does not say which)|untested|",
		"FreeBSD 13 (64-bit)":                             "FreeBSD 13 (64-bit)|as-is|",
		"Other (64-bit)":                                  "Other (the list does not say which)|not-known|",
		"":                                                "|not-known|",
	} {
		s := SystemOf(os)
		got := s.Name + "|" + s.Level + "|"
		if s.Agent {
			got += "agent"
		}
		if got != want {
			t.Errorf("SystemOf(%q) = %s, want %s", os, got, want)
		}
	}
}

// Twenty thousand machines with their disks: read in bounded time and
// memory (the file is a customer's whole estate).
func TestTwentyThousandRows(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	const n = 20000
	info := [][]string{vInfoHead}
	disk := [][]string{{"VM", "Disk", "Capacity MiB", "Raw", "Disk Mode", "Sharing mode", "Shared Bus", "Path", "VM ID"}}
	oses := []string{"Microsoft Windows Server 2019 (64-bit)", "Amazon Linux 2 (64-bit)", "Ubuntu Linux (64-bit)", "Microsoft Windows 2000 Server", "Other (64-bit)"}
	for i := 0; i < n; i++ {
		name, id := fmt.Sprintf("vm-%05d.example.test", i), fmt.Sprintf("vm-%d", 1000+i)
		info = append(info, vInfoRow(name, "poweredOn", oses[i%len(oses)], id, fmt.Sprintf("5001aaaa-0000-0000-0000-%012d", i), func(m map[string]string) {
			m["Annotation"] = "owner team " + fmt.Sprint(i%97) + ", ticket " + fmt.Sprint(i)
			m["Cluster"] = fmt.Sprintf("Prod-%02d", i%40)
		}))
		for d := 0; d < 2; d++ {
			disk = append(disk, []string{name, fmt.Sprintf("Hard disk %d", d+1), "102,400", "False", "persistent", "sharingNone", "noSharing", "[ds-1] " + name + ".vmdk", id})
		}
	}
	data := makeXLSX(t, false, sheetData{"vInfo", info}, sheetData{"vDisk", disk})
	info, disk = nil, nil
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	l, err := Parse(data, "big.xlsx", nil, Limits{})
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	kept := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	t.Logf("%d machines from a %d KiB workbook in %s; %d MiB kept for the rows", len(l.Rows), len(data)>>10, took, kept>>20)
	if len(l.Rows) != n {
		t.Fatalf("%d rows", len(l.Rows))
	}
	if took > 60*time.Second && !raceOn { // the race detector makes it several times slower
		t.Fatalf("took %s", took)
	}
	if kept > 96<<20 {
		t.Fatalf("the rows keep %d MiB", kept>>20)
	}
	a := Summarize(l.Rows)
	if a.Machines != n || a.Verdicts[Tested] != n/5*2 || a.Verdicts[NotKnown] != n/5 {
		t.Fatalf("%+v", a.Verdicts)
	}
	runtime.KeepAlive(data)
}
