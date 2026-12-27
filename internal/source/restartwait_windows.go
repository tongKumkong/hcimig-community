//go:build windows

package source

import (
	"syscall"
	"time"
)

// localRestartWait: since when this Windows has been waiting for a restart to
// finish what was installed (nil: it waits for none). Two parts of Windows say
// so, each by a key that is there as long as it waits: the component store
// (updates, roles and features) and Windows Update. The list of files to be
// renamed at the next start (PendingFileRenameOperations) is no such sign:
// antivirus programs and setups leave entries there all the time.
func localRestartWait() *time.Time {
	const cv = `SOFTWARE\Microsoft\Windows\CurrentVersion\`
	var marks []time.Time
	for _, k := range []string{cv + `Component Based Servicing\RebootPending`, cv + `WindowsUpdate\Auto Update\RebootRequired`} {
		if t, ok := regWritten(k); ok {
			marks = append(marks, t)
		}
	}
	var start time.Time
	if up := UpFor(); up > 0 {
		start = time.Now().Add(-up)
	}
	return restartWait(marks, start)
}

// regWritten: when a key of HKEY_LOCAL_MACHINE was last written to (false: it
// is not there, or cannot be read).
func regWritten(key string) (time.Time, bool) {
	kp, _ := syscall.UTF16PtrFromString(key)
	var h syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, kp, 0, syscall.KEY_READ|0x0100 /* KEY_WOW64_64KEY */, &h) != nil {
		return time.Time{}, false
	}
	defer syscall.RegCloseKey(h)
	var at syscall.Filetime
	if syscall.RegQueryInfoKey(h, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, &at) != nil {
		return time.Time{}, false
	}
	return time.Unix(0, at.Nanoseconds()), true
}
