package source

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// oldTablesLook: how many index files of MyISAM tables are looked at. A server for
// web sites can have a hundred thousand.
const oldTablesLook = 20000

// oldTables: how many MyISAM tables in a MySQL's data directory were written within
// the last day, and how large they are together. Such a table has no log: the copy of
// a running server holds it as after a power cut, and nothing repairs it by itself.
// The server's own folders do not count, every server writes there. Names, sizes and
// times only.
func oldTables(dir string, now time.Time) (n int, bytes int64) {
	dbs, _ := os.ReadDir(dir)
	looked := 0
	for _, d := range dbs {
		switch strings.ToLower(d.Name()) {
		case "mysql", "performance_schema", "information_schema", "sys":
			continue
		}
		if !d.IsDir() {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(dir, d.Name()))
		for _, f := range files {
			ext := filepath.Ext(f.Name())
			if !strings.EqualFold(ext, ".MYI") {
				continue
			}
			if looked++; looked > oldTablesLook {
				return n, bytes
			}
			index := filepath.Join(dir, d.Name(), f.Name())
			// Asked by name: what a folder of Windows says of an open file is old.
			fi, err := os.Stat(index)
			if err != nil {
				continue
			}
			size, last := fi.Size(), fi.ModTime()
			for _, e := range []string{".MYD", ".myd"} {
				if fd, err := os.Stat(strings.TrimSuffix(index, ext) + e); err == nil {
					size += fd.Size()
					if fd.ModTime().After(last) {
						last = fd.ModTime()
					}
					break
				}
			}
			if now.Sub(last) < 24*time.Hour {
				n, bytes = n+1, bytes+size
			}
		}
	}
	return n, bytes
}

// mysqlDataDir: where a MySQL or MariaDB that is a service of Windows keeps its data,
// from the service's ImagePath and the settings file it names (read gives its text).
func mysqlDataDir(image string, read func(path string) string) string {
	arg := func(name string) string {
		i := strings.Index(strings.ToLower(image), name)
		if i < 0 {
			return ""
		}
		v := image[i+len(name):]
		if strings.HasPrefix(v, `"`) { // --defaults-file="C:\a b\my.ini"
			v = v[1:]
		} else if i == 0 || image[i-1] != '"' { // and not "--defaults-file=C:\a b\my.ini"
			v, _, _ = strings.Cut(v, " ")
		}
		v, _, _ = strings.Cut(v, `"`)
		return v
	}
	if d := arg("--datadir="); d != "" {
		return d
	}
	base := ""
	for _, l := range strings.Split(read(arg("--defaults-file=")), "\n") {
		k, v, _ := strings.Cut(l, "=")
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "datadir":
			return v
		case "basedir":
			base = v
		}
	}
	if base == "" { // <base>\bin\mysqld.exe
		i := strings.LastIndex(strings.ToLower(strings.ReplaceAll(image, "/", `\`)), `\bin\mysqld`)
		if i < 0 {
			return ""
		}
		base = strings.TrimPrefix(image[:i], `"`)
	}
	return base + `\data`
}
