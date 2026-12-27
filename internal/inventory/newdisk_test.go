package inventory

import (
	"encoding/binary"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// What a Windows needs of its drives, by its registry. The drive that a recorder writes
// to is none of them, though the command line of its service names it.
func TestWhatAWindowsNeedsOfItsDrives(t *testing.T) {
	const winNT = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`
	id := []byte("0123456789abcdef")
	base := func() winReg {
		r := winReg{}
		r.set(winNT, "SystemRoot", sz(`C:\Windows`))
		r.set(winCtl+`\Session Manager\Memory Management`, "PagingFiles", sz(`C:\pagefile.sys 0 0`))
		r.set(winSvc+`\Recorder`, "ImagePath", sz(`"C:\Program Files\Recorder\rec.exe" --store D:\Rec`))
		r.set(winSvc+`\Recorder`, "Start", dword(2))
		r.set(`SYSTEM\MountedDevices`, `\DosDevices\D:`, append([]byte("DMIO:ID:"), id...))
		return r
	}
	files := map[string]string{
		`C:\ProgramData\MySQL\MySQL Server 8.0\my.ini`: "[mysqld]\r\n# datadir=E:/old\r\nport=3306\r\ndatadir=D:/MySQL/Data\r\nlog-error=\"F:/x.err\"\r\n",
		`C:\MongoDB\mongod.cfg`:                        "storage:\n  dbPath: D:\\data\\db\nsystemLog:\n  path: G:\\log\n",
	}
	read := func(p string) string { return files[p] }
	part := " part " + GUIDText(id)
	service := func(name, image string) func(winReg) {
		return func(r winReg) {
			r.set(winSvc+`\`+name, "ImagePath", sz(image))
			r.set(winSvc+`\`+name, "Start", dword(2))
		}
	}
	for _, c := range []struct {
		name string
		more func(winReg)
		want string
	}{
		{"a recorder's drive", func(winReg) {}, ""},
		{"a page file", func(r winReg) {
			r.set(winCtl+`\Session Manager\Memory Management`, "ExistingPageFiles", sz(`\??\D:\pagefile.sys`))
		}, "paging D:" + part},
		{"the service's program", service("Store", `D:\Store\store.exe -k`), "programs D:" + part + " Store"},
		{"a service that is switched off", func(r winReg) {
			service("Store", `D:\Store\store.exe`)(r)
			r[strings.ToLower(winSvc+`\Store`)].values["start"] = dword(4)
		}, ""},
		{"an installed program", func(r winReg) {
			r.set(`SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\{1}`, "DisplayName", sz("Ledger 7"))
			r.set(`SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\{1}`, "InstallLocation", sz(`D:\Ledger\`))
		}, "programs D:" + part + " Ledger 7"},
		{"the accounts' folders", func(r winReg) { r.set(winNT+`\ProfileList\S-1-5-21-1`, "ProfileImagePath", sz(`D:\Users\ann`)) }, "homes D:" + part},
		{"SQL Server", func(r winReg) {
			r.set(`SOFTWARE\Microsoft\Microsoft SQL Server\Instance Names\SQL`, "MSSQLSERVER", sz("MSSQL15.MSSQLSERVER"))
			r.set(`SOFTWARE\Microsoft\Microsoft SQL Server\MSSQL15.MSSQLSERVER\MSSQLServer\Parameters`, "SQLArg0", sz(`-dD:\SQL\master.mdf`))
		}, "data D:" + part + " SQL Server MSSQLSERVER"},
		{"MySQL, by its settings", service("MySQL80", `"C:\Program Files\MySQL\MySQL Server 8.0\bin\mysqld.exe" --defaults-file="C:\ProgramData\MySQL\MySQL Server 8.0\my.ini" MySQL80`), "data D:" + part + " MySQL80"},
		{"MongoDB, by its settings", service("MongoDB", `C:\MongoDB\bin\mongod.exe --config C:\MongoDB\mongod.cfg --service`), "data D:" + part + " MongoDB"},
		{"PostgreSQL", service("postgresql-x64-16", `"C:\Program Files\PostgreSQL\16\bin\pg_ctl.exe" runservice -N "postgresql-x64-16" -D "D:\pgdata" -w`), "data D:" + part + " postgresql-x64-16"},
		{"Active Directory", func(r winReg) { r.set(winSvc+`\NTDS\Parameters`, "DSA Database file", sz(`D:\NTDS\ntds.dit`)) }, "data D:" + part + " Active Directory"},
	} {
		r := base()
		c.more(r)
		var got []string
		for _, n := range WindowsNeeds(r, read) {
			if n.On != "C:" {
				got = append(got, strings.TrimSpace(fmt.Sprintf("%s %s %s %s", n.Why, n.On, n.Dev, n.Who)))
			}
		}
		if s := strings.Join(got, "\n"); s != c.want {
			t.Errorf("%s: %q, not %q", c.name, s, c.want)
		}
	}
	mbr := binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint32(nil, 0x1234abcd), 32256)
	if got := WindowsPart(mbr); got != MBRPart(0x1234abcd, 32256) {
		t.Errorf("a partition of an older table: %q", got)
	}
	if got := WindowsPart(sz(`\??\SCSI#CdRom`)); got != "" {
		t.Errorf("a DVD drive: %q", got)
	}
}

