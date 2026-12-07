//go:build !windows

package vhdx

import "os"

// OpenShared opens a file read-only. On this system an open file never
// blocks another reader.
func OpenShared(path string) (File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return osFile{f}, nil
}
