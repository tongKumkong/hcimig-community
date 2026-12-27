package source

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// MyISAM tables that were written lately are counted with their data; the server's
// own, old ones and those of another engine are not.
func TestOldTables(t *testing.T) {
	dir, now := t.TempDir(), time.Now()
	for name, f := range map[string]struct {
		size int
		age  time.Duration
	}{
		"his/patient.MYD": {1000, time.Minute}, "his/patient.MYI": {24, 90 * 24 * time.Hour}, // only its data is written
		"his/visit.MYD": {500, 48 * time.Hour}, "his/visit.MYI": {24, 48 * time.Hour},
		"his/drug.ibd": {4096, time.Minute}, "his/stray.MYD": {70, time.Minute},
		"mysql/user.MYD": {10, time.Minute}, "mysql/user.MYI": {10, time.Minute},
		"shop/cart.myi": {6, time.Hour}, "shop/cart.myd": {100, time.Hour},
		"binlog.000004": {9, time.Minute},
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, f.size), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now.Add(-f.age), now.Add(-f.age)); err != nil {
			t.Fatal(err)
		}
	}
	if n, size := oldTables(dir, now); n != 2 || size != 1024+106 {
		t.Errorf("%d tables, %d bytes", n, size)
	}
	if n, size := oldTables(filepath.Join(dir, "none"), now); n != 0 || size != 0 {
		t.Errorf("no such directory: %d, %d", n, size)
	}
}

// Where a service of Windows says its MySQL keeps its data.
func TestMySQLDataDir(t *testing.T) {
	files := map[string]string{
		`C:\ProgramData\MySQL\MySQL Server 8.0\my.ini`: "[client]\r\nport=3306\r\n[mysqld]\r\n# datadir=D:/old\r\nbasedir=\"C:/Program Files/MySQL/MySQL Server 8.0/\"\r\ndatadir=C:/ProgramData/MySQL/MySQL Server 8.0/Data\r\n",
		`C:\xampp\mysql\bin\my.ini`:                    "[mysqld]\nbasedir=\"C:/xampp/mysql\"\ndatadir = \"C:/xampp/mysql/data\"\n",
		`D:\his\my.ini`:                                "[mysqld]\nbasedir=D:/his/mysql\n",
	}
	for image, want := range map[string]string{
		`"C:\Program Files\MySQL\MySQL Server 8.0\bin\mysqld.exe" --defaults-file="C:\ProgramData\MySQL\MySQL Server 8.0\my.ini" MySQL80`: "C:/ProgramData/MySQL/MySQL Server 8.0/Data",
		`c:\xampp\mysql\bin\mysqld.exe --defaults-file=c:\xampp\mysql\bin\my.ini mysql`:                                                   "C:/xampp/mysql/data",
		`"D:\his\mysql\bin\mysqld-nt.exe" "--defaults-file=D:\his\my.ini" MySQL56_HIS`:                                                    `D:/his/mysql\data`,
		`"C:\Program Files\MariaDB 10.11\bin\mysqld.exe" MariaDB`:                                                                         `C:\Program Files\MariaDB 10.11\data`,
		`C:\MySQL\bin\mysqld.exe --datadir=E:\data MySQL`:                                                                                 `E:\data`,
		`C:\Windows\System32\svchost.exe -k netsvcs`:                                                                                      "",
	} {
		read := func(p string) string {
			for name, text := range files {
				if equalPath(name, p) {
					return text
				}
			}
			return ""
		}
		if got := mysqlDataDir(image, read); got != want {
			t.Errorf("%s\n got %q\nwant %q", image, got, want)
		}
	}
}

func equalPath(a, b string) bool { return strings.EqualFold(a, b) }
