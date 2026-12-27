package source

import (
	"net"
	"os"
	"strings"
	"time"
	"unsafe"
)

var procNetSessionEnum = netapi32.NewProc("NetSessionEnum")

// sessionInfo is Windows' SESSION_INFO_1.
type sessionInfo struct {
	From, User              *uint16
	Opens, Since, Idle, May uint32
}

// OpenFilesNow asks Windows' file service what other machines have open in the shared
// folders of this one. false: it shares none. It takes two seconds at most, with a hundred
// thousand files open.
func OpenFilesNow() (OpenFiles, bool) {
	shares := localShares()
	if len(shares) == 0 {
		return OpenFiles{}, false
	}
	var files []openShared
	openOverShares(func(path, user string, may uint32) {
		if f := (openShared{path, user, may}); f.counts(shares) {
			files = append(files, f)
		}
	})
	if len(files) == 0 {
		return OpenFiles{}, true
	}
	return countOpen(files, shareSessions()), true
}

// shareSessions: which machines are connected to the shares, with which account.
func shareSessions() (out []shareSession) {
	const more = 234 // ERROR_MORE_DATA
	var resume uint32
	own, until := ownNames(), time.Now().Add(time.Second)
	for time.Now().Before(until) {
		var buf *sessionInfo
		var n, total uint32
		r, _, _ := procNetSessionEnum.Call(0, 0, 0, 1, uintptr(unsafe.Pointer(&buf)), 1<<18, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&resume)))
		if buf == nil {
			return out
		}
		if r == 0 || r == more {
			for _, s := range unsafe.Slice(buf, n) {
				if s.From == nil || s.User == nil {
					continue
				}
				from, _, _ := strings.Cut(strings.ToLower(strings.Trim(wideString(unsafe.Pointer(s.From)), `\[]`)), "%")
				out = append(out, shareSession{from: from, user: wideString(unsafe.Pointer(s.User)), opens: s.Opens, own: own[from]})
			}
		}
		procNetApiBufferFree.Call(uintptr(unsafe.Pointer(buf)))
		if r != more || n == 0 {
			return out
		}
	}
	return out
}

// ownNames: what a connection of this machine to itself comes from.
func ownNames() map[string]bool {
	own := map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true}
	if h, err := os.Hostname(); err == nil {
		own[strings.ToLower(h)] = true
	}
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok {
			own[n.IP.String()] = true
		}
	}
	return own
}
