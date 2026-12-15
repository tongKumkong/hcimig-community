package trace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// RotFile is an append-only file that rotates at MaxBytes into path.1,
// path.2, ... keeping Keep old files (Keep < 0: keep all; the owner prunes).
// Files are created with mode 0600 and the directory with 0700. Writes go to
// the operating system at once; Sync is left to the caller (at most once a
// second is plenty for logs).
type RotFile struct {
	Path     string
	MaxBytes int64
	Keep     int
	// NoFollow: the file is never opened through a link (a spool's files,
	// in a folder private to the process's user).
	NoFollow bool
	// OnRotate is called (outside the lock) after a rotation.
	OnRotate func()

	mu    sync.Mutex
	shut  bool // Shut: closed for good, writes are dropped
	f     *os.File
	size  int64
	dirty bool
	last  time.Time
}

func (r *RotFile) open() error {
	if r.f != nil {
		return nil
	}
	if r.shut {
		return errShut
	}
	if err := os.MkdirAll(filepath.Dir(r.Path), 0o700); err != nil {
		return err
	}
	flags := os.O_WRONLY | os.O_APPEND | os.O_CREATE
	if r.NoFollow {
		flags |= noFollow
	}
	f, err := os.OpenFile(r.Path, flags, 0o600)
	if err != nil {
		return err
	}
	f.Chmod(0o600)
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	r.f, r.size = f, st.Size()
	return nil
}

// Write appends p (whole lines). A line is never split across files.
func (r *RotFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	rotated := false
	if r.MaxBytes > 0 && r.f != nil && r.size > 0 && r.size+int64(len(p)) > r.MaxBytes {
		r.rotateLocked()
		rotated = true
	}
	if err := r.open(); err != nil {
		r.mu.Unlock()
		return 0, err
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	r.dirty = true
	r.last = time.Now()
	r.mu.Unlock()
	if rotated && r.OnRotate != nil {
		r.OnRotate()
	}
	return n, err
}

func (r *RotFile) rotateLocked() {
	if r.f != nil {
		r.f.Sync()
		r.f.Close()
		r.f = nil
	}
	if r.Keep == 0 {
		os.Remove(r.Path)
		return
	}
	// Find the highest existing index, shift everything up by one.
	hi := 0
	for {
		if _, err := os.Stat(fmt.Sprintf("%s.%d", r.Path, hi+1)); err != nil {
			break
		}
		hi++
	}
	for i := hi; i >= 1; i-- {
		if r.Keep > 0 && i >= r.Keep {
			os.Remove(fmt.Sprintf("%s.%d", r.Path, i))
			continue
		}
		os.Rename(fmt.Sprintf("%s.%d", r.Path, i), fmt.Sprintf("%s.%d", r.Path, i+1))
	}
	os.Rename(r.Path, r.Path+".1")
	r.size = 0
}

// Sync flushes to stable storage if something was written since the last
// call. Returns whether there was anything to sync.
func (r *RotFile) Sync() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.dirty || r.f == nil {
		return false
	}
	r.f.Sync()
	r.dirty = false
	return true
}

// Close closes the current file.
func (r *RotFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	r.f.Sync()
	err := r.f.Close()
	r.f = nil
	return err
}

// errShut: a write to a file that was shut.
var errShut = errors.New("the file was closed for good (its folder is being removed)")

// Shut closes the file for good: a later write is dropped and does not
// create the file or its folder again (an agent removing itself closes its
// readable log first, and a line still on its way must not bring the
// folder back after the removal).
func (r *RotFile) Shut() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shut = true
	if r.f == nil {
		return nil
	}
	r.f.Sync()
	err := r.f.Close()
	r.f = nil
	return err
}

// LastWrite is the time of the last write (zero if none in this process).
func (r *RotFile) LastWrite() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

// Segments returns the existing files of r, oldest first (path.N ... path).
func Segments(path string) []string {
	var out []string
	hi := 0
	for {
		if _, err := os.Stat(fmt.Sprintf("%s.%d", path, hi+1)); err != nil {
			break
		}
		hi++
	}
	for i := hi; i >= 1; i-- {
		out = append(out, fmt.Sprintf("%s.%d", path, i))
	}
	if _, err := os.Stat(path); err == nil {
		out = append(out, path)
	}
	return out
}
