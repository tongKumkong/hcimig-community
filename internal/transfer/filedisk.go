package transfer

import (
	"os"

	"hcimig/internal/inventory"
)

// FileDisk is a disk backed by an *os.File: a raw image file, or a block
// device opened by the platform code. It serves as source and as target.
type FileDisk struct {
	F        *os.File
	DiskInfo inventory.Disk
	// ZeroFn, when set, zeroes a range faster than writing zeros (for
	// example BLKZEROOUT on Linux). It may return an error to fall back.
	ZeroFn func(off, n int64) error
	// DropFn, when set, writes what is cached and drops the device's page
	// cache (BLKFLSBUF on Linux): see CacheDropper.
	DropFn func() error
}

// DropCache implements CacheDropper.
func (d *FileDisk) DropCache() error {
	if d.DropFn == nil {
		return nil
	}
	return d.DropFn()
}

// OpenImage opens a raw image file as a source disk.
func OpenImage(path string, index int) (*FileDisk, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	d := &FileDisk{F: f, DiskInfo: inventory.Disk{Index: index, Name: st.Name(), Path: path, Size: st.Size(), SectorSize: 512, Bus: "image"}}
	d.DiskInfo.Table, d.DiskInfo.HasESP, d.DiskInfo.Bootable, d.DiskInfo.BIOSBoot = inventory.ProbeDisk(f, 512)
	return d, nil
}

// OpenImageTarget opens (and if needed creates and sizes) a raw image file
// as a destination disk.
func OpenImageTarget(path string, size int64) (*FileDisk, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if size > st.Size() {
		if err := f.Truncate(size); err != nil {
			f.Close()
			return nil, err
		}
	} else {
		size = st.Size()
	}
	return &FileDisk{F: f, DiskInfo: inventory.Disk{Name: path, Path: path, Size: size}}, nil
}

func (d *FileDisk) Info() inventory.Disk                     { return d.DiskInfo }
func (d *FileDisk) Name() string                             { return d.DiskInfo.Name }
func (d *FileDisk) Size() int64                              { return d.DiskInfo.Size }
func (d *FileDisk) ReadAt(p []byte, off int64) (int, error)  { return d.F.ReadAt(p, off) }
func (d *FileDisk) WriteAt(p []byte, off int64) (int, error) { return d.F.WriteAt(p, off) }
func (d *FileDisk) Sync() error                              { return d.F.Sync() }
func (d *FileDisk) Close() error                             { return d.F.Close() }

func (d *FileDisk) Zero(off, n int64) error {
	if d.ZeroFn != nil {
		if err := d.ZeroFn(off, n); err == nil {
			return nil
		}
	}
	for n > 0 {
		m := n
		if m > int64(len(zeroBlock)) {
			m = int64(len(zeroBlock))
		}
		if _, err := d.F.WriteAt(zeroBlock[:m], off); err != nil {
			return err
		}
		off += m
		n -= m
	}
	return nil
}
