package source

import (
	"fmt"
	"io"

	"hcimig/internal/transfer"
)

// A volume that lies encrypted on the disk (BitLocker) and has no shadow
// copy to be read from.
//
// Windows hands a volume out decrypted, and its shadow copy too; the
// physical drive under it holds the encrypted form. Until 2026-12-24 every
// volume without a shadow copy was read from the physical drive, this one
// as well. So the copies of one machine did not deliver the same thing: a
// copy read from the shadow copy brought the volume decrypted, and when no
// shadow copy could be made for the next one (or the final one), it brought
// what was written since in its encrypted form. The new VM was left with a
// mix of both, which neither Windows nor a recovery key can open. Found by
// reading the code; never seen on a machine.
//
// Now such a volume is read through Windows' own volume while Windows runs:
// decrypted, the same bytes its shadow copy hands out. Nothing holds it
// still, so it is said and the cutover is held as for every volume read
// live. When Windows' volume cannot be read either, the copy ends with the
// reason instead of delivering the encrypted form. The same goes for a
// FAT32 or exFAT volume under BitLocker, which never has a shadow copy: it
// was copied encrypted, while the pre-check says that Windows hands the
// agent such volumes decrypted.
//
// Every other volume read live is read from the physical drive as before:
// there the disk holds what Windows shows. A locked volume is not among
// them (Windows names no file system for it, listAllVolumes): it is copied
// as it lies on the disk, encrypted, at every copy, and read in full when
// it was unlocked or locked since the copy before (layoutChange).

// bitLockerSign is what a BitLocker volume has on the disk where a file
// system has its name (sectorName).
const bitLockerSign = "-FVE-FS-"

// sectorName: what the first sector of a volume has where a file system
// puts its name ("" when the sector is too short).
func sectorName(first []byte) string {
	if len(first) < 11 {
		return ""
	}
	return string(first[3:11])
}

// sealedForm: first, the first sector of a volume, is not what Windows
// shows of it when it reads the file system fs there: it has BitLocker's
// sign, or it belongs to an NTFS or ReFS volume and does not name that file
// system (another program that encrypts below Windows' volume). FAT32 and
// exFAT are told by BitLocker's sign alone: what a FAT volume has in this
// place is free text.
func sealedForm(first []byte, fs string) bool {
	name := sectorName(first)
	switch {
	case name == "" || fs == "":
		return false
	case name == bitLockerSign:
		return true
	case fs == "NTFS":
		return name != "NTFS    "
	case fs == "ReFS":
		return name[:4] != "ReFS"
	}
	return false
}

// sealedVol is a volume that lies in one piece on a physical drive and has
// no shadow copy to be read from.
type sealedVol struct {
	label, fs string // how the record names it; the file system Windows reads there
	disk      string // the physical drive
	start     int64  // the volume's first byte there
	size      int64
	noShadow  string // why it has no shadow copy to be read from
}

// look decides how the volume is read. drive reads the physical drive. open
// opens Windows' own volume; it is asked only when the drive holds the
// volume in another form than Windows shows. how "" and no error: from the
// drive, like the rest of the disk. how set: through the volume that open
// gave; how names what the drive holds. An error: the copy must not start.
func (v sealedVol) look(drive io.ReaderAt, open func() (io.ReaderAt, error)) (how string, err error) {
	first := make([]byte, 512)
	if n, err := drive.ReadAt(first, v.start); n < len(first) {
		return "", v.refuse(fmt.Sprintf("its first sector on %s cannot be read (%v), so it is not known whether it lies encrypted there", v.disk, err))
	}
	if !sealedForm(first, v.fs) {
		return "", nil
	}
	bitLocker := sectorName(first) == bitLockerSign
	how = "BitLocker"
	if !bitLocker {
		how = "not BitLocker: the disk does not show the file system Windows reads there"
	}
	vol, err := open()
	if err == nil {
		var n int
		if n, err = vol.ReadAt(first, 0); n == len(first) {
			err = nil
		}
	}
	switch {
	case err != nil:
		return "", v.refuse(fmt.Sprintf("it lies encrypted on %s (%s), and it cannot be read through Windows' own volume either (%v)", v.disk, how, err))
	case !sealedForm(first, v.fs):
		return how, nil
	case bitLocker:
		return "", v.refuse(fmt.Sprintf("it lies encrypted on %s (%s), and Windows' own volume does not show the file system either", v.disk, how))
	}
	// Windows shows the same: a damaged first sector, nothing encrypted.
	return "", nil
}

// refuse is the error that ends a copy before it starts. The encrypted form
// is not a poorer copy of such a volume, it is another content.
func (v sealedVol) refuse(why string) error {
	todo := "Run the copy again"
	if v.fs == "NTFS" || v.fs == "ReFS" {
		todo = "Put the shadow copies of this machine right (vssadmin list writers, vssadmin list shadowstorage) and run the copy again"
	}
	return fmt.Errorf("volume %s (%s) has no shadow copy to be read from (%s); %s. This copy did not start: the encrypted form of a volume does not fit the decrypted one the other copies deliver, and the new VM could not open a mix of both. What was delivered before is kept. %s",
		v.label, v.fs, v.noShadow, why, todo)
}

// line is the record's line for a volume read through Windows' own volume.
func (v sealedVol) line(how string) string {
	return fmt.Sprintf("volume %s (%s, %s) lies encrypted on %s (%s): it is read through Windows' own volume, decrypted, the same bytes its shadow copy would hand out",
		v.label, v.fs, transfer.Human(v.size), v.disk, how)
}
