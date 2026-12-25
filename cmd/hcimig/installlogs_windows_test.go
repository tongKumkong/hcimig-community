//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/manager"
)

// A person can put a link into the own profile, and the removal runs as the system
// account: nothing is deleted through it, neither at the link nor behind it.
func TestRemovalFollowsNoLinkInProfiles(t *testing.T) {
	root := realFolder(t.TempDir())
	users, target := filepath.Join(root, "Users"), filepath.Join(root, "another program")
	victim := spoolAt(t, filepath.Join(target, "log-spool-0123456789ab"))
	local := func(who string) string { return filepath.Join(users, who, "AppData", "Local") }
	junction := func(at, to string) {
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", at, to).CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v %s", err, out)
		}
	}
	junction(filepath.Join(local("anna"), "hcimig"), target)                           // the hcimig folder is a link
	junction(filepath.Join(local("bert"), "hcimig", "log-spool-aaaaaaaaaaaa"), victim) // the log's folder is one
	os.MkdirAll(filepath.Join(root, "elsewhere", "hcimig"), 0o700)                     // and one further up
	deep := spoolAt(t, filepath.Join(root, "elsewhere", "hcimig", "log-spool-bbbbbbbbbbbb"))
	junction(local("carl"), filepath.Join(root, "elsewhere"))
	mine := spoolAt(t, filepath.Join(local("dora"), "hcimig", "log-spool-cccccccccccc"))

	defer func(f func() string) { peopleFolder = f }(peopleFolder)
	peopleFolder = func() string { return users }
	res := &manager.UninstallResult{}
	takeInstallLogs(res, func(p, why string) { res.Left = append(res.Left, p+": "+why) })
	for _, d := range []string{victim, deep} {
		for _, n := range []string{"events.jsonl", "state.json", "agent.log"} {
			if !exists(filepath.Join(d, n)) {
				t.Errorf("deleted through a link: %s", filepath.Join(d, n))
			}
		}
	}
	if exists(mine) || exists(filepath.Join(local("dora"), "hcimig")) {
		t.Errorf("the log that really lies in a profile stayed: %v", res)
	}
	if len(res.Removed) != 1 || res.Removed[0] != mine {
		t.Errorf("removed: %q", res.Removed)
	}

	// One by one: a file, a folder with something in it, an empty folder, a link.
	f := filepath.Join(root, "one", "agent.log")
	os.MkdirAll(filepath.Dir(f), 0o700)
	os.WriteFile(f, []byte("x"), 0o600)
	if err := removeExactly(filepath.Dir(f)); err == nil || !exists(f) {
		t.Errorf("a folder that is not empty: %v", err)
	}
	if err := removeExactly(f); err != nil || exists(f) {
		t.Errorf("a file: %v", err)
	}
	if err := removeExactly(filepath.Dir(f)); err != nil || exists(filepath.Dir(f)) {
		t.Errorf("an empty folder: %v", err)
	}
	if err := removeExactly(filepath.Join(local("anna"), "hcimig")); err == nil || !exists(victim) {
		t.Errorf("a link: %v", err)
	}
	if err := removeExactly(filepath.Join(root, "not there")); !os.IsNotExist(err) {
		t.Errorf("what is not there: %v", err)
	}
}

// The folder with the profiles is found, also by the system account.
func TestProfilesRootHoldsPublic(t *testing.T) {
	r := profilesRoot()
	if st, err := os.Stat(filepath.Join(r, "Public")); r == "" || strings.HasPrefix(r, `\\`) || err != nil || !st.IsDir() {
		t.Fatalf("profiles in %q: %v", r, err)
	}
}
