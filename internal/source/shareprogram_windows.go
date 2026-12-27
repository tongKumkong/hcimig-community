package source

import (
	"fmt"
	"syscall"
	"time"
	"unsafe"

	"hcimig/internal/inventory"
)

var (
	procNetFileEnum  = netapi32.NewProc("NetFileEnum")
	version          = syscall.NewLazyDLL("version.dll")
	procVersionSize  = version.NewProc("GetFileVersionInfoSizeW")
	procVersionInfo  = version.NewProc("GetFileVersionInfoW")
	procVersionQuery = version.NewProc("VerQueryValueW")
)

// localSharePrograms: the programs that PCs start from a shared folder of this Windows.
func localSharePrograms() []inventory.Attached {
	return localPrograms.take(programLook{now: time.Now, shares: localShares, open: pathsOverShares, says: versionOf,
		onDisks: func(dir string) bool { return len(folderDisks(dir)) > 0 }})
}

// openFile is Windows' FILE_INFO_3.
type openFile struct {
	ID, May, Locks uint32
	Path, User     *uint16
}

func pathsOverShares(each func(path string)) {
	openOverShares(func(path, _ string, _ uint32) { each(path) })
}

// openOverShares asks Windows' file service which files other machines have open, under
// which account, and what they may do with them. It ends after a second, or a hundred
// thousand files.
func openOverShares(each func(path, user string, may uint32)) {
	const more = 234 // ERROR_MORE_DATA
	var resume uintptr
	until := time.Now().Add(time.Second)
	for seen := 0; seen < 100000 && time.Now().Before(until); {
		var buf *openFile
		var n, total uint32
		r, _, _ := procNetFileEnum.Call(0, 0, 0, 3, uintptr(unsafe.Pointer(&buf)), 1<<18, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&resume)))
		if buf == nil {
			return
		}
		if r == 0 || r == more {
			for i := uint32(0); i < n; i++ {
				f := (*openFile)(unsafe.Pointer(uintptr(unsafe.Pointer(buf)) + uintptr(i)*unsafe.Sizeof(*buf)))
				if f.Path == nil {
					continue
				}
				user := ""
				if f.User != nil {
					user = wideString(unsafe.Pointer(f.User))
				}
				each(wideString(unsafe.Pointer(f.Path)), user, f.May)
			}
		}
		procNetApiBufferFree.Call(uintptr(unsafe.Pointer(buf)))
		if seen += int(n); r != more || n == 0 {
			return
		}
	}
}

// versionOf: what a program says of itself.
func versionOf(path string) (product, maker string) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return "", ""
	}
	size, _, _ := procVersionSize.Call(uintptr(unsafe.Pointer(p)), 0)
	if size == 0 || size > 1<<20 {
		return "", ""
	}
	info := make([]byte, size)
	if r, _, _ := procVersionInfo.Call(uintptr(unsafe.Pointer(p)), 0, size, uintptr(unsafe.Pointer(&info[0]))); r == 0 {
		return "", ""
	}
	query := func(what string) (at unsafe.Pointer, n uint32) {
		w, err := syscall.UTF16PtrFromString(what)
		if err != nil {
			return nil, 0
		}
		if r, _, _ := procVersionQuery.Call(uintptr(unsafe.Pointer(&info[0])), uintptr(unsafe.Pointer(w)), uintptr(unsafe.Pointer(&at)), uintptr(unsafe.Pointer(&n))); r == 0 {
			return nil, 0
		}
		return at, n
	}
	at, n := query(`\VarFileInfo\Translation`)
	if at == nil || n < 4 {
		return "", ""
	}
	lang := *(*[2]uint16)(at)
	text := func(name string) string {
		at, n := query(fmt.Sprintf(`\StringFileInfo\%04x%04x\%s`, lang[0], lang[1], name))
		if at == nil || n == 0 {
			return ""
		}
		return wideString(at)
	}
	return text("ProductName"), text("CompanyName")
}
