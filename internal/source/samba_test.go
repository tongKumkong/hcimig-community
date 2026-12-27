package source

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// The folders a Samba server offers are the sections with a path, wherever its
// settings are kept, and what users shared themselves.
func TestSambaShares(t *testing.T) {
	root := t.TempDir()
	put := func(p, text string) {
		t.Helper()
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("etc/samba/smb.conf", `
# Global parameters
[global]
   workgroup = OFFICE
   path = /tmp
   include = /etc/samba/shares.conf
[homes]
   path = /home/%S
[printers]
   path = /var/spool/samba
[print$]
   Path = /var/lib/samba/printers
; [Off]
;  path = /srv/off
[No path]
   comment = only a word
`)
	put("etc/samba/shares.conf", "[Scan]\r\n\tPA TH = /mnt/usb/scan\r\n[Profiles]\r\n path = /mnt/usb/profiles/%U\r\n[Long]\r\n path = /srv/\\\r\nlong\r\n[scan]\r\n directory=\"/mnt/usb/new scan\"\r\n")
	put("var/lib/samba/usershares/my folder", "#VERSION 2\npath=/home/u/Shared\ncomment=\nusershare_acl=S-1-1-0:F\nguest_ok=n\nsharename=My Folder\n")
	if got := sambaShares(root); got != nil {
		t.Errorf("only the client's programs are installed: %v", got)
	}
	put("usr/sbin/smbd", "")
	if got, want := fmt.Sprint(sambaShares(root)), "[{Scan /mnt/usb/new scan} {Profiles /mnt/usb/profiles/} {Long /srv/long} {My Folder /home/u/Shared}]"; got != want {
		t.Errorf("shared:\n%s, want\n%s", got, want)
	}
}