// A need names the volume as the system does. It is found on the disk by what lies there.
func TestADiskThatIsNeeded(t *testing.T) {
	d := Disk{Name: "Hard disk 2", Index: 1, New: &NewDisk{FS: []NewFS{
		{Kind: "ext4", ID: "0A1b-2", Label: "rec", Part: "part 11-22"}, {Kind: "ntfs", Part: MBRPart(7, 1<<20)}}}}
	for dev, want := range map[string]bool{
		"UUID=0a1B-2": true, `UUID="0a1b-2"`: true, "/dev/disk/by-uuid/0a1b-2": true, "LABEL=rec": true, "LABEL=REC": false, "/dev/disk/by-label/rec": true,
		"PARTUUID=11-22": true, "part 11-22": true, MBRPart(7, 1<<20): true, MBRPart(7, 2<<20): false,
		"/dev/sdb1": true, "/dev/vdb": true, "/dev/xvdb3": true, "/dev/sda1": false, "/dev/sdab1": false, "/dev/mapper/a-b": false, "": false, "UUID=": false, "LABEL=": false,
	} {
		if got := d.NeededBy([]Need{{Why: NeedHomes, Dev: "UUID=x"}, {Why: NeedPaging, Dev: dev}}); (got != nil) != want || got != nil && got.Why != NeedPaging {
			t.Errorf("%q: %+v", dev, got)
		}
	}
	if (Disk{Index: 1}).NeededBy([]Need{{Dev: "/dev/sdb1"}}) != nil {
		t.Error("a disk that is copied is not asked about")
	}
	m := &Machine{Disks: []Disk{{Name: "Hard disk 1"}, d}}
	if l := m.Needed([]Need{{Why: NeedData, On: "/srv", Who: "MySQL", Dev: "LABEL=rec"}}); len(l) != 1 || l[0].Disk != "Hard disk 2" || l[0].Text() != "data of a database lies on it: MySQL (/srv)" {
		t.Errorf("named to a person: %+v", l)
	}
	if l := CleanNeeds([]Need{{Why: "data", On: "/a\nRESULT starts=yes", Who: strings.Repeat("x", 500)}}); l[0].On != "/aRESULT starts=yes" || len(l[0].Who) > 80 {
		t.Errorf("read off a disk: %+v", l)
	}
}

// The new VM has its disks in one order, whichever of them are copied.
func TestNewDisksKeepTheirPlace(t *testing.T) {
	var all []Disk
	for i, n := range []string{"a", "b", "c", "d", "e"} {
		all = append(all, Disk{Name: n, Index: i})
	}
	order := func(l []Disk) (s string) {
		for i, d := range l {
			if s += d.Name; d.Index != i {
				s += fmt.Sprintf("(%d)", d.Index)
			}
		}
		return s
	}
	for _, c := range []struct{ empty, copied, news string }{
		{"", "abcde", ""}, {"b", "acde", "b(1)"}, {"B,c", "ade", "b(1)c(2)"}, {"e", "abcd", "e(4)"}, {"b,d,e", "ac", "b(1)d(3)e(4)"},
	} {
		copied, news := PartEmpty(all, strings.Split(c.empty, ","))
		if order(copied) != c.copied || order(news) != c.news {
			t.Errorf("%q: copied %s, new %s", c.empty, order(copied), order(news))
		}
		m := &Machine{Disks: copied, EmptyDisks: news}
		if w := m.Whole(); order(w.Disks) != "abcde" || len(w.EmptyDisks) > 0 {
			t.Errorf("%q: together %s", c.empty, order(w.Disks))
		}
		if order(m.Disks) != c.copied {
			t.Errorf("%q: the machine itself was changed: %s", c.empty, order(m.Disks))
		}
	}
	rest := Without([]string{"a", "B", "c"}, []string{"b"})
	sort.Strings(rest)
	if strings.Join(rest, "") != "ac" {
		t.Errorf("the disks that are copied: %v", rest)
	}
}
