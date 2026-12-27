package source

// Programs that PCs start from a shared folder of this machine.
//
// The accounting program of a small office lies in a folder of its server, and every PC
// starts it from there. No service and no port shows that on the server, and such
// programs are often registered to the machine they lie on: to its board, its processor
// or the serial numbers of its disks. The new VM has others, and the program asks for a
// new registration on the first morning. So it is named before the cutover.
//
// It is found by how it is used: another machine has it open over the share, more than
// once or for longer. Where nobody works (a weekend), by what lies beside it: a file of a
// database that PCs open directly over a share, and that was written to lately. Only names
// of files are looked at, and of a program that counts what it says of itself. Who has a
// file open is not looked at.

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
)

const (
	programStays  = time.Hour           // open at two looks that lie so far apart, by one PC
	programShare  = 1000                // a pause is at least so many times as long as the look took
	programWalk   = 24 * time.Hour      // how often the folders are looked into
	programLately = 30 * 24 * time.Hour // a database file that somebody works with
	programNames  = 20000               // names that one look into the folders reads
	programFor    = 2 * time.Second     // and how long it may take
	programDirs   = 200                 // folders right under a shared one
)

// shareData: the files of the databases that a program on each PC opens itself, over the
// share: dBASE and FoxPro, Access, Clarion, Btrieve. Nothing else tells them from others.
var shareData = map[string]bool{".dbf": true, ".mdb": true, ".accdb": true, ".mde": true, ".accde": true, ".tps": true, ".btr": true}

// noProgram: part of the name of a program that is started once, to install or renew
// something: a folder with such files is shared on many servers.
var noProgram = []string{"setup", "install", "unins", "update", "upgrade", "patch", "redist", "autorun", "hotfix"}

func shareProgram(path string) bool {
	name := strings.ToLower(baseName(path))
	if !strings.HasSuffix(name, ".exe") {
		return false
	}
	for _, w := range noProgram {
		if strings.Contains(name, w) {
			return false
		}
	}
	return true
}

// baseName: of a path as Windows writes it, or this system.
func baseName(path string) string {
	return path[strings.LastIndexAny(path, `\/`)+1:]
}

// programsHere is what the looks have found so far.
type programsHere struct {
	mu    sync.Mutex
	seen  map[string]*programSeen // by its path in small letters
	open  time.Time               // the next look at what is open
	walks time.Time               // the next look into the folders
}

type programSeen struct {
	path, share string
	first, last time.Time // open over the share
	counts      bool
}

// programLook: how a system is asked. Tests bring their own.
type programLook struct {
	now     func() time.Time
	shares  func() []sharedFolder
	open    func(each func(path string)) // the files that others have open over a share
	says    func(path string) (product, maker string)
	onDisks func(dir string) bool // the folder is on a disk of this machine
}

var localPrograms programsHere

// take looks again where it is time for that, and names what counts.
func (h *programsHere) take(l programLook) []inventory.Attached {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := l.now()
	shares := l.shares()
	if len(shares) == 0 {
		return nil
	}
	if h.seen == nil {
		h.seen = map[string]*programSeen{}
	}
	if !now.Before(h.open) {
		times := map[string]int{}
		l.open(func(p string) {
			if shareProgram(p) {
				times[p]++
			}
		})
		for p, n := range times {
			s := h.at(p, shares)
			if s == nil {
				continue
			}
			if s.first.IsZero() {
				s.first = now
			}
			s.last = now
			s.counts = s.counts || n > 1 || s.last.Sub(s.first) >= programStays
		}
		h.open = l.now().Add(programShare * l.now().Sub(now))
	}
	if !now.Before(h.walks) {
		for _, p := range besideData(shares, l, now) {
			if s := h.at(p, shares); s != nil && !h.inFolder(filepath.Dir(p)) { // one that is started there is known already
				s.counts = true
			}
		}
		h.walks = now.Add(programWalk)
	}
	var out []inventory.Attached
	for k, s := range h.seen {
		if !s.counts {
			continue
		}
		if _, err := os.Stat(s.path); os.IsNotExist(err) {
			delete(h.seen, k)
			continue
		}
		a := inventory.Attached{Kind: inventory.AttachedProgram, Name: baseName(s.path), On: "share " + s.share}
		if product, maker := l.says(s.path); product != "" {
			if a.Name = product; maker != "" {
				a.On = maker + ", " + a.On
			}
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].On+out[i].Name < out[k].On+out[k].Name })
	return out
}

// at: what is known of a program; nil: it is in none of these folders.
func (h *programsHere) at(path string, shares []sharedFolder) *programSeen {
	share := shareOf(path, shares)
	if share == "" {
		return nil
	}
	k := strings.ToLower(path)
	if h.seen[k] == nil {
		h.seen[k] = &programSeen{path: path}
	}
	h.seen[k].share = share
	return h.seen[k]
}

func (h *programsHere) inFolder(dir string) bool {
	for _, s := range h.seen {
		if s.counts && strings.EqualFold(filepath.Dir(s.path), dir) {
			return true
		}
	}
	return false
}

// shareOf: which of these folders a file lies in, the innermost one. Windows' own shares
// (C$) are none of them: who works there looks after the machine.
func shareOf(path string, shares []sharedFolder) (name string) {
	p, most := strings.ToLower(path), 0
	for _, s := range shares {
		d := strings.ToLower(strings.TrimRight(s.Path, `\/`))
		if len(d) > most && strings.HasPrefix(p, d) && len(p) > len(d) && (p[len(d)] == '\\' || p[len(d)] == '/') {
			name, most = s.Name, len(d)
		}
	}
	return name
}

// besideData looks into the shared folders and those right under them for a program that
// lies beside the files of its database, one for each folder.
func besideData(shares []sharedFolder, l programLook, now time.Time) (out []string) {
	left, until := programNames, l.now().Add(programFor)
	done := map[string]bool{}
	look := func(dir string, under bool) (dirs []string) {
		if k := strings.ToLower(dir); done[k] || left <= 0 || l.now().After(until) {
			return nil
		} else {
			done[k] = true
		}
		f, err := os.Open(dir)
		if err != nil {
			return nil
		}
		defer f.Close()
		data, prog, size := false, "", int64(0)
		for left > 0 && !l.now().After(until) {
			// Readdir brings size and time with the names on Windows; elsewhere it asks for
			// each, so few at a time.
			entries, err := f.Readdir(256)
			for _, fi := range entries {
				left--
				n := fi.Name()
				switch {
				case fi.IsDir():
					if under && len(dirs) < programDirs {
						dirs = append(dirs, filepath.Join(dir, n))
					}
				case !fi.Mode().IsRegular():
				case shareData[strings.ToLower(filepath.Ext(n))]:
					data = data || now.Sub(fi.ModTime()) < programLately
				case shareProgram(n) && fi.Size() > size: // the largest: beside it are its helpers
					prog, size = filepath.Join(dir, n), fi.Size()
				}
			}
			if err != nil {
				break
			}
		}
		if data && prog != "" {
			out = append(out, prog)
		}
		return dirs
	}
	for _, s := range shares {
		if !l.onDisks(s.Path) {
			continue // another machine's, or not there
		}
		for _, d := range look(s.Path, true) {
			look(d, false)
		}
	}
	return out
}
