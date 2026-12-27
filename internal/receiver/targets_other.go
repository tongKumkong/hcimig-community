//go:build !linux

package receiver

import (
	"errors"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// ListAllDisks is only meaningful inside the Linux boot image.
func ListAllDisks([]string) ([]string, []transfer.DiskRef, error) {
	return nil, nil, errors.New("--all-disks is only available in the Linux boot image; name image files with --disk")
}

// HideUSB: see ListAllDisks.
func HideUSB(*trace.Logger, []transfer.TargetInfo) error { return nil }

// OpenTarget opens a raw image file as a destination (used for testing the
// receiver on a workstation).
func OpenTarget(path string) (transfer.TargetDisk, error) {
	return transfer.OpenImageTarget(path, 0)
}

// LocalInfo is only available on Linux.
func LocalInfo() (uuid string, macs []string, memMB int64) { return "", nil, 0 }
