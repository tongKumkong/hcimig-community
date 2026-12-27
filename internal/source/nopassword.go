package source

import (
	"path/filepath"
	"strings"
)

// noPassword: no account of the Linux whose disk is mounted at root has a password, as
// where all sign in with keys (templates, images made for a cloud). Nobody signs in at the
// console of such a machine. false as well where that cannot be told: accounts come from
// elsewhere, or a file is not there. Of a password only its first character is looked at,
// which locks it, and nothing of it goes on from here.
func noPassword(root string) bool {
	lines := func(file string) []string {
		return strings.Split(readSmall(InRoot(root, file, false)), "\n")
	}
	for _, l := range lines("/etc/nsswitch.conf") {
		from, ok := strings.CutPrefix(strings.TrimSpace(l), "passwd:")
		if !ok {
			continue
		}
		rule := false
		for _, w := range strings.Fields(from) {
			// [NOTFOUND=return], with or without spaces
			if rule = rule || w[0] == '['; rule {
				rule = !strings.HasSuffix(w, "]")
				continue
			}
			switch w {
			case "files", "compat", "systemd", "altfiles":
			case "sss":
				// Red Hat's name it on every machine: it knows somebody once it has settings.
				parts, _ := filepath.Glob(filepath.Join(root, "etc/sssd/conf.d/*.conf"))
				if len(parts) > 0 || InRoot(root, "/etc/sssd/sssd.conf", false) != "" {
					return false
				}
			default:
				return false
			}
		}
	}
	for _, file := range []string{"/etc/passwd", "/etc/shadow"} {
		seen := false
		for _, l := range lines(file) {
			f := strings.Split(l, ":")
			if len(f) < 2 {
				continue
			}
			elsewhere := file == "/etc/passwd" && f[1] == "x" // in the other file
			if !elsewhere && !strings.HasPrefix(f[1], "!") && !strings.HasPrefix(f[1], "*") {
				return false // also a line "+::", which stands for a directory
			}
			seen = true
		}
		if !seen {
			return false
		}
	}
	return true
}
