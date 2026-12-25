package main

import (
	"fmt"
	"io"
	"os"

	"hcimig/internal/bootgeo"
)

// bootsectorMain: the boot image's adaptation (finalize.sh, block oldboot) has
// a disk from which a Windows of before Vista starts made ready for the BIOS of
// the new VM:
//
//	hcimig bootsector DISK    prints what was found and done (bootgeo.Fit), or
//	                          the reason, with status 1, when it cannot be done.
func bootsectorMain(args []string) {
	line, code := bootsectorRun(args)
	fmt.Println(line)
	os.Exit(code)
}

func bootsectorRun(args []string) (line string, code int) {
	if len(args) != 1 {
		return "usage: hcimig bootsector DISK", 2
	}
	f, err := os.OpenFile(args[0], os.O_RDWR, 0)
	if err != nil {
		return err.Error(), 1
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err == nil {
		line, err = bootgeo.Fit(f, size/512)
	}
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		return err.Error(), 1
	}
	return line, 0
}
