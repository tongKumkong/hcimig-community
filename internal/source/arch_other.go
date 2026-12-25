//go:build !windows

package source

import "runtime"

func localArch() string { return runtime.GOARCH }
