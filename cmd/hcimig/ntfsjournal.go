package main

import (
	"fmt"
	"io"
	"os"

	"hcimig/internal/source"
)

// ntfsJournalMain: the boot image's adaptation (finalize.sh, fix_windows) has the journal
// of an NTFS volume applied that Windows had not closed, before a driver opens it:
//
//	hcimig ntfs-journal DEVICE    prints what was done (source.ApplyJournal), or the
//	                              reason, with status 1, when it cannot be done.
//	                              Nothing was written to the device then.
func ntfsJournalMain(args []string) {
	line, code := ntfsJournalRun(args)
	fmt.Println(line)
	os.Exit(code)
}

func ntfsJournalRun(args []string) (line string, code int) {
	do := source.ApplyJournal
	if len(args) == 2 && args[0] == "--mark" {
		do, args = source.MarkJournal, args[1:]
	}
	if len(args) != 1 {
		return "usage: hcimig ntfs-journal [--mark] DEVICE", 2
	}
	// O_EXCL: Linux does not open a block device then that is still mounted.
	f, err := os.OpenFile(args[0], os.O_RDWR|os.O_EXCL, 0)
	if err != nil {
		return err.Error(), 1
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err == nil {
		line, err = do(f, size)
	}
	if err != nil {
		return err.Error(), 1
	}
	return line, 0
}
