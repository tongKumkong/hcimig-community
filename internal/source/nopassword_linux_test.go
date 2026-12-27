package source

import (
	"testing"
)

// A Linux that is used with keys only: nobody can sign in at its console.
func TestNoAccountHasAPassword(t *testing.T) {
	const keys = `
etc/passwd = root:x:0:0:root:/root:/bin/bash\ndaemon:x:1:1::/:/usr/sbin/nologin\nubuntu:x:1000:1000::/home/ubuntu:/bin/bash\n
etc/shadow = root:*:19000:0:99999:7:::\ndaemon:*:19000:0:99999:7:::\nubuntu:!:19000:0:99999:7:::\n
`
	for _, x := range []struct {
		what, files string
		want        bool
	}{
		{"keys only", keys + `etc/nsswitch.conf = # passwd: ldap\npasswd:         files systemd\ngroup: files ldap\n`, true},
		{"no list of sources", keys, true},
		{"a password that was locked", keys + `etc/shadow = root:!$6$aaaaaaaa$bbbb:19000::::::\nec2-user:!!:19000::::::\n`, true},
		{"one with a password", keys + `etc/shadow = root:*:19000::::::\nubuntu:$6$aaaaaaaa$bbbb:19000::::::\n`, false},
		{"one that needs none", keys + `etc/shadow = root::19000::::::\nubuntu:!:19000::::::\n`, false},
		{"a password in the old place", keys + `etc/passwd = root:aaBBccDDeeFFg:0:0::/root:/bin/sh\n`, false},
		{"passwords in a place of their own", `etc/passwd = root:x:0:0::/root:/bin/sh\n`, false},
		{"nothing to be read", ``, false},
		{"a directory", keys + `etc/nsswitch.conf = passwd: files winbind\n`, false},
		{"a directory after a rule", keys + `etc/nsswitch.conf = passwd: files [NOTFOUND=continue UNAVAIL=continue] ldap\n`, false},
		{"a rule", keys + `etc/nsswitch.conf = passwd: files [ NOTFOUND = return ] systemd\n`, true},
		{"a directory by a line of its own", keys + `etc/passwd = root:x:0:0::/root:/bin/sh\n+::::::\n` + "\n" + `etc/nsswitch.conf = passwd: compat\n`, false},
		// Red Hat's name it whether it is used or not, and the file is a link there.
		{"SSSD without settings", keys + `
etc/nsswitch.conf -> /etc/authselect/nsswitch.conf
etc/authselect/nsswitch.conf = passwd:     sss files systemd\n
etc/sssd/conf.d/
`, true},
		{"SSSD in use", keys + `
etc/nsswitch.conf = passwd: sss files\n
etc/sssd/sssd.conf = [sssd]\n
`, false},
		{"SSSD in use, settings in parts", keys + `
etc/nsswitch.conf = passwd: files sss\n
etc/sssd/conf.d/site.conf = [sssd]\n
`, false},
	} {
		root := t.TempDir()
		layOut(t, root, x.files)
		if got := noPassword(root); got != x.want {
			t.Errorf("%s: %v", x.what, got)
		}
	}
}
