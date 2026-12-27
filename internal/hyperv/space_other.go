//go:build !windows

package hyperv

import "errors"

// volumeSpace: Hyper-V is read on its own host, which runs Windows
// (space_windows.go). Elsewhere (the tests) Config.VolumeSpace stands in.
func volumeSpace(dir string) (Volume, error) {
	return Volume{}, errors.New("not on a Windows host")
}

func volumeInFile(root string) bool { return false }
