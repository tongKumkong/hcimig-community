package source

import (
	"os"
	"path"
	"path/filepath"
	"strings"
)

// InRoot: where a file of a system whose disk is mounted at root is for this
// program, "" when it is not there. A link is followed as that system would: an
// absolute one does not lead out of root. fold: capitals make no difference
// (Windows).
func InRoot(root, file string, fold bool) string {
	at, left, links := root, strings.Split(file, "/"), 0
	for len(left) > 0 {
		name := left[0]
		left = left[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			if at != root {
				at = filepath.Dir(at)
			}
			continue
		}
		next := filepath.Join(at, name)
		st, err := os.Lstat(next)
		if err != nil && fold {
			l, _ := os.ReadDir(at)
			for _, e := range l {
				if err != nil && strings.EqualFold(e.Name(), name) {
					next = filepath.Join(at, e.Name())
					st, err = os.Lstat(next)
				}
			}
		}
		if err != nil {
			return ""
		}
		if st.Mode()&os.ModeSymlink == 0 {
			at = next
			continue
		}
		to, err := os.Readlink(next)
		if links++; err != nil || links > 20 {
			return ""
		}
		if path.IsAbs(to) {
			at = root
		}
		left = append(strings.Split(to, "/"), left...)
	}
	return at
}
