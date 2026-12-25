//go:build !windows

package manager

import "syscall"

// freeRoomOf: the bytes free for this user on the disk that holds dir, and
// how many that disk has in all.
func freeRoomOf(dir string) (free, size int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Blocks) * int64(st.Bsize), nil
}
