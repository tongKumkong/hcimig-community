// Package statedir keeps hcimig's state folder on Windows,
// %ProgramData%\hcimig: the node files with the node's id and secret, the
// startup tasks' definitions while they are registered, the request left
// for the Hyper-V host service, the removal task's script, the services'
// single-instance locks and the bookkeeping of shadow copies, write
// tracking and stopped services. Programs running as SYSTEM read these
// files and act on them, so the folder is made safe before any of them is
// written or read:
//
//   - it is a real folder, not a link to another place;
//   - its owner is SYSTEM or Administrators;
//   - its rights are SYSTEM and Administrators only, full control, handed
//     down to everything in it, and nothing inherited from %ProgramData%
//     (where any user may create folders and files).
//
// A folder that already exists with another owner or other rights gets its
// owner and rights set again as a whole, and what is in it is looked at
// too: an entry whose owner is not SYSTEM or Administrators, a link, or a
// file with more than one name was not made by hcimig; it is removed and
// said in one line, and nothing of it is used. The one exception are the
// node files of earlier builds whose rights were already SYSTEM and
// Administrators only (identityFiles): they get the owner Administrators
// and are kept. Entries of a right owner with other rights get the
// folder's rights again. When the folder cannot
// be made safe, Ensure says why, and callers neither write nor read there.
//
// Other systems have no such folder (Path is ""): the Linux service keeps
// its files in /var/lib/hcimig, made by root with mode 0700.
package statedir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"hcimig/internal/trace"
)

// Path is the state folder; "" on a system that has none. Replaceable in
// tests.
var Path = defaultPath

func defaultPath() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	pd := os.Getenv("ProgramData")
	if pd == "" {
		pd = `C:\ProgramData`
	}
	return filepath.Join(pd, "hcimig")
}

// Report is what making the folder safe found and did.
type Report struct {
	Created   bool     // the folder was made now, with its rights from the start
	Repaired  bool     // its owner or rights were not right and were set again
	Untrusted []string // entries not made by hcimig: removed, not used
	Resecured []string // entries of a right owner whose rights were set again
}

// Secure is the system's own step that makes dir safe (secure_windows.go,
// secure_other.go). Replaceable in tests.
var Secure = secure

// Own gives a file hcimig has just made in the state folder the owner
// Administrators, when its owner is not SYSTEM or Administrators already.
// On client editions of Windows what an administrator makes is owned by the
// administrator's own account, and the folder's check believes only files
// owned by SYSTEM or Administrators. Nothing to do on other systems.
// Replaceable in tests.
var Own = own

// Logf receives the lines said about entries that were not believed.
var Logf = func(format string, a ...interface{}) { trace.Default().Logf(format, a...) }

var (
	mu       sync.Mutex
	repaired bool // the folder was set right by this process at least once
)

// Ensure makes the state folder safe and returns its path. Each entry that
// was not made by hcimig is named once in the log; it is gone by then.
func Ensure() (string, error) {
	d := Path()
	if d == "" {
		return "", errors.New("this system has no state folder of hcimig")
	}
	mu.Lock()
	defer mu.Unlock()
	r, err := Secure(d)
	if r != nil {
		for _, p := range r.Untrusted {
			Logf("%s was not made by hcimig (its owner was not SYSTEM or Administrators, or it was a link): it was removed and nothing in it was used", p)
		}
		if r.Repaired {
			repaired = true
		}
	}
	if err != nil {
		return "", fmt.Errorf("the folder %s could not be made safe (only SYSTEM and Administrators may have rights to it): %v; nothing is written to it or read from it", d, err)
	}
	return d, nil
}

// Holds reports whether p is a file directly in the state folder.
func Holds(p string) bool {
	d := Path()
	return d != "" && p != "" && strings.EqualFold(filepath.Clean(filepath.Dir(p)), filepath.Clean(d))
}

// Guard makes the state folder safe when p is in it (nil otherwise): the
// step before p is read and acted on. A folder that is not there is not
// made for a read: the answer is then an error that is os.ErrNotExist
// (there is nothing to read, and nothing made meanwhile is read either).
func Guard(p string) error {
	if !Holds(p) {
		return nil
	}
	if _, err := os.Lstat(Path()); os.IsNotExist(err) {
		return &os.PathError{Op: "open", Path: p, Err: os.ErrNotExist}
	}
	_, err := Ensure()
	return err
}

// File is the path of name in the state folder, once the folder is safe.
func File(name string) (string, error) {
	d, err := Ensure()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, name), nil
}

// CreateNew writes b to a new file p in the state folder, made safe first.
// An earlier file of that name (only SYSTEM and Administrators can have
// put one there) is deleted first; the file is then created new, never
// opened as it is: a name taken meanwhile makes it fail.
func CreateNew(p string, b []byte) error {
	if !Holds(p) {
		return fmt.Errorf("%s is not in hcimig's state folder", p)
	}
	if _, err := Ensure(); err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := Own(p); err != nil {
		f.Close()
		os.Remove(p)
		return err
	}
	_, werr := f.Write(b)
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(p)
	}
	return werr
}

// Check makes the folder safe, reads its owner and rights back and says
// them in one line, for the log at the start of a service and at an
// install ("" on a system without the folder).
func Check() string {
	d, err := Ensure()
	if err != nil {
		if Path() == "" {
			return ""
		}
		return "state folder check: " + err.Error()
	}
	s := describe(d)
	if s == "" {
		return ""
	}
	mu.Lock()
	r := repaired
	mu.Unlock()
	set := "no"
	if r {
		set = "yes"
	}
	return fmt.Sprintf("state folder check: %s: %s; owner or rights set right by this process: %s", d, s, set)
}
