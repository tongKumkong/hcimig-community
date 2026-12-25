//go:build !windows

package main

import "errors"

// scmRuns: there is no service control manager here.
func scmRuns(string) (bool, error) { return false, errors.New("not Windows") }
