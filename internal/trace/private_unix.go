//go:build !windows

package trace

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// noFollow: opening a spool file never follows a link.
const noFollow = syscall.O_NOFOLLOW

// privateDir makes dir (and the folders above it that are missing, each
// 0700) and checks that it is private to the user this process runs as:
// see checkPrivate. The folders that exist already are checked before
// anything is made below them, so no folder is made where a link leads.
func privateDir(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	var missing []string
	p := abs
	for {
		if _, err := os.Lstat(p); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return err
		}
		missing = append(missing, p)
		q := filepath.Dir(p)
		if q == p {
			break
		}
		p = q
	}
	if err := safeChain(p); err != nil {
		return err
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0o700); err != nil && !os.IsExist(err) {
			return err
		}
	}
	return checkPrivate(abs)
}

// checkPrivate: dir is a folder (not a link) of the user this process runs
// as, which no other user can write to, and every folder above it belongs
// to that user or to root and cannot be changed by another user (one that
// others can write to, as /tmp, must have the sticky bit, so that nobody
// else can rename or replace what is in it). Nobody else can then put a
// file or a link into dir.
func checkPrivate(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a link, not a folder", abs)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", abs)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%s belongs to another user (uid %d), not to this one (uid %d)", abs, st.Uid, os.Geteuid())
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("other users can write to %s (mode %o)", abs, fi.Mode().Perm())
	}
	return safeChain(filepath.Dir(abs))
}

// safeChain checks p and the folders above it (chainOK), and where a link
// on the way leads as well.
func safeChain(p string) error {
	if err := chainOK(p); err != nil {
		return err
	}
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return err
	}
	if r != p {
		return chainOK(r)
	}
	return nil
}

func chainOK(p string) error {
	uid, gid := os.Geteuid(), os.Getegid()
	for {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			if int(st.Uid) != uid && st.Uid != 0 {
				return fmt.Errorf("%s belongs to another user (uid %d)", p, st.Uid)
			}
			if fi.IsDir() && fi.Mode()&os.ModeSticky == 0 {
				perm := fi.Mode().Perm()
				if perm&0o002 != 0 || perm&0o020 != 0 && int(st.Gid) != gid && st.Gid != 0 {
					return fmt.Errorf("other users can change %s (mode %o)", p, perm)
				}
			}
		}
		q := filepath.Dir(p)
		if q == p {
			return nil
		}
		p = q
	}
}
