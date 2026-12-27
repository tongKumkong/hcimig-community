//go:build windows

package source

import (
	"errors"
	"syscall"
)

var procRegFlushKey = advapi32.NewProc("RegFlushKey")

// loadedHives: the hives Windows has loaded from a file, by its own names, as
// it lists them itself.
func loadedHives() (names []string) {
	for _, v := range regValues(`SYSTEM\CurrentControlSet\Control\hivelist`) {
		names = append(names, v.Name) // regValues leaves out those without a file: they are only in memory
	}
	return names
}

// flushHive has Windows write one hive to the disk.
func flushHive(name string) error {
	root, key, ok := hiveRoot(name)
	if !ok {
		return errors.New("it cannot be opened by name")
	}
	at := syscall.Handle(syscall.HKEY_LOCAL_MACHINE)
	if root == "HKU" {
		at = syscall.HKEY_USERS
	}
	p, err := syscall.UTF16PtrFromString(key)
	if err != nil {
		return err
	}
	var h syscall.Handle
	switch err := syscall.RegOpenKeyEx(at, p, 0, syscall.KEY_QUERY_VALUE|0x0100 /* KEY_WOW64_64KEY */, &h); err {
	case nil:
	case syscall.ERROR_FILE_NOT_FOUND:
		return nil // its user signed off meanwhile: Windows wrote it then
	default:
		return err
	}
	defer syscall.RegCloseKey(h)
	if r, _, _ := procRegFlushKey.Call(uintptr(h)); r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

// flushRegistry: the final copy's call (regflush.go).
func (o *Options) flushRegistry(before string) {
	line, warn := flushHives(loadedHives(), flushHive, hiveFlushMost, before)
	if warn {
		line = "WARNING: " + line
	}
	o.logf("%s", line)
}
