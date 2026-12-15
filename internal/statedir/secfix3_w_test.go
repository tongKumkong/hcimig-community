package statedir

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The folder counts as safe only with owner SYSTEM or Administrators, a
// protected list and SYSTEM and Administrators alone, with full control
// handed down. What Windows reads back for the old icacls lockdown passes;
// a folder a user made, or one with a user's entry left in it, does not.
func TestStateFolderRightsRead(t *testing.T) {
	for _, c := range []struct {
		sddl   string
		locked bool
		trust  bool
		only   bool
	}{
		{"O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", true, true, true},
		{"O:SYD:PAI(A;OICI;FA;;;BA)(A;OICI;FA;;;SY)", true, true, true},
		{"O:S-1-5-32-544D:P(A;OICI;0x1f01ff;;;S-1-5-18)(A;OICI;FA;;;BA)", true, true, true}, // the same, written with numbers
		// a user made the folder; the old lockdown kept the owner and the user's own entry
		{"O:S-1-5-21-1-2-3-1001D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;S-1-5-21-1-2-3-1001)", false, false, false},
		// inherited from %ProgramData%: Users may create files
		{"O:BAD:AI(A;OICIID;FA;;;SY)(A;OICIID;FA;;;BA)(A;CIID;DCLCRPCR;;;BU)", false, true, false},
		// a deny entry is not ours either
		{"O:BAD:P(D;OICI;FA;;;BU)(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", false, true, false},
		// a file made inside the safe folder
		{"O:BAD:AI(A;ID;FA;;;SY)(A;ID;FA;;;BA)", false, true, true},
	} {
		i := parseSDDL(c.sddl)
		if i.folderLocked() != c.locked || i.ownerTrusted() != c.trust || i.onlyTrusted() != c.only {
			t.Errorf("%s: locked %v trusted %v only %v; want %v %v %v (%+v)", c.sddl, i.folderLocked(), i.ownerTrusted(), i.onlyTrusted(), c.locked, c.trust, c.only, i)
		}
	}
	// The SDDL this code sets is itself as it must be.
	if !parseSDDL(folderSDDL).folderLocked() || !parseSDDL(fileSDDL).onlyTrusted() || !parseSDDL(fileSDDL).ownerTrusted() {
		t.Fatal("the rights this code sets do not pass its own check")
	}
}

// The self-check's line names well-known accounts only.
func TestStateFolderSummary(t *testing.T) {
	s := parseSDDL("O:S-1-5-21-9-9-9-1001D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;S-1-5-21-9-9-9-1001)").summary()
	if strings.Contains(s, "S-1-5-21") || !strings.Contains(s, "owner another account") || !strings.Contains(s, "2 access entries") || !strings.Contains(s, "protected yes") || !strings.Contains(s, "as it must be no") {
		t.Fatalf("summary: %s", s)
	}
	s = parseSDDL(folderSDDL).summary()
	if !strings.Contains(s, "owner Administrators (S-1-5-32-544)") || !strings.Contains(s, "as it must be yes") {
		t.Fatalf("summary: %s", s)
	}
}

func withFolder(t *testing.T, sec func(string) (*Report, error)) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "hcimig")
	op, os0, ol := Path, Secure, Logf
	Path = func() string { return d }
	if sec != nil {
		Secure = sec
	}
	Logf = func(string, ...interface{}) {}
	t.Cleanup(func() { Path, Secure, Logf = op, os0, ol })
	return d
}

// A folder that cannot be made safe: Ensure says so and nothing is
// written by CreateNew.
func TestStateFolderUnsafeRefused(t *testing.T) {
	d := withFolder(t, func(string) (*Report, error) { return &Report{}, errors.New("access is denied") })
	if _, err := Ensure(); err == nil || !strings.Contains(err.Error(), "could not be made safe") {
		t.Fatalf("Ensure: %v", err)
	}
	if err := CreateNew(filepath.Join(d, "x.ps1"), []byte("x")); err == nil {
		t.Fatal("written into a folder that is not safe")
	}
	if err := Guard(filepath.Join(d, "node.json")); err == nil {
		t.Fatal("Guard passed a folder that is not safe")
	}
	if err := Guard(filepath.Join(t.TempDir(), "node.json")); err != nil {
		t.Fatalf("a file outside the state folder: %v", err)
	}
}

// CreateNew makes a new file: a name taken by a link meanwhile is not
// written through.
func TestStateFolderCreateNew(t *testing.T) {
	d := withFolder(t, nil)
	if _, err := Ensure(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, "hcimig-remove.ps1")
	if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CreateNew(p, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "new" {
		t.Fatalf("content %q", b)
	}
	if err := CreateNew(filepath.Join(t.TempDir(), "elsewhere.ps1"), []byte("x")); err == nil {
		t.Fatal("CreateNew wrote outside the state folder")
	}
}

// A node file an earlier build wrote from an administrator's elevated
// window (owner: that account, on client editions of Windows) and then
// gave SYSTEM and Administrators only is kept; the same name with rights
// for another account, a second name, or any other file of another owner
// is not.
func TestNodeFileOfEarlierBuildKept(t *testing.T) {
	admin := parseSDDL("O:S-1-5-21-1-2-3-1001D:P(A;;FA;;;SY)(A;;FA;;;BA)")
	open := parseSDDL("O:S-1-5-21-1-2-3-1001D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;S-1-5-21-1-2-3-1001)")
	inherited := parseSDDL("O:S-1-5-21-1-2-3-1001D:AI(A;ID;FA;;;SY)(A;ID;FA;;;BA)(A;ID;0x1200a9;;;BU)")
	for _, c := range []struct {
		name  string
		i     sdInfo
		dir   bool
		links uint32
		kept  bool
	}{
		{"node.json", admin, false, 1, true},
		{"HYPERV-HOST.JSON", admin, false, 1, true},
		{"node.json", open, false, 1, false},
		{"node.json", inherited, false, 1, false},
		{"node.json", admin, false, 2, false},
		{"node.json", admin, true, 1, false},
		{"hyperv-host.request", admin, false, 1, false},
		{"shadows.txt", admin, false, 1, false},
	} {
		if got := keptByRights(c.name, c.i, c.dir, c.links); got != c.kept {
			t.Errorf("%s %+v dir %v links %d: kept %v", c.name, c.i, c.dir, c.links, got)
		}
	}
}
