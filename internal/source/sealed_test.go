package source

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// firstSector is a volume's first sector with name where a file system (or
// BitLocker) has its own.
func firstSector(name string) []byte {
	b := make([]byte, 512)
	copy(b, "\xeb\x52\x90")
	copy(b[3:], name)
	b[510], b[511] = 0x55, 0xaa
	return b
}

const (
	nameNTFS  = "NTFS    "
	nameReFS  = "ReFS\x00\x00\x00\x00"
	nameExFAT = "EXFAT   "
	nameNoise = "\x8f\x11\xc3\x02\x9a\x77\x10\xee"
)

// unreadable is a drive or a volume whose reads fail.
type unreadable struct{ err error }

func (u unreadable) ReadAt([]byte, int64) (int, error) { return 0, u.err }

// How a volume without a shadow copy is read. Read from the disk, a
// BitLocker volume came encrypted at one copy and decrypted at the next.
func TestSealedLook(t *testing.T) {
	const start = 4096
	drive := func(name string) io.ReaderAt {
		return bytes.NewReader(append(make([]byte, start), firstSector(name)...))
	}
	vol := func(name string) func() (io.ReaderAt, error) {
		return func() (io.ReaderAt, error) { return bytes.NewReader(firstSector(name)), nil }
	}
	never := func() (io.ReaderAt, error) {
		t.Error("Windows' own volume was opened for a volume the disk holds as it is")
		return nil, errors.New("not to be asked")
	}
	for _, c := range []struct {
		what   string
		fs     string
		drive  io.ReaderAt
		open   func() (io.ReaderAt, error)
		how    string // how it starts; "" for the drive
		refuse string // part of the error; "" for none
	}{
		{"plain NTFS", "NTFS", drive(nameNTFS), never, "", ""},
		{"plain ReFS", "ReFS", drive(nameReFS), never, "", ""},
		{"plain exFAT", "exFAT", drive(nameExFAT), never, "", ""},
		{"FAT32: what stands there is free text", "FAT32", drive("mkfs.fat"), never, "", ""},
		{"no file system Windows reads", "", drive(bitLockerSign), never, "", ""},

		{"BitLocker on NTFS", "NTFS", drive(bitLockerSign), vol(nameNTFS), "BitLocker", ""},
		{"BitLocker on ReFS", "ReFS", drive(bitLockerSign), vol(nameReFS), "BitLocker", ""},
		{"BitLocker on exFAT", "exFAT", drive(bitLockerSign), vol(nameExFAT), "BitLocker", ""},
		{"another program's encryption", "NTFS", drive(nameNoise), vol(nameNTFS), "not BitLocker", ""},
		{"a damaged first sector, the same in Windows", "NTFS", drive(nameNoise), vol(nameNoise), "", ""},

		{"the drive cannot be read", "NTFS", unreadable{errors.New("a device error")}, never, "", "not known whether it lies encrypted"},
		{"BitLocker, the volume cannot be opened", "NTFS", drive(bitLockerSign),
			func() (io.ReaderAt, error) { return nil, errors.New("Access is denied.") }, "", "Access is denied."},
		{"BitLocker, the volume cannot be read", "NTFS", drive(bitLockerSign),
			func() (io.ReaderAt, error) { return unreadable{errors.New("The volume is locked.")}, nil }, "", "The volume is locked."},
		{"BitLocker, Windows' volume shows the encrypted form too", "NTFS", drive(bitLockerSign), vol(bitLockerSign), "", "does not show the file system either"},
		{"BitLocker on exFAT, the volume cannot be opened", "exFAT", drive(bitLockerSign),
			func() (io.ReaderAt, error) { return nil, errors.New("Access is denied.") }, "", "Access is denied."},
	} {
		v := sealedVol{label: "D:", fs: c.fs, disk: "PhysicalDrive1", start: start, size: 100 << 30, noShadow: "the service is off"}
		how, err := v.look(c.drive, c.open)
		if (c.how == "") != (how == "") || !strings.HasPrefix(how, c.how) {
			t.Errorf("%s: how %q, want %q", c.what, how, c.how)
		}
		if c.refuse == "" {
			if err != nil {
				t.Errorf("%s: refused: %v", c.what, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: not refused", c.what)
			continue
		}
		for _, w := range []string{c.refuse, "D:", "PhysicalDrive1", "the service is off", "This copy did not start", "What was delivered before is kept", "un the copy again"} {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: the error does not say %q: %v", c.what, w, err)
			}
		}
		// exFAT never has a shadow copy: nothing to put right there.
		if got, want := strings.Contains(err.Error(), "vssadmin"), c.fs == "NTFS"; got != want {
			t.Errorf("%s: vssadmin named: %v, want %v", c.what, got, want)
		}
	}
	l := sealedVol{label: "D:", fs: "NTFS", disk: "PhysicalDrive1", size: 100 << 30}.line("BitLocker")
	for _, w := range []string{"D:", "NTFS", "PhysicalDrive1", "BitLocker", "Windows' own volume", "decrypted"} {
		if !strings.Contains(l, w) {
			t.Errorf("the line does not say %q: %s", w, l)
		}
	}
	// Too short to say anything.
	if sealedForm(firstSector(bitLockerSign)[:10], "NTFS") || sealedForm(nil, "NTFS") {
		t.Error("a sector cut short was taken for an encrypted one")
	}
}

// An agent that runs with --no-snapshot names every volume as read live, in
// the shape the manager holds a cutover on: no volume counted among those
// with a shadow copy.
func TestNoSnapshotNote(t *testing.T) {
	set := makeShadowSet(nil, nil, "", nil)
	for _, v := range []string{"C:", "D:"} {
		set.note.readLive(v, "no shadow copy: "+errNoSnapshot.Error())
	}
	n := set.note
	if n.Mode != ShadowVolumes || len(n.Volumes) != 0 || len(n.Apart) != 0 || len(n.Live) != 2 {
		t.Fatalf("note %+v", n)
	}
	if n.Live[1] != "D: (no shadow copy: shadow copies are switched off for this agent (--no-snapshot))" {
		t.Fatalf("live: %q", n.Live[1])
	}
	if set.session != nil || len(set.ids()) != 0 || set.release() != "" {
		t.Fatal("Windows was asked for something")
	}
}
