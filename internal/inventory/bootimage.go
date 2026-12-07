package inventory

import (
	"io"
	"strings"
)

// IsBootImage reports whether a disk is hcimig's own boot image: an ISO 9660
// volume on the whole device whose label starts with HCIMIG. A machine
// started from a USB stick, or from a remote console's virtual media that
// presents the image as a hard disk, sees its start-up medium as a disk:
// it is neither a disk to copy nor a disk to write to. (A CD drive is not
// in the lists at all.)
func IsBootImage(r io.ReaderAt) bool {
	buf := make([]byte, 64)
	// The primary volume descriptor: sector 16 of 2048 bytes; type 1,
	// "CD001", and the volume identifier from byte 40.
	if n, _ := r.ReadAt(buf, 32768); n < 64 || buf[0] != 1 || string(buf[1:6]) != "CD001" {
		return false
	}
	return strings.HasPrefix(string(buf[40:]), "HCIMIG")
}
