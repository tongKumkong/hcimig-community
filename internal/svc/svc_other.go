//go:build !linux && !windows

package svc

import "errors"

// Look: only a Linux and a Windows are asked.
func Look([]string) map[string]State { return nil }

// Start starts nothing here.
func Start(string) error { return errors.New("services are started on Linux and Windows only") }
