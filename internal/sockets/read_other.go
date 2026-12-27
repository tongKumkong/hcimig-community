//go:build !linux && !windows

package sockets

// Agents run on Linux and Windows only.

func Ports() []Port               { return nil }
func Conns(func(Conn))            {}
func HandOut(bool) (from, to int) { return 49152, 65535 }
func HangUp() (int, func())       { return 0, func() {} }
func HangUpLines() (_, _ string)  { return "", "" }
func Names(ports []Port) []string { return make([]string, len(ports)) }

func programs(map[uint64]bool) map[uint64]string { return nil }
