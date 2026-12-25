package main

import (
	"fmt"
	"io"
	"os"

	"hcimig/internal/source"
)

// ntfsSDSMain: the boot image's adaptation (finalize.sh, umount_windows) has the
// gaps in the list of descriptors of an NTFS volume filled with zeros, which the
// kernel's driver leaves as they are:
//
//	hcimig ntfs-sds DEVICE    prints what was found and done
//	                          (source.ZeroSDSGaps), or the reason, with status 1,
//	                          when it cannot be done.
func ntfsSDSMain(args []string) {
	line, code := ntfsSDSRun(args)
	fmt.Println(line)
	os.Exit(code)
}

func ntfsSDSRun(args []string) (line string, code int) {
	if len(args) != 1 {
		return "usage: hcimig ntfs-sds DEVICE", 2
	}
	// O_EXCL: Linux does not open a block device then that is still mounted.
	f, err := os.OpenFile(args[0], os.O_RDWR|os.O_EXCL, 0)
	if err != nil {
		return err.Error(), 1
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err == nil {
		line, err = source.ZeroSDSGaps(f, size)
	}
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		return err.Error(), 1
	}
	return line, 0
}
