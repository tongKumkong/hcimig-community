package drives

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"testing"
)

// On a real Windows (go test -c, and started there): what Now says of the disks and the
// volumes is what Windows' own WMI says of them. Nothing is changed.
func TestTheDrivesOfThisWindows(t *testing.T) {
	d := Now()
	b, _ := json.Marshal(d)
	t.Logf("%s", b)
	ask := func(cmd string) (out []string) {
		b, err := exec.Command("powershell", "-NoProfile", "-Command", "[Console]::OutputEncoding=[Text.Encoding]::UTF8; "+cmd).Output()
		if err != nil {
			t.Skipf("Windows does not say: %v", err)
		}
		for _, l := range strings.Split(string(b), "\n") {
			// (PowerShell 2.0 puts a byte order mark before its first line.)
			if l = strings.TrimSpace(strings.TrimPrefix(l, "\ufeff")); l != "" {
				out = append(out, l)
			}
		}
		sort.Strings(out)
		return out
	}

	// By letter or folder: "D:|Data|2199022202880". One that nobody can use has no size.
	var ours, theirs []string
	bare := 0
	for _, v := range d.Here {
		if v.At == "" {
			bare++
			continue
		}
		ours = append(ours, fmt.Sprintf("%s|%s|%d", v.At, v.Label, v.Size))
	}
	sort.Strings(ours)
	for _, l := range ask("Get-WmiObject Win32_Volume -Filter 'DriveType=3' | Where-Object { $_.Capacity } | ForEach-Object { $_.Name + '|' + $_.Label + '|' + $_.Capacity }") {
		if strings.HasPrefix(l, `\\?\`) {
			continue // without either
		}
		if len(l) > 3 && l[1:4] == `:\|` {
			l = l[:2] + l[3:]
		}
		theirs = append(theirs, l)
	}
	if a, b := strings.Join(ours, "\n"), strings.Join(theirs, "\n"); a != b {
		t.Errorf("volumes:\n%s\nWindows says:\n%s", a, b)
	}

	disks := ask("Get-WmiObject Win32_DiskDrive | Where-Object { $_.Size -and $_.InterfaceType -ne 'USB' } | ForEach-Object { [string]$_.Index + ' ' + $_.InterfaceType + ' ' + $_.Size + ' ' + $_.Model }")
	t.Logf("%d volumes without letter or folder; disks by WMI: %s", bare, strings.Join(disks, ", "))
	if len(disks) != d.Disks && !d.Pooled {
		t.Errorf("%d disks, and Windows says %d", d.Disks, len(disks))
	}
}
