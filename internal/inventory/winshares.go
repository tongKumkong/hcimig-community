package inventory

import (
	"encoding/binary"
	"strconv"
	"strings"
)

// SharedFolder is the folder that one value of the registry key
// LanmanServer\Shares stands for, with lines such as "Path=D:\Data" and "Type=0", when
// people save files in it: no printer, not the drivers' folder of a shared printer, not
// the folder of all profiles, which a PC shares when its public folders are.
func SharedFolder(name string, lines []string) (path string, ok bool) {
	for _, l := range lines {
		k, val, _ := strings.Cut(l, "=")
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "path":
			path = strings.TrimSpace(val)
		case "type":
			t, err := strconv.ParseUint(strings.TrimSpace(val), 10, 32)
			ok = err == nil && t&0xff == 0 // STYPE_DISKTREE; the high bits: hidden, temporary
		}
	}
	return path, ok && path != "" && !strings.EqualFold(name, "print$") && !(len(path) > 2 && strings.EqualFold(path[1:], `:\Users`))
}

// WindowsShares: how many folders a Windows shares that does not run, by its registry.
// The agent asks the Windows in which it runs (source/shares.go).
func WindowsShares(r Registry) (n int) {
	const service = winSvc + `\LanmanServer`
	start := r.Value(service, "Start")
	if len(start) < 4 || !ServiceCounts(binary.LittleEndian.Uint32(start), true) {
		return 0
	}
	for _, name := range r.Names(service + `\Shares`) {
		if _, ok := SharedFolder(name, regList(r.Value(service+`\Shares`, name))); ok {
			n++
		}
	}
	return n
}
