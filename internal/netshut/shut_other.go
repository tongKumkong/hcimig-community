//go:build !windows

package netshut

import "errors"

var errNotWindows = errors.New("this system is not a Windows")

// Prepare and Shut are for Windows only: a Linux agent pauses the writes instead.
func Prepare(string) error     { return errNotWindows }
func Shut(Plan) (Block, error) { return nil, errNotWindows }
func Clear() (bool, error)     { return false, nil }
