//go:build !linux && !windows

package source

func localFree(disks []string) map[string]int64 { return nil }
