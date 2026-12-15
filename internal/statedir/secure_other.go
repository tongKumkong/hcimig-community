//go:build !windows

package statedir

import (
	"errors"
	"os"
)

// secure, on a system other than Windows: a real folder, made with mode
// 0700 when it is not there. Used only where Path is set (tests).
func secure(dir string) (*Report, error) {
	r := &Report{}
	st, err := os.Lstat(dir)
	switch {
	case os.IsNotExist(err):
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return r, err
		}
		r.Created = true
	case err != nil:
		return r, err
	case st.Mode()&os.ModeSymlink != 0 || !st.IsDir():
		return r, errors.New("it is not a folder")
	}
	return r, nil
}

// describe: no rights of Windows to read back here.
func describe(string) string { return "" }

// own: owners are not changed here.
func own(string) error { return nil }
