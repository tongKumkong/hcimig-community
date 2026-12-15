//go:build windows

package trace

import (
	"fmt"
	"os"
)

// noFollow: Windows has no such flag; a spool lies in a profile folder
// that only its user (or SYSTEM and Administrators) can write to.
const noFollow = 0

// privateDir makes dir. On Windows the rights of the profile folder it
// lies in keep it private.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	os.Chmod(dir, 0o700)
	return checkPrivate(dir)
}

// checkPrivate: dir is a folder, not a link.
func checkPrivate(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	return nil
}
