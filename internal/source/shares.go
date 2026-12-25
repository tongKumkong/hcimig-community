package source

import (
	"strconv"
	"strings"
)

// sharesKey is where Windows keeps the folders and printers that somebody
// shared: one value each, with lines such as "Path=D:\Data" and "Type=0". The
// shares Windows makes by itself at each start (C$, ADMIN$, IPC$) are not
// there.
const sharesKey = `SYSTEM\CurrentControlSet\Services\LanmanServer\Shares`

// sharedFolders counts the folders among them that people save files in: no
// printer, not the drivers' folder of a shared printer, not the folder of all
// profiles, which a PC shares when its public folders are.
func sharedFolders(vals []fntsValue) (n int) {
	for _, v := range vals {
		path, folder := "", false
		for _, l := range v.Lines {
			k, val, _ := strings.Cut(l, "=")
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "path":
				path = strings.TrimSpace(val)
			case "type":
				t, err := strconv.ParseUint(strings.TrimSpace(val), 10, 32)
				folder = err == nil && t&0xff == 0 // STYPE_DISKTREE; the high bits: hidden, temporary
			}
		}
		if folder && path != "" && !strings.EqualFold(v.Name, "print$") && !(len(path) > 2 && strings.EqualFold(path[1:], `:\Users`)) {
			n++
		}
	}
	return n
}
