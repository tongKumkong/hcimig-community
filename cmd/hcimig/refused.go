package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// A hardened server may refuse a program that is not its own, for root too:
// fapolicyd (a STIG profile asks for it) and KYSEC (Kylin, set to enforcing)
// run only what the administrator has allowed, and a file system can be
// mounted noexec. All the system answers is "permission denied" or
// "operation not permitted".

// runsHere starts program for its version only and returns an error when
// this server refuses to start it. Any other failure is not its business.
func runsHere(root, program string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, program, "version").Run(); errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("this server refuses to run %s (%v)%s", program, err, whyRefused(root, program))
	}
	return nil
}

// whyRefused names what refuses program and what its administrator can do.
// hcimig touches none of these controls.
func whyRefused(root, program string) string {
	const then = "; then run the install from there (operations guide, 12.3)"
	comms, _ := filepath.Glob(filepath.Join(root, "proc/[0-9]*/comm"))
	for _, c := range comms {
		if b, _ := os.ReadFile(c); strings.TrimSpace(string(b)) == "fapolicyd" {
			return ". fapolicyd runs only programs it was told to trust. As root: fapolicyd-cli --file add " + program + " && fapolicyd-cli --update" + then
		}
	}
	for _, p := range []string{"usr/sbin/kysec_set", "usr/bin/kysec_set", "etc/kysec"} {
		if _, err := os.Stat(filepath.Join(root, p)); err == nil {
			return ". KYSEC runs only programs marked as trusted. As root: kysec_set -n exectl -v trusted " + program + then
		}
	}
	if at := noexecMount(root, program); at != "" {
		return ". The file system at " + at + " is mounted noexec: no program can run from it"
	}
	return ". Its administrator has to allow this program"
}

// noexecMount is the mount point program lies under when that is mounted
// noexec, "" when it is not.
func noexecMount(root, program string) (at string) {
	b, _ := os.ReadFile(filepath.Join(root, "proc/self/mountinfo"))
	best := 0
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l) // id parent dev root mountpoint options ...
		if len(f) < 6 {
			continue
		}
		mp := f[4]
		if n := len(strings.TrimSuffix(mp, "/")); strings.HasPrefix(program, strings.TrimSuffix(mp, "/")+"/") && n+1 >= best {
			// A later line on the same point lies over the one before it.
			best, at = n+1, ""
			if strings.Contains(","+f[5]+",", ",noexec,") {
				at = mp
			}
		}
	}
	return at
}
