//go:build !windows

package main

import "os/exec"

func outlastServices(int) bool { return false }

func withoutWindow(*exec.Cmd) {}
