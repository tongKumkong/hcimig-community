package source

import (
	"syscall"
	"unsafe"
)

var (
	wtsapi32                        = syscall.NewLazyDLL("wtsapi32.dll")
	procWTSEnumerateSessionsW       = wtsapi32.NewProc("WTSEnumerateSessionsW")
	procWTSQuerySessionInformationW = wtsapi32.NewProc("WTSQuerySessionInformationW")
	procWTSFreeMemory               = wtsapi32.NewProc("WTSFreeMemory")
)

// wtsSession is WTS_SESSION_INFOW.
type wtsSession struct {
	id    uint32
	name  uintptr // its window station's, not read
	state int32
}

// SignedInNow asks Windows who is signed in; false: it does not say. It may
// take as long as Windows' session service takes to answer.
func SignedInNow() (SignedIn, bool) {
	for _, p := range []*syscall.LazyProc{procWTSEnumerateSessionsW, procWTSQuerySessionInformationW, procWTSFreeMemory} {
		if p.Find() != nil {
			return SignedIn{}, false
		}
	}
	var list unsafe.Pointer
	var n uint32
	if r, _, _ := procWTSEnumerateSessionsW.Call(0, 0, 1, uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&n))); r == 0 || list == nil {
		return SignedIn{}, false
	}
	defer procWTSFreeMemory.Call(uintptr(list))
	if n > 4096 {
		n = 4096
	}
	const userName, sessionInfo = 5, 24 // WTS_INFO_CLASS; the second one since Vista
	var ss []winSession
	for _, s := range unsafe.Slice((*wtsSession)(list), n) {
		name := wtsInfo(s.id, userName)
		ss = append(ss, winSession{id: s.id, state: s.state, user: len(name) > 2 && (name[0] != 0 || name[1] != 0), info: wtsInfo(s.id, sessionInfo)})
	}
	return signedIn(ss), true
}

// wtsInfo: what Windows says of one session; nil: nothing.
func wtsInfo(id uint32, class uintptr) []byte {
	var buf unsafe.Pointer
	var size uint32
	if r, _, _ := procWTSQuerySessionInformationW.Call(0, uintptr(id), class, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&size))); r == 0 || buf == nil {
		return nil
	}
	defer procWTSFreeMemory.Call(uintptr(buf))
	if size > 4096 {
		size = 4096
	}
	return append([]byte(nil), unsafe.Slice((*byte)(buf), size)...)
}
