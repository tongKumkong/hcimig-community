package source

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// What NamedMACs reads at most: beside its settings such a disk can hold anything.
const (
	settingsDeep  = 10      // folders below the root
	settingsSeen  = 20000   // files and folders
	settingsFiles = 2000    // files read
	settingsSize  = 1 << 20 // of one of them
)

// passing: folders with what a system writes down as it runs. An address in there is
// no setting.
var passing = map[string]bool{"log": true, "logs": true, "cache": true, "tmp": true, "temp": true, "run": true, "proc": true, "sys": true, "dev": true}

// NamedMACs: the MAC addresses that stand in the text files of a system that hcimig does
// not know. root: where its disk is mounted. The files nearest to the root come first,
// and after wait it ends with what it has. Links are not followed: one of a disk that
// somebody else filled leads anywhere.
func NamedMACs(root string, wait time.Duration) []inventory.NamedMAC {
	end := time.Now().Add(wait)
	var out []inventory.NamedMAC
	seen, read := 0, 0
	level := []string{root}
	for deep := 0; deep <= settingsDeep && len(level) > 0; deep++ {
		var next []string
		for _, dir := range level {
			d, err := os.Open(dir)
			if err != nil {
				continue
			}
			l, _ := d.ReadDir(settingsSeen - seen)
			d.Close()
			seen += len(l)
			sort.Slice(l, func(i, k int) bool { return l[i].Name() < l[k].Name() })
			for _, e := range l {
				if time.Now().After(end) || read == settingsFiles {
					return inventory.CleanNamedMACs(out)
				}
				p, name := filepath.Join(dir, e.Name()), strings.ToLower(e.Name())
				switch {
				case e.IsDir() && !passing[name]:
					next = append(next, p)
				case e.Type().IsRegular() && !strings.HasSuffix(name, ".log"):
					read++
					for _, mac := range inventory.MACsIn(textOf(p)) {
						out = append(out, inventory.NamedMAC{MAC: mac, File: e.Name()})
					}
				}
			}
			if seen >= settingsSeen {
				return inventory.CleanNamedMACs(out)
			}
		}
		level = next
	}
	return inventory.CleanNamedMACs(out)
}

// textOf is what stands in a small text file, "" for any other.
func textOf(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() > settingsSize {
		return ""
	}
	head := make([]byte, 4<<10)
	n, _ := io.ReadFull(f, head)
	if bytes.IndexByte(head[:n], 0) >= 0 {
		return ""
	}
	rest, _ := io.ReadAll(io.LimitReader(f, settingsSize))
	return string(append(head[:n], rest...))
}
