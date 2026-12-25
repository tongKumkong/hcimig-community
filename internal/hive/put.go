package hive

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
)

// ErrKept marks an error of Put after which the file is what it was.
var ErrKept = errors.New("the file is as it was")

// file is what Put needs of an open file.
type file interface {
	io.ReaderAt
	io.WriterAt
	Truncate(int64) error
	Sync() error
}

// Put gives the file at path the content of the file at from, in its place: no
// new file, so on an NTFS the owner and the rights stay, and the room it has
// stays its own. Only what differs is written. What makes the file longer
// comes first: on a volume without room that is what fails, before anything of
// the old content is touched. When a write fails, the old content is written
// back over the room it had. An error with ErrKept in it says that this went
// well; any other, that the file is damaged.
func Put(path, from string) error {
	src, err := os.Open(from)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrKept, err)
	}
	defer src.Close()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrKept, err)
	}
	defer f.Close()
	was, err := f.Stat()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrKept, err)
	}
	is, err := src.Stat()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrKept, err)
	}
	return put(f, was.Size(), src, is.Size())
}

const piece = 64 << 10

func put(f file, size int64, src io.ReaderAt, n int64) error {
	common := size
	if n < size {
		common = n
	}
	if n > size {
		err := each(size, n, func(at int64, b []byte) error {
			if err := read(src, b, at); err != nil {
				return err
			}
			_, err := f.WriteAt(b, at)
			return err
		})
		if err == nil {
			err = f.Sync()
		}
		if err != nil {
			if terr := f.Truncate(size); terr != nil {
				return fmt.Errorf("it could not be made longer (%v) nor cut back (%v)", err, terr)
			}
			return fmt.Errorf("%w: it could not be made longer: %v", ErrKept, err)
		}
	}
	// The old content of what is changed: a small part of a registry file.
	var old []patch
	err := each(0, size, func(at int64, b []byte) error {
		if err := read(f, b, at); err != nil {
			return err
		}
		is := make([]byte, len(b))
		if at < common {
			if at+int64(len(is)) > common {
				is = is[:common-at]
			}
			if err := read(src, is, at); err != nil {
				return err
			}
			if len(is) == len(b) && bytes.Equal(is, b) {
				return nil
			}
		}
		old = append(old, patch{int(at), append([]byte(nil), b...)})
		if at >= common {
			return nil
		}
		_, err := f.WriteAt(is, at)
		return err
	})
	if err == nil && n < size {
		err = f.Truncate(n)
	}
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		err = each(0, n, func(at int64, b []byte) error {
			is := make([]byte, len(b))
			if err := read(src, is, at); err != nil {
				return err
			}
			return same(f, is, at)
		})
	}
	if err == nil {
		return nil
	}
	if back := putBack(f, size, old); back != nil {
		return fmt.Errorf("writing it failed (%v), and so did writing back what it held (%v)", err, back)
	}
	return fmt.Errorf("%w: writing it failed: %v", ErrKept, err)
}

func putBack(f file, size int64, old []patch) error {
	for _, p := range old {
		// The write that failed may have changed nothing, and in a sparse file
		// the same bytes would find no room again.
		if same(f, p.data, int64(p.at)) == nil {
			continue
		}
		if _, err := f.WriteAt(p.data, int64(p.at)); err != nil {
			return err
		}
	}
	if err := f.Truncate(size); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	for _, p := range old {
		if err := same(f, p.data, int64(p.at)); err != nil {
			return err
		}
	}
	return nil
}

// each calls do for the bytes from..to in pieces.
func each(from, to int64, do func(at int64, b []byte) error) error {
	buf := make([]byte, piece)
	for at := from; at < to; at += piece {
		b := buf
		if to-at < piece {
			b = buf[:to-at]
		}
		if err := do(at, b); err != nil {
			return err
		}
	}
	return nil
}

func same(f file, want []byte, at int64) error {
	b := make([]byte, len(want))
	if err := read(f, b, at); err != nil {
		return err
	}
	if !bytes.Equal(b, want) {
		return errors.New("what was read back is not what was written")
	}
	return nil
}

func read(f io.ReaderAt, b []byte, at int64) error {
	n, err := f.ReadAt(b, at)
	if n == len(b) {
		return nil
	}
	if err == nil {
		err = io.ErrUnexpectedEOF
	}
	return err
}
